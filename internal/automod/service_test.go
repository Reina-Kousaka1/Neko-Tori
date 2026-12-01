package automod

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/Reina-Kousaka1/NekoDB/protocol/v1"
)

type memoryStore struct {
	mu                sync.Mutex
	config            v1.AutoModConfig
	events            []v1.AutoModEvent
	ambiguousFailures map[string]int
	writeFailures     map[string]int
	attempts          map[string]int
	configFailures    int
	configAttempts    int
}

func (s *memoryStore) AutoModConfig(context.Context, string) (v1.AutoModConfig, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.configAttempts++
	if s.configFailures > 0 {
		s.configFailures--
		return v1.AutoModConfig{}, errors.New("simulated configuration read failure")
	}
	return s.config, nil
}

func (s *memoryStore) RecordAutoModDetection(_ context.Context, event v1.AutoModEvent) (v1.AutoModEvent, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.attempts == nil {
		s.attempts = make(map[string]int)
	}
	s.attempts[event.RuleID]++
	if s.writeFailures[event.RuleID] > 0 {
		s.writeFailures[event.RuleID]--
		return v1.AutoModEvent{}, false, errors.New("simulated storage failure")
	}
	for _, previous := range s.events {
		if previous.MessageID == event.MessageID && previous.RuleID == event.RuleID {
			return previous, true, nil
		}
	}
	event.Ordinal = uint64(len(s.events) + 1)
	s.events = append(s.events, event)
	if s.ambiguousFailures[event.RuleID] > 0 {
		s.ambiguousFailures[event.RuleID]--
		return event, false, errors.New("simulated lost acknowledgement")
	}
	return event, false, nil
}

func TestProcessRetriesAmbiguousDetectionWriteIdempotently(t *testing.T) {
	store := &memoryStore{config: v1.AutoModConfig{GuildID: "123456789012345678", Enabled: true, Rules: []v1.AutoModRule{
		{ID: "invite-link", Enabled: true, Threshold: 1},
	}}, ambiguousFailures: map[string]int{"invite-link": 1}}
	service, err := New(store)
	if err != nil {
		t.Fatal(err)
	}
	message := testMessage("111111111111111111", "https://discord.gg/example", 0)
	if err := service.Process(context.Background(), message); err != nil {
		t.Fatal(err)
	}
	if got := store.attempts["invite-link"]; got != 2 {
		t.Fatalf("record attempts=%d, want one retry", got)
	}
	if len(store.events) != 1 || store.events[0].MessageID != message.MessageID {
		t.Fatalf("retry created duplicate or lost detection: %+v", store.events)
	}
}

func TestProcessRetriesTransientConfigurationRead(t *testing.T) {
	store := &memoryStore{config: v1.AutoModConfig{GuildID: "123456789012345678", Enabled: true, Rules: []v1.AutoModRule{
		{ID: "invite-link", Enabled: true, Threshold: 1},
	}}, configFailures: 2}
	service, err := New(store)
	if err != nil {
		t.Fatal(err)
	}
	if err := service.Process(context.Background(), testMessage("111111111111111111", "https://discord.gg/example", 0)); err != nil {
		t.Fatal(err)
	}
	if store.configAttempts != 3 || len(store.events) != 1 {
		t.Fatalf("configuration retries=%d events=%+v", store.configAttempts, store.events)
	}
}

func TestProcessBoundsWriteRetriesAndContinuesOtherRules(t *testing.T) {
	store := &memoryStore{config: v1.AutoModConfig{GuildID: "123456789012345678", Enabled: true, Rules: []v1.AutoModRule{
		{ID: "invite-link", Enabled: true, Threshold: 1}, {ID: "mention-burst", Enabled: true, Threshold: 3},
	}}, writeFailures: map[string]int{"invite-link": writeAttempts}}
	service, err := New(store)
	if err != nil {
		t.Fatal(err)
	}
	err = service.Process(context.Background(), testMessage("111111111111111111", "https://discord.gg/example", 3))
	if err == nil {
		t.Fatal("persistent write failure was hidden")
	}
	if store.attempts["invite-link"] != writeAttempts || store.attempts["mention-burst"] != 1 {
		t.Fatalf("write attempts after failure: %+v", store.attempts)
	}
	if len(store.events) != 1 || store.events[0].RuleID != "mention-burst" {
		t.Fatalf("later matching rule was not recorded: %+v", store.events)
	}
}

func TestProcessDetectsInviteAndMentionWithoutPersistingContent(t *testing.T) {
	store := &memoryStore{config: v1.AutoModConfig{GuildID: "123456789012345678", Enabled: true, Rules: []v1.AutoModRule{
		{ID: "invite-link", Enabled: true, Threshold: 1}, {ID: "mention-burst", Enabled: true, Threshold: 3},
	}}}
	service, err := New(store)
	if err != nil {
		t.Fatal(err)
	}
	message := testMessage("111111111111111111", "Join https://discord.gg/example", 3)
	if err := service.Process(context.Background(), message); err != nil {
		t.Fatal(err)
	}
	if len(store.events) != 2 || store.events[0].RuleID != "invite-link" || store.events[1].RuleID != "mention-burst" {
		t.Fatalf("events=%+v", store.events)
	}
	for _, event := range store.events {
		if event.MessageID != message.MessageID || event.UserID != message.UserID {
			t.Fatalf("stored event=%+v", event)
		}
	}
}

func TestProcessRequiresOptInAndDetectsRepeatedMessages(t *testing.T) {
	store := &memoryStore{config: v1.AutoModConfig{GuildID: "123456789012345678", Enabled: false}}
	service, _ := New(store)
	first := testMessage("111111111111111111", "same message", 0)
	if err := service.Process(context.Background(), first); err != nil || len(store.events) != 0 {
		t.Fatalf("disabled policy events=%+v err=%v", store.events, err)
	}
	store.config = v1.AutoModConfig{GuildID: first.GuildID, Enabled: true, Rules: []v1.AutoModRule{
		{ID: "repeated-message", Enabled: true, Threshold: 2, WindowMS: 30_000},
	}}
	service.invalidateConfig(first.GuildID)
	if err := service.Process(context.Background(), first); err != nil || len(store.events) != 0 {
		t.Fatalf("first message events=%+v err=%v", store.events, err)
	}
	second := first
	second.MessageID = "222222222222222222"
	second.ObservedAt = first.ObservedAt.Add(time.Second)
	if err := service.Process(context.Background(), second); err != nil || len(store.events) != 1 || store.events[0].RuleID != "repeated-message" {
		t.Fatalf("repeat detection events=%+v err=%v", store.events, err)
	}
}

func TestSubmitEnforcesPerGuildQueueShareAndRejectsInvalidIdentifiers(t *testing.T) {
	service, _ := New(&memoryStore{})
	invalid := testMessage("not-a-discord-id", "text", 0)
	if service.Submit(invalid) {
		t.Fatal("invalid message identifier was accepted")
	}
	for i := 0; i < maxQueuedPerGuild; i++ {
		message := testMessage(decimalMessageID(i+1), "bounded", 0)
		message.GuildID = "111111111111111111"
		if !service.Submit(message) {
			t.Fatalf("queue rejected message %d before capacity", i)
		}
	}
	extra := testMessage("999999999999999999", "bounded", 0)
	extra.GuildID = "111111111111111111"
	if service.Submit(extra) || service.Dropped() != 1 {
		t.Fatalf("guild queue share accepted an extra message; dropped=%d", service.Dropped())
	}
	otherGuild := extra
	otherGuild.GuildID = "111111111111111115"
	otherGuild.MessageID = "333333333333333333"
	if shardForGuild(otherGuild.GuildID) != shardForGuild(extra.GuildID) {
		t.Fatal("fairness test guilds must share the same serial worker shard")
	}
	if !service.Submit(otherGuild) {
		t.Fatal("one busy guild prevented another guild from using its queue share")
	}
	if service.QueueDepth() != maxQueuedPerGuild+1 {
		t.Fatalf("queue depth=%d, want %d", service.QueueDepth(), maxQueuedPerGuild+1)
	}
}

func TestSubmitSerializesPerGuildAdmission(t *testing.T) {
	service, err := New(&memoryStore{})
	if err != nil {
		t.Fatal(err)
	}
	const attempts = queueCapacity
	var workers sync.WaitGroup
	accepted := make(chan struct{}, attempts)
	for i := 0; i < attempts; i++ {
		workers.Add(1)
		go func(index int) {
			defer workers.Done()
			message := testMessage(decimalMessageID(index+1), "bounded", 0)
			message.GuildID = "111111111111111111"
			if service.Submit(message) {
				accepted <- struct{}{}
			}
		}(i)
	}
	workers.Wait()
	close(accepted)
	if len(accepted) != maxQueuedPerGuild || service.QueueDepth() != maxQueuedPerGuild ||
		service.Dropped() != attempts-maxQueuedPerGuild {
		t.Fatalf("concurrent admission accepted=%d queued=%d dropped=%d; want %d/%d/%d",
			len(accepted), service.QueueDepth(), service.Dropped(), maxQueuedPerGuild, maxQueuedPerGuild, attempts-maxQueuedPerGuild)
	}
}

func TestSubmitSharedCapacityBoundsMultipleShards(t *testing.T) {
	service, err := New(&memoryStore{})
	if err != nil {
		t.Fatal(err)
	}
	guilds := []string{"111111111111111111", "111111111111111112", "111111111111111113", "111111111111111114"}
	seenShards := make(map[int]bool, workerCount)
	for _, guildID := range guilds {
		shard := shardForGuild(guildID)
		if seenShards[shard] {
			t.Fatalf("test guild %s shares shard %d", guildID, shard)
		}
		seenShards[shard] = true
	}
	for guildIndex, guildID := range guilds {
		for i := 0; i < maxQueuedPerGuild; i++ {
			message := testMessage(decimalMessageID(guildIndex*maxQueuedPerGuild+i+1), "bounded", 0)
			message.GuildID = guildID
			if !service.Submit(message) {
				t.Fatalf("shared queue rejected guild %d item %d before global capacity", guildIndex, i)
			}
		}
	}
	if queuedCount(service) != queueCapacity {
		t.Fatalf("queued=%d, want global capacity %d", queuedCount(service), queueCapacity)
	}
	if service.QueueDepth() != queueCapacity {
		t.Fatalf("shared queue depth=%d, want %d", service.QueueDepth(), queueCapacity)
	}
	extra := testMessage("999999999999999999", "bounded", 0)
	extra.GuildID = "111111111111111115"
	if service.Submit(extra) || service.Dropped() != 1 {
		t.Fatalf("global capacity admitted extra work; dropped=%d", service.Dropped())
	}
}

func TestSubmitSkipsGuildWithFreshDisabledPolicyCache(t *testing.T) {
	store := &memoryStore{config: v1.AutoModConfig{GuildID: "123456789012345678", Enabled: false}}
	service, err := New(store)
	if err != nil {
		t.Fatal(err)
	}
	message := testMessage("111111111111111111", "private message content", 0)
	if err := service.Process(context.Background(), message); err != nil {
		t.Fatal(err)
	}
	if queuedCount(service) != 0 || store.configAttempts != 1 {
		t.Fatalf("initial disabled-policy lookup queued work: queued=%d lookups=%d", queuedCount(service), store.configAttempts)
	}
	for guildIndex, guildID := range []string{"111111111111111112", "111111111111111113", "111111111111111114", "111111111111111115"} {
		for i := 0; i < maxQueuedPerGuild; i++ {
			queued := message
			queued.GuildID = guildID
			queued.MessageID = decimalMessageID(guildIndex*maxQueuedPerGuild + i + 1)
			if !service.Submit(queued) {
				t.Fatalf("unconfigured guild %d event %d was not admitted", guildIndex, i)
			}
		}
	}
	message.MessageID = "999999999999999999"
	if !service.Submit(message) {
		t.Fatal("freshly disabled guild policy was treated as a dropped event")
	}
	if queuedCount(service) != queueCapacity || service.Dropped() != 0 || store.configAttempts != 1 {
		t.Fatalf("cached disabled policy consumed queue or caused a drop: queued=%d dropped=%d lookups=%d",
			queuedCount(service), service.Dropped(), store.configAttempts)
	}
}

func TestSubmitDoesNotSkipExpiredDisabledPolicyCache(t *testing.T) {
	store := &memoryStore{config: v1.AutoModConfig{GuildID: "123456789012345678", Enabled: false}}
	service, err := New(store)
	if err != nil {
		t.Fatal(err)
	}
	message := testMessage("111111111111111111", "message after cache expiry", 0)
	if err := service.Process(context.Background(), message); err != nil {
		t.Fatal(err)
	}
	service.mu.Lock()
	cached := service.configs[message.GuildID]
	cached.loadedAt = time.Now().Add(-configCacheTTL)
	service.configs[message.GuildID] = cached
	service.mu.Unlock()
	message.MessageID = "222222222222222222"
	if !service.Submit(message) || queuedCount(service) != 1 {
		t.Fatal("expired disabled policy cache suppressed a fresh gateway event")
	}
}

func TestGuildsOnDifferentShardsProcessConcurrently(t *testing.T) {
	store := &concurrentConfigStore{arrived: make(chan struct{}, 2), release: make(chan struct{})}
	service, err := New(store)
	if err != nil {
		t.Fatal(err)
	}
	first := testMessage("111111111111111111", "one", 0)
	second := first
	for candidate := 2; candidate < 100; candidate++ {
		second.GuildID = decimalMessageID(candidate + 123456789012345600)
		if shardForGuild(first.GuildID) != shardForGuild(second.GuildID) {
			break
		}
	}
	if shardForGuild(first.GuildID) == shardForGuild(second.GuildID) {
		t.Fatal("could not find distinct worker shards")
	}
	second.MessageID = "222222222222222222"
	if !service.Submit(first) || !service.Submit(second) {
		t.Fatal("failed to submit shard test messages")
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		service.Run(ctx, nil)
		close(done)
	}()
	for i := 0; i < 2; i++ {
		select {
		case <-store.arrived:
		case <-time.After(2 * time.Second):
			close(store.release)
			cancel()
			<-done
			t.Fatal("different guild shards did not enter policy reads concurrently")
		}
	}
	close(store.release)
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("sharded AutoMod workers did not stop")
	}
}

type concurrentConfigStore struct {
	arrived chan struct{}
	release chan struct{}
}

func (s *concurrentConfigStore) AutoModConfig(ctx context.Context, guildID string) (v1.AutoModConfig, error) {
	s.arrived <- struct{}{}
	select {
	case <-s.release:
		return v1.AutoModConfig{GuildID: guildID, Enabled: false}, nil
	case <-ctx.Done():
		return v1.AutoModConfig{}, ctx.Err()
	}
}

func (*concurrentConfigStore) RecordAutoModDetection(context.Context, v1.AutoModEvent) (v1.AutoModEvent, bool, error) {
	return v1.AutoModEvent{}, false, nil
}

func queuedCount(service *Service) int {
	total := 0
	for _, queue := range service.queues {
		total += len(queue)
	}
	return total
}

func TestFuturePolicyCacheTimestampIsExpired(t *testing.T) {
	store := &memoryStore{config: v1.AutoModConfig{GuildID: "123456789012345678", Enabled: true, Rules: []v1.AutoModRule{
		{ID: "invite-link", Enabled: true, Threshold: 1},
	}}}
	service, err := New(store)
	if err != nil {
		t.Fatal(err)
	}
	message := testMessage("111111111111111111", "https://discord.gg/example", 0)
	service.configs[message.GuildID] = cachedConfig{value: v1.AutoModConfig{GuildID: message.GuildID}, loadedAt: time.Now().Add(time.Hour)}
	if service.cachedPolicyDisabled(message.GuildID, time.Now()) {
		t.Fatal("future-dated disabled policy suppressed a message")
	}
	if err := service.Process(context.Background(), message); err != nil {
		t.Fatal(err)
	}
	if store.configAttempts != 1 || len(store.events) != 1 {
		t.Fatalf("future-dated policy cache was trusted: config reads=%d events=%+v", store.configAttempts, store.events)
	}
}

func TestRunCountsMessagesThatExhaustPersistentStoreRetries(t *testing.T) {
	store := &memoryStore{configFailures: writeAttempts + 1}
	service, err := New(store)
	if err != nil {
		t.Fatal(err)
	}
	if !service.Submit(testMessage("111111111111111111", "https://discord.gg/example", 0)) {
		t.Fatal("valid event was not queued")
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		service.Run(ctx, nil)
		close(done)
	}()
	deadline := time.NewTimer(2 * time.Second)
	ticker := time.NewTicker(5 * time.Millisecond)
	defer deadline.Stop()
	defer ticker.Stop()
	for service.Failed() == 0 {
		select {
		case <-deadline.C:
			cancel()
			<-done
			t.Fatal("failed message count did not increase after retry exhaustion")
		case <-ticker.C:
		}
	}
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("AutoMod worker did not stop after cancellation")
	}
	if service.Failed() != 1 {
		t.Fatalf("failed count=%d, want 1", service.Failed())
	}
	retryMessage := testMessage("222222222222222222", "https://discord.gg/example", 0)
	if !service.Submit(retryMessage) || service.QueueDepth() != 1 {
		t.Fatal("processed event did not release its guild and global queue capacity")
	}
}

func testMessage(id, content string, mentions int) Message {
	return Message{GuildID: "123456789012345678", ChannelID: "223456789012345678", UserID: "323456789012345678",
		MessageID: id, Content: content, Mentions: mentions, ObservedAt: time.Date(2026, 11, 30, 10, 0, 0, 0, time.UTC)}
}

func decimalMessageID(value int) string {
	const digits = "00000000000000000000"
	text := ""
	for value > 0 {
		text = string(rune('0'+value%10)) + text
		value /= 10
	}
	if len(text) < len(digits) {
		text = digits[:len(digits)-len(text)] + text
	}
	return text
}
