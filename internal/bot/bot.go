package bot

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Reina-Kousaka1/Neko-Tori/internal/automod"
	"github.com/Reina-Kousaka1/Neko-Tori/internal/commands"
	"github.com/Reina-Kousaka1/Neko-Tori/internal/config"
	"github.com/Reina-Kousaka1/Neko-Tori/internal/controller"
	"github.com/Reina-Kousaka1/Neko-Tori/internal/database"
	"github.com/Reina-Kousaka1/Neko-Tori/internal/moderation"
	"github.com/Reina-Kousaka1/Neko-Tori/internal/modmail"
	"github.com/Reina-Kousaka1/Neko-Tori/internal/music"
	"github.com/Reina-Kousaka1/Neko-Tori/internal/persona"
	"github.com/Reina-Kousaka1/Neko-Tori/internal/presence"
	"github.com/Reina-Kousaka1/Neko-Tori/internal/reminders"
	"github.com/Reina-Kousaka1/NekoDB/protocol/v1"
	"github.com/bwmarrin/discordgo"
)

type Bot struct {
	session             *discordgo.Session
	config              config.Config
	registry            *commands.Registry
	databaseReadiness   databaseReadiness
	commandLimiter      *commandLimiter
	experienceQueue     chan commands.Invocation
	experienceMu        sync.Mutex
	experienceLast      map[string]time.Time
	ready               atomic.Bool
	stopping            atomic.Bool
	seenReady           atomic.Bool
	presenceReady       chan struct{}
	presenceMu          sync.RWMutex
	presenceCalendar    commands.FashionCalendarDatabase
	presenceNailStudio  NailStudioPresenceDatabase
	presenceBotID       string
	musicBackend        *music.DisGoLinkBackend
	musicService        *music.Service
	musicConnectMu      sync.Mutex
	musicConnecting     bool
	musicConnected      atomic.Bool
	modmailService      *modmail.Service
	suggestionOutbox    database.SuggestionOutboxStore
	reminderService     *reminders.Service
	autoModService      *automod.Service
	autoModDropWarnMu   sync.Mutex
	autoModDropWarned   time.Time
	modmailQueue        chan modmail.IncomingMessage
	countingQueue       chan countingMessage
	modmailRejects      chan string
	modmailReady        chan struct{}
	modmailOutboxReady  chan struct{}
	suggestionReady     chan struct{}
	reminderReady       chan struct{}
	slashCommandReady   chan struct{}
	mentionSlots        chan struct{}
	suggestionMu        sync.Mutex
	suggestionRequests  map[string]*suggestionRequest
	suggestionCooldowns map[string]time.Time
	runContext          context.Context
	runStarted          atomic.Bool
}

type countingMessage struct {
	guildID, channelID, messageID, content string
}

type suggestionRequest struct {
	digest    [32]byte
	completed chan struct{}
	err       error
	created   time.Time
}

// NailStudioPresenceDatabase reports whether a calendar-selected collection
// includes any configured Nail Studio products.
type NailStudioPresenceDatabase interface {
	HasActiveNailCollection(context.Context, string, string, string) (bool, error)
}

const (
	messageExperienceCooldown  = time.Minute
	messageExperienceQueue     = 256
	messageExperienceUsers     = 10000
	maxConcurrentCommands      = 64
	maxConcurrentCommandsGuild = 8
	modmailShutdownGrace       = 10 * time.Second
	commandShutdownGrace       = 10 * time.Second
	autoModDropLogInterval     = 30 * time.Second
)

func New(cfg config.Config, registry *commands.Registry) (*Bot, error) {
	if cfg.DiscordToken == "" || cfg.ApplicationID == "" || registry == nil {
		return nil, errors.New("Neko-Tori bot configuration is incomplete")
	}
	if cfg.CommandTimeout == 0 {
		cfg.CommandTimeout = config.DefaultCommandTimeout
	}
	if cfg.CommandTimeout < time.Second || cfg.CommandTimeout > 2*time.Minute {
		return nil, errors.New("Neko-Tori command timeout is invalid")
	}
	session, err := discordgo.New("Bot " + cfg.DiscordToken)
	if err != nil {
		return nil, errors.New("unable to initialize Discord gateway client")
	}
	session.Identify.Intents = discordgo.IntentsGuilds | discordgo.IntentsGuildMessages | discordgo.IntentsDirectMessages |
		discordgo.IntentsMessageContent | discordgo.IntentsGuildVoiceStates
	bot := &Bot{session: session, config: cfg, registry: registry, presenceReady: make(chan struct{}, 1),
		mentionSlots: make(chan struct{}, 16), commandLimiter: newCommandLimiter(), reminderReady: make(chan struct{}, 1),
		slashCommandReady:  make(chan struct{}, 1),
		suggestionRequests: make(map[string]*suggestionRequest)}
	if err := registry.RegisterSoundboardCommands(&discordSoundboardService{session: session}); err != nil {
		return nil, errors.New("unable to register soundboard command")
	}
	if registry.MessageExperienceEnabled() {
		bot.experienceQueue = make(chan commands.Invocation, messageExperienceQueue)
		bot.experienceLast = make(map[string]time.Time)
	}
	if cfg.CountingChannelID != "" && registry.CountingEnabled() {
		bot.countingQueue = make(chan countingMessage, 256)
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
		bot.musicService = service
	}
	return bot, nil
}

// RegisterSuggestionOutbox connects suggestion publication to NekoDB's
// durable encrypted outbox. The process-local send cache is only a coalescing
// optimization; NekoDB remains the source of delivery state across restarts.
func (b *Bot) RegisterSuggestionOutbox(store database.SuggestionOutboxStore) error {
	if b == nil || b.session == nil || b.registry == nil || b.suggestionOutbox != nil || store == nil || b.config.SuggestionChannelID == "" {
		return errors.New("durable suggestion delivery is not configured")
	}
	b.suggestionOutbox = store
	b.suggestionReady = make(chan struct{}, 1)
	b.registry.SetSuggestionPublisher(b)
	return nil
}

// SetDatabaseReadiness supplies the mandatory NekoDB probe used by the local
// readiness endpoint. Health responses never include dependency error details.
func (b *Bot) SetDatabaseReadiness(database databaseReadiness) error {
	if b == nil || database == nil {
		return errors.New("NekoDB readiness checker is required")
	}
	b.databaseReadiness = database
	return nil
}

// RegisterReminders connects the durable NekoDB queue to the existing Discord
// session. It sends nothing until a reminder is due and the Gateway is ready.
func (b *Bot) RegisterReminders(store reminders.Store) error {
	if b == nil || b.session == nil || b.registry == nil || b.reminderService != nil || store == nil {
		return errors.New("reminder runtime is not initialized")
	}
	service, err := reminders.New(store, discordReminderSender{session: b.session})
	if err != nil {
		return errors.New("unable to initialize durable reminder service")
	}
	b.reminderService = service
	return nil
}

type discordReminderSender struct{ session *discordgo.Session }

func (s discordReminderSender) SendReminder(ctx context.Context, userID, text string) error {
	if s.session == nil || ctx == nil || userID == "" || text == "" {
		return errors.New("reminder delivery is unavailable")
	}
	channel, err := s.session.UserChannelCreate(userID, discordgo.WithContext(ctx))
	if err != nil || channel == nil || channel.ID == "" {
		return errors.New("reminder DM channel is unavailable")
	}
	_, err = s.session.ChannelMessageSendComplex(channel.ID, &discordgo.MessageSend{
		Content:         "⏰ Reminder: " + text,
		AllowedMentions: &discordgo.MessageAllowedMentions{Parse: []discordgo.AllowedMentionType{}, Users: []string{}, Roles: []string{}},
	}, discordgo.WithContext(ctx))
	if err != nil {
		return errors.New("reminder DM delivery was not confirmed")
	}
	return nil
}

const suggestionRequestRetention = 24 * time.Hour
const suggestionCooldown = time.Minute
const maxSuggestionRequests = 4096

// PublishSuggestion durably enqueues a suggestion before sending it only to
// the configured guild channel. Discord delivery remains at-most-once across
// ambiguous outcomes: uncertain posts are marked unknown and never replayed.
func (b *Bot) PublishSuggestion(ctx context.Context, invocation commands.Invocation, idea string) error {
	if b == nil || b.session == nil || b.session.State == nil || b.session.State.User == nil ||
		b.suggestionOutbox == nil || b.config.SuggestionChannelID == "" || invocation.GuildID == "" || invocation.UserID == "" ||
		invocation.RequestID == "" || strings.TrimSpace(idea) == "" || ctx == nil {
		return errors.New("suggestion delivery is unavailable")
	}
	channel, err := b.session.State.Channel(b.config.SuggestionChannelID)
	if err != nil || channel == nil || channel.GuildID != invocation.GuildID || channel.Type != discordgo.ChannelTypeGuildText {
		return errors.New("suggestion destination is unavailable")
	}
	permissions, err := b.session.State.UserChannelPermissions(b.session.State.User.ID, channel.ID)
	needed := int64(discordgo.PermissionViewChannel | discordgo.PermissionSendMessages | discordgo.PermissionEmbedLinks)
	if err != nil || permissions&needed != needed {
		return errors.New("suggestion destination permissions are unavailable")
	}

	key := invocation.GuildID + ":" + invocation.RequestID
	digest := sha256.Sum256([]byte(invocation.GuildID + "\x00" + invocation.UserID + "\x00" + channel.ID + "\x00" + idea))
	now := time.Now()
	b.suggestionMu.Lock()
	if b.suggestionRequests == nil {
		b.suggestionRequests = make(map[string]*suggestionRequest)
	}
	if b.suggestionCooldowns == nil {
		b.suggestionCooldowns = make(map[string]time.Time)
	}
	for requestKey, request := range b.suggestionRequests {
		if request.completed != nil {
			select {
			case <-request.completed:
				if now.Sub(request.created) > suggestionRequestRetention {
					delete(b.suggestionRequests, requestKey)
				}
			default:
			}
		}
	}
	for caller, expiresAt := range b.suggestionCooldowns {
		if !now.Before(expiresAt) {
			delete(b.suggestionCooldowns, caller)
		}
	}
	if request, exists := b.suggestionRequests[key]; exists {
		if request.digest != digest {
			b.suggestionMu.Unlock()
			return errors.New("suggestion request identifier was reused")
		}
		completed := request.completed
		b.suggestionMu.Unlock()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-completed:
			return request.err
		}
	}
	if len(b.suggestionRequests) >= maxSuggestionRequests {
		b.suggestionMu.Unlock()
		return errors.New("suggestion delivery is busy")
	}
	callerKey := invocation.GuildID + ":" + invocation.UserID
	if _, exists := b.suggestionCooldowns[callerKey]; exists {
		b.suggestionMu.Unlock()
		return commands.ErrSuggestionCooldown
	}
	if len(b.suggestionCooldowns) >= maxSuggestionRequests {
		b.suggestionMu.Unlock()
		return errors.New("suggestion delivery is busy")
	}
	// Reserve before making the Discord request: an ambiguous response must not
	// let a second interaction immediately create another post.
	b.suggestionCooldowns[callerKey] = now.Add(suggestionCooldown)
	request := &suggestionRequest{digest: digest, completed: make(chan struct{})}
	b.suggestionRequests[key] = request
	b.suggestionMu.Unlock()

	deliveryErr := b.enqueueAndDeliverSuggestion(ctx, invocation, channel.ID, idea, now)
	b.suggestionMu.Lock()
	request.err = deliveryErr
	request.created = time.Now()
	close(request.completed)
	if deliveryErr != nil {
		delete(b.suggestionRequests, key)
	}
	b.suggestionMu.Unlock()
	return deliveryErr
}

func (b *Bot) enqueueAndDeliverSuggestion(ctx context.Context, invocation commands.Invocation, channelID, idea string, now time.Time) error {
	message := v1.SuggestionDeliveryMessage{GuildID: invocation.GuildID, RequestID: invocation.RequestID,
		UserID: invocation.UserID, ChannelID: channelID, Content: idea, CreatedAt: now.UTC()}
	if _, err := b.suggestionOutbox.EnqueueSuggestion(ctx, message); err != nil {
		return fmt.Errorf("suggestion could not be durably queued: %w", err)
	}
	item, found, err := b.suggestionOutbox.GetSuggestion(ctx, invocation.GuildID, invocation.UserID, invocation.RequestID)
	if err != nil || !found {
		return errors.New("suggestion delivery state could not be verified")
	}
	switch item.State {
	case "delivered":
		return nil
	case "unknown":
		return errors.New("suggestion delivery outcome is unknown; automatic retry is disabled")
	case "claimed":
		return errors.New("suggestion delivery is already being resolved")
	case "pending":
	default:
		return errors.New("suggestion is no longer available for delivery")
	}
	if _, err := b.deliverPendingSuggestions(ctx, invocation.GuildID, invocation.RequestID, 8); err != nil {
		return err
	}
	item, found, err = b.suggestionOutbox.GetSuggestion(ctx, invocation.GuildID, invocation.UserID, invocation.RequestID)
	if err != nil || !found || item.State != "delivered" {
		return errors.New("suggestion delivery could not be confirmed; check with a moderator before retrying")
	}
	return nil
}

func (b *Bot) deliverPendingSuggestions(ctx context.Context, guildID, targetRequestID string, limit int) (int, error) {
	processed := 0
	for delivered := 0; delivered < limit; delivered++ {
		workerID, err := newSuggestionWorkerID()
		if err != nil {
			return processed, errors.New("suggestion delivery is unavailable")
		}
		item, found, err := b.suggestionOutbox.ClaimSuggestion(ctx, guildID, workerID)
		if err != nil {
			return processed, errors.New("suggestion queue could not be claimed")
		}
		if !found {
			return processed, nil
		}
		processed++
		channel, channelErr := b.session.State.Channel(item.Message.ChannelID)
		if channelErr != nil || channel == nil || channel.ID != b.config.SuggestionChannelID || channel.GuildID != guildID || channel.Type != discordgo.ChannelTypeGuildText {
			_ = b.suggestionOutbox.ResolveSuggestion(ctx, guildID, item.Message.RequestID, workerID, "release", "")
			return processed, errors.New("suggestion destination is unavailable")
		}
		permissions, permissionErr := b.session.State.UserChannelPermissions(b.session.State.User.ID, channel.ID)
		needed := int64(discordgo.PermissionViewChannel | discordgo.PermissionSendMessages | discordgo.PermissionEmbedLinks)
		if permissionErr != nil || permissions&needed != needed {
			_ = b.suggestionOutbox.ResolveSuggestion(ctx, guildID, item.Message.RequestID, workerID, "release", "")
			return processed, errors.New("suggestion destination permissions are unavailable")
		}
		cleanIdea := strings.ReplaceAll(item.Message.Content, "@", "@\u200b")
		posted, sendErr := b.session.ChannelMessageSendComplex(channel.ID, &discordgo.MessageSend{
			Embeds: []*discordgo.MessageEmbed{{Title: "Neko-Tori Suggestion", Description: cleanIdea, Color: 0x9b59b6,
				Timestamp: item.Message.CreatedAt.UTC().Format(time.RFC3339), Footer: &discordgo.MessageEmbedFooter{Text: "Submitted by user ID " + item.Message.UserID}}},
			AllowedMentions: &discordgo.MessageAllowedMentions{Parse: []discordgo.AllowedMentionType{}, Users: []string{}, Roles: []string{}},
		}, discordgo.WithContext(ctx))
		if sendErr != nil || posted == nil || !validDiscordSnowflake(posted.ID) {
			resolveCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			_ = b.suggestionOutbox.ResolveSuggestion(resolveCtx, guildID, item.Message.RequestID, workerID, "unknown", "")
			cancel()
			if item.Message.RequestID == targetRequestID {
				return processed, errors.New("suggestion delivery outcome is unknown; automatic retry is disabled")
			}
			continue
		}
		resolveCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		resolveErr := b.suggestionOutbox.ResolveSuggestion(resolveCtx, guildID, item.Message.RequestID, workerID, "delivered", posted.ID)
		cancel()
		if resolveErr != nil {
			if item.Message.RequestID == targetRequestID {
				return processed, errors.New("suggestion was posted but durable confirmation is pending; automatic retry is disabled")
			}
			return processed, errors.New("suggestion delivery confirmation is unavailable")
		}
	}
	return processed, nil
}

func validDiscordSnowflake(value string) bool {
	if len(value) < 17 || len(value) > 20 {
		return false
	}
	for _, char := range value {
		if char < '0' || char > '9' {
			return false
		}
	}
	return true
}

func newSuggestionWorkerID() (string, error) {
	var id [16]byte
	if _, err := rand.Read(id[:]); err != nil {
		return "", err
	}
	return "tori-" + hex.EncodeToString(id[:]), nil
}

// RegisterModmail installs the one-channel DM forwarding service and its
// administrator-only configuration commands. No channel is created here.
func (b *Bot) RegisterModmail(store modmail.Store) error {
	if b == nil || b.session == nil || b.registry == nil || b.modmailService != nil {
		return errors.New("Modmail runtime is not initialized")
	}
	transport, err := modmail.NewDiscordGoTransport(b.session)
	if err != nil {
		return errors.New("unable to initialize Discord Modmail transport")
	}
	service, err := modmail.New(store, transport)
	if err != nil {
		return errors.New("unable to initialize persistent Modmail service")
	}
	if err := service.EnableTranscripts(b.config.ModmailTranscriptEnabled); err != nil {
		return errors.New("unable to initialize the configured Modmail transcript store")
	}
	if err := service.EnableDurableOutbox(b.config.ModmailDurableQueueEnabled); err != nil {
		return errors.New("unable to initialize the configured durable Modmail queue")
	}
	if err := b.registry.RegisterModmailCommands(service); err != nil {
		return errors.New("unable to register Modmail commands")
	}
	b.modmailService = service
	b.modmailQueue = make(chan modmail.IncomingMessage, 128)
	b.modmailRejects = make(chan string, 128)
	b.modmailReady = make(chan struct{}, 1)
	b.modmailOutboxReady = make(chan struct{}, 1)
	return nil
}

// RegisterAutoMod installs the bounded detection worker. NekoDB stores
// per-guild policy and content-free audit records; this service takes no action.
func (b *Bot) RegisterAutoMod(store automod.Store) error {
	if b == nil || b.session == nil || b.registry == nil || b.autoModService != nil {
		return errors.New("AutoMod runtime is not initialized")
	}
	var spool *automod.Spool
	if b.config.AutoModSpoolDirectory != "" {
		var err error
		spool, err = automod.OpenSpool(b.config.AutoModSpoolDirectory, b.config.AutoModSpoolKey)
		if err != nil {
			return errors.New("unable to initialize encrypted AutoMod retry spool")
		}
	}
	service, err := automod.NewWithSpool(store, spool)
	if err != nil {
		return errors.New("unable to initialize detection-only AutoMod")
	}
	clear(b.config.AutoModSpoolKey)
	b.config.AutoModSpoolKey = nil
	b.autoModService = service
	return nil
}

// SetPresenceCalendar enables read-only collection-aware activities for the
// explicitly configured presence guild. The lookup runs only after Gateway
// readiness and falls back to configured activities on any database error.
func (b *Bot) SetPresenceCalendar(calendar commands.FashionCalendarDatabase) {
	if b == nil {
		return
	}
	b.presenceMu.Lock()
	b.presenceCalendar = calendar
	b.presenceMu.Unlock()
}

// SetPresenceNailStudio enables read-only Nail Studio context for the
// explicitly configured presence guild.
func (b *Bot) SetPresenceNailStudio(database NailStudioPresenceDatabase) {
	if b == nil {
		return
	}
	b.presenceMu.Lock()
	b.presenceNailStudio = database
	b.presenceMu.Unlock()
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
	if !b.startRun() {
		return errors.New("Neko-Tori bot runtime can only be started once")
	}
	b.session.AddHandler(b.onMessage)
	b.session.AddHandler(b.onInteraction)
	b.session.AddHandler(b.onReady)
	b.session.AddHandler(b.onResumed)
	b.session.AddHandler(b.onDisconnect)
	workerCtx, workerCancel := context.WithCancel(ctx)
	b.musicConnectMu.Lock()
	b.runContext = workerCtx
	b.musicConnectMu.Unlock()
	workerDone := make(chan struct{})
	presenceDone := make(chan struct{})
	schedule, scheduleErr := presence.LoadSchedule(os.LookupEnv)
	if scheduleErr != nil {
		slog.Warn("sister presence schedule is invalid; rotation is disabled")
		close(presenceDone)
	} else {
		extraMessages := make([]presence.Message, 0, len(b.config.PresenceActivities))
		for i, activity := range b.config.PresenceActivities {
			extraMessages = append(extraMessages, presence.Message{ID: "legacy-" + strconv.Itoa(i),
				Category: "standard", Type: activity.Type, Text: activity.Text})
		}
		go presence.Run(workerCtx, b.presenceReady, presence.WorkerOptions{
			Schedule: schedule, Role: presence.RoleNekoTori, Ready: b.ready.Load,
			ExtraMessages: extraMessages,
			ResolveExtras: func(ctx context.Context) ([]presence.Message, error) {
				activity, available, err := b.resolveCalendarPresence(ctx)
				if err != nil || !available {
					return nil, err
				}
				return []presence.Message{{ID: "nekodb-calendar", Category: "standard",
					Type: activity.Type, Text: activity.Text}}, nil
			},
			MusicTracks: func() []presence.MusicTrack {
				if b.musicService == nil {
					return nil
				}
				snapshots := b.musicService.PresenceSnapshot()
				tracks := make([]presence.MusicTrack, 0, len(snapshots))
				for _, track := range snapshots {
					tracks = append(tracks, presence.MusicTrack{GuildID: track.GuildID,
						Title: track.Title, Artist: track.Artist})
				}
				return tracks
			},
			Update:  func(activity presence.Activity) error { return b.updateSisterPresence(activity) },
			OnError: func(err error) { slog.Warn("sister presence update failed", "reason", err.Error()) },
		}, presenceDone)
	}
	if b.experienceQueue != nil {
		go b.runExperienceWorker(workerCtx, workerDone)
	} else {
		close(workerDone)
	}
	countingDone := make(chan struct{})
	if b.countingQueue != nil {
		go b.runCountingWorker(workerCtx, countingDone)
	} else {
		close(countingDone)
	}
	modmailDone := make(chan struct{})
	if b.modmailQueue != nil {
		go b.runModmailWorker(workerCtx, modmailDone)
	} else {
		close(modmailDone)
	}
	modmailOutboxDone := make(chan struct{})
	if b.modmailService != nil && b.modmailService.DurableOutboxEnabled() {
		go b.runModmailOutboxWorker(workerCtx, modmailOutboxDone)
	} else {
		close(modmailOutboxDone)
	}
	suggestionDone := make(chan struct{})
	if b.suggestionOutbox != nil {
		go b.runSuggestionOutboxWorker(workerCtx, suggestionDone)
	} else {
		close(suggestionDone)
	}
	modmailMaintenanceDone := make(chan struct{})
	if b.config.ModmailTranscriptEnabled || b.config.ModmailDurableQueueEnabled {
		go b.runModmailMaintenance(workerCtx, modmailMaintenanceDone)
	} else {
		close(modmailMaintenanceDone)
	}
	reminderDone := make(chan struct{})
	go b.runReminderWorker(workerCtx, reminderDone)
	slashSyncDone := make(chan struct{})
	if b.config.RegisterSlashCommands {
		go runSlashCommandSync(workerCtx, slashSyncDone, b.slashCommandReady, b.ready.Load, b.syncSlashCommands)
	} else {
		close(slashSyncDone)
	}
	autoModDone := make(chan struct{})
	if b.autoModService != nil {
		go func() {
			defer close(autoModDone)
			b.autoModService.Run(workerCtx, func(error) {
				slog.Warn("AutoMod detection could not be persisted")
			})
			if dropped := b.autoModService.Dropped(); dropped > 0 {
				slog.Warn("AutoMod messages were dropped because the bounded queue was full", "count", dropped)
			}
		}()
	} else {
		close(autoModDone)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:8722")
	if err != nil {
		workerCancel()
		<-workerDone
		<-countingDone
		<-modmailDone
		<-modmailOutboxDone
		<-suggestionDone
		<-modmailMaintenanceDone
		<-reminderDone
		<-slashSyncDone
		<-autoModDone
		if b.autoModService != nil {
			b.autoModService.Close()
		}
		<-presenceDone
		return errors.New("unable to start local health listener")
	}
	var musicReady func() bool
	if b.musicBackend != nil {
		musicReady = b.musicBackend.Available
	}
	var autoModMetrics func() (dropped, failed, pending, queued uint64)
	if b.autoModService != nil {
		autoModMetrics = func() (dropped, failed, pending, queued uint64) {
			return b.autoModService.Dropped(), b.autoModService.Failed(), b.autoModService.Pending(), b.autoModService.QueueDepth()
		}
	}
	healthServer := &http.Server{Handler: healthHandlerWithAutoMod(b.ready.Load, b.databaseReadiness, musicReady, autoModMetrics), ReadHeaderTimeout: 2 * time.Second}
	healthDone := make(chan error, 1)
	go func() { healthDone <- healthServer.Serve(listener) }()
	if err := b.session.Open(); err != nil {
		workerCancel()
		<-workerDone
		<-countingDone
		<-modmailDone
		<-modmailOutboxDone
		<-suggestionDone
		<-modmailMaintenanceDone
		<-reminderDone
		<-slashSyncDone
		<-autoModDone
		if b.autoModService != nil {
			b.autoModService.Close()
		}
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
	<-ctx.Done()
	b.stopping.Store(true)
	commandIdle := b.commandLimiter.stop()
	workerCancel()
	<-workerDone
	<-countingDone
	<-modmailDone
	<-modmailOutboxDone
	<-suggestionDone
	<-modmailMaintenanceDone
	<-reminderDone
	<-slashSyncDone
	<-autoModDone
	if b.autoModService != nil {
		b.autoModService.Close()
	}
	<-presenceDone
	b.waitForCommands(commandIdle)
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

// ControllerHealth reports only signals checked by the existing runtime.
func (b *Bot) ControllerHealth() controller.Health {
	if b == nil || !b.runStarted.Load() {
		return controller.Starting
	}
	if b.stopping.Load() {
		return controller.Stopping
	}
	if !b.ready.Load() {
		if b.seenReady.Load() {
			return controller.Degraded
		}
		return controller.Starting
	}
	ctx, cancel := context.WithTimeout(context.Background(), healthReadinessTimeout)
	defer cancel()
	if b.databaseReadiness == nil || !databaseReady(ctx, b.databaseReadiness) {
		return controller.Degraded
	}
	if b.musicBackend != nil && !b.musicBackend.Available() {
		return controller.Degraded
	}
	return controller.Healthy
}
func (b *Bot) startRun() bool {
	return b != nil && b.runStarted.CompareAndSwap(false, true)
}

func (b *Bot) onReady(_ *discordgo.Session, event *discordgo.Ready) {
	b.seenReady.Store(true)
	b.ready.Store(true)
	slog.Info("Discord Gateway READY")
	if b.slashCommandReady != nil {
		select {
		case b.slashCommandReady <- struct{}{}:
		default:
		}
	}
	if b.reminderReady != nil {
		select {
		case b.reminderReady <- struct{}{}:
		default:
		}
	}
	if b.modmailReady != nil {
		select {
		case b.modmailReady <- struct{}{}:
		default:
		}
	}
	if b.modmailOutboxReady != nil {
		select {
		case b.modmailOutboxReady <- struct{}{}:
		default:
		}
	}
	if b.suggestionReady != nil {
		select {
		case b.suggestionReady <- struct{}{}:
		default:
		}
	}
	if event != nil && event.User != nil {
		b.presenceMu.Lock()
		b.presenceBotID = event.User.ID
		b.presenceMu.Unlock()
	}
	select {
	case b.presenceReady <- struct{}{}:
	default:
	}
	if b.musicBackend != nil && event != nil && event.User != nil {
		b.startMusicConnection(event.User.ID)
	}
}

func (b *Bot) resolveCalendarPresence(ctx context.Context) (config.PresenceActivity, bool, error) {
	if b == nil || b.config.PresenceGuildID == "" || ctx == nil {
		return config.PresenceActivity{}, false, nil
	}
	b.presenceMu.RLock()
	calendar, nailStudio, botID := b.presenceCalendar, b.presenceNailStudio, b.presenceBotID
	b.presenceMu.RUnlock()
	if calendar == nil || botID == "" {
		return config.PresenceActivity{}, false, nil
	}
	requestCtx, cancel := context.WithTimeout(ctx, b.config.DatabaseTimeout)
	defer cancel()
	active, err := calendar.CurrentCollection(requestCtx, b.config.PresenceGuildID, botID)
	if err != nil {
		return config.PresenceActivity{}, false, err
	}
	text := "Exploring " + active.Name + " at the Neko Boutique"
	nailCollection := false
	if nailStudio != nil && active.CollectionID != "" {
		hasNails, nailErr := nailStudio.HasActiveNailCollection(requestCtx, b.config.PresenceGuildID, botID, active.CollectionID)
		if nailErr != nil {
			slog.Warn("NekoDB Nail Studio presence unavailable; using calendar activity")
		} else {
			nailCollection = hasNails
		}
	}
	if nailCollection {
		text = "Visiting the Neko Nail Studio · " + active.Name
	}
	contextParts := make([]string, 0, 2)
	if active.Season != "" {
		switch active.Season {
		case "spring", "summer", "autumn", "winter":
		default:
			return config.PresenceActivity{}, false, errors.New("active collection has an invalid season")
		}
		contextParts = append(contextParts, active.Season)
	}
	if active.Segment != "" {
		switch active.Segment {
		case "day", "evening", "night":
		default:
			return config.PresenceActivity{}, false, errors.New("active collection has an invalid time segment")
		}
		contextParts = append(contextParts, active.Segment)
	}
	if len(contextParts) > 0 {
		if nailCollection {
			text = "Visiting the Neko Nail Studio · " + active.Name + " · " + strings.Join(contextParts, " ")
		} else {
			text = "Exploring " + active.Name + " · " + strings.Join(contextParts, " ")
		}
	}
	if len([]rune(text)) > 128 {
		return config.PresenceActivity{}, false, errors.New("active collection name exceeds Discord presence limit")
	}
	return config.PresenceActivity{Type: "playing", Text: text}, true, nil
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
			if errors.Is(err, music.ErrLavalinkDAVEUnsupported) {
				slog.Warn("Lavalink node does not meet the required DAVE version; music remains unavailable")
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

func (b *Bot) onResumed(_ *discordgo.Session, _ *discordgo.Resumed) {
	// A resumed Gateway session does not emit READY again. Restore readiness
	// after a transient disconnect so health checks and workers recover.
	b.ready.Store(true)
	slog.Info("Discord Gateway RESUMED")
	for _, signal := range []chan struct{}{b.reminderReady, b.modmailReady, b.modmailOutboxReady, b.suggestionReady, b.presenceReady, b.slashCommandReady} {
		if signal == nil {
			continue
		}
		select {
		case signal <- struct{}{}:
		default:
		}
	}
}

func (b *Bot) onDisconnect(_ *discordgo.Session, _ *discordgo.Disconnect) {
	b.ready.Store(false)
	slog.Warn("Discord Gateway disconnected; waiting for reconnect")
}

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

func (b *Bot) updateSisterPresence(activity presence.Activity) error {
	if b == nil || b.session == nil || strings.TrimSpace(activity.Text) == "" ||
		len([]rune(activity.Text)) > presence.MaxActivityCodePoints {
		return errors.New("sister presence activity is invalid")
	}
	if activity.Type == "custom" {
		return b.session.UpdateCustomStatus(activity.Text)
	}
	activityType := discordgo.ActivityTypeGame
	switch activity.Type {
	case "watching":
		activityType = discordgo.ActivityTypeWatching
	case "listening":
		activityType = discordgo.ActivityTypeListening
	case "playing":
	default:
		return errors.New("unsupported sister presence activity type")
	}
	return b.session.UpdateStatusComplex(discordgo.UpdateStatusData{
		Status: "online", Activities: []*discordgo.Activity{{Name: activity.Text, Type: activityType}},
	})
}

func runPresenceLoop(ctx context.Context, done chan<- struct{}, ready <-chan struct{}, interval time.Duration,
	activities []config.PresenceActivity, connected func() bool,
	resolve func(context.Context) (config.PresenceActivity, bool, error), update func(config.PresenceActivity) error) {
	defer close(done)
	if interval <= 0 || len(activities) < 2 || connected == nil || update == nil {
		return
	}
	timer := time.NewTimer(interval)
	if !timer.Stop() {
		<-timer.C
	}
	defer timer.Stop()
	var timerC <-chan time.Time
	index := -1
	lastApplied := config.PresenceActivity{}
	hasLastApplied := false
	apply := func(force bool) {
		if !connected() {
			return
		}
		options := activities
		if resolve != nil {
			requestCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
			activity, available, err := resolve(requestCtx)
			cancel()
			if err != nil {
				slog.Warn("NekoDB presence context unavailable; using configured rotation")
			} else if available {
				options = append(append([]config.PresenceActivity(nil), activities...), activity)
			}
		}
		if index < 0 {
			index = 0
		} else {
			index = (index + 1) % len(options)
		}
		if index >= len(options) {
			index %= len(options)
		}
		activity := options[index]
		if !force && hasLastApplied && activity == lastApplied {
			return
		}
		if err := update(activity); err != nil {
			slog.Warn("Discord presence update failed")
			return
		}
		lastApplied = activity
		hasLastApplied = true
	}
	resetTimer := func() {
		if !timer.Stop() {
			select {
			case <-timer.C:
			default:
			}
		}
		timer.Reset(interval)
		timerC = timer.C
	}
	for {
		select {
		case <-ctx.Done():
			return
		case <-ready:
			if connected() {
				hasLastApplied = false
				apply(true)
				resetTimer()
			}
		case <-timerC:
			timerC = nil
			if !connected() {
				continue
			}
			apply(false)
			resetTimer()
		}
	}
}

func (b *Bot) onMessage(session *discordgo.Session, event *discordgo.MessageCreate) {
	if event == nil || event.Message == nil || event.Author == nil || event.Author.Bot {
		return
	}
	if event.GuildID == "" {
		b.queueModmail(event)
		return
	}
	if b.autoModService != nil {
		observedAt := event.Timestamp
		if observedAt.IsZero() {
			observedAt = time.Now().UTC()
		}
		mentions := len(event.Mentions) + len(event.MentionRoles)
		if event.MentionEveryone {
			mentions++
		}
		if !b.autoModService.Submit(automod.Message{GuildID: event.GuildID, ChannelID: event.ChannelID,
			UserID: event.Author.ID, MessageID: event.ID, Content: event.Content, Mentions: mentions, ObservedAt: observedAt}) &&
			b.shouldLogAutoModDrop(time.Now()) {
			slog.Warn("AutoMod detection queue rejected an event", "dropped_total", b.autoModService.Dropped())
		}
	}
	botID := ""
	if session.State != nil && session.State.User != nil {
		botID = session.State.User.ID
	}
	name, arguments, matched := commands.ParsePrefix(event.Content, botID)
	if !matched {
		if _, wasAFK := b.registry.ClearAFKStatus(event.GuildID, event.Author.ID); wasAFK {
			_, _ = session.ChannelMessageSendComplex(event.ChannelID, &discordgo.MessageSend{
				Content:         "<@" + event.Author.ID + "> is back from being away.",
				AllowedMentions: &discordgo.MessageAllowedMentions{Parse: []discordgo.AllowedMentionType{}, Users: []string{}, Roles: []string{}},
			})
		}
		b.announceAFKMentions(session, event)
	}
	if !matched {
		if commands.IsBotMentionOnly(event.Content, botID) {
			b.respondToMention(event)
			return
		}
		if b.countingQueue != nil && event.ChannelID == b.config.CountingChannelID {
			item := countingMessage{guildID: event.GuildID, channelID: event.ChannelID, messageID: event.ID, content: event.Content}
			select {
			case b.countingQueue <- item:
			default:
				slog.Warn("Counting queue is full; message was not processed")
				_, _ = session.ChannelMessageSend(event.ChannelID, "The counting channel is busy; please try again in a moment.")
			}
			return
		}
		b.queueMessageExperience(event)
		return
	}
	if _, exists := b.registry.Definition(name); !exists {
		return
	}
	if !b.acquireCommandSlot(event.GuildID) {
		_, _ = session.ChannelMessageSend(event.ChannelID, "I'm handling several commands right now. Please try again in a moment.")
		return
	}
	definition, _ := b.registry.Definition(name)
	if definition.EmbedHandler != nil {
		guildID, channelID, userID, requestID := event.GuildID, event.ChannelID, event.Author.ID, event.Message.ID
		locale := guildPreferredLocale(session, guildID)
		arguments := append([]string(nil), arguments...)
		go b.executeRichMessageCommand(session, guildID, channelID, userID, requestID, locale, name, arguments)
		return
	}
	defer b.releaseCommandSlot(event.GuildID)
	ctx, cancel := b.newCommandContext()
	defer cancel()
	ctx = commands.WithInvocation(ctx, commands.Invocation{GuildID: event.GuildID, UserID: event.Author.ID,
		RequestID: event.Message.ID, OccurredAt: messageCreatedAt(event.Message), Locale: guildPreferredLocale(session, event.GuildID), VoiceChannelID: b.userVoiceChannel(event.GuildID, event.Author.ID),
		GatewayLatency: measuredGatewayLatency(session), Administrator: messageIsAdministrator(session, event.Message), GuildMemberCheck: &discordGuildMemberVerifier{session: session}})
	response, found, err := b.registry.Execute(ctx, name, arguments)
	if !found {
		return
	}
	if err != nil {
		response = "I couldn't complete that command right now."
	}
	_, _ = session.ChannelMessageSend(event.ChannelID, response)
}

func (b *Bot) announceAFKMentions(session *discordgo.Session, event *discordgo.MessageCreate) {
	if b == nil || b.registry == nil || session == nil || event == nil || event.Message == nil || event.GuildID == "" {
		return
	}
	notices := b.afkMentionNotices(event.GuildID, event.Author.ID, event.Mentions)
	if len(notices) == 0 {
		return
	}
	_, _ = session.ChannelMessageSendComplex(event.ChannelID, &discordgo.MessageSend{
		Content:         strings.Join(notices, "\n"),
		AllowedMentions: &discordgo.MessageAllowedMentions{Parse: []discordgo.AllowedMentionType{}, Users: []string{}, Roles: []string{}},
	})
}

func (b *Bot) afkMentionNotices(guildID, authorID string, mentions []*discordgo.User) []string {
	if b == nil || b.registry == nil || guildID == "" {
		return nil
	}
	var notices []string
	seen := make(map[string]struct{}, 3)
	for _, member := range mentions {
		if member == nil || member.ID == "" || member.ID == authorID {
			continue
		}
		if _, ok := seen[member.ID]; ok {
			continue
		}
		status, active := b.registry.AFKStatus(guildID, member.ID)
		if !active {
			continue
		}
		seen[member.ID] = struct{}{}
		notices = append(notices, "<@"+member.ID+"> is away: "+status.Reason)
		if len(notices) == 3 {
			break
		}
	}
	return notices
}

func (b *Bot) runCountingWorker(ctx context.Context, done chan<- struct{}) {
	defer close(done)
	for {
		select {
		case <-ctx.Done():
			return
		case item := <-b.countingQueue:
			requestCtx, cancel := b.newCommandContext()
			response := b.registry.ProcessCountingMessage(requestCtx, item.guildID, item.messageID, item.content)
			cancel()
			if ctx.Err() == nil {
				if _, err := b.session.ChannelMessageSend(item.channelID, response); err != nil {
					slog.Warn("Counting response could not be delivered")
				}
			}
		}
	}
}

func (b *Bot) executeRichMessageCommand(session *discordgo.Session, guildID, channelID, userID, requestID, locale, name string, arguments []string) {
	defer b.releaseCommandSlot(guildID)
	ctx, cancel := b.newCommandContext()
	defer cancel()
	ctx = commands.WithInvocation(ctx, commands.Invocation{GuildID: guildID, UserID: userID, RequestID: requestID, Locale: locale,
		GatewayLatency: measuredGatewayLatency(session), PrivateResponse: false})
	result, found, err := b.registry.ExecuteRich(ctx, name, arguments)
	if ctx.Err() == context.Canceled {
		return
	}
	if !found {
		return
	}
	if err != nil {
		_, _ = session.ChannelMessageSend(channelID, "I couldn't retrieve those stats right now. Please try again shortly.")
		return
	}
	if result.Embed != nil {
		_, _ = session.ChannelMessageSendEmbed(channelID, discordCommandEmbed(result.Embed))
		return
	}
	if result.Content != "" {
		_, _ = session.ChannelMessageSend(channelID, result.Content)
	}
}

func (b *Bot) shouldLogAutoModDrop(now time.Time) bool {
	if b == nil {
		return false
	}
	b.autoModDropWarnMu.Lock()
	defer b.autoModDropWarnMu.Unlock()
	if !b.autoModDropWarned.IsZero() {
		elapsed := now.Sub(b.autoModDropWarned)
		if elapsed >= 0 && elapsed < autoModDropLogInterval {
			return false
		}
	}
	b.autoModDropWarned = now
	return true
}

func (b *Bot) acquireCommandSlot(guildID string) bool {
	if b == nil || b.commandLimiter == nil {
		return false
	}
	return b.commandLimiter.acquire(guildID)
}

func (b *Bot) releaseCommandSlot(guildID string) {
	if b == nil || b.commandLimiter == nil {
		return
	}
	b.commandLimiter.release(guildID)
}

func (b *Bot) newCommandContext() (context.Context, context.CancelFunc) {
	b.musicConnectMu.Lock()
	parent := b.runContext
	b.musicConnectMu.Unlock()
	if parent == nil {
		parent = context.Background()
	}
	return context.WithTimeout(parent, b.config.CommandTimeout)
}

func (b *Bot) waitForCommands(idle <-chan struct{}) {
	select {
	case <-idle:
	case <-time.After(commandShutdownGrace):
		slog.Warn("Neko-Tori commands did not finish within the shutdown grace period")
	}
}

func (b *Bot) respondToMention(event *discordgo.MessageCreate) {
	if b == nil || event == nil || event.Author == nil || b.session == nil || b.registry == nil {
		return
	}
	fallback := persona.MentionResponse(event.ID, time.Now())
	channelID, guildID, userID, messageID := event.ChannelID, event.GuildID, event.Author.ID, event.ID
	locale := guildPreferredLocale(b.session, guildID)
	select {
	case b.mentionSlots <- struct{}{}:
	default:
		slog.Warn("Neko-Tori mention response queue is full")
		return
	}
	go func() {
		defer func() { <-b.mentionSlots }()
		response := fallback
		if guildID != "" {
			ctx, cancel := context.WithTimeout(context.Background(), b.config.DatabaseTimeout)
			if configured, ok := b.registry.MentionResponseForLocale(ctx, guildID, userID, messageID, locale); ok {
				response = configured
			} else {
				slog.Warn("NekoDB persona response unavailable; using local response")
			}
			cancel()
		}
		if _, err := b.session.ChannelMessageSend(channelID, response); err != nil {
			slog.Warn("Neko-Tori mention response could not be sent")
		}
	}()
}

func guildPreferredLocale(session *discordgo.Session, guildID string) string {
	if session == nil || session.State == nil || guildID == "" {
		return ""
	}
	guild, err := session.State.Guild(guildID)
	if err != nil || guild == nil || len(guild.PreferredLocale) > 35 {
		return ""
	}
	return guild.PreferredLocale
}

func messageCreatedAt(message *discordgo.Message) time.Time {
	if message == nil {
		return time.Time{}
	}
	if !message.Timestamp.IsZero() {
		return message.Timestamp.UTC()
	}
	return discordSnowflakeTime(message.ID)
}

func discordSnowflakeTime(id string) time.Time {
	created, err := discordgo.SnowflakeTimestamp(id)
	if err != nil {
		return time.Time{}
	}
	return created.UTC()
}

func messageIsAdministrator(session *discordgo.Session, message *discordgo.Message) bool {
	if session == nil || session.State == nil || message == nil || message.GuildID == "" ||
		message.Author == nil || message.Member == nil {
		return false
	}
	permissions, err := session.State.MessagePermissions(message)
	return err == nil && permissions&discordgo.PermissionAdministrator != 0
}

func (b *Bot) queueModmail(event *discordgo.MessageCreate) {
	if b == nil || b.modmailService == nil || b.modmailQueue == nil || event == nil || event.Message == nil || event.Author == nil {
		return
	}
	message := modmail.IncomingMessage{ID: event.ID, UserID: event.Author.ID, Username: event.Author.Username,
		Content: event.Content, Timestamp: event.Timestamp, Attachments: make([]modmail.Attachment, 0, len(event.Attachments))}
	for _, attachment := range event.Attachments {
		if attachment != nil {
			message.Attachments = append(message.Attachments, modmail.Attachment{Name: attachment.Filename, URL: attachment.URL})
		}
	}
	select {
	case b.modmailQueue <- message:
	default:
		select {
		case b.modmailRejects <- event.Author.ID:
		default:
			slog.Warn("Modmail delivery and rejection queues are full")
		}
	}
}

func (b *Bot) runModmailWorker(ctx context.Context, done chan<- struct{}) {
	defer close(done)
	for {
		select {
		case <-ctx.Done():
			b.drainModmailQueues()
			return
		case userID := <-b.modmailRejects:
			if err := b.notifyModmailQueueFull(context.Background(), userID); err != nil {
				slog.Warn("Modmail overload notice could not be delivered")
			}
		case message := <-b.modmailQueue:
			if err := b.deliverModmail(context.Background(), message); err != nil && !errors.Is(err, modmail.ErrRateLimited) {
				slog.Warn("Modmail message could not be confirmed for delivery")
			}
		}
	}
}

func (b *Bot) runModmailMaintenance(ctx context.Context, done chan<- struct{}) {
	defer close(done)
	ticker := time.NewTicker(24 * time.Hour)
	defer ticker.Stop()
	prune := func() {
		if b == nil || b.modmailService == nil || !b.ready.Load() || b.session == nil || b.session.State == nil || b.session.State.User == nil {
			return
		}
		requestCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
		removed := 0
		var err error
		if b.config.ModmailTranscriptEnabled {
			removed, err = b.modmailService.PruneExpiredTranscripts(requestCtx, b.session.State.User.ID, 8)
		}
		if err == nil && b.config.ModmailDurableQueueEnabled {
			var outboxRemoved int
			outboxRemoved, err = b.modmailService.PruneExpiredDeliveries(requestCtx, b.session.State.User.ID, 8)
			removed += outboxRemoved
		}
		cancel()
		if err != nil {
			stage, code := modmailMaintenanceErrorDetails(err)
			slog.Warn("expired Modmail record pruning did not complete", "stage", stage, "error_code", code)
			return
		}
		if removed > 0 {
			slog.Info("expired Modmail records pruned", "count", removed)
		}
	}
	for {
		select {
		case <-ctx.Done():
			return
		case <-b.modmailReady:
			prune()
		case <-ticker.C:
			prune()
		}
	}
}

func (b *Bot) runModmailOutboxWorker(ctx context.Context, done chan<- struct{}) {
	defer close(done)
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()
	process := func() {
		if b == nil || b.modmailService == nil || !b.ready.Load() || b.session == nil || b.session.State == nil || b.session.State.User == nil {
			return
		}
		for batch := 0; batch < 4; batch++ {
			requestCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
			count, err := b.modmailService.ProcessPendingDeliveries(requestCtx, b.session.State.User.ID, 8)
			cancel()
			if err != nil {
				stage, code := modmailMaintenanceErrorDetails(err)
				slog.Warn("durable Modmail delivery processing did not complete", "stage", stage, "error_code", code)
				return
			}
			if count < 8 {
				return
			}
		}
	}
	for {
		select {
		case <-ctx.Done():
			return
		case <-b.modmailOutboxReady:
			process()
		case <-ticker.C:
			process()
		}
	}
}

func modmailMaintenanceErrorDetails(err error) (string, string) {
	stage, code := "unknown", "DELIVERY_FAILED"
	var maintenanceErr *modmail.MaintenanceError
	if errors.As(err, &maintenanceErr) {
		if maintenanceErr.Stage != "" {
			stage = maintenanceErr.Stage
		}
		if maintenanceErr.Code != "" {
			code = maintenanceErr.Code
		}
		return stage, code
	}
	var remoteErr *database.RemoteError
	if errors.As(err, &remoteErr) {
		return stage, remoteErr.ErrorCode()
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return stage, "TIMEOUT"
	}
	if errors.Is(err, database.ErrInvalidResponse) {
		return stage, "INVALID_RESPONSE"
	}
	return stage, code
}

func (b *Bot) runSuggestionOutboxWorker(ctx context.Context, done chan<- struct{}) {
	defer close(done)
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()
	process := func() {
		if b == nil || b.suggestionOutbox == nil || !b.ready.Load() || b.session == nil || b.session.State == nil || b.session.State.User == nil {
			return
		}
		channel, err := b.session.State.Channel(b.config.SuggestionChannelID)
		if err != nil || channel == nil || channel.GuildID == "" {
			slog.Warn("durable suggestion delivery is waiting for its configured destination")
			return
		}
		requestCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		_, recoverErr := b.suggestionOutbox.MaintainSuggestions(requestCtx, channel.GuildID, b.session.State.User.ID, "recover", 64)
		cancel()
		if recoverErr != nil {
			slog.Warn("durable suggestion recovery did not complete")
			return
		}
		requestCtx, cancel = context.WithTimeout(ctx, 10*time.Second)
		_, pruneErr := b.suggestionOutbox.MaintainSuggestions(requestCtx, channel.GuildID, b.session.State.User.ID, "prune", 64)
		cancel()
		if pruneErr != nil {
			slog.Warn("durable suggestion retention maintenance did not complete")
			return
		}
		for batch := 0; batch < 4; batch++ {
			requestCtx, cancel = context.WithTimeout(ctx, 30*time.Second)
			processed, deliveryErr := b.deliverPendingSuggestions(requestCtx, channel.GuildID, "", 8)
			cancel()
			if deliveryErr != nil {
				slog.Warn("durable suggestion delivery did not complete")
				return
			}
			if processed == 0 {
				return
			}
		}
	}
	for {
		select {
		case <-ctx.Done():
			return
		case <-b.suggestionReady:
			process()
		case <-ticker.C:
			process()
		}
	}
}

func (b *Bot) deliverModmail(parent context.Context, message modmail.IncomingMessage) error {
	requestCtx, cancel := context.WithTimeout(parent, b.config.DatabaseTimeout)
	err := b.modmailService.HandleDM(requestCtx, message)
	cancel()
	if err != nil || !b.modmailService.DurableOutboxEnabled() || !b.ready.Load() || b.session == nil || b.session.State == nil || b.session.State.User == nil {
		return err
	}
	drainCtx, drainCancel := context.WithTimeout(parent, 30*time.Second)
	defer drainCancel()
	_, drainErr := b.modmailService.ProcessPendingDeliveries(drainCtx, b.session.State.User.ID, 8)
	return drainErr
}

func (b *Bot) notifyModmailQueueFull(parent context.Context, userID string) error {
	requestCtx, cancel := context.WithTimeout(parent, b.config.DatabaseTimeout)
	defer cancel()
	return b.modmailService.NotifyQueueFull(requestCtx, userID)
}

func (b *Bot) drainModmailQueues() {
	if b == nil || b.modmailService == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), modmailShutdownGrace)
	defer cancel()
	for {
		select {
		case message := <-b.modmailQueue:
			if err := b.deliverModmail(ctx, message); err != nil && !errors.Is(err, modmail.ErrRateLimited) {
				slog.Warn("Queued Modmail message could not be completed during shutdown")
			}
		case userID := <-b.modmailRejects:
			if err := b.notifyModmailQueueFull(ctx, userID); err != nil {
				slog.Warn("Queued Modmail overload notice could not be delivered during shutdown")
			}
		case <-ctx.Done():
			if len(b.modmailQueue)+len(b.modmailRejects) > 0 {
				slog.Warn("Modmail shutdown grace expired with queued work remaining")
			}
			return
		default:
			return
		}
	}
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
	if event == nil || event.Interaction == nil {
		return
	}
	if event.Type == discordgo.InteractionModalSubmit {
		b.onModalSubmit(session, event)
		return
	}
	if event.Type == discordgo.InteractionApplicationCommandAutocomplete {
		b.onAutocomplete(session, event)
		return
	}
	if event.Type == discordgo.InteractionMessageComponent {
		b.onPaginationComponent(session, event)
		return
	}
	if event.Type != discordgo.InteractionApplicationCommand {
		return
	}
	commandData := event.ApplicationCommandData()
	name, commandOptions, ok := slashCommandTarget(commandData)
	if !ok {
		_ = session.InteractionRespond(event.Interaction, &discordgo.InteractionResponse{
			Type: discordgo.InteractionResponseChannelMessageWithSource,
			Data: &discordgo.InteractionResponseData{Content: "Please choose a valid command and try again.", Flags: discordgo.MessageFlagsEphemeral},
		})
		return
	}
	definition, ok := b.registry.Definition(name)
	if !ok {
		_ = session.InteractionRespond(event.Interaction, &discordgo.InteractionResponse{
			Type: discordgo.InteractionResponseChannelMessageWithSource,
			Data: &discordgo.InteractionResponseData{Content: "This command is no longer available. Please refresh the command list.", Flags: discordgo.MessageFlagsEphemeral},
		})
		return
	}
	if !b.acquireCommandSlot(event.GuildID) {
		_ = session.InteractionRespond(event.Interaction, &discordgo.InteractionResponse{
			Type: discordgo.InteractionResponseChannelMessageWithSource,
			Data: &discordgo.InteractionResponseData{Content: "I'm handling several commands right now. Please try again in a moment.",
				Flags: discordgo.MessageFlagsEphemeral},
		})
		return
	}
	defer b.releaseCommandSlot(event.GuildID)
	if name == "outfit-save" {
		userID := ""
		if event.Member != nil && event.Member.User != nil {
			userID = event.Member.User.ID
		} else if event.User != nil {
			userID = event.User.ID
		}
		if event.GuildID == "" || userID == "" {
			_ = session.InteractionRespond(event.Interaction, &discordgo.InteractionResponse{Type: discordgo.InteractionResponseChannelMessageWithSource,
				Data: &discordgo.InteractionResponseData{Content: "Outfit presets are available inside a server.", Flags: discordgo.MessageFlagsEphemeral}})
			return
		}
		_ = session.InteractionRespond(event.Interaction, outfitSaveModalResponse(event.GuildID, userID))
		return
	}
	if err := session.InteractionRespond(event.Interaction, &discordgo.InteractionResponse{
		Type: discordgo.InteractionResponseDeferredChannelMessageWithSource,
		Data: &discordgo.InteractionResponseData{Flags: responseFlags(definition)},
	}); err != nil {
		return
	}
	ctx, cancel := b.newCommandContext()
	defer cancel()
	userID := ""
	administrator := false
	if event.Member != nil && event.Member.User != nil {
		userID = event.Member.User.ID
		administrator = event.Member.Permissions&discordgo.PermissionAdministrator != 0
	} else if event.User != nil {
		userID = event.User.ID
	}
	ctx = commands.WithInvocation(ctx, commands.Invocation{GuildID: event.GuildID, UserID: userID,
		RequestID: event.ID, OccurredAt: discordSnowflakeTime(event.ID), Locale: guildPreferredLocale(session, event.GuildID), VoiceChannelID: b.userVoiceChannel(event.GuildID, userID), Administrator: administrator,
		GatewayLatency: measuredGatewayLatency(session), PrivateResponse: true, GuildMemberCheck: &discordGuildMemberVerifier{session: session}})
	arguments, argumentErr := slashCommandArguments(definition, commandOptions)
	response := ""
	var responseEmbed *commands.EmbedResponse
	var err error
	if argumentErr != nil {
		response = "Please check the command options and try again."
	} else {
		result, _, executeErr := b.registry.ExecuteRich(ctx, name, arguments)
		err = executeErr
		response, responseEmbed = result.Content, result.Embed
	}
	if err != nil {
		var privateResponse *commands.PrivateResponseError
		if errors.As(err, &privateResponse) {
			_, followupErr := session.FollowupMessageCreate(event.Interaction, true, &discordgo.WebhookParams{
				Content: privateResponse.Message,
				Flags:   discordgo.MessageFlagsEphemeral,
			})
			if followupErr == nil {
				_ = session.InteractionResponseDelete(event.Interaction)
				return
			}
			response = "I couldn't confirm that daily claim. Please try again shortly."
		} else {
			response = "I couldn't complete that command right now."
		}
		responseEmbed = nil
	}
	edit := &discordgo.WebhookEdit{Content: &response}
	if responseEmbed != nil {
		edit.Embeds = &[]*discordgo.MessageEmbed{discordCommandEmbed(responseEmbed)}
	}
	if page, total, category, ok := parsePaginationPage(name, response); ok && (total > 1 || name == "help") {
		components := paginationComponents(name, userID, page, total, category)
		edit.Components = &components
	}
	_, _ = session.InteractionResponseEdit(event.Interaction, edit)
}

func slashCommandTarget(data discordgo.ApplicationCommandInteractionData) (string, []*discordgo.ApplicationCommandInteractionDataOption, bool) {
	name, options := data.Name, data.Options
	if name != "economy" {
		return name, options, true
	}
	if len(options) != 1 || options[0] == nil || options[0].Type != discordgo.ApplicationCommandOptionSubCommand {
		return "", nil, false
	}
	if _, grouped := economySlashSubcommands[options[0].Name]; !grouped {
		return "", nil, false
	}
	return options[0].Name, options[0].Options, true
}

func outfitSaveModalResponse(guildID, userID string) *discordgo.InteractionResponse {
	customID := outfitSaveModalID(guildID, userID)
	return &discordgo.InteractionResponse{Type: discordgo.InteractionResponseModal, Data: &discordgo.InteractionResponseData{
		CustomID: customID, Title: "Save your Neko Boutique outfit",
		Components: []discordgo.MessageComponent{discordgo.ActionsRow{Components: []discordgo.MessageComponent{discordgo.TextInput{
			CustomID: "preset", Label: "Preset name", Style: discordgo.TextInputShort,
			Placeholder: "moonlit-evening", Required: true, MinLength: 1, MaxLength: 24,
		}}}},
	}}
}

func outfitSaveModalID(guildID, userID string) string {
	if guildID == "" || userID == "" {
		return ""
	}
	return "nekotori:modal:outfit-save:" + guildID + ":" + userID
}

func parseOutfitSaveModalID(customID, guildID, userID string) bool {
	parts := strings.Split(customID, ":")
	return len(parts) == 5 && parts[0] == "nekotori" && parts[1] == "modal" && parts[2] == "outfit-save" &&
		guildID != "" && userID != "" && parts[3] == guildID && parts[4] == userID
}

func outfitSaveModalValue(components []discordgo.MessageComponent) (string, bool) {
	if len(components) != 1 {
		return "", false
	}
	row, ok := components[0].(discordgo.ActionsRow)
	if !ok || len(row.Components) != 1 {
		return "", false
	}
	input, ok := row.Components[0].(discordgo.TextInput)
	if !ok || input.CustomID != "preset" {
		return "", false
	}
	value := strings.TrimSpace(input.Value)
	if value == "" || len([]rune(value)) > 24 {
		return "", false
	}
	for _, character := range value {
		if !(character >= 'a' && character <= 'z') && !(character >= '0' && character <= '9') && character != '-' && character != '_' {
			return "", false
		}
	}
	return value, true
}

func discordCommandEmbed(response *commands.EmbedResponse) *discordgo.MessageEmbed {
	if response == nil {
		return nil
	}
	embed := &discordgo.MessageEmbed{Title: response.Title, Description: response.Description, Color: response.Color}
	for _, field := range response.Fields {
		embed.Fields = append(embed.Fields, &discordgo.MessageEmbedField{Name: field.Name, Value: field.Value, Inline: field.Inline})
	}
	return embed
}

func (b *Bot) onModalSubmit(session *discordgo.Session, event *discordgo.InteractionCreate) {
	if b == nil || b.registry == nil || session == nil || event == nil || event.Interaction == nil || event.GuildID == "" || event.Member == nil || event.Member.User == nil {
		return
	}
	data := event.ModalSubmitData()
	if !parseOutfitSaveModalID(data.CustomID, event.GuildID, event.Member.User.ID) {
		_ = session.InteractionRespond(event.Interaction, &discordgo.InteractionResponse{Type: discordgo.InteractionResponseChannelMessageWithSource,
			Data: &discordgo.InteractionResponseData{Content: "That outfit form is unavailable for this member or server.", Flags: discordgo.MessageFlagsEphemeral}})
		return
	}
	value, valid := outfitSaveModalValue(data.Components)
	if !valid {
		_ = session.InteractionRespond(event.Interaction, &discordgo.InteractionResponse{Type: discordgo.InteractionResponseChannelMessageWithSource,
			Data: &discordgo.InteractionResponseData{Content: "Choose a short lowercase preset name using letters, numbers, hyphens, or underscores.", Flags: discordgo.MessageFlagsEphemeral}})
		return
	}
	if err := session.InteractionRespond(event.Interaction, &discordgo.InteractionResponse{Type: discordgo.InteractionResponseDeferredChannelMessageWithSource,
		Data: &discordgo.InteractionResponseData{Flags: discordgo.MessageFlagsEphemeral}}); err != nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), b.config.DatabaseTimeout)
	defer cancel()
	ctx = commands.WithInvocation(ctx, commands.Invocation{GuildID: event.GuildID, UserID: event.Member.User.ID,
		RequestID: event.ID, PrivateResponse: true})
	content, _, err := b.registry.Execute(ctx, "outfit-save", []string{value})
	if err != nil {
		content = "I couldn't save that outfit right now."
	}
	_, _ = session.InteractionResponseEdit(event.Interaction, &discordgo.WebhookEdit{Content: &content})
}

func (b *Bot) onPaginationComponent(session *discordgo.Session, event *discordgo.InteractionCreate) {
	if b == nil || b.registry == nil || session == nil || event == nil || event.Interaction == nil {
		return
	}
	component := event.MessageComponentData()
	if strings.HasPrefix(component.CustomID, "nekotori:help-category:") {
		b.onHelpCategoryComponent(session, event, component)
		return
	}
	if !strings.HasPrefix(component.CustomID, "nekotori:shop:") && !strings.HasPrefix(component.CustomID, "nekotori:help:") {
		return
	}
	if strings.HasPrefix(component.CustomID, "nekotori:shop:") && event.GuildID == "" {
		return
	}
	userID := ""
	if event.Member != nil && event.Member.User != nil {
		userID = event.Member.User.ID
	} else if event.User != nil {
		userID = event.User.ID
	}
	command, page, category, allowed := parsePaginationComponent(component.CustomID, userID)
	if !allowed {
		_ = session.InteractionRespond(event.Interaction, &discordgo.InteractionResponse{Type: discordgo.InteractionResponseChannelMessageWithSource,
			Data: &discordgo.InteractionResponseData{Content: "These controls belong to another member.", Flags: discordgo.MessageFlagsEphemeral}})
		return
	}
	if err := session.InteractionRespond(event.Interaction, &discordgo.InteractionResponse{Type: discordgo.InteractionResponseDeferredMessageUpdate}); err != nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), b.config.DatabaseTimeout)
	defer cancel()
	ctx = commands.WithInvocation(ctx, commands.Invocation{GuildID: event.GuildID, UserID: userID, RequestID: event.ID, PrivateResponse: true})
	args := []string{strconv.Itoa(page)}
	if command == "help" {
		args = []string{category, strconv.Itoa(page)}
	}
	content, _, err := b.registry.Execute(ctx, command, args)
	if err != nil {
		content = "I couldn't load that page right now."
	}
	edit := &discordgo.WebhookEdit{Content: &content}
	if current, total, currentCategory, validPage := parsePaginationPage(command, content); validPage && (total > 1 || command == "help") {
		components := paginationComponents(command, userID, current, total, currentCategory)
		edit.Components = &components
	} else {
		components := []discordgo.MessageComponent{}
		edit.Components = &components
	}
	_, _ = session.InteractionResponseEdit(event.Interaction, edit)
}

func (b *Bot) onHelpCategoryComponent(session *discordgo.Session, event *discordgo.InteractionCreate, component discordgo.MessageComponentInteractionData) {
	userID := ""
	if event.Member != nil && event.Member.User != nil {
		userID = event.Member.User.ID
	} else if event.User != nil {
		userID = event.User.ID
	}
	if !parseHelpCategoryComponent(component.CustomID, userID) || len(component.Values) != 1 || !commands.ValidHelpCategory(component.Values[0]) {
		_ = session.InteractionRespond(event.Interaction, &discordgo.InteractionResponse{Type: discordgo.InteractionResponseChannelMessageWithSource,
			Data: &discordgo.InteractionResponseData{Content: "That command guide selection is unavailable.", Flags: discordgo.MessageFlagsEphemeral}})
		return
	}
	if err := session.InteractionRespond(event.Interaction, &discordgo.InteractionResponse{Type: discordgo.InteractionResponseDeferredMessageUpdate}); err != nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), b.config.DatabaseTimeout)
	defer cancel()
	ctx = commands.WithInvocation(ctx, commands.Invocation{GuildID: event.GuildID, UserID: userID, RequestID: event.ID})
	content, _, err := b.registry.Execute(ctx, "help", []string{component.Values[0], "1"})
	if err != nil {
		content = "I couldn't load that command guide right now."
	}
	edit := &discordgo.WebhookEdit{Content: &content}
	if page, total, category, ok := parsePaginationPage("help", content); ok {
		components := paginationComponents("help", userID, page, total, category)
		edit.Components = &components
	} else {
		components := []discordgo.MessageComponent{}
		edit.Components = &components
	}
	_, _ = session.InteractionResponseEdit(event.Interaction, edit)
}

func parsePaginationPage(command, content string) (page, total int, category string, ok bool) {
	heading := ""
	switch command {
	case "shop":
		heading = "Neko Coins Shop — page "
	case "help":
		heading = "Neko-Tori Command Guide — "
	default:
		return 0, 0, "", false
	}
	line, _, _ := strings.Cut(content, "\n")
	if !strings.HasPrefix(line, heading) {
		return 0, 0, "", false
	}
	pagePart := strings.TrimPrefix(line, heading)
	if command == "help" {
		category, pagePart, ok = strings.Cut(pagePart, " — page ")
		if !ok || !commands.ValidHelpCategory(category) {
			return 0, 0, "", false
		}
	}
	parts := strings.Split(pagePart, "/")
	if len(parts) != 2 {
		return 0, 0, "", false
	}
	page, pageErr := strconv.Atoi(parts[0])
	total, totalErr := strconv.Atoi(parts[1])
	maxPage := 99
	if command == "shop" {
		maxPage = 8
	}
	if pageErr != nil || totalErr != nil || page < 1 || total < 1 || page > total || total > maxPage {
		return 0, 0, "", false
	}
	return page, total, category, true
}

func paginationComponents(command, userID string, page, total int, category string) []discordgo.MessageComponent {
	if (command != "shop" && command != "help") || userID == "" || page < 1 || total < 1 || page > total || total > 99 {
		return nil
	}
	if command == "shop" && total < 2 {
		return nil
	}
	if command == "help" && !commands.ValidHelpCategory(category) {
		return nil
	}
	components := make([]discordgo.MessageComponent, 0, 2)
	if command == "help" {
		options := make([]discordgo.SelectMenuOption, 0, len(commands.HelpCategories()))
		for _, choice := range commands.HelpCategories() {
			options = append(options, discordgo.SelectMenuOption{Label: choice.Name, Value: choice.Value, Default: category == choice.Value})
		}
		components = append(components, discordgo.ActionsRow{Components: []discordgo.MessageComponent{discordgo.SelectMenu{
			MenuType: discordgo.StringSelectMenu, CustomID: fmt.Sprintf("nekotori:help-category:%s", userID),
			Placeholder: "Choose a command category", MinValues: intPointer(1), MaxValues: 1, Options: options,
		}}})
	}
	if total > 1 {
		previousID := fmt.Sprintf("nekotori:%s:%s:%d", command, userID, max(1, page-1))
		currentID := fmt.Sprintf("nekotori:%s:%s:%d", command, userID, page)
		nextID := fmt.Sprintf("nekotori:%s:%s:%d", command, userID, min(total, page+1))
		if command == "help" {
			previousID = fmt.Sprintf("nekotori:help:%s:%d:%s", userID, max(1, page-1), category)
			currentID = fmt.Sprintf("nekotori:help:%s:%d:%s", userID, page, category)
			nextID = fmt.Sprintf("nekotori:help:%s:%d:%s", userID, min(total, page+1), category)
		}
		components = append(components, discordgo.ActionsRow{Components: []discordgo.MessageComponent{
			discordgo.Button{Label: "Previous", Style: discordgo.SecondaryButton, Disabled: page == 1,
				CustomID: previousID},
			discordgo.Button{Label: fmt.Sprintf("Page %d/%d", page, total), Style: discordgo.SecondaryButton, Disabled: true,
				CustomID: currentID},
			discordgo.Button{Label: "Next", Style: discordgo.SecondaryButton, Disabled: page == total,
				CustomID: nextID},
		}})
	}
	return components
}

func parsePaginationComponent(customID, actorID string) (string, int, string, bool) {
	parts := strings.Split(customID, ":")
	if len(parts) < 4 || parts[0] != "nekotori" || actorID == "" {
		return "", 0, "", false
	}
	command, pageText, category := "", "", ""
	if len(parts) == 4 && parts[1] == "shop" && parts[2] == actorID {
		command, pageText = "shop", parts[3]
	} else if len(parts) == 5 && parts[1] == "help" && parts[2] == actorID {
		command, pageText, category = "help", parts[3], parts[4]
	} else {
		return "", 0, "", false
	}
	page, err := strconv.Atoi(pageText)
	maxPage := 99
	if command == "shop" {
		maxPage = 8
	} else if !commands.ValidHelpCategory(category) {
		return "", 0, "", false
	}
	if err != nil || page < 1 || page > maxPage {
		return "", 0, "", false
	}
	return command, page, category, true
}

func parseHelpCategoryComponent(customID, actorID string) bool {
	parts := strings.Split(customID, ":")
	return len(parts) == 3 && parts[0] == "nekotori" && parts[1] == "help-category" && actorID != "" && parts[2] == actorID
}

func intPointer(value int) *int { return &value }

func (b *Bot) onAutocomplete(session *discordgo.Session, event *discordgo.InteractionCreate) {
	if b == nil || b.registry == nil || session == nil || event == nil || event.Interaction == nil {
		return
	}
	data := event.ApplicationCommandData()
	_, ok := b.registry.Definition(data.Name)
	focused, found := focusedSlashOption(data.Options)
	choices := []*discordgo.ApplicationCommandOptionChoice{}
	if ok && found && focused.Type == discordgo.ApplicationCommandOptionString {
		userID := ""
		if event.Member != nil && event.Member.User != nil {
			userID = event.Member.User.ID
		} else if event.User != nil {
			userID = event.User.ID
		}
		ctx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
		query, validQuery := focused.Value.(string)
		if !validQuery {
			cancel()
			_ = session.InteractionRespond(event.Interaction, &discordgo.InteractionResponse{
				Type: discordgo.InteractionApplicationCommandAutocompleteResult,
				Data: &discordgo.InteractionResponseData{Choices: choices},
			})
			return
		}
		result, err := b.registry.Autocomplete(ctx, data.Name, focused.Name, query, commands.Invocation{
			GuildID: event.GuildID, UserID: userID, RequestID: event.ID, PrivateResponse: true,
		})
		cancel()
		if err == nil {
			for _, choice := range result {
				choices = append(choices, &discordgo.ApplicationCommandOptionChoice{Name: choice.Name, Value: choice.Value})
			}
		}
	}
	_ = session.InteractionRespond(event.Interaction, &discordgo.InteractionResponse{
		Type: discordgo.InteractionApplicationCommandAutocompleteResult,
		Data: &discordgo.InteractionResponseData{Choices: choices},
	})
}

func focusedSlashOption(options []*discordgo.ApplicationCommandInteractionDataOption) (*discordgo.ApplicationCommandInteractionDataOption, bool) {
	var focused *discordgo.ApplicationCommandInteractionDataOption
	for _, option := range options {
		if option == nil {
			continue
		}
		if option.Focused {
			if focused != nil {
				return nil, false
			}
			focused = option
		}
		if len(option.Options) > 0 {
			nested, ok := focusedSlashOption(option.Options)
			if !ok || nested == nil {
				return nil, false
			}
			if focused != nil {
				return nil, false
			}
			focused = nested
		}
	}
	return focused, focused != nil
}

func slashCommandArguments(definition commands.Definition, supplied []*discordgo.ApplicationCommandInteractionDataOption) ([]string, error) {
	if len(definition.Subcommands) == 0 {
		return slashArguments(definition.Options, supplied)
	}
	if len(supplied) != 1 || supplied[0] == nil || supplied[0].Type != discordgo.ApplicationCommandOptionSubCommand {
		return nil, errors.New("a valid slash subcommand is required")
	}
	for _, subcommand := range definition.Subcommands {
		if supplied[0].Name != subcommand.Name {
			continue
		}
		arguments, err := slashArguments(subcommand.Options, supplied[0].Options)
		if err != nil {
			return nil, err
		}
		return append([]string{subcommand.Name}, arguments...), nil
	}
	return nil, errors.New("unknown slash subcommand")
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

func measuredGatewayLatency(session *discordgo.Session) time.Duration {
	if session == nil {
		return 0
	}
	latency := session.HeartbeatLatency()
	if latency <= 0 {
		return 0
	}
	return latency
}

type discordGuildMemberVerifier struct{ session *discordgo.Session }

func (v *discordGuildMemberVerifier) IsGuildMember(ctx context.Context, guildID, userID string) (bool, error) {
	if v == nil || v.session == nil || guildID == "" || userID == "" {
		return false, errors.New("guild member verification is unavailable")
	}
	member, err := v.session.GuildMember(guildID, userID, discordgo.WithContext(ctx))
	if err != nil || member == nil || member.User == nil || member.User.ID != userID || member.User.Bot {
		return false, errors.New("guild member could not be verified")
	}
	return true, nil
}

func responseFlags(definition commands.Definition) discordgo.MessageFlags {
	if definition.Ephemeral {
		return discordgo.MessageFlagsEphemeral
	}
	return 0
}

func (b *Bot) syncSlashCommands() error {
	return syncSlashCommands(b.session, b.config.ApplicationID, b.config.SlashCommandGuildID, b.registry)
}

type slashCommandRegistrar interface {
	ApplicationCommands(string, string, ...discordgo.RequestOption) ([]*discordgo.ApplicationCommand, error)
	ApplicationCommandEdit(string, string, string, *discordgo.ApplicationCommand, ...discordgo.RequestOption) (*discordgo.ApplicationCommand, error)
	ApplicationCommandCreate(string, string, *discordgo.ApplicationCommand, ...discordgo.RequestOption) (*discordgo.ApplicationCommand, error)
	ApplicationCommandDelete(string, string, string, ...discordgo.RequestOption) error
}

func syncSlashCommands(session slashCommandRegistrar, applicationID, guildID string, registry *commands.Registry) error {
	if session == nil || applicationID == "" || registry == nil {
		return errors.New("slash command registration is not initialized")
	}
	definitions := makeSlashCommandDefinitions(registry)
	current, err := session.ApplicationCommands(applicationID, guildID)
	if err != nil {
		return &slashCommandSyncError{stage: "list", cause: err}
	}
	byName := make(map[string]*discordgo.ApplicationCommand, len(current))
	wanted := make(map[string]struct{}, len(definitions))
	for _, definition := range definitions {
		wanted[definition.Name] = struct{}{}
	}
	for _, command := range current {
		if command == nil || command.Type != discordgo.ChatApplicationCommand {
			continue
		}
		if _, exists := wanted[command.Name]; !exists {
			if err := session.ApplicationCommandDelete(applicationID, guildID, command.ID); err != nil {
				return &slashCommandSyncError{stage: "delete", command: command.Name, cause: err}
			}
			continue
		}
		byName[command.Name] = command
	}
	sort.Slice(definitions, func(i, j int) bool { return definitions[i].Name < definitions[j].Name })
	for _, definition := range definitions {
		if existing := byName[definition.Name]; existing != nil {
			if slashCommandEquivalent(existing, definition) {
				continue
			}
			if _, err := session.ApplicationCommandEdit(applicationID, guildID, existing.ID, definition); err != nil {
				return &slashCommandSyncError{stage: "edit", command: definition.Name, cause: err}
			}
			continue
		}
		if _, err := session.ApplicationCommandCreate(applicationID, guildID, definition); err != nil {
			return &slashCommandSyncError{stage: "create", command: definition.Name, cause: err}
		}
	}
	return nil
}

var economySlashSubcommands = map[string]struct{}{
	"achievements": {}, "balance": {}, "bank": {}, "career": {}, "daily": {}, "deposit": {}, "pay": {},
	"profile": {}, "timezone": {}, "wallet-audit": {}, "wallet-history": {}, "weekly": {}, "withdraw": {}, "work": {},
}

func makeSlashCommandDefinitions(registry *commands.Registry) []*discordgo.ApplicationCommand {
	names := registry.Names()
	definitions := make([]*discordgo.ApplicationCommand, 0, len(names))
	economyOptions := make([]*discordgo.ApplicationCommandOption, 0, len(economySlashSubcommands))
	for _, name := range names {
		definition, _ := registry.Definition(name)
		options := slashOptions(definition.Options)
		for _, subcommand := range definition.Subcommands {
			options = append(options, &discordgo.ApplicationCommandOption{Type: discordgo.ApplicationCommandOptionSubCommand,
				Name: subcommand.Name, Description: subcommand.Description, Options: slashOptions(subcommand.Options)})
		}
		if _, grouped := economySlashSubcommands[name]; grouped && len(definition.Subcommands) == 0 {
			economyOptions = append(economyOptions, &discordgo.ApplicationCommandOption{Type: discordgo.ApplicationCommandOptionSubCommand,
				Name: definition.Name, Description: definition.Description, Options: options})
			continue
		}
		definitions = append(definitions, &discordgo.ApplicationCommand{Type: discordgo.ChatApplicationCommand,
			Name: definition.Name, Description: definition.Description, Options: options})
	}
	if len(economyOptions) > 0 {
		sort.Slice(economyOptions, func(i, j int) bool { return economyOptions[i].Name < economyOptions[j].Name })
		definitions = append(definitions, &discordgo.ApplicationCommand{Type: discordgo.ChatApplicationCommand,
			Name: "economy", Description: "Manage your Neko Coins and economy profile.", Options: economyOptions})
	}
	return definitions
}

func slashOptions(definitions []commands.OptionDefinition) []*discordgo.ApplicationCommandOption {
	options := make([]*discordgo.ApplicationCommandOption, 0, len(definitions))
	for _, option := range definitions {
		options = append(options, &discordgo.ApplicationCommandOption{Type: discordOptionType(option.Type), Name: option.Name,
			Description: option.Description, Required: option.Required, Autocomplete: option.Autocomplete,
			Choices: discordOptionChoices(option.Choices)})
	}
	return options
}

type slashChoiceSignature struct {
	Name  string
	Value string
}

type slashOptionSignature struct {
	Type         discordgo.ApplicationCommandOptionType
	Name         string
	Description  string
	Required     bool
	Autocomplete bool
	Choices      []slashChoiceSignature
	Options      []slashOptionSignature
}

type slashCommandSignature struct {
	Type        discordgo.ApplicationCommandType
	Name        string
	Description string
	Options     []slashOptionSignature
}

func slashCommandEquivalent(current, wanted *discordgo.ApplicationCommand) bool {
	if current == nil || wanted == nil {
		return false
	}
	return reflect.DeepEqual(slashCommandSignatureFor(current), slashCommandSignatureFor(wanted))
}

func slashCommandSignatureFor(command *discordgo.ApplicationCommand) slashCommandSignature {
	signature := slashCommandSignature{Type: command.Type, Name: command.Name, Description: command.Description}
	for _, option := range command.Options {
		if option != nil {
			signature.Options = append(signature.Options, slashOptionSignatureFor(option))
		}
	}
	return signature
}

func slashOptionSignatureFor(option *discordgo.ApplicationCommandOption) slashOptionSignature {
	signature := slashOptionSignature{Type: option.Type, Name: option.Name, Description: option.Description,
		Required: option.Required, Autocomplete: option.Autocomplete}
	for _, choice := range option.Choices {
		if choice == nil {
			continue
		}
		encoded, err := json.Marshal(choice.Value)
		if err != nil {
			encoded = []byte("<invalid>")
		}
		signature.Choices = append(signature.Choices, slashChoiceSignature{Name: choice.Name, Value: string(encoded)})
	}
	for _, child := range option.Options {
		if child != nil {
			signature.Options = append(signature.Options, slashOptionSignatureFor(child))
		}
	}
	return signature
}

func discordOptionChoices(choices []commands.OptionChoice) []*discordgo.ApplicationCommandOptionChoice {
	if len(choices) == 0 {
		return nil
	}
	result := make([]*discordgo.ApplicationCommandOptionChoice, 0, len(choices))
	for _, choice := range choices {
		result = append(result, &discordgo.ApplicationCommandOptionChoice{Name: choice.Name, Value: choice.Value})
	}
	return result
}

func discordOptionType(optionType commands.OptionType) discordgo.ApplicationCommandOptionType {
	switch optionType {
	case commands.OptionUser:
		return discordgo.ApplicationCommandOptionUser
	case commands.OptionChannel:
		return discordgo.ApplicationCommandOptionChannel
	default:
		return discordgo.ApplicationCommandOptionString
	}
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
		} else if definition.Type == commands.OptionChannel {
			expectedType = discordgo.ApplicationCommandOptionChannel
		}
		if option.Type != expectedType {
			return nil, errors.New("slash command option type does not match")
		}
		value, ok := option.Value.(string)
		if !ok || value == "" {
			return nil, errors.New("slash command option value is invalid")
		}
		if len(definition.Choices) > 0 {
			allowed := false
			for _, choice := range definition.Choices {
				if value == choice.Value {
					allowed = true
					break
				}
			}
			if !allowed {
				return nil, errors.New("slash command option value is not an allowed choice")
			}
		}
		arguments[index] = value
	}
	return arguments, nil
}

// RunFromEnvironment starts the runtime with signal-aware graceful shutdown.
func RunFromEnvironment(run func(context.Context) error) error {
	return RunFromEnvironmentWithReload(run, nil)
}

// RunFromEnvironmentWithReload starts the runtime with graceful shutdown and
// invokes reloadTLS after the platform's supported reload signal.
func RunFromEnvironmentWithReload(run func(context.Context) error, reloadTLS func() error) error {
	if run == nil {
		return errors.New("runtime callback is required")
	}
	return runWithTLSReload(run, reloadTLS)
}
