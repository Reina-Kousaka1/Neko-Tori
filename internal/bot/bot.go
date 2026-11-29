package bot

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/Reina-Kousaka1/Neko-Tori/internal/commands"
	"github.com/Reina-Kousaka1/Neko-Tori/internal/config"
	"github.com/Reina-Kousaka1/Neko-Tori/internal/moderation"
	"github.com/Reina-Kousaka1/Neko-Tori/internal/music"
	"github.com/Reina-Kousaka1/Neko-Tori/internal/persona"
	"github.com/bwmarrin/discordgo"
)

type Bot struct {
	session         *discordgo.Session
	config          config.Config
	registry        *commands.Registry
	experienceQueue chan commands.Invocation
	experienceMu    sync.Mutex
	experienceLast  map[string]time.Time
	ready           atomic.Bool
	presenceReady   chan struct{}
	musicBackend    *music.DisGoLinkBackend
	musicConnectMu  sync.Mutex
	musicConnecting bool
	musicConnected  atomic.Bool
	runContext      context.Context
}

const (
	messageExperienceCooldown = time.Minute
	messageExperienceQueue    = 256
	messageExperienceUsers    = 10000
)

func New(cfg config.Config, registry *commands.Registry) (*Bot, error) {
	if cfg.DiscordToken == "" || cfg.ApplicationID == "" || registry == nil {
		return nil, errors.New("Neko-Tori bot configuration is incomplete")
	}
	session, err := discordgo.New("Bot " + cfg.DiscordToken)
	if err != nil {
		return nil, errors.New("unable to initialize Discord gateway client")
	}
	session.Identify.Intents = discordgo.IntentsGuilds | discordgo.IntentsGuildMessages | discordgo.IntentsMessageContent | discordgo.IntentsGuildVoiceStates
	bot := &Bot{session: session, config: cfg, registry: registry, presenceReady: make(chan struct{}, 1)}
	if registry.MessageExperienceEnabled() {
		bot.experienceQueue = make(chan commands.Invocation, messageExperienceQueue)
		bot.experienceLast = make(map[string]time.Time)
	}
	if cfg.LavalinkEnabled {
		backend, err := music.NewDisGoLinkBackend(cfg.LavalinkAddress, cfg.LavalinkPassword, cfg.LavalinkSecure, session)
		if err != nil {
			return nil, errors.New("unable to initialize Lavalink adapter")
		}
		service, err := music.NewService(backend)
		if err != nil || registry.RegisterMusicCommands(service) != nil {
			return nil, errors.New("unable to register music commands")
		}
		backend.SetService(service)
		bot.musicBackend = backend
	}
	return bot, nil
}

// RegisterModerationCommands wires durable NekoDB cases to fresh Discord REST
// authorization and action requests. It does not open a second Gateway client.
func (b *Bot) RegisterModerationCommands(store moderation.CaseStore) error {
	if b == nil || b.session == nil || b.registry == nil {
		return errors.New("Neko-Tori runtime is not initialized")
	}
	discordAPI, err := moderation.NewDiscordGoAPI(b.session)
	if err != nil {
		return errors.New("unable to initialize moderation REST adapter")
	}
	executor, err := moderation.NewService(store, discordAPI)
	if err != nil {
		return errors.New("unable to initialize durable moderation service")
	}
	if err := b.registry.RegisterModerationCommands(executor); err != nil {
		return errors.New("unable to register moderation commands")
	}
	return nil
}

// Run opens one Discord Gateway session and closes it when ctx is cancelled.
// Prefix, mention, and slash invocation all dispatch into the same registry.
func (b *Bot) Run(ctx context.Context) error {
	if b == nil || b.session == nil || ctx == nil {
		return errors.New("Neko-Tori bot and runtime context are required")
	}
	b.session.AddHandler(b.onMessage)
	b.session.AddHandler(b.onInteraction)
	b.session.AddHandler(b.onReady)
	b.session.AddHandler(b.onDisconnect)
	workerCtx, workerCancel := context.WithCancel(ctx)
	b.musicConnectMu.Lock()
	b.runContext = workerCtx
	b.musicConnectMu.Unlock()
	workerDone := make(chan struct{})
	presenceDone := make(chan struct{})
	go runPresenceLoop(workerCtx, presenceDone, b.presenceReady, b.config.PresenceInterval,
		b.config.PresenceActivities, b.ready.Load, b.updatePresence)
	if b.experienceQueue != nil {
		go b.runExperienceWorker(workerCtx, workerDone)
	} else {
		close(workerDone)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:8722")
	if err != nil {
		workerCancel()
		<-workerDone
		<-presenceDone
		return errors.New("unable to start local health listener")
	}
	healthServer := &http.Server{Handler: healthHandler(b.ready.Load), ReadHeaderTimeout: 2 * time.Second}
	healthDone := make(chan error, 1)
	go func() { healthDone <- healthServer.Serve(listener) }()
	if err := b.session.Open(); err != nil {
		workerCancel()
		<-workerDone
		<-presenceDone
		_ = healthServer.Close()
		<-healthDone
		return errors.New("unable to connect to Discord Gateway")
	}
	defer b.session.Close()
	defer func() {
		workerCancel()
		if b.musicBackend != nil {
			b.musicBackend.Close()
		}
	}()
	if b.config.RegisterSlashCommands {
		if err := b.syncSlashCommands(); err != nil {
			workerCancel()
			<-workerDone
			<-presenceDone
			_ = healthServer.Close()
			<-healthDone
			return fmt.Errorf("unable to register Neko-Tori slash commands: %w", err)
		}
	}
	<-ctx.Done()
	workerCancel()
	<-workerDone
	<-presenceDone
	b.ready.Store(false)
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	shutdownErr := healthServer.Shutdown(shutdownCtx)
	serveErr := <-healthDone
	if errors.Is(serveErr, http.ErrServerClosed) {
		serveErr = nil
	}
	return errors.Join(shutdownErr, serveErr)
}

func (b *Bot) onReady(_ *discordgo.Session, event *discordgo.Ready) {
	b.ready.Store(true)
	select {
	case b.presenceReady <- struct{}{}:
	default:
	}
	if b.musicBackend != nil && event != nil && event.User != nil {
		b.startMusicConnection(event.User.ID)
	}
}

func (b *Bot) startMusicConnection(botID string) {
	b.musicConnectMu.Lock()
	if b.musicConnecting || b.musicConnected.Load() || b.runContext == nil {
		b.musicConnectMu.Unlock()
		return
	}
	b.musicConnecting = true
	ctx := b.runContext
	b.musicConnectMu.Unlock()
	go func() {
		defer func() {
			b.musicConnectMu.Lock()
			b.musicConnecting = false
			b.musicConnectMu.Unlock()
		}()
		for attempt := 0; attempt < 3; attempt++ {
			err := b.musicBackend.Connect(ctx, botID)
			if err == nil {
				b.musicConnected.Store(true)
				return
			}
			slog.Warn("Lavalink connection attempt failed", "attempt", attempt+1)
			if attempt == 2 {
				return
			}
			timer := time.NewTimer(time.Duration(1<<attempt) * time.Second)
			select {
			case <-ctx.Done():
				timer.Stop()
				return
			case <-timer.C:
			}
		}
	}()
}

func (b *Bot) onDisconnect(_ *discordgo.Session, _ *discordgo.Disconnect) { b.ready.Store(false) }

func (b *Bot) updatePresence(activity config.PresenceActivity) error {
	activityType := discordgo.ActivityTypeGame
	switch activity.Type {
	case "watching":
		activityType = discordgo.ActivityTypeWatching
	case "listening":
		activityType = discordgo.ActivityTypeListening
	case "playing":
	default:
		return errors.New("unsupported configured presence type")
	}
	return b.session.UpdateStatusComplex(discordgo.UpdateStatusData{
		Status: "online", Activities: []*discordgo.Activity{{Name: activity.Text, Type: activityType}},
	})
}

func runPresenceLoop(ctx context.Context, done chan<- struct{}, ready <-chan struct{}, interval time.Duration,
	activities []config.PresenceActivity, connected func() bool, update func(config.PresenceActivity) error) {
	defer close(done)
	if interval <= 0 || len(activities) < 2 || connected == nil || update == nil {
		return
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	index := -1
	apply := func() {
		if !connected() {
			return
		}
		if index < 0 {
			index = 0
		} else {
			index = (index + 1) % len(activities)
		}
		if err := update(activities[index]); err != nil {
			slog.Warn("Discord presence update failed")
		}
	}
	for {
		select {
		case <-ctx.Done():
			return
		case <-ready:
			apply()
		case <-ticker.C:
			apply()
		}
	}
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
		if commands.IsBotMentionOnly(event.Content, botID) {
			_, _ = session.ChannelMessageSend(event.ChannelID, persona.MentionResponse(event.ID, time.Now()))
			return
		}
		b.queueMessageExperience(event)
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), b.config.DatabaseTimeout)
	defer cancel()
	ctx = commands.WithInvocation(ctx, commands.Invocation{GuildID: event.GuildID, UserID: event.Author.ID,
		RequestID: event.Message.ID, VoiceChannelID: b.userVoiceChannel(event.GuildID, event.Author.ID)})
	response, found, err := b.registry.Execute(ctx, name, arguments)
	if !found {
		return
	}
	if err != nil {
		response = "I couldn't complete that command right now."
	}
	_, _ = session.ChannelMessageSend(event.ChannelID, response)
}

func (b *Bot) queueMessageExperience(event *discordgo.MessageCreate) {
	if b == nil || b.experienceQueue == nil || event == nil || event.Message == nil || event.Author == nil ||
		event.GuildID == "" || event.Author.ID == "" || strings.TrimSpace(event.Content) == "" {
		return
	}
	now := time.Now()
	key := event.GuildID + "\x00" + event.Author.ID
	b.experienceMu.Lock()
	if last, ok := b.experienceLast[key]; ok && now.Sub(last) < messageExperienceCooldown {
		b.experienceMu.Unlock()
		return
	}
	if len(b.experienceLast) >= messageExperienceUsers {
		for userKey, last := range b.experienceLast {
			if now.Sub(last) >= 2*messageExperienceCooldown {
				delete(b.experienceLast, userKey)
			}
		}
	}
	if len(b.experienceLast) >= messageExperienceUsers {
		b.experienceMu.Unlock()
		slog.Warn("message XP local throttle is full; event was not queued")
		return
	}
	b.experienceLast[key] = now
	b.experienceMu.Unlock()
	invocation := commands.Invocation{GuildID: event.GuildID, UserID: event.Author.ID, RequestID: event.ID}
	select {
	case b.experienceQueue <- invocation:
	default:
		b.experienceMu.Lock()
		if b.experienceLast[key] == now {
			delete(b.experienceLast, key)
		}
		b.experienceMu.Unlock()
		slog.Warn("message XP queue is full; event was not queued")
	}
}

func (b *Bot) runExperienceWorker(ctx context.Context, done chan<- struct{}) {
	defer close(done)
	for {
		select {
		case <-ctx.Done():
			return
		case invocation := <-b.experienceQueue:
			requestCtx, cancel := context.WithTimeout(ctx, b.config.DatabaseTimeout)
			err := b.registry.AwardMessageExperience(requestCtx, invocation)
			cancel()
			if err != nil {
				slog.Warn("message XP award could not be confirmed")
			}
		}
	}
}

func (b *Bot) onInteraction(session *discordgo.Session, event *discordgo.InteractionCreate) {
	if event == nil || event.Interaction == nil || event.Type != discordgo.InteractionApplicationCommand {
		return
	}
	name := event.ApplicationCommandData().Name
	definition, ok := b.registry.Definition(name)
	if !ok {
		return
	}
	if err := session.InteractionRespond(event.Interaction, &discordgo.InteractionResponse{
		Type: discordgo.InteractionResponseDeferredChannelMessageWithSource,
		Data: &discordgo.InteractionResponseData{Flags: responseFlags(definition)},
	}); err != nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), b.config.DatabaseTimeout)
	defer cancel()
	userID := ""
	if event.Member != nil && event.Member.User != nil {
		userID = event.Member.User.ID
	} else if event.User != nil {
		userID = event.User.ID
	}
	ctx = commands.WithInvocation(ctx, commands.Invocation{GuildID: event.GuildID, UserID: userID,
		RequestID: event.ID, VoiceChannelID: b.userVoiceChannel(event.GuildID, userID)})
	arguments, argumentErr := slashArguments(definition.Options, event.ApplicationCommandData().Options)
	response := ""
	var err error
	if argumentErr != nil {
		response = "Please check the command options and try again."
	} else {
		response, _, err = b.registry.Execute(ctx, name, arguments)
	}
	if err != nil {
		response = "I couldn't complete that command right now."
	}
	_, _ = session.InteractionResponseEdit(event.Interaction, &discordgo.WebhookEdit{Content: &response})
}

func (b *Bot) userVoiceChannel(guildID, userID string) string {
	if b == nil || b.session == nil || b.session.State == nil || guildID == "" || userID == "" {
		return ""
	}
	state, err := b.session.State.VoiceState(guildID, userID)
	if err != nil || state == nil {
		return ""
	}
	return state.ChannelID
}

func responseFlags(definition commands.Definition) discordgo.MessageFlags {
	if definition.Ephemeral {
		return discordgo.MessageFlagsEphemeral
	}
	return 0
}

func (b *Bot) syncSlashCommands() error {
	definitions := make([]*discordgo.ApplicationCommand, 0, len(b.registry.Names()))
	for _, name := range b.registry.Names() {
		definition, _ := b.registry.Definition(name)
		options := make([]*discordgo.ApplicationCommandOption, 0, len(definition.Options))
		for _, option := range definition.Options {
			optionType := discordgo.ApplicationCommandOptionString
			if option.Type == commands.OptionUser {
				optionType = discordgo.ApplicationCommandOptionUser
			}
			options = append(options, &discordgo.ApplicationCommandOption{
				Type: optionType, Name: option.Name, Description: option.Description, Required: option.Required,
			})
		}
		definitions = append(definitions, &discordgo.ApplicationCommand{Type: discordgo.ChatApplicationCommand,
			Name: definition.Name, Description: definition.Description, Options: options})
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

func slashArguments(definitions []commands.OptionDefinition, supplied []*discordgo.ApplicationCommandInteractionDataOption) ([]string, error) {
	if len(supplied) > len(definitions) {
		return nil, errors.New("unexpected slash command option")
	}
	provided := make(map[string]*discordgo.ApplicationCommandInteractionDataOption, len(supplied))
	for _, option := range supplied {
		if option == nil || option.Name == "" || provided[option.Name] != nil {
			return nil, errors.New("invalid slash command option")
		}
		known := false
		for _, definition := range definitions {
			if definition.Name == option.Name {
				known = true
				break
			}
		}
		if !known {
			return nil, errors.New("unknown slash command option")
		}
		provided[option.Name] = option
	}
	arguments := make([]string, len(definitions))
	for index, definition := range definitions {
		option := provided[definition.Name]
		if option == nil {
			if definition.Required {
				return nil, errors.New("required slash command option is missing")
			}
			continue
		}
		expectedType := discordgo.ApplicationCommandOptionString
		if definition.Type == commands.OptionUser {
			expectedType = discordgo.ApplicationCommandOptionUser
		}
		if option.Type != expectedType {
			return nil, errors.New("slash command option type does not match")
		}
		value, ok := option.Value.(string)
		if !ok || value == "" {
			return nil, errors.New("slash command option value is invalid")
		}
		arguments[index] = value
	}
	return arguments, nil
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
