package commands

import (
	"context"
	"errors"
	"reflect"
	"testing"
)

type healthStub struct{ err error }

func (s healthStub) Health(context.Context) error { return s.err }

type economyStub struct{ cooldown bool }

func (economyStub) Health(context.Context) error { return nil }
func (s economyStub) Daily(context.Context, string, string, string) (int64, int64, uint64, bool, error) {
	if s.cooldown {
		return 0, 0, 0, false, cooldownStub{}
	}
	return 100, 250, 3, false, nil
}
func (economyStub) Balance(context.Context, string, string) (int64, error) { return 250, nil }

type cooldownStub struct{}

func (cooldownStub) Error() string         { return "cooldown" }
func (cooldownStub) IsDailyCooldown() bool { return true }

func TestPrefixAndMentionUseSharedCommandNames(t *testing.T) {
	tests := []struct {
		content string
		name    string
		args    []string
		matched bool
	}{
		{"j!ping", "ping", nil, true},
		{" j!db-health now ", "db-health", []string{"now"}, true},
		{"<@123> ping", "ping", nil, true},
		{"<@!123> DB-HEALTH", "db-health", nil, true},
		{"<@124> ping", "", nil, false},
		{"unrelated", "", nil, false},
		{"j!", "", nil, false},
	}
	for _, test := range tests {
		name, args, matched := ParsePrefix(test.content, "123")
		if name != test.name || !reflect.DeepEqual(args, test.args) || matched != test.matched {
			t.Errorf("ParsePrefix(%q)=(%q,%v,%v)", test.content, name, args, matched)
		}
	}
}

func TestDefaultCommandsHandleDatabaseSuccessAndFailureSafely(t *testing.T) {
	registry, err := DefaultRegistry(healthStub{})
	if err != nil {
		t.Fatal(err)
	}
	response, found, err := registry.Execute(context.Background(), "db-health", nil)
	if err != nil || !found || response != "NekoDB is reachable and authenticated." {
		t.Fatalf("healthy response=%q found=%v err=%v", response, found, err)
	}
	registry, err = DefaultRegistry(healthStub{err: errors.New("synthetic transport failure")})
	if err != nil {
		t.Fatal(err)
	}
	response, found, err = registry.Execute(context.Background(), "db-health", nil)
	if err != nil || !found || response != "NekoDB is unavailable right now." {
		t.Fatalf("failure response=%q found=%v err=%v", response, found, err)
	}
	response, found, err = registry.Execute(context.Background(), "ping", nil)
	if err != nil || !found || response == "" {
		t.Fatalf("ping response=%q found=%v err=%v", response, found, err)
	}
	if _, found, err := registry.Execute(context.Background(), "unknown", nil); err != nil || found {
		t.Fatalf("unknown command found=%v err=%v", found, err)
	}
}

func TestRegistryRejectsDuplicateDefinitions(t *testing.T) {
	registry := NewRegistry()
	definition := Definition{Name: "ping", Description: "health", Handler: func(context.Context, []string) (string, error) { return "ok", nil }}
	if err := registry.Register(definition); err != nil {
		t.Fatal(err)
	}
	if err := registry.Register(definition); !errors.Is(err, ErrInvalidCommand) {
		t.Fatalf("duplicate registration error=%v", err)
	}
}

func TestEconomyCommandsRequireGuildIdentityAndUseDurableInvocationID(t *testing.T) {
	registry, err := DefaultRegistry(economyStub{})
	if err != nil {
		t.Fatal(err)
	}
	response, found, err := registry.Execute(context.Background(), "daily", nil)
	if err != nil || !found || response != "Daily rewards are available only in a server." {
		t.Fatalf("missing identity response=%q found=%v err=%v", response, found, err)
	}
	ctx := WithInvocation(context.Background(), Invocation{GuildID: "guild-1", UserID: "user-1", RequestID: "discord-interaction-1"})
	response, found, err = registry.Execute(ctx, "daily", nil)
	if err != nil || !found || response != "You received 100 Royal Ribbons! Your balance is 250, with a streak of 3." {
		t.Fatalf("daily response=%q found=%v err=%v", response, found, err)
	}
	response, found, err = registry.Execute(ctx, "balance", nil)
	if err != nil || !found || response != "Your balance in this server is 250 Royal Ribbons." {
		t.Fatalf("balance response=%q found=%v err=%v", response, found, err)
	}
	registry, err = DefaultRegistry(economyStub{cooldown: true})
	if err != nil {
		t.Fatal(err)
	}
	response, found, err = registry.Execute(ctx, "daily", nil)
	if err != nil || !found || response != "Your daily reward is not ready yet. Please come back after the cooldown." {
		t.Fatalf("cooldown response=%q found=%v err=%v", response, found, err)
	}
}
