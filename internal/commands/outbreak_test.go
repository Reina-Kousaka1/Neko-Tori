package commands

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestOutbreakScenarioRulesAndReplay(t *testing.T) {
	roll := 79
	manager := &OutbreakManager{replays: make(map[string]outbreakReplay), choose: func(int) (int, error) { return roll, nil }, now: time.Now}
	success := manager.Resolve("100", "200", "300", "shelter")
	if !strings.Contains(success, "made it through") || !strings.Contains(success, "No Neko Coins") {
		t.Fatalf("shelter result = %q", success)
	}
	if replay := manager.Resolve("100", "200", "300", "shelter"); replay != success {
		t.Fatalf("duplicate replay = %q, want %q", replay, success)
	}
	if conflict := manager.Resolve("100", "200", "300", "rescue"); !strings.Contains(conflict, "different outbreak choice") {
		t.Fatalf("idempotency conflict = %q", conflict)
	}
	roll = 55
	failure := manager.Resolve("100", "200", "301", "supply-run")
	if !strings.Contains(failure, "didn't work") {
		t.Fatalf("supply run threshold result = %q", failure)
	}
	roll = 54
	if got := manager.Resolve("100", "200", "303", "supply-run"); !strings.Contains(got, "made it through") {
		t.Fatalf("successful supply run result = %q", got)
	}
	if invalid := manager.Resolve("100", "200", "302", "fight"); !strings.Contains(invalid, "Choose shelter") {
		t.Fatalf("unsupported choice response = %q", invalid)
	}
}

func TestOutbreakReplayExpiryAndInvalidRandomResults(t *testing.T) {
	now := time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC)
	roll := 0
	manager := &OutbreakManager{replays: make(map[string]outbreakReplay), choose: func(int) (int, error) { return roll, nil }, now: func() time.Time { return now }}
	initial := manager.Resolve("100", "200", "300", "shelter")
	roll = 99
	if stillReplayed := manager.Resolve("100", "200", "300", "shelter"); stillReplayed != initial {
		t.Fatalf("result changed within replay lifetime: %q != %q", stillReplayed, initial)
	}
	now = now.Add(outbreakReplayTTL)
	if expired := manager.Resolve("100", "200", "300", "shelter"); !strings.Contains(expired, "didn't work") {
		t.Fatalf("expired replay was not resolved afresh: %q", expired)
	}
	for index, value := range []int{-1, 100} {
		manager.choose = func(int) (int, error) { return value, nil }
		requestID := []string{"304", "305"}[index]
		response := manager.Resolve("100", "200", requestID, "rescue")
		if !strings.Contains(response, "couldn't safely resolve") {
			t.Errorf("invalid entropy value %d produced response %q", value, response)
		}
	}
}

func TestOutbreakConcurrentDuplicateAndGuildIsolation(t *testing.T) {
	manager := &OutbreakManager{replays: make(map[string]outbreakReplay), choose: func(int) (int, error) { return 0, nil }, now: time.Now}
	const callers = 20
	responses := make([]string, callers)
	var wg sync.WaitGroup
	for i := range responses {
		wg.Add(1)
		go func(index int) {
			defer wg.Done()
			responses[index] = manager.Resolve("100", "200", "300", "rescue")
		}(i)
	}
	wg.Wait()
	for _, response := range responses[1:] {
		if response != responses[0] {
			t.Fatalf("concurrent replay responses differ: %q and %q", response, responses[0])
		}
	}
	if otherGuild := manager.Resolve("101", "200", "300", "rescue"); otherGuild != responses[0] {
		t.Fatalf("same user action in a separate guild should have an independent replay identity: %q", otherGuild)
	}
	if len(manager.replays) != 2 {
		t.Fatalf("separate guild request was not recorded independently: %d replay records", len(manager.replays))
	}
}

func TestOutbreakCommandRoutesAndValidates(t *testing.T) {
	registry, err := DefaultRegistry(healthStub{})
	if err != nil {
		t.Fatal(err)
	}
	definition, ok := registry.Definition("outbreak")
	if !ok || !definition.Ephemeral || len(definition.Options) != 1 || len(definition.Options[0].Choices) != 3 || helpCategoryFor("outbreak") != "games" {
		t.Fatalf("outbreak definition=%+v exists=%v", definition, ok)
	}
	ctx := WithInvocation(context.Background(), Invocation{GuildID: "100", UserID: "200", RequestID: "300"})
	if response, found, err := registry.Execute(ctx, "outbreak", []string{"rescue"}); err != nil || !found || !strings.Contains(response, "rescue") {
		t.Fatalf("command response=%q found=%v err=%v", response, found, err)
	}
	name, args, matched := ParsePrefix("nya!outbreak shelter", "900")
	if !matched || name != "outbreak" || len(args) != 1 || args[0] != "shelter" {
		t.Fatalf("prefix parse=%q %v matched=%v", name, args, matched)
	}
	name, args, matched = ParsePrefix("<@900> outbreak supply-run", "900")
	if !matched || name != "outbreak" || len(args) != 1 || args[0] != "supply-run" {
		t.Fatalf("mention parse=%q %v matched=%v", name, args, matched)
	}
}
