package gaming

import (
	"context"
	"strings"
	"testing"

	"github.com/Reina-Kousaka1/Neko-Tori/internal/commands"
)

type lookupStub struct {
	profile      Profile
	err          error
	game, player string
	platform     string
}

func (s *lookupStub) Lookup(_ context.Context, game, player string) (Profile, error) {
	s.game, s.player = game, player
	return s.profile, s.err
}

func (s *lookupStub) LookupRainbow(ctx context.Context, player, platform string) (Profile, error) {
	s.platform = platform
	return s.Lookup(ctx, "rainbow", player)
}

func TestRegistersExactlyFiveIndependentCommandsWithRequiredUsername(t *testing.T) {
	registry := commands.NewRegistry()
	if err := RegisterCommands(registry, &lookupStub{}); err != nil {
		t.Fatal(err)
	}
	want := map[string]bool{"fortnite": true, "valorant": true, "rainbow": true, "overwatch": true, "osu": true}
	if got := registry.Names(); len(got) != len(want) {
		t.Fatalf("registered names=%v", got)
	}
	for _, name := range registry.Names() {
		if !want[name] {
			t.Fatalf("unexpected command %q", name)
		}
		definition, ok := registry.Definition(name)
		wantOptions := 1
		if name == "rainbow" {
			wantOptions = 2
		}
		if !ok || len(definition.Options) != wantOptions || definition.Options[0].Name != "username" || !definition.Options[0].Required || len(definition.Subcommands) != 0 {
			t.Fatalf("unexpected definition for %q: %#v", name, definition)
		}
	}
	if _, ok := registry.Definition("stats"); ok {
		t.Fatal("unexpected stats parent command")
	}
}

func TestCommandBuildsEmbedFromRealMetricsAndSanitizesMention(t *testing.T) {
	registry := commands.NewRegistry()
	stub := &lookupStub{profile: Profile{Game: "Fortnite", Player: "@everyone", Source: "provider", Metrics: []Metric{{"Wins", "3"}}}}
	if err := RegisterCommands(registry, stub); err != nil {
		t.Fatal(err)
	}
	result, found, err := registry.ExecuteRich(context.Background(), "fortnite", []string{"player"})
	if err != nil || !found || result.Embed == nil || result.Content != "" {
		t.Fatalf("result=%#v found=%v err=%v", result, found, err)
	}
	if result.Embed.Fields[0].Value != "3" || stub.game != "fortnite" || stub.player != "player" || result.Embed.Description == "" {
		t.Fatalf("unexpected embed/lookup: %#v %+v", result.Embed, stub)
	}
	if got := safeText("@everyone", 100); got == "@everyone" {
		t.Fatal("mention was not neutralized")
	}
}

func TestSafeTextTruncatesOnUTF8BoundariesAndRemovesControls(t *testing.T) {
	got := safeText("猫\x00\n猫猫", 3)
	if got != "猫 猫" {
		t.Fatalf("sanitized text=%q", got)
	}
	if strings.ToValidUTF8(got, "�") != got {
		t.Fatalf("sanitized text is not valid UTF-8: %q", got)
	}
}

func TestUnsupportedProviderReturnsHonestEmbed(t *testing.T) {
	registry := commands.NewRegistry()
	if err := RegisterCommands(registry, &lookupStub{err: ErrUnavailable}); err != nil {
		t.Fatal(err)
	}
	result, found, err := registry.ExecuteRich(context.Background(), "valorant", []string{"name"})
	if err != nil || !found || result.Embed == nil || !strings.Contains(result.Embed.Description, "Riot requires player authorization") {
		t.Fatalf("result=%#v found=%v err=%v", result, found, err)
	}
}

func TestRainbowCommandForwardsOptionalPlatform(t *testing.T) {
	registry := commands.NewRegistry()
	stub := &lookupStub{profile: Profile{Game: "Rainbow Six Siege", Player: "Player · Xbox", Source: "Arenyze", Metrics: []Metric{{"K/D", "1.1"}}}}
	if err := RegisterCommands(registry, stub); err != nil {
		t.Fatal(err)
	}
	result, found, err := registry.ExecuteRich(context.Background(), "rainbow", []string{"Player", "xbl"})
	if err != nil || !found || result.Embed == nil || stub.platform != "xbl" || stub.game != "rainbow" {
		t.Fatalf("embed=%#v platform=%q game=%q found=%v err=%v", result.Embed, stub.platform, stub.game, found, err)
	}
}

func TestCommandMapsRateLimitAndConfigurationFailures(t *testing.T) {
	for _, tc := range []struct {
		err      error
		fragment string
	}{{ErrRateLimited, "rate-limited"}, {ErrNotConfigured, "required"}} {
		registry := commands.NewRegistry()
		if err := RegisterCommands(registry, &lookupStub{err: tc.err}); err != nil {
			t.Fatal(err)
		}
		result, _, err := registry.ExecuteRich(context.Background(), "fortnite", []string{"name"})
		if err != nil || result.Embed == nil || !strings.Contains(result.Embed.Description, tc.fragment) {
			t.Fatalf("message=%q err=%v", result.Embed.Description, err)
		}
	}
}
