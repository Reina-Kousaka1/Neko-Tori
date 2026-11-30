package commands

import (
	"context"
	"testing"

	nekodbv1 "github.com/Reina-Kousaka1/NekoDB/protocol/v1"
)

type autoModCommandStub struct {
	config nekodbv1.AutoModConfig
	sets   int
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
	if !ok || !definition.Ephemeral || len(definition.Subcommands) != 4 {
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
	if !ok || len(definition.Subcommands) != 4 || definition.Subcommands[3].Options[0].Name != "name" {
		t.Fatalf("slash command definition=%+v found=%v", definition, ok)
	}
	name, args, matched := ParsePrefix("nya!automod status", "999999999999999999")
	if !matched || name != "automod" || len(args) != 1 || args[0] != "status" {
		t.Fatalf("prefix parse name=%q args=%v matched=%v", name, args, matched)
	}
}
