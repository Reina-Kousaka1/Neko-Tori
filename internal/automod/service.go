// Package automod detects configured message patterns and writes content-free
// audit records. It deliberately performs no moderation actions.
package automod

import (
	"context"
	"crypto/sha256"
	"errors"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Reina-Kousaka1/NekoDB/protocol/v1"
)

const (
	queueCapacity     = 256
	workerCount       = 4
	maxQueuedPerGuild = queueCapacity / workerCount
	maxSenders        = 10_000
	maxGuilds         = 4_096
	maxContent        = 4_000
	configCacheTTL    = time.Second
	writeAttempts     = 3
)

var inviteLink = regexp.MustCompile(`(?i)(?:https?://)?(?:www\.)?(?:discord\.gg|discord(?:app)?\.com/invite)/[a-z0-9-]+`)

// Store is the narrow durable interface used by the detection worker.
type Store interface {
	AutoModConfig(context.Context, string) (v1.AutoModConfig, error)
	RecordAutoModDetection(context.Context, v1.AutoModEvent) (v1.AutoModEvent, bool, error)
}

// Message contains gateway fields needed for detection. Content is held only
// in the bounded in-memory queue and is never sent to NekoDB or logged.
type Message struct {
	GuildID    string
	ChannelID  string
	UserID     string
	MessageID  string
	Content    string
	Mentions   int
	ObservedAt time.Time
}

type repeatState struct {
	digest [32]byte
	count  int
	seenAt time.Time
}

type cachedConfig struct {
	value    v1.AutoModConfig
	loadedAt time.Time
}

// Service processes bounded, guild-sharded queues so gateway callbacks never
// wait for NekoDB network or disk operations.
type Service struct {
	store       Store
	spool       *Spool
	queues      []chan Message
	slots       chan struct{}
	admissionMu sync.Mutex
	guildQueued map[string]int
	dropped     atomic.Uint64
	failed      atomic.Uint64
	mu          sync.Mutex
	repeat      map[string]repeatState
	configs     map[string]cachedConfig
}

func New(store Store) (*Service, error) {
	return NewWithSpool(store, nil)
}

// NewWithSpool creates the detection worker with an optional encrypted retry
// spool. A failed NekoDB write is acknowledged locally only after the event is
// durably sealed by that spool.
func NewWithSpool(store Store, spool *Spool) (*Service, error) {
	if store == nil {
		return nil, errors.New("AutoMod store is required")
	}
	queues := make([]chan Message, workerCount)
	for i := range queues {
		queues[i] = make(chan Message, queueCapacity)
	}
	return &Service{store: store, spool: spool, queues: queues, slots: make(chan struct{}, queueCapacity), repeat: make(map[string]repeatState),
		guildQueued: make(map[string]int), configs: make(map[string]cachedConfig)}, nil
}

// Submit queues a message without blocking the gateway. A fresh cached
// disabled policy means the message is accepted without entering the queue.
// False means the event was invalid, the bounded queue is full, or this guild
// already occupies its fair share of pending work.
func (s *Service) Submit(message Message) bool {
	if s == nil || !validMessage(message) {
		return false
	}
	if s.cachedPolicyDisabled(message.GuildID, time.Now()) {
		return true
	}
	message.ObservedAt = message.ObservedAt.UTC()
	queue := s.queues[shardForGuild(message.GuildID)]
	s.admissionMu.Lock()
	defer s.admissionMu.Unlock()
	if s.guildQueued[message.GuildID] >= maxQueuedPerGuild {
		s.dropped.Add(1)
		return false
	}
	select {
	case s.slots <- struct{}{}:
	default:
		s.dropped.Add(1)
		return false
	}
	select {
	case queue <- message:
		s.guildQueued[message.GuildID]++
		return true
	default:
		<-s.slots
		s.dropped.Add(1)
		return false
	}
}

func (s *Service) releaseQueuedSlot(guildID string) {
	s.admissionMu.Lock()
	defer s.admissionMu.Unlock()
	if queued := s.guildQueued[guildID]; queued <= 1 {
		delete(s.guildQueued, guildID)
	} else {
		s.guildQueued[guildID] = queued - 1
	}
	<-s.slots
}

func (s *Service) cachedPolicyDisabled(guildID string, now time.Time) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	cached, ok := s.configs[guildID]
	if !ok {
		return false
	}
	age := now.Sub(cached.loadedAt)
	return age >= 0 && age < configCacheTTL && !cached.value.Enabled
}

// Dropped returns the number of messages rejected after the queue filled.
func (s *Service) Dropped() uint64 {
	if s == nil {
		return 0
	}
	return s.dropped.Load()
}

// Failed returns the number of queued messages whose policy read or detection
// write exhausted its bounded retry policy. This is a process-local signal;
// it does not recover the event or prove that NekoDB retained it.
func (s *Service) Failed() uint64 {
	if s == nil {
		return 0
	}
	return s.failed.Load()
}

// QueueDepth returns the number of messages waiting across all bounded shards.
// It excludes messages already being processed by a worker.
func (s *Service) QueueDepth() uint64 {
	if s == nil {
		return 0
	}
	return uint64(len(s.slots))
}

// Pending returns the number of verified, encrypted records awaiting NekoDB.
func (s *Service) Pending() uint64 {
	if s == nil || s.spool == nil {
		return 0
	}
	count, err := s.spool.Count()
	if err != nil {
		return 1
	}
	return count
}

// Run processes queued events until ctx is cancelled. It does not retry
// ambiguous writes itself; the same Discord message/rule keys are safe to
// submit again through NekoDB's idempotency receipts.
func (s *Service) Run(ctx context.Context, onError func(error)) {
	if s == nil || ctx == nil {
		return
	}
	var lastError time.Time
	var lastErrorMu sync.Mutex
	replayTicker := time.NewTicker(5 * time.Second)
	defer replayTicker.Stop()
	report := func(err error) {
		if onError == nil {
			return
		}
		now := time.Now()
		lastErrorMu.Lock()
		shouldReport := lastError.IsZero() || now.Sub(lastError) >= 30*time.Second
		if shouldReport {
			lastError = now
		}
		lastErrorMu.Unlock()
		if shouldReport {
			onError(err)
		}
	}
	if s.spool != nil {
		if err := s.replaySpool(ctx); err != nil && onError != nil {
			report(err)
		}
	}
	workerCtx, stopWorkers := context.WithCancel(ctx)
	var workers sync.WaitGroup
	workers.Add(len(s.queues))
	for _, queue := range s.queues {
		go func(queue <-chan Message) {
			defer workers.Done()
			for {
				select {
				case <-workerCtx.Done():
					return
				case message := <-queue:
					s.releaseQueuedSlot(message.GuildID)
					if err := s.Process(workerCtx, message); err != nil {
						s.failed.Add(1)
						report(err)
					}
				}
			}
		}(queue)
	}
	for {
		select {
		case <-ctx.Done():
			stopWorkers()
			workers.Wait()
			drainCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			for _, queue := range s.queues {
				for {
					select {
					case message := <-queue:
						s.releaseQueuedSlot(message.GuildID)
						if err := s.Process(drainCtx, message); err != nil {
							s.failed.Add(1)
							report(err)
						}
					case <-drainCtx.Done():
						return
					default:
						goto nextQueue
					}
				}
			nextQueue:
			}
			return
		case <-replayTicker.C:
			if err := s.replaySpool(ctx); err != nil && onError != nil {
				report(err)
			}
		}
	}
}

func shardForGuild(guildID string) int {
	shard := 0
	for i := 0; i < len(guildID); i++ {
		shard = (shard*10 + int(guildID[i]-'0')) % workerCount
	}
	return shard
}

// Process loads the persisted policy, evaluates bounded rules, and persists
// only rule IDs and Discord identifiers. It is exported for deterministic tests.
func (s *Service) Process(ctx context.Context, message Message) error {
	if s == nil || ctx == nil || !validMessage(message) {
		return errors.New("invalid AutoMod event")
	}
	var config v1.AutoModConfig
	err := retry(ctx, func() error {
		var loadErr error
		config, loadErr = s.getConfig(ctx, message.GuildID)
		return loadErr
	})
	if err != nil || !config.Enabled {
		return err
	}
	var firstErr error
	for _, rule := range config.Rules {
		if !rule.Enabled {
			continue
		}
		matched := false
		switch rule.ID {
		case "mention-burst":
			matched = message.Mentions >= rule.Threshold
		case "invite-link":
			matched = inviteLink.MatchString(message.Content)
		case "repeated-message":
			matched = s.repeated(message, rule)
		}
		if !matched {
			continue
		}
		err := s.recordDetection(ctx, v1.AutoModEvent{GuildID: message.GuildID,
			MessageID: message.MessageID, ChannelID: message.ChannelID, UserID: message.UserID,
			RuleID: rule.ID, ObservedAt: message.ObservedAt})
		if err != nil {
			event := v1.AutoModEvent{GuildID: message.GuildID, MessageID: message.MessageID,
				ChannelID: message.ChannelID, UserID: message.UserID, RuleID: rule.ID, ObservedAt: message.ObservedAt}
			if s.spool != nil {
				if spoolErr := s.spool.Save(event); spoolErr == nil {
					continue
				} else {
					err = errors.Join(err, spoolErr)
				}
			}
			if firstErr == nil {
				firstErr = err
			}
		}
	}
	return firstErr
}

func (s *Service) replaySpool(ctx context.Context) error {
	if s == nil || s.spool == nil {
		return nil
	}
	events, err := s.spool.NextBatch()
	if err != nil {
		return err
	}
	for _, event := range events {
		if err := s.recordDetection(ctx, event); err != nil {
			return err
		}
		if err := s.spool.Ack(event); err != nil {
			return err
		}
	}
	return nil
}

// Close clears the spool cipher state after its worker has stopped.
func (s *Service) Close() {
	if s != nil && s.spool != nil {
		s.spool.Close()
	}
}

func (s *Service) recordDetection(ctx context.Context, event v1.AutoModEvent) error {
	return retry(ctx, func() error {
		_, _, err := s.store.RecordAutoModDetection(ctx, event)
		return err
	})
}

func retry(ctx context.Context, operation func() error) error {
	var lastErr error
	for attempt := 0; attempt < writeAttempts; attempt++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := operation(); err == nil {
			return nil
		} else {
			lastErr = err
		}
		if attempt+1 == writeAttempts {
			break
		}
		delay := time.Duration(1<<attempt) * 50 * time.Millisecond
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
			return ctx.Err()
		case <-timer.C:
		}
	}
	return lastErr
}

func (s *Service) getConfig(ctx context.Context, guildID string) (v1.AutoModConfig, error) {
	now := time.Now()
	s.mu.Lock()
	if cached, ok := s.configs[guildID]; ok {
		age := now.Sub(cached.loadedAt)
		if age >= 0 && age < configCacheTTL {
			config := cached.value
			config.Rules = append([]v1.AutoModRule(nil), config.Rules...)
			s.mu.Unlock()
			return config, nil
		}
	}
	s.mu.Unlock()
	config, err := s.store.AutoModConfig(ctx, guildID)
	if err != nil {
		return v1.AutoModConfig{}, err
	}
	config.Rules = append([]v1.AutoModRule(nil), config.Rules...)
	s.mu.Lock()
	if len(s.configs) >= maxGuilds {
		oldestGuild := ""
		var oldest time.Time
		for candidate, cached := range s.configs {
			if oldestGuild == "" || cached.loadedAt.Before(oldest) {
				oldestGuild, oldest = candidate, cached.loadedAt
			}
		}
		delete(s.configs, oldestGuild)
	}
	s.configs[guildID] = cachedConfig{value: config, loadedAt: now}
	s.mu.Unlock()
	return config, nil
}

func (s *Service) invalidateConfig(guildID string) {
	if s == nil {
		return
	}
	s.mu.Lock()
	delete(s.configs, guildID)
	s.mu.Unlock()
}

func (s *Service) repeated(message Message, rule v1.AutoModRule) bool {
	if len(message.Content) == 0 || len(message.Content) > maxContent || rule.WindowMS <= 0 {
		return false
	}
	digest := sha256.Sum256([]byte(strings.TrimSpace(message.Content)))
	key := message.GuildID + ":" + message.ChannelID + ":" + message.UserID
	now := message.ObservedAt
	s.mu.Lock()
	defer s.mu.Unlock()
	for sender, state := range s.repeat {
		if now.Sub(state.seenAt) > 10*time.Minute || now.Before(state.seenAt) {
			delete(s.repeat, sender)
		}
	}
	state, exists := s.repeat[key]
	if !exists || now.Sub(state.seenAt) > time.Duration(rule.WindowMS)*time.Millisecond || state.digest != digest {
		state = repeatState{digest: digest, count: 1, seenAt: now}
	} else {
		if state.count < rule.Threshold {
			state.count++
		}
		state.seenAt = now
	}
	if len(s.repeat) >= maxSenders {
		oldestKey := ""
		var oldest time.Time
		for candidate, candidateState := range s.repeat {
			if oldestKey == "" || candidateState.seenAt.Before(oldest) {
				oldestKey, oldest = candidate, candidateState.seenAt
			}
		}
		if oldestKey != key {
			delete(s.repeat, oldestKey)
		}
	}
	s.repeat[key] = state
	return state.count >= rule.Threshold
}

func validMessage(message Message) bool {
	return decimalID(message.GuildID) && decimalID(message.ChannelID) && decimalID(message.UserID) &&
		decimalID(message.MessageID) && message.Mentions >= 0 && message.Mentions <= 100 &&
		len(message.Content) <= maxContent && !message.ObservedAt.IsZero()
}

func decimalID(value string) bool {
	if value == "" || len(value) > 20 {
		return false
	}
	for _, character := range value {
		if character < '0' || character > '9' {
			return false
		}
	}
	return true
}
