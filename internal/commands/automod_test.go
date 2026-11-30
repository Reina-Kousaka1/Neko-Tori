package commands

import (
	"context"
	"strings"
	"testing"
	"time"

	nekodbv1 "github.com/Reina-Kousaka1/NekoDB/protocol/v1"
)

type autoModCommandStub struct {
	config nekodbv1.AutoModConfig
	sets   int
	events []nekodbv1.AutoModEvent
	limit  int
	guild  string
}

func (*autoModCommandStub) Health(context.Context) error { return nil }
func (s *autoModCommandStub) AutoModConfig(_ context.Context, guildID string) (nekodbv1.AutoModConfig, error) {
	config := s.config
	config.GuildID = guildID
	return config, nil
}
func (s *autoModCommandStub) SetAutoModConfig(_ context.Context, config nekodbv1.AutoModConfig, expected uint64, _ string) (nekodbv1.AutoModConfig, bool, error) {
	if expected != s.config.Version {
		return nekodbv1.AutoModConfig{}, false, errAutoModConflict
	}
	config.Version = expected + 1
	s.config = config
	s.sets++
	return config, false, nil
}
func (s *autoModCommandStub) RecentAutoModDetections(_ context.Context, guildID string, limit int) ([]nekodbv1.AutoModEvent, error) {
	s.guild, s.limit = guildID, limit
	if len(s.events) > limit {
		return append([]nekodbv1.AutoModEvent(nil), s.events[:limit]...), nil
	}
	return append([]nekodbv1.AutoModEvent(nil), s.events...), nil
}

var errAutoModConflict = commandConflictError{}

type commandConflictError struct{}

func (commandConflictError) Error() string { return "configuration conflict" }

func TestAutoModCommandsAreAdminOnlyAndExplicitlyOptIn(t *testing.T) {
	database := &autoModCommandStub{}
	registry, err := DefaultRegistry(database)
	if err != nil {
		t.Fatal(err)
	}
	definition, ok := registry.Definition("automod")
	if !ok || !definition.Ephemeral || len(definition.Subcommands) != 5 {
		t.Fatalf("automod definition=%+v found=%v", definition, ok)
	}
	ctx := WithInvocation(context.Background(), Invocation{GuildID: "123456789012345678", UserID: "223456789012345678", RequestID: "333333333333333333"})
	response, found, err := registry.Execute(ctx, "automod", []string{"enable"})
	if err != nil || !found || database.sets != 0 || response != "AutoMod settings are available only to server administrators." {
		t.Fatalf("non-admin response=%q found=%v sets=%d err=%v", response, found, database.sets, err)
	}
	ctx = WithInvocation(context.Background(), Invocation{GuildID: "123456789012345678", UserID: "223456789012345678", RequestID: "333333333333333333", Administrator: true})
	response, found, err = registry.Execute(ctx, "automod", []string{"enable"})
	if err != nil || !found || database.sets != 1 || !database.config.Enabled || database.config.Version != 1 || len(database.config.Rules) != 3 {
		t.Fatalf("enable response=%q config=%+v sets=%d found=%v err=%v", response, database.config, database.sets, found, err)
	}
	for _, rule := range database.config.Rules {
		if rule.Enabled {
			t.Fatalf("enable silently enabled rule %q", rule.ID)
		}
	}
	response, found, err = registry.Execute(ctx, "automod", []string{"rule", "invite-link", "true"})
	if err != nil || !found || database.sets != 2 || !database.config.Enabled {
		t.Fatalf("rule configuration response=%q config=%+v sets=%d found=%v err=%v", response, database.config, database.sets, found, err)
	}
	for _, rule := range database.config.Rules {
		if rule.ID == "invite-link" && !rule.Enabled {
			t.Fatal("explicit rule enable did not persist")
		}
	}
}

func TestAutoModCommandDefinitionAndNyaPrefixUseSameRegistry(t *testing.T) {
	registry, err := DefaultRegistry(&autoModCommandStub{})
	if err != nil {
		t.Fatal(err)
	}
	definition, ok := registry.Definition("automod")
	if !ok || len(definition.Subcommands) != 5 || definition.Subcommands[4].Options[0].Name != "name" {
		t.Fatalf("slash command definition=%+v found=%v", definition, ok)
	}
	name, args, matched := ParsePrefix("nya!automod status", "999999999999999999")
	if !matched || name != "automod" || len(args) != 1 || args[0] != "status" {
		t.Fatalf("prefix parse name=%q args=%v matched=%v", name, args, matched)
	}
}

func TestAutoModHistoryRequiresPrivateAdminInvocationAndIsBounded(t *testing.T) {
	database := &autoModCommandStub{events: []nekodbv1.AutoModEvent{{
		GuildID: "123456789012345678", UserID: "223456789012345678", RuleID: "invite-link",
		ObservedAt: time.Date(2026, 11, 30, 10, 0, 0, 0, time.UTC),
	}}}
	registry, err := DefaultRegistry(database)
	if err != nil {
		t.Fatal(err)
	}
	admin := Invocation{GuildID: "123456789012345678", UserID: "323456789012345678", Administrator: true}
	ctx := WithInvocation(context.Background(), admin)
	response, found, err := registry.Execute(ctx, "automod", []string{"history"})
	if err != nil || !found || database.limit != 0 || !strings.Contains(response, "only through a private slash command") {
		t.Fatalf("public history response=%q found=%v limit=%d err=%v", response, found, database.limit, err)
	}
	admin.PrivateResponse = true
	ctx = WithInvocation(context.Background(), admin)
	response, found, err = registry.Execute(ctx, "automod", []string{"history", "5"})
	if err != nil || !found || database.limit != 5 || database.guild != admin.GuildID ||
		!strings.Contains(response, "invite-link") || strings.Contains(response, "discord.gg") {
		t.Fatalf("private history response=%q found=%v guild=%q limit=%d err=%v", response, found, database.guild, database.limit, err)
	}
	response, _, err = registry.Execute(ctx, "automod", []string{"history", "21"})
	if err != nil || !strings.Contains(response, "from 1 to 20") || database.limit != 5 {
		t.Fatalf("invalid limit response=%q limit=%d err=%v", response, database.limit, err)
	}
}
