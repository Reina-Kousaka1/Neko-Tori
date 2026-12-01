package commands

import (
	"context"
	"strings"
	"testing"
	"time"
)

type moderationExecutorStub struct {
	action, target, reason string
	duration               time.Duration
	historyLimit           int
	purgeChannel           string
	purgeLimit             int
	reviewNumber           uint64
	reviewOutcome          string
	reviewEvidence         string
	reconcileNumber        uint64
}

func (s *moderationExecutorStub) ExecuteModeration(_ context.Context, _ Invocation, action, target, reason string,
	duration time.Duration) (string, error) {
	s.action, s.target, s.reason, s.duration = action, target, reason, duration
	return "recorded", nil
}

func (s *moderationExecutorStub) ExecuteModerationHistory(_ context.Context, _ Invocation, limit int) (string, error) {
	s.historyLimit = limit
	return "recent cases", nil
}

func (s *moderationExecutorStub) ExecutePurge(_ context.Context, _ Invocation, channel string, limit int, reason string) (string, error) {
	s.purgeChannel, s.purgeLimit, s.reason = channel, limit, reason
	return "purged", nil
}

func (s *moderationExecutorStub) ExecuteModerationResolution(_ context.Context, _ Invocation, number uint64,
	outcome, evidence string) (string, error) {
	s.reviewNumber, s.reviewOutcome, s.reviewEvidence = number, outcome, evidence
	return "reviewed", nil
}

func (s *moderationExecutorStub) ExecuteModerationReconciliation(_ context.Context, _ Invocation, number uint64) (string, error) {
	s.reconcileNumber = number
	return "reconciled", nil
}

func TestModerationCommandsShareRegistryAndParseInputs(t *testing.T) {
	registry := NewRegistry()
	executor := &moderationExecutorStub{}
	if err := registry.RegisterModerationCommands(executor); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"warn", "timeout", "kick", "ban", "unban", "purge", "cases", "case-resolve", "case-reconcile"} {
		definition, ok := registry.Definition(name)
		if !ok || !definition.Ephemeral {
			t.Fatalf("moderation command %q definition=%+v present=%v", name, definition, ok)
		}
	}
	ctx := WithInvocation(context.Background(), Invocation{GuildID: "100", UserID: "200", RequestID: "300"})
	response, found, err := registry.Execute(ctx, "timeout", []string{"<@!400>", "30m", "Repeated", "flooding"})
	if err != nil || !found || response != "recorded" || executor.action != "timeout" || executor.target != "400" ||
		executor.reason != "Repeated flooding" || executor.duration != 30*time.Minute {
		t.Fatalf("response=%q found=%v err=%v executor=%+v", response, found, err, executor)
	}
	response, found, err = registry.Execute(ctx, "purge", []string{"<#500>", "37", "clean up"})
	if err != nil || !found || response != "purged" || executor.purgeChannel != "500" || executor.purgeLimit != 37 || executor.reason != "clean up" {
		t.Fatalf("purge response=%q found=%v err=%v executor=%+v", response, found, err, executor)
	}
	response, found, err = registry.Execute(ctx, "purge", []string{"500", "101"})
	if err != nil || !found || executor.purgeLimit != 37 || !strings.Contains(response, "1 to 100") {
		t.Fatalf("invalid purge response=%q found=%v err=%v limit=%d", response, found, err, executor.purgeLimit)
	}
	response, found, err = registry.Execute(ctx, "timeout", []string{"400", "29d"})
	if err != nil || !found || executor.duration != 30*time.Minute {
		t.Fatalf("invalid timeout should be rejected before execution; response=%q found=%v err=%v executor=%+v", response, found, err, executor)
	}
	response, found, err = registry.Execute(ctx, "cases", []string{"8"})
	if err != nil || !found || response != "recent cases" || executor.historyLimit != 8 {
		t.Fatalf("cases response=%q found=%v err=%v limit=%d", response, found, err, executor.historyLimit)
	}
	response, found, err = registry.Execute(ctx, "cases", []string{"9"})
	if err != nil || !found || executor.historyLimit != 8 || !strings.Contains(response, "limit from 1 to 8") {
		t.Fatalf("invalid cases limit response=%q found=%v err=%v limit=%d", response, found, err, executor.historyLimit)
	}
	privateCtx := WithInvocation(context.Background(), Invocation{GuildID: "100", UserID: "200", RequestID: "301", PrivateResponse: true})
	response, found, err = registry.Execute(privateCtx, "case-resolve", []string{"42", "SUCCEEDED", "Verified", "audit entry"})
	if err != nil || !found || response != "reviewed" || executor.reviewNumber != 42 || executor.reviewOutcome != "succeeded" ||
		executor.reviewEvidence != "Verified audit entry" {
		t.Fatalf("case-resolve response=%q found=%v err=%v executor=%+v", response, found, err, executor)
	}
	for _, invalid := range [][]string{{"0", "succeeded", "evidence"}, {"42", "unknown", "evidence"}, {"42", "failed"}, {"42", "failed", strings.Repeat("x", 513)}} {
		response, found, err = registry.Execute(privateCtx, "case-resolve", invalid)
		if err != nil || !found || response == "reviewed" {
			t.Fatalf("invalid case-resolve args=%v response=%q found=%v err=%v", invalid, response, found, err)
		}
	}
	response, found, err = registry.Execute(privateCtx, "case-reconcile", []string{"42"})
	if err != nil || !found || response != "reconciled" || executor.reconcileNumber != 42 {
		t.Fatalf("case-reconcile response=%q found=%v err=%v executor=%+v", response, found, err, executor)
	}
	for _, invalid := range [][]string{{}, {"0"}, {"bad"}, {"42", "43"}} {
		response, found, err = registry.Execute(privateCtx, "case-reconcile", invalid)
		if err != nil || !found || response == "reconciled" || executor.reconcileNumber != 42 {
			t.Fatalf("invalid case-reconcile args=%v response=%q found=%v err=%v", invalid, response, found, err)
		}
	}
	publicCtx := WithInvocation(context.Background(), Invocation{GuildID: "100", UserID: "200", RequestID: "302"})
	response, found, err = registry.Execute(publicCtx, "case-reconcile", []string{"42"})
	if err != nil || !found || response == "reconciled" || executor.reconcileNumber != 42 {
		t.Fatalf("public case-reconcile response=%q found=%v err=%v", response, found, err)
	}
}

func TestModerationRegistrationDoesNotPartiallyModifyRegistry(t *testing.T) {
	registry := NewRegistry()
	if err := registry.Register(Definition{Name: "warn", Description: "existing", Handler: func(context.Context, []string) (string, error) {
		return "", nil
	}}); err != nil {
		t.Fatal(err)
	}
	if err := registry.RegisterModerationCommands(&moderationExecutorStub{}); err == nil {
		t.Fatal("registration collision was accepted")
	}
	for _, name := range []string{"timeout", "kick", "ban", "unban", "purge", "cases", "case-resolve", "case-reconcile"} {
		if _, ok := registry.Definition(name); ok {
			t.Fatalf("partial registration left command %q", name)
		}
	}
}
