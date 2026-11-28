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

func TestSlashArgumentsMatchRegisteredOptionOrderAndTypes(t *testing.T) {
	definitions := []commands.OptionDefinition{
		{Name: "recipient", Type: commands.OptionUser, Required: true},
		{Name: "amount", Type: commands.OptionString, Required: true},
	}
	arguments, err := slashArguments(definitions, []*discordgo.ApplicationCommandInteractionDataOption{
		{Name: "amount", Type: discordgo.ApplicationCommandOptionString, Value: "25"},
		{Name: "recipient", Type: discordgo.ApplicationCommandOptionUser, Value: "123456789012345678"},
	})
	if err != nil || len(arguments) != 2 || arguments[0] != "123456789012345678" || arguments[1] != "25" {
		t.Fatalf("slash arguments=%v err=%v", arguments, err)
	}
	for _, supplied := range [][]*discordgo.ApplicationCommandInteractionDataOption{
		{},
		{{Name: "recipient", Type: discordgo.ApplicationCommandOptionUser, Value: "123456789012345678"},
			{Name: "amount", Type: discordgo.ApplicationCommandOptionInteger, Value: float64(25)}},
		{{Name: "recipient", Type: discordgo.ApplicationCommandOptionUser, Value: "123456789012345678"},
			{Name: "recipient", Type: discordgo.ApplicationCommandOptionUser, Value: "223456789012345678"}},
	} {
		if _, err := slashArguments(definitions, supplied); err == nil {
			t.Errorf("accepted malformed slash options: %+v", supplied)
		}
	}
}

func TestSlashArgumentsAcceptCatalogItemOption(t *testing.T) {
	definitions := []commands.OptionDefinition{{Name: "item", Type: commands.OptionString, Required: true}}
	arguments, err := slashArguments(definitions, []*discordgo.ApplicationCommandInteractionDataOption{
		{Name: "item", Type: discordgo.ApplicationCommandOptionString, Value: "tea-cup"},
	})
	if err != nil || len(arguments) != 1 || arguments[0] != "tea-cup" {
		t.Fatalf("shop slash arguments=%v err=%v", arguments, err)
	}
}

func TestEphemeralCommandsSetPrivateInteractionResponseFlag(t *testing.T) {
	if got := responseFlags(commands.Definition{Ephemeral: true}); got != discordgo.MessageFlagsEphemeral {
		t.Fatalf("ephemeral response flags=%v", got)
	}
	if got := responseFlags(commands.Definition{}); got != 0 {
		t.Fatalf("public response flags=%v", got)
	}
}
