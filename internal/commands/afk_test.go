package commands

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestAFKStatusIsGuildScopedSanitizedAndExpires(t *testing.T) {
	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	manager := &AFKManager{statuses: make(map[string]AFKStatus), now: func() time.Time { return now }}
	if !manager.Set("100", "200", "@everyone\nback soon") {
		t.Fatal("could not set valid AFK status")
	}
	status, exists := manager.Status("100", "200")
	if !exists || strings.Contains(status.Reason, "@everyone") || !strings.Contains(status.Reason, "@\u200beveryone") {
		t.Fatalf("unsafe or missing AFK status: %+v exists=%v", status, exists)
	}
	if _, exists := manager.Status("101", "200"); exists {
		t.Fatal("AFK status leaked into another guild")
	}
	now = now.Add(afkStatusTTL)
	if _, exists := manager.Status("100", "200"); exists {
		t.Fatal("expired AFK status remained available")
	}
}

func TestAFKCommandRoutesAndClearsOnNextMessage(t *testing.T) {
	registry, err := DefaultRegistry(healthStub{})
	if err != nil {
		t.Fatal(err)
	}
	definition, ok := registry.Definition("afk")
	if !ok || !definition.Ephemeral || len(definition.Options) != 1 || definition.Options[0].Name != "reason" || helpCategoryFor("afk") != "social" {
		t.Fatalf("AFK registration=%+v exists=%v", definition, ok)
	}
	ctx := WithInvocation(context.Background(), Invocation{GuildID: "100", UserID: "200", RequestID: "300"})
	response, found, err := registry.Execute(ctx, "afk", []string{"in a meeting"})
	if err != nil || !found || !strings.Contains(response, "will clear") {
		t.Fatalf("AFK set response=%q found=%v err=%v", response, found, err)
	}
	status, exists := registry.AFKStatus("100", "200")
	if !exists || status.Reason != "in a meeting" {
		t.Fatalf("AFK status=%+v exists=%v", status, exists)
	}
	name, args, matched := ParsePrefix("nya!afk", "900")
	if !matched || name != "afk" || len(args) != 0 {
		t.Fatalf("AFK prefix parse=%q %v matched=%v", name, args, matched)
	}
	status, cleared := registry.ClearAFKStatus("100", "200")
	if !cleared || status.Reason != "in a meeting" {
		t.Fatalf("AFK clear status=%+v cleared=%v", status, cleared)
	}
	if _, exists := registry.AFKStatus("100", "200"); exists {
		t.Fatal("cleared AFK status still exists")
	}
	response, found, err = registry.Execute(ctx, "afk", []string{"back", "after", "dinner"})
	if err != nil || !found || !strings.Contains(response, "will clear") {
		t.Fatalf("prefix-style multiword AFK response=%q found=%v err=%v", response, found, err)
	}
	status, exists = registry.AFKStatus("100", "200")
	if !exists || status.Reason != "back after dinner" {
		t.Fatalf("multiword AFK status=%+v exists=%v", status, exists)
	}
}

func TestAFKRejectsOversizedReasonsAndBoundsEntries(t *testing.T) {
	manager := &AFKManager{statuses: make(map[string]AFKStatus), now: time.Now}
	if manager.Set("100", "200", strings.Repeat("x", afkMaxReason+1)) {
		t.Fatal("oversized AFK reason was accepted")
	}
	manager.statuses = make(map[string]AFKStatus, afkMaxUsers)
	for i := 0; i < afkMaxUsers; i++ {
		manager.statuses["g\x00"+string(rune(i+1))] = AFKStatus{Reason: "occupied", Since: time.Now()}
	}
	if manager.Set("100", "200", "away") {
		t.Fatal("AFK manager exceeded its configured bound")
	}
}
