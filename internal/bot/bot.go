package bot

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"sort"
	"syscall"

	"github.com/Reina-Kousaka1/Neko-Tori/internal/commands"
	"github.com/Reina-Kousaka1/Neko-Tori/internal/config"
	"github.com/bwmarrin/discordgo"
)

type Bot struct {
	session  *discordgo.Session
	config   config.Config
	registry *commands.Registry
}

func New(cfg config.Config, registry *commands.Registry) (*Bot, error) {
	if cfg.DiscordToken == "" || cfg.ApplicationID == "" || registry == nil {
		return nil, errors.New("Neko-Tori bot configuration is incomplete")
	}
	session, err := discordgo.New("Bot " + cfg.DiscordToken)
	if err != nil {
		return nil, errors.New("unable to initialize Discord gateway client")
	}
	session.Identify.Intents = discordgo.IntentsGuilds | discordgo.IntentsGuildMessages | discordgo.IntentsMessageContent
	return &Bot{session: session, config: cfg, registry: registry}, nil
}

// Run opens one Discord Gateway session and closes it when ctx is cancelled.
// Prefix, mention, and slash invocation all dispatch into the same registry.
func (b *Bot) Run(ctx context.Context) error {
	if b == nil || b.session == nil || ctx == nil {
		return errors.New("Neko-Tori bot and runtime context are required")
	}
	b.session.AddHandler(b.onMessage)
	b.session.AddHandler(b.onInteraction)
	if err := b.session.Open(); err != nil {
		return errors.New("unable to connect to Discord Gateway")
	}
	defer b.session.Close()
	if b.config.RegisterSlashCommands {
		if err := b.syncSlashCommands(); err != nil {
			return fmt.Errorf("unable to register Neko-Tori slash commands: %w", err)
		}
	}
	<-ctx.Done()
	return nil
}

func (b *Bot) onMessage(session *discordgo.Session, event *discordgo.MessageCreate) {
	if event == nil || event.Message == nil || event.Author == nil || event.Author.Bot {
		return
	}
	botID := ""
	if session.State != nil && session.State.User != nil {
		botID = session.State.User.ID
	}
	name, arguments, matched := commands.ParsePrefix(event.Content, botID)
	if !matched {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), b.config.DatabaseTimeout)
	defer cancel()
	response, found, err := b.registry.Execute(ctx, name, arguments)
	if !found {
		return
	}
	if err != nil {
		response = "I couldn't complete that command right now."
	}
	_, _ = session.ChannelMessageSend(event.ChannelID, response)
}

func (b *Bot) onInteraction(session *discordgo.Session, event *discordgo.InteractionCreate) {
	if event == nil || event.Interaction == nil || event.Type != discordgo.InteractionApplicationCommand {
		return
	}
	name := event.ApplicationCommandData().Name
	if _, ok := b.registry.Definition(name); !ok {
		return
	}
	if err := session.InteractionRespond(event.Interaction, &discordgo.InteractionResponse{
		Type: discordgo.InteractionResponseDeferredChannelMessageWithSource,
	}); err != nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), b.config.DatabaseTimeout)
	defer cancel()
	response, _, err := b.registry.Execute(ctx, name, nil)
	if err != nil {
		response = "I couldn't complete that command right now."
	}
	_, _ = session.InteractionResponseEdit(event.Interaction, &discordgo.WebhookEdit{Content: &response})
}

func (b *Bot) syncSlashCommands() error {
	definitions := make([]*discordgo.ApplicationCommand, 0, len(b.registry.Names()))
	for _, name := range b.registry.Names() {
		definition, _ := b.registry.Definition(name)
		definitions = append(definitions, &discordgo.ApplicationCommand{Type: discordgo.ChatApplicationCommand,
			Name: definition.Name, Description: definition.Description})
	}
	current, err := b.session.ApplicationCommands(b.config.ApplicationID, "")
	if err != nil {
		return err
	}
	byName := make(map[string]*discordgo.ApplicationCommand, len(current))
	for _, command := range current {
		if command != nil && command.Type == discordgo.ChatApplicationCommand {
			byName[command.Name] = command
		}
	}
	sort.Slice(definitions, func(i, j int) bool { return definitions[i].Name < definitions[j].Name })
	for _, definition := range definitions {
		if existing := byName[definition.Name]; existing != nil {
			if _, err := b.session.ApplicationCommandEdit(b.config.ApplicationID, "", existing.ID, definition); err != nil {
				return err
			}
			continue
		}
		if _, err := b.session.ApplicationCommandCreate(b.config.ApplicationID, "", definition); err != nil {
			return err
		}
	}
	return nil
}

// RunFromEnvironment starts the runtime with signal-aware graceful shutdown.
func RunFromEnvironment(run func(context.Context) error) error {
	if run == nil {
		return errors.New("runtime callback is required")
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	return run(ctx)
}
