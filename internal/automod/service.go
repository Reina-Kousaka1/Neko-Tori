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
	queueCapacity  = 256
	maxSenders     = 10_000
	maxGuilds      = 4_096
	maxContent     = 4_000
	configCacheTTL = time.Second
	writeAttempts  = 3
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

// Service processes a bounded queue in one worker so gateway callbacks never
// wait for NekoDB network or disk operations.
type Service struct {
	store   Store
	queue   chan Message
	dropped atomic.Uint64
	failed  atomic.Uint64
	mu      sync.Mutex
	repeat  map[string]repeatState
	configs map[string]cachedConfig
}

func New(store Store) (*Service, error) {
	if store == nil {
		return nil, errors.New("AutoMod store is required")
	}
	return &Service{store: store, queue: make(chan Message, queueCapacity), repeat: make(map[string]repeatState),
		configs: make(map[string]cachedConfig)}, nil
}

// Submit queues a message without blocking the gateway. False means the event
// was rejected or the bounded queue is full; callers may count/report drops.
func (s *Service) Submit(message Message) bool {
	if s == nil || !validMessage(message) {
		return false
	}
	message.ObservedAt = message.ObservedAt.UTC()
	select {
	case s.queue <- message:
		return true
	default:
		s.dropped.Add(1)
		return false
	}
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

// Run processes queued events until ctx is cancelled. It does not retry
// ambiguous writes itself; the same Discord message/rule keys are safe to
// submit again through NekoDB's idempotency receipts.
func (s *Service) Run(ctx context.Context, onError func(error)) {
	if s == nil || ctx == nil {
		return
	}
	var lastError time.Time
	report := func(err error) {
		if onError == nil {
			return
		}
		now := time.Now()
		if lastError.IsZero() || now.Sub(lastError) >= 30*time.Second {
			lastError = now
			onError(err)
		}
	}
	for {
		select {
		case <-ctx.Done():
			drainCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			for {
				select {
				case message := <-s.queue:
					if err := s.Process(drainCtx, message); err != nil {
						s.failed.Add(1)
						if onError != nil {
							report(err)
						}
					}
				case <-drainCtx.Done():
					return
				default:
					return
				}
			}
		case message := <-s.queue:
			if err := s.Process(ctx, message); err != nil {
				s.failed.Add(1)
				if onError != nil {
					report(err)
				}
			}
		}
	}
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
			if firstErr == nil {
				firstErr = err
			}
		}
	}
	return firstErr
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
	if cached, ok := s.configs[guildID]; ok && now.Sub(cached.loadedAt) < configCacheTTL {
		config := cached.value
		config.Rules = append([]v1.AutoModRule(nil), config.Rules...)
		s.mu.Unlock()
		return config, nil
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
