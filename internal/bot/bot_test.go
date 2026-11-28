package bot

import (
	"testing"

	"github.com/Reina-Kousaka1/Neko-Tori/internal/commands"
	"github.com/Reina-Kousaka1/Neko-Tori/internal/config"
	"github.com/bwmarrin/discordgo"
)

func TestGatewayRequestsOnlyRequiredIntents(t *testing.T) {
	registry, err := commands.DefaultRegistry(nil)
	if err != nil {
		t.Fatal(err)
	}
	runtime, err := New(config.Config{DiscordToken: "synthetic-token", ApplicationID: "123456789012345678"}, registry)
	if err != nil {
		t.Fatal(err)
	}
	want := discordgo.IntentsGuilds | discordgo.IntentsGuildMessages | discordgo.IntentsMessageContent
	if runtime.session.Identify.Intents != want {
		t.Fatalf("gateway intents=%v want=%v", runtime.session.Identify.Intents, want)
	}
}
