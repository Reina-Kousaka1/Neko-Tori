package commands

import (
	"context"
	"math"
	"strconv"
	"strings"
	"sync"
	"testing"
)

type countingReceipt struct {
	expected, next, result int64
	exists                 bool
}

type countingStub struct {
	mu       sync.Mutex
	values   map[string]int64
	exists   map[string]bool
	receipts map[string]countingReceipt
}

func newCountingStub() *countingStub {
	return &countingStub{values: make(map[string]int64), exists: make(map[string]bool), receipts: make(map[string]countingReceipt)}
}

func (s *countingStub) CountingGet(_ context.Context, guild string) (int64, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.values[guild], s.exists[guild], nil
}

func (s *countingStub) CountingCompareAndSwap(_ context.Context, guild, requestID string,
	expected int64, expectedExists bool, next int64) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	key := guild + ":" + requestID
	if prior, ok := s.receipts[key]; ok {
		if prior.expected != expected || prior.exists != expectedExists || prior.next != next {
			return 0, countingRemoteError("IDEMPOTENCY_CONFLICT")
		}
		return prior.result, nil
	}
	if s.exists[guild] != expectedExists || s.values[guild] != expected {
		return 0, countingRemoteError("COUNTER_CONFLICT")
	}
	s.values[guild] = next
	s.exists[guild] = true
	s.receipts[key] = countingReceipt{expected: expected, exists: expectedExists, next: next, result: next}
	return s.values[guild], nil
}

type countingRemoteError string

func (e countingRemoteError) Error() string     { return string(e) }
func (e countingRemoteError) ErrorCode() string { return string(e) }

func TestCountingSequenceResetReplayAndGuildIsolation(t *testing.T) {
	db := newCountingStub()
	registry := NewRegistry()
	registry.counter = db
	ctx := context.Background()
	if got := registry.ProcessCountingMessage(ctx, "guild-a", "1001", "1"); got != "1 — nicely counted!" {
		t.Fatalf("first count response=%q", got)
	}
	if got := registry.ProcessCountingMessage(ctx, "guild-a", "1002", "4"); !strings.Contains(got, "reset to 1") {
		t.Fatalf("incorrect count response=%q", got)
	}
	if got := registry.ProcessCountingMessage(ctx, "guild-a", "1003", "1"); got != "1 — nicely counted!" {
		t.Fatalf("restart count response=%q", got)
	}
	if got := registry.ProcessCountingMessage(ctx, "guild-a", "1004", "2"); got != "2 — nicely counted!" {
		t.Fatalf("second count response=%q", got)
	}
	if got := registry.ProcessCountingMessage(ctx, "guild-a", "1003", "1"); !strings.Contains(got, "already processed") {
		t.Fatalf("replayed message response=%q", got)
	}
	if value, _, _ := db.CountingGet(ctx, "guild-a"); value != 2 {
		t.Fatalf("duplicate or changed replay altered count: %d", value)
	}
	if got := registry.ProcessCountingMessage(ctx, "guild-b", "2001", "1"); got != "1 — nicely counted!" {
		t.Fatalf("other guild response=%q", got)
	}
	if value, _, _ := db.CountingGet(ctx, "guild-a"); value != 2 {
		t.Fatalf("guild isolation failed: %d", value)
	}
}

func TestCountingConcurrentMessagesAcrossRegistriesRemainAtomicAndNonnegative(t *testing.T) {
	db := newCountingStub()
	registries := []*Registry{NewRegistry(), NewRegistry()}
	for _, registry := range registries {
		registry.counter = db
	}
	const total = 64
	var wait sync.WaitGroup
	for i := 1; i <= total; i++ {
		wait.Add(1)
		go func(n int) {
			defer wait.Done()
			registries[n%len(registries)].ProcessCountingMessage(context.Background(), "guild-a", strconv.Itoa(3000+n), "1")
		}(i)
	}
	wait.Wait()
	value, exists, err := db.CountingGet(context.Background(), "guild-a")
	if err != nil || !exists || value < 0 || value > 1 {
		t.Fatalf("concurrent counting value=%d exists=%v err=%v", value, exists, err)
	}
}

func TestCountingOverflowFailsClosed(t *testing.T) {
	db := newCountingStub()
	db.values["guild-a"], db.exists["guild-a"] = math.MaxInt64, true
	registry := NewRegistry()
	registry.counter = db
	if got := registry.ProcessCountingMessage(context.Background(), "guild-a", "4001", "9223372036854775807"); !strings.Contains(got, "supported limit") {
		t.Fatalf("overflow response=%q", got)
	}
	if db.values["guild-a"] != math.MaxInt64 {
		t.Fatal("overflow changed the stored counter")
	}
}
