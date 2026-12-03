// Package modmail routes member DMs to one verified, private moderation channel.
package modmail

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/url"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/Reina-Kousaka1/Neko-Tori/internal/database"
	"github.com/Reina-Kousaka1/NekoDB/protocol/v1"
)

var (
	ErrInvalidRequest              = errors.New("invalid modmail request")
	ErrUnavailable                 = errors.New("modmail delivery is unavailable")
	ErrRateLimited                 = errors.New("modmail sender is rate limited")
	ErrTranscriptUnavailable error = transcriptUnavailableError{}
)

// MaintenanceError preserves a safe processing stage and upstream error code
// while keeping the user-facing and logged error text free of request data.
type MaintenanceError struct {
	Stage string
	Code  string
	Cause error
}

func (e *MaintenanceError) Error() string        { return "modmail maintenance did not complete" }
func (e *MaintenanceError) Unwrap() error        { return e.Cause }
func (e *MaintenanceError) Is(target error) bool { return target == ErrUnavailable }

func maintenanceFailure(stage string, cause error) error {
	code := "DELIVERY_FAILED"
	var remote interface{ ErrorCode() string }
	if errors.As(cause, &remote) && remote.ErrorCode() != "" {
		code = remote.ErrorCode()
	} else if errors.Is(cause, context.DeadlineExceeded) {
		code = "TIMEOUT"
	} else if errors.Is(cause, database.ErrInvalidResponse) {
		code = "INVALID_RESPONSE"
	} else if errors.Is(cause, ErrInvalidRequest) {
		code = "INVALID_REQUEST"
	}
	return &MaintenanceError{Stage: stage, Code: code, Cause: cause}
}

type transcriptUnavailableError struct{}

func (transcriptUnavailableError) Error() string {
	return "modmail message was delivered but transcript storage is unavailable"
}
func (transcriptUnavailableError) IsTranscriptUnavailable() bool { return true }

const (
	configKey               = "modmail/config/v1"
	deliveryKeyPrefix       = "modmail/delivery/v1/"
	memberKeyPrefix         = "modmail/member/v1/"
	replyKeyPrefix          = "modmail/reply/v1/"
	confirmationDelivered   = "Your message has been delivered to the moderation team. They'll review it as soon as possible~ 💜"
	confirmationUnavailable = "Modmail delivery is temporarily unavailable. Your message was not forwarded; please try again later~"
	confirmationDuplicate   = "Your message has already been delivered to the moderation team~ 💜"
	confirmationUncertain   = "Your message's delivery status is uncertain. The moderation team may have received it; please don't resend it yet~"
	confirmationQueued      = "Your message is securely queued for the moderation team, but delivery is still pending. I'll keep trying safely~ 💜"
	confirmationRecordIssue = "Your message reached the moderation team, but I couldn't confirm its saved delivery record. Please don't resend it~ 💜"
	confirmationArchive     = "Your message was delivered to the moderation team, but its encrypted transcript could not be confirmed. Please don't resend it~ 💜"
	confirmationRateLimit   = "A message was just sent. Please wait before sending another~"
	maxContentBytes         = 8000
	maxContentRunes         = 2000
	maxAttachments          = 10
	maxAttachmentTextBytes  = 2500
	maxTrackedSenders       = 10000
	defaultSenderCooldown   = 15 * time.Second
)

type Store interface {
	Get(context.Context, string) ([]byte, bool, error)
	Put(context.Context, string, []byte, string) (database.WriteResult, error)
}

type sessionStore interface {
	ModmailSession(context.Context, string, string, string, string, string) (v1.ModmailSession, bool, error)
}

type transcriptStore interface {
	AppendModmailTranscript(context.Context, string, string, uint64, string, string, string, string) (bool, error)
}

type transcriptReader interface {
	ReadModmailTranscript(context.Context, string, string, string, uint64, string, int) (v1.ModmailTranscriptPage, error)
}

type transcriptPruner interface {
	PruneModmailTranscript(context.Context, string, string, string, int) (v1.ModmailTranscriptPage, int, error)
}

type durableDeliveryStore interface {
	EnqueueModmailDelivery(context.Context, v1.ModmailDeliveryMessage) (bool, error)
	GetModmailDelivery(context.Context, string, string, string) (v1.ModmailDeliveryItem, bool, error)
	ClaimModmailDelivery(context.Context, string, string, string) (v1.ModmailDeliveryItem, bool, error)
	ResolveModmailDelivery(context.Context, string, string, string, string, string, string, string) error
	RecoverModmailDeliveries(context.Context, string, string, string, int) (int, error)
	PruneModmailDeliveries(context.Context, string, string, string, int) (int, error)
}

// Transport is the only Discord-facing boundary. Implementations must verify
// that the destination remains private and usable before forwarding.
type Transport interface {
	ValidateDestination(context.Context, string, string) error
	IsGuildMember(context.Context, string, string) bool
	Forward(context.Context, string, ForwardedMessage) (string, error)
	Confirm(context.Context, string, string) error
	Reply(context.Context, string, string) (string, error)
}

type Attachment struct {
	Name string
	URL  string
}

type IncomingMessage struct {
	ID          string
	UserID      string
	Username    string
	Content     string
	Timestamp   time.Time
	Attachments []Attachment
}

type ForwardedMessage struct {
	MessageID   string
	UserID      string
	Username    string
	Content     string
	Timestamp   time.Time
	Attachments []Attachment
}

type Config struct {
	GuildID   string `json:"guild_id"`
	ChannelID string `json:"channel_id"`
}

type deliveryRecord struct {
	State             string    `json:"state"`
	ClaimID           string    `json:"claim_id,omitempty"`
	SourceMessageID   string    `json:"source_message_id"`
	UserID            string    `json:"user_id"`
	GuildID           string    `json:"guild_id"`
	ChannelID         string    `json:"channel_id"`
	ChannelMessageID  string    `json:"channel_message_id"`
	ContentDigest     string    `json:"content_digest,omitempty"`
	SessionGeneration uint64    `json:"session_generation,omitempty"`
	DeliveredAt       time.Time `json:"delivered_at"`
}

type replyRecord struct {
	State             string    `json:"state"`
	ClaimID           string    `json:"claim_id,omitempty"`
	RequestID         string    `json:"request_id"`
	GuildID           string    `json:"guild_id"`
	ActorID           string    `json:"actor_id"`
	UserID            string    `json:"user_id"`
	Digest            string    `json:"content_digest"`
	DiscordID         string    `json:"discord_message_id,omitempty"`
	SessionGeneration uint64    `json:"session_generation,omitempty"`
	CreatedAt         time.Time `json:"created_at,omitempty"`
}

type memberRecord struct {
	GuildID          string    `json:"guild_id"`
	UserID           string    `json:"user_id"`
	SourceMessageID  string    `json:"source_message_id"`
	ChannelMessageID string    `json:"channel_message_id"`
	DeliveredAt      time.Time `json:"delivered_at"`
}

type messageLock struct {
	mu   sync.Mutex
	refs int
}

type Service struct {
	store              Store
	sessions           sessionStore
	transport          Transport
	durableDeliveries  durableDeliveryStore
	transcripts        transcriptStore
	transcriptsEnabled bool
	durableEnabled     bool
	cooldown           time.Duration
	now                func() time.Time
	mu                 sync.Mutex
	configMu           sync.Mutex
	messageLocks       map[string]*messageLock
	senderLastSent     map[string]time.Time
	durableMu          sync.Mutex
}

func New(store Store, transport Transport) (*Service, error) {
	if store == nil || transport == nil {
		return nil, ErrInvalidRequest
	}
	service := &Service{store: store, transport: transport, cooldown: defaultSenderCooldown,
		now: time.Now, messageLocks: make(map[string]*messageLock), senderLastSent: make(map[string]time.Time)}
	service.sessions, _ = store.(sessionStore)
	service.transcripts, _ = store.(transcriptStore)
	return service, nil
}

// EnableTranscripts opts in to encrypted NekoDB transcript storage. The NekoDB
// command definition must also be provisioned with a retention period.
func (s *Service) EnableTranscripts(enabled bool) error {
	if s == nil {
		return ErrInvalidRequest
	}
	if enabled {
		_, canPrune := s.store.(transcriptPruner)
		_, canRead := s.store.(transcriptReader)
		if s.sessions == nil || s.transcripts == nil || !canRead || !canPrune {
			return ErrUnavailable
		}
	}
	s.transcriptsEnabled = enabled
	return nil
}

// EnableDurableOutbox opts in to encrypted NekoDB storage of queued Modmail
// bodies. It is disabled by default because the queue temporarily retains
// private messages; NekoDB expires records using the owning command definition's
// bounded retention policy.
func (s *Service) EnableDurableOutbox(enabled bool) error {
	if s == nil {
		return ErrInvalidRequest
	}
	if enabled {
		outbox, ok := s.store.(durableDeliveryStore)
		if !ok {
			return ErrUnavailable
		}
		s.durableDeliveries = outbox
	} else {
		s.durableDeliveries = nil
	}
	s.durableEnabled = enabled
	return nil
}

func (s *Service) DurableOutboxEnabled() bool {
	return s != nil && s.durableEnabled && s.durableDeliveries != nil
}

// PruneExpiredTranscripts removes up to maxPages of expired rows for the
// configured guild. It is intended for a low-frequency background worker.
func (s *Service) PruneExpiredTranscripts(ctx context.Context, actorID string, maxPages int) (int, error) {
	if s == nil || ctx == nil || !s.transcriptsEnabled || !decimalID(actorID) || maxPages < 1 || maxPages > 8 {
		return 0, ErrInvalidRequest
	}
	pruner, ok := s.store.(transcriptPruner)
	if !ok {
		return 0, ErrUnavailable
	}
	cfg, found, err := s.loadConfig(ctx)
	if err != nil {
		return 0, maintenanceFailure("load_config", err)
	}
	if !found {
		return 0, nil
	}
	cursor, removed := "", 0
	for pageIndex := 0; pageIndex < maxPages; pageIndex++ {
		page, count, err := pruner.PruneModmailTranscript(ctx, cfg.GuildID, actorID, cursor, 32)
		if err != nil {
			return removed, maintenanceFailure("prune_transcripts", err)
		}
		removed += count
		if !page.More {
			return removed, nil
		}
		if page.Cursor == "" || page.Cursor == cursor {
			return removed, ErrUnavailable
		}
		cursor = page.Cursor
	}
	return removed, nil
}

// PruneExpiredDeliveries removes expired durable queue payloads in bounded
// pages. NekoDB retains its own idempotency evidence under the store's
// checkpoint and receipt-retention rules.
func (s *Service) PruneExpiredDeliveries(ctx context.Context, actorID string, maxPages int) (int, error) {
	if s == nil || ctx == nil || !s.DurableOutboxEnabled() || !decimalID(actorID) || maxPages < 1 || maxPages > 8 {
		return 0, ErrInvalidRequest
	}
	cfg, found, err := s.loadConfig(ctx)
	if err != nil {
		return 0, maintenanceFailure("load_config", err)
	}
	if !found {
		return 0, nil
	}
	removed := 0
	for page := 0; page < maxPages; page++ {
		requestID, idErr := newClaimID()
		if idErr != nil {
			return removed, maintenanceFailure("create_prune_request", idErr)
		}
		count, pruneErr := s.durableDeliveries.PruneModmailDeliveries(ctx, cfg.GuildID, actorID, requestID, 32)
		if pruneErr != nil {
			return removed, maintenanceFailure("prune_deliveries", pruneErr)
		}
		removed += count
		if count < 32 {
			return removed, nil
		}
	}
	return removed, nil
}

// ProcessPendingDeliveries recovers expired claims conservatively and forwards
// a bounded number of durable messages. An ambiguous Discord result becomes
// unknown and is never retried automatically.
func (s *Service) ProcessPendingDeliveries(ctx context.Context, actorID string, limit int) (int, error) {
	if s == nil || ctx == nil || !s.DurableOutboxEnabled() || !decimalID(actorID) || limit < 1 || limit > 8 {
		return 0, ErrInvalidRequest
	}
	s.durableMu.Lock()
	defer s.durableMu.Unlock()
	cfg, configured, err := s.loadConfig(ctx)
	if err != nil {
		return 0, maintenanceFailure("load_config", err)
	}
	if !configured {
		return 0, nil
	}
	guildID := cfg.GuildID
	recoveryID, err := newClaimID()
	if err != nil {
		return 0, maintenanceFailure("create_recovery_request", err)
	}
	if _, err := s.durableDeliveries.RecoverModmailDeliveries(ctx, guildID, actorID, recoveryID, 32); err != nil {
		return 0, maintenanceFailure("recover_deliveries", err)
	}
	processed := 0
	for processed < limit {
		claimID, claimErr := newClaimID()
		if claimErr != nil {
			return processed, ErrUnavailable
		}
		item, found, claimErr := s.durableDeliveries.ClaimModmailDelivery(ctx, guildID, actorID, claimID)
		if claimErr != nil {
			return processed, ErrUnavailable
		}
		if !found {
			return processed, nil
		}
		processed++
		message := item.Message
		if message.GuildID != guildID || !decimalID(message.MessageID) || !decimalID(message.MemberID) {
			_ = s.durableDeliveries.ResolveModmailDelivery(ctx, guildID, actorID, message.MessageID, claimID, "unknown", "", "")
			return processed, ErrUnavailable
		}
		if !s.transport.IsGuildMember(ctx, guildID, message.MemberID) || s.transport.ValidateDestination(ctx, cfg.GuildID, cfg.ChannelID) != nil {
			_ = s.durableDeliveries.ResolveModmailDelivery(ctx, guildID, actorID, message.MessageID, claimID, "release", "", "")
			return processed, ErrUnavailable
		}
		incoming := IncomingMessage{ID: message.MessageID, UserID: message.MemberID, Username: message.Username,
			Content: message.Content, Timestamp: message.Timestamp, Attachments: make([]Attachment, len(message.Attachments))}
		for index, attachment := range message.Attachments {
			incoming.Attachments[index] = Attachment{Name: attachment.Name, URL: attachment.URL}
		}
		forwarded, prepareErr := prepareForward(incoming)
		if prepareErr != nil {
			_ = s.durableDeliveries.ResolveModmailDelivery(ctx, guildID, actorID, message.MessageID, claimID, "release", "", "")
			return processed, ErrUnavailable
		}
		channelMessageID, forwardErr := s.transport.Forward(ctx, cfg.ChannelID, forwarded)
		if forwardErr != nil || !decimalID(channelMessageID) {
			_ = s.durableDeliveries.ResolveModmailDelivery(ctx, guildID, actorID, message.MessageID, claimID, "unknown", "", "")
			_ = s.transport.Confirm(ctx, message.MemberID, confirmationUncertain)
			return processed, ErrUnavailable
		}
		session, sessionErr := s.recordSessionReceive(ctx, guildID, message.MemberID, message.MessageID)
		if sessionErr != nil {
			_ = s.durableDeliveries.ResolveModmailDelivery(ctx, guildID, actorID, message.MessageID, claimID, "unknown", "", "")
			_ = s.transport.Confirm(ctx, message.MemberID, confirmationRecordIssue)
			return processed, ErrUnavailable
		}
		if s.transcriptsEnabled {
			if err := s.appendTranscript(ctx, guildID, message.MemberID, session.Generation, message.MessageID,
				message.MemberID, "member", transcriptContent(message.Content, len(message.Attachments))); err != nil {
				_ = s.durableDeliveries.ResolveModmailDelivery(ctx, guildID, actorID, message.MessageID, claimID, "unknown", "", "")
				_ = s.transport.Confirm(ctx, message.MemberID, confirmationArchive)
				return processed, ErrTranscriptUnavailable
			}
		}
		persistErr := s.persistDeliveredOutboxMessage(ctx, cfg, item, channelMessageID, session.Generation, contentDigest(message.Content))
		if err := s.durableDeliveries.ResolveModmailDelivery(ctx, guildID, actorID, message.MessageID, claimID,
			"delivered", cfg.ChannelID, channelMessageID); err != nil {
			_ = s.transport.Confirm(ctx, message.MemberID, confirmationUncertain)
			return processed, ErrUnavailable
		}
		if persistErr != nil {
			_ = s.transport.Confirm(ctx, message.MemberID, confirmationRecordIssue)
			return processed, ErrUnavailable
		}
		_ = s.transport.Confirm(ctx, message.MemberID, confirmationDelivered)
	}
	return processed, nil
}

// SetChannel verifies the destination before persisting it. Only an
// administrator-authorized command should call this method.
func (s *Service) SetChannel(ctx context.Context, guildID, channelID, requestID string) error {
	if s == nil || ctx == nil || !decimalID(guildID) || !decimalID(channelID) || !decimalID(requestID) {
		return ErrInvalidRequest
	}
	s.configMu.Lock()
	defer s.configMu.Unlock()
	current, configured, err := s.loadConfig(ctx)
	if err != nil || (configured && current.GuildID != guildID) {
		return ErrUnavailable
	}
	if err := s.transport.ValidateDestination(ctx, guildID, channelID); err != nil {
		return ErrUnavailable
	}
	data, err := json.Marshal(Config{GuildID: guildID, ChannelID: channelID})
	if err != nil {
		return ErrUnavailable
	}
	if _, err := s.store.Put(ctx, configKey, data, "modmail-config-"+requestID); err != nil {
		return ErrUnavailable
	}
	return nil
}

// Status reports only whether the listener has a configured usable target;
// it does not reveal the private channel ID or internal failure details.
func (s *Service) CommandStatus(ctx context.Context, guildID string) (bool, bool, error) {
	if s == nil || ctx == nil || !decimalID(guildID) {
		return false, false, ErrUnavailable
	}
	cfg, found, err := s.loadConfig(ctx)
	if err != nil {
		return false, false, ErrUnavailable
	}
	if !found {
		return false, false, nil
	}
	if cfg.GuildID != guildID {
		return false, false, nil
	}
	return true, s.transport.ValidateDestination(ctx, cfg.GuildID, cfg.ChannelID) == nil, nil
}

// Reply sends one staff response as a DM and stores delivery metadata only.
// A pending record is a conservative barrier: ambiguous outcomes are never
// resent automatically, preventing duplicate private replies.
func (s *Service) Reply(ctx context.Context, guildID, actorID, userID, content, requestID string) error {
	if s == nil || ctx == nil || !decimalID(guildID) || !decimalID(actorID) || !decimalID(userID) || !decimalID(requestID) ||
		!utf8.ValidString(content) || strings.TrimSpace(content) == "" || len(content) > 1800 || utf8.RuneCountInString(content) > 1500 {
		return ErrInvalidRequest
	}
	content = strings.ReplaceAll(content, "@", "@\u200b")
	content = transcriptContent(content, 0)
	digest := sha256.Sum256([]byte(content))
	contentDigest := hex.EncodeToString(digest[:])
	unlock, ok := s.lockMessage("reply-" + requestID)
	if !ok {
		return ErrUnavailable
	}
	defer unlock()
	key := replyKey(requestID)
	if prior, found, err := s.store.Get(ctx, key); err != nil {
		return ErrUnavailable
	} else if found {
		var record replyRecord
		if json.Unmarshal(prior, &record) != nil || record.RequestID != requestID || record.GuildID != guildID ||
			record.ActorID != actorID || record.UserID != userID || record.Digest != contentDigest {
			return ErrUnavailable
		}
		if record.State == "delivered" && decimalID(record.DiscordID) {
			if s.transcriptsEnabled {
				if err := s.appendTranscript(ctx, guildID, userID, record.SessionGeneration, record.DiscordID,
					actorID, "staff", content); err != nil {
					return ErrTranscriptUnavailable
				}
			}
			return nil
		}
		return ErrUnavailable
	}
	cfg, configured, err := s.loadConfig(ctx)
	if err != nil || !configured || cfg.GuildID != guildID || s.transport.ValidateDestination(ctx, cfg.GuildID, cfg.ChannelID) != nil ||
		!s.transport.IsGuildMember(ctx, guildID, userID) {
		return ErrUnavailable
	}
	memberData, memberFound, err := s.store.Get(ctx, memberKey(guildID, userID))
	var member memberRecord
	if err != nil || !memberFound || json.Unmarshal(memberData, &member) != nil || member.GuildID != guildID || member.UserID != userID ||
		!decimalID(member.SourceMessageID) || !decimalID(member.ChannelMessageID) {
		return ErrUnavailable
	}
	sessionGeneration := uint64(0)
	if s.sessions != nil {
		session, _, sessionErr := s.sessions.ModmailSession(ctx, guildID, actorID, userID, "get", "")
		if sessionErr != nil || session.State != "open" || (session.AssignedTo != "" && session.AssignedTo != actorID) {
			return ErrUnavailable
		}
		sessionGeneration = session.Generation
	}
	if s.transcriptsEnabled && sessionGeneration == 0 {
		return ErrUnavailable
	}
	claimID, err := newClaimID()
	if err != nil {
		return ErrUnavailable
	}
	pending, err := json.Marshal(replyRecord{State: "pending", ClaimID: claimID, RequestID: requestID, GuildID: guildID,
		ActorID: actorID, UserID: userID, Digest: contentDigest, SessionGeneration: sessionGeneration})
	if err != nil {
		return ErrUnavailable
	}
	if _, err := s.store.Put(ctx, key, pending, "modmail-reply-pending-"+requestID); err != nil {
		return ErrUnavailable
	}
	messageID, err := s.transport.Reply(ctx, userID, content)
	if err != nil || !decimalID(messageID) {
		return ErrUnavailable
	}
	delivered, err := json.Marshal(replyRecord{State: "delivered", RequestID: requestID, GuildID: guildID, ActorID: actorID, UserID: userID,
		Digest: contentDigest, DiscordID: messageID, SessionGeneration: sessionGeneration, CreatedAt: s.now().UTC()})
	if err != nil {
		return ErrUnavailable
	}
	if _, err := s.store.Put(ctx, key, delivered, "modmail-reply-delivered-"+requestID); err != nil {
		return ErrUnavailable
	}
	if s.transcriptsEnabled {
		if err := s.appendTranscript(ctx, guildID, userID, sessionGeneration, messageID, actorID, "staff", content); err != nil {
			return ErrTranscriptUnavailable
		}
	}
	return nil
}

func (s *Service) rememberMember(ctx context.Context, delivery deliveryRecord) error {
	if !decimalID(delivery.GuildID) || !decimalID(delivery.UserID) || !decimalID(delivery.SourceMessageID) ||
		!decimalID(delivery.ChannelMessageID) || delivery.State != "delivered" {
		return ErrUnavailable
	}
	data, err := json.Marshal(memberRecord{GuildID: delivery.GuildID, UserID: delivery.UserID,
		SourceMessageID: delivery.SourceMessageID, ChannelMessageID: delivery.ChannelMessageID, DeliveredAt: delivery.DeliveredAt})
	if err != nil {
		return ErrUnavailable
	}
	if _, err := s.store.Put(ctx, memberKey(delivery.GuildID, delivery.UserID), data,
		"modmail-member-"+delivery.GuildID+"-"+delivery.UserID+"-"+delivery.SourceMessageID); err != nil {
		return ErrUnavailable
	}
	return nil
}

// NotifyQueueFull makes overload visible to the sender without doing Discord
// I/O in the Gateway callback.
func (s *Service) NotifyQueueFull(ctx context.Context, userID string) error {
	if s == nil || ctx == nil || !decimalID(userID) {
		return ErrInvalidRequest
	}
	if err := s.transport.Confirm(ctx, userID, confirmationUnavailable); err != nil {
		return ErrUnavailable
	}
	return nil
}

// HandleDM forwards a member's direct message to the configured moderation
// channel. Message content is retained only when the encrypted transcript
// archive is explicitly enabled; otherwise only delivery metadata and
// Discord message references are persisted.
func (s *Service) HandleDM(ctx context.Context, message IncomingMessage) error {
	if s == nil || ctx == nil || !decimalID(message.ID) || !decimalID(message.UserID) ||
		strings.TrimSpace(message.Username) == "" || len(message.Username) > 128 || !utf8.ValidString(message.Username) ||
		!utf8.ValidString(message.Content) ||
		len(message.Content) > maxContentBytes || utf8.RuneCountInString(message.Content) > maxContentRunes ||
		len(message.Attachments) > maxAttachments {
		return ErrInvalidRequest
	}
	unlock, ok := s.lockMessage(message.ID)
	if !ok {
		return ErrUnavailable
	}
	defer unlock()

	key := deliveryKey(message.ID)
	if prior, found, err := s.store.Get(ctx, key); err != nil {
		return s.confirmFailure(ctx, message.UserID)
	} else if found {
		var record deliveryRecord
		if json.Unmarshal(prior, &record) != nil || record.SourceMessageID != message.ID || record.UserID != message.UserID ||
			(record.ContentDigest != "" && record.ContentDigest != contentDigest(message.Content)) ||
			(s.transcriptsEnabled && record.ContentDigest == "") {
			return s.confirmFailure(ctx, message.UserID)
		}
		if record.State == "delivered" && decimalID(record.ChannelMessageID) {
			if err := s.rememberMember(ctx, record); err != nil {
				return s.confirmFailure(ctx, message.UserID)
			}
			if record.SessionGeneration == 0 {
				if s.transcriptsEnabled {
					_ = s.transport.Confirm(ctx, message.UserID, confirmationArchive)
					return ErrTranscriptUnavailable
				}
				if _, err := s.recordSessionReceive(ctx, record.GuildID, message.UserID, message.ID); err != nil {
					return s.confirmFailure(ctx, message.UserID)
				}
			}
			if s.transcriptsEnabled {
				if err := s.appendTranscript(ctx, record.GuildID, message.UserID, record.SessionGeneration,
					message.ID, message.UserID, "member", transcriptContent(message.Content, len(message.Attachments))); err != nil {
					_ = s.transport.Confirm(ctx, message.UserID, confirmationArchive)
					return ErrTranscriptUnavailable
				}
			}
			_ = s.transport.Confirm(ctx, message.UserID, confirmationDuplicate)
			return nil
		}
		_ = s.transport.Confirm(ctx, message.UserID, confirmationUncertain)
		return ErrUnavailable
	}
	cfg, configured, err := s.loadConfig(ctx)
	if err != nil || !configured {
		return s.confirmFailure(ctx, message.UserID)
	}
	if !s.transport.IsGuildMember(ctx, cfg.GuildID, message.UserID) {
		_ = s.transport.Confirm(ctx, message.UserID, "Modmail is available to members of the configured server only.")
		return ErrUnavailable
	}
	if err := s.allowSender(message.UserID); err != nil {
		_ = s.transport.Confirm(ctx, message.UserID, confirmationRateLimit)
		return err
	}
	if err := s.transport.ValidateDestination(ctx, cfg.GuildID, cfg.ChannelID); err != nil {
		return s.confirmFailure(ctx, message.UserID)
	}
	forwarded, err := prepareForward(message)
	if err != nil {
		_ = s.transport.Confirm(ctx, message.UserID, confirmationUnavailable)
		return err
	}
	if s.DurableOutboxEnabled() {
		return s.enqueueDurableDelivery(ctx, cfg, message, forwarded)
	}
	// Persist an in-flight marker before the external Discord side effect. If
	// Discord accepts the message but the response or final receipt is lost,
	// redelivery is held as ambiguous instead of posting a duplicate.
	claimID, err := newClaimID()
	if err != nil {
		return s.confirmFailure(ctx, message.UserID)
	}
	pending := deliveryRecord{State: "pending", ClaimID: claimID, SourceMessageID: message.ID, UserID: message.UserID,
		GuildID: cfg.GuildID, ChannelID: cfg.ChannelID, ContentDigest: contentDigest(message.Content)}
	pendingData, err := json.Marshal(pending)
	if err != nil {
		return s.confirmFailure(ctx, message.UserID)
	}
	if _, err := s.store.Put(ctx, key, pendingData, "modmail-pending-"+message.ID); err != nil {
		return s.confirmFailure(ctx, message.UserID)
	}
	channelMessageID, err := s.transport.Forward(ctx, cfg.ChannelID, forwarded)
	if err != nil || !decimalID(channelMessageID) {
		_ = s.transport.Confirm(ctx, message.UserID, confirmationUncertain)
		return ErrUnavailable
	}
	record := deliveryRecord{State: "delivered", SourceMessageID: message.ID, UserID: message.UserID, GuildID: cfg.GuildID,
		ChannelID: cfg.ChannelID, ChannelMessageID: channelMessageID, ContentDigest: contentDigest(message.Content),
		DeliveredAt: s.now().UTC()}
	data, err := json.Marshal(record)
	if err != nil {
		_ = s.transport.Confirm(ctx, message.UserID, confirmationUncertain)
		return ErrUnavailable
	}
	if _, err := s.store.Put(ctx, key, data, "modmail-delivery-"+message.ID); err != nil {
		_ = s.transport.Confirm(ctx, message.UserID, confirmationUncertain)
		return ErrUnavailable
	}
	if err := s.rememberMember(ctx, record); err != nil {
		_ = s.transport.Confirm(ctx, message.UserID, confirmationUncertain)
		return ErrUnavailable
	}
	session, err := s.recordSessionReceive(ctx, record.GuildID, message.UserID, message.ID)
	if err != nil {
		_ = s.transport.Confirm(ctx, message.UserID, confirmationUncertain)
		return ErrUnavailable
	}
	if session.Generation > 0 {
		record.SessionGeneration = session.Generation
		updated, marshalErr := json.Marshal(record)
		if marshalErr != nil {
			_ = s.transport.Confirm(ctx, message.UserID, confirmationUncertain)
			return ErrUnavailable
		}
		if _, putErr := s.store.Put(ctx, key, updated, "modmail-generation-"+message.ID); putErr != nil {
			_ = s.transport.Confirm(ctx, message.UserID, confirmationUncertain)
			return ErrUnavailable
		}
	}
	if s.transcriptsEnabled {
		if err := s.appendTranscript(ctx, record.GuildID, message.UserID, record.SessionGeneration,
			message.ID, message.UserID, "member", transcriptContent(message.Content, len(message.Attachments))); err != nil {
			_ = s.transport.Confirm(ctx, message.UserID, confirmationArchive)
			return ErrTranscriptUnavailable
		}
	}
	_ = s.transport.Confirm(ctx, message.UserID, confirmationDelivered)
	return nil
}

func (s *Service) enqueueDurableDelivery(ctx context.Context, cfg Config, message IncomingMessage, forwarded ForwardedMessage) error {
	attachments := make([]v1.ModmailDeliveryAttachment, len(forwarded.Attachments))
	for index, attachment := range forwarded.Attachments {
		attachments[index] = v1.ModmailDeliveryAttachment{Name: attachment.Name, URL: attachment.URL}
	}
	queued := v1.ModmailDeliveryMessage{GuildID: cfg.GuildID, MessageID: message.ID, MemberID: message.UserID,
		Username: forwarded.Username, Content: message.Content, Timestamp: forwarded.Timestamp.UTC(), Attachments: attachments}
	if _, err := s.durableDeliveries.EnqueueModmailDelivery(ctx, queued); err != nil {
		return s.confirmFailure(ctx, message.UserID)
	}
	item, found, err := s.durableDeliveries.GetModmailDelivery(ctx, cfg.GuildID, message.UserID, message.ID)
	if err != nil || !found {
		return s.confirmFailure(ctx, message.UserID)
	}
	if item.State == "delivered" {
		session, sessionErr := s.recordSessionReceive(ctx, cfg.GuildID, message.UserID, message.ID)
		if sessionErr != nil {
			_ = s.transport.Confirm(ctx, message.UserID, confirmationRecordIssue)
			return ErrUnavailable
		}
		if s.transcriptsEnabled {
			if err := s.appendTranscript(ctx, cfg.GuildID, message.UserID, session.Generation, message.ID, message.UserID,
				"member", transcriptContent(message.Content, len(message.Attachments))); err != nil {
				_ = s.transport.Confirm(ctx, message.UserID, confirmationArchive)
				return ErrTranscriptUnavailable
			}
		}
		if persistErr := s.persistDeliveredOutboxMessage(ctx, cfg, item, item.ChannelMessageID, session.Generation, contentDigest(message.Content)); persistErr != nil {
			_ = s.transport.Confirm(ctx, message.UserID, confirmationRecordIssue)
			return ErrUnavailable
		}
		_ = s.transport.Confirm(ctx, message.UserID, confirmationDuplicate)
		return nil
	}
	if item.State != "pending" {
		_ = s.transport.Confirm(ctx, message.UserID, confirmationUncertain)
		return ErrUnavailable
	}
	_ = s.transport.Confirm(ctx, message.UserID, confirmationQueued)
	return nil
}

func (s *Service) persistDeliveredOutboxMessage(ctx context.Context, cfg Config, item v1.ModmailDeliveryItem, channelMessageID string,
	sessionGeneration uint64, messageDigest string) error {
	message := item.Message
	if !decimalID(cfg.GuildID) || cfg.GuildID != message.GuildID || !decimalID(message.MessageID) ||
		!decimalID(message.MemberID) || !decimalID(cfg.ChannelID) || !decimalID(channelMessageID) {
		return ErrUnavailable
	}
	if messageDigest == "" || len(messageDigest) != 64 {
		return ErrUnavailable
	}
	key := deliveryKey(message.MessageID)
	record := deliveryRecord{}
	prior, found, err := s.store.Get(ctx, key)
	if err != nil {
		return ErrUnavailable
	}
	if found {
		if json.Unmarshal(prior, &record) != nil || record.State != "delivered" || record.SourceMessageID != message.MessageID ||
			record.UserID != message.MemberID || record.GuildID != cfg.GuildID || record.ChannelID != cfg.ChannelID ||
			record.ChannelMessageID != channelMessageID || record.ContentDigest != messageDigest || record.DeliveredAt.IsZero() {
			return ErrUnavailable
		}
	} else {
		record = deliveryRecord{State: "delivered", SourceMessageID: message.MessageID, UserID: message.MemberID,
			GuildID: cfg.GuildID, ChannelID: cfg.ChannelID, ChannelMessageID: channelMessageID,
			ContentDigest: messageDigest, SessionGeneration: sessionGeneration, DeliveredAt: s.now().UTC()}
	}
	data, err := json.Marshal(record)
	if err != nil {
		return ErrUnavailable
	}
	if _, err := s.store.Put(ctx, key, data, "modmail-delivery-"+message.MessageID); err != nil {
		return ErrUnavailable
	}
	if err := s.rememberMember(ctx, record); err != nil {
		return ErrUnavailable
	}
	return nil
}

func (s *Service) recordSessionReceive(ctx context.Context, guildID, memberID, messageID string) (v1.ModmailSession, error) {
	if s.sessions == nil {
		return v1.ModmailSession{}, nil
	}
	session, _, err := s.sessions.ModmailSession(ctx, guildID, memberID, memberID, "receive", messageID)
	if err != nil || session.GuildID != guildID || session.MemberID != memberID || session.State != "open" {
		return v1.ModmailSession{}, ErrUnavailable
	}
	return session, nil
}

func (s *Service) appendTranscript(ctx context.Context, guildID, memberID string, generation uint64,
	messageID, actorID, direction, content string) error {
	if !s.transcriptsEnabled || s.transcripts == nil || generation == 0 {
		return ErrTranscriptUnavailable
	}
	if _, err := s.transcripts.AppendModmailTranscript(ctx, guildID, memberID, generation,
		messageID, actorID, direction, content); err != nil {
		return ErrTranscriptUnavailable
	}
	return nil
}

func transcriptContent(content string, attachmentCount int) string {
	content = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) && r != '\n' && r != '\r' && r != '\t' {
			return ' '
		}
		return r
	}, content)
	if strings.TrimSpace(content) == "" && attachmentCount > 0 {
		return "[Attachment-only message; attachments are not retained in the transcript.]"
	}
	return content
}

func contentDigest(content string) string {
	digest := sha256.Sum256([]byte(content))
	return hex.EncodeToString(digest[:])
}

// Session reads the persistent lifecycle state for one member in one guild.
func (s *Service) Session(ctx context.Context, guildID, actorID, memberID string) (v1.ModmailSession, error) {
	if s == nil || s.sessions == nil || ctx == nil || !decimalID(guildID) || !decimalID(actorID) || !decimalID(memberID) {
		return v1.ModmailSession{}, ErrUnavailable
	}
	session, _, err := s.sessions.ModmailSession(ctx, guildID, actorID, memberID, "get", "")
	if err != nil {
		return v1.ModmailSession{}, ErrUnavailable
	}
	return session, nil
}

// ReadTranscript returns one bounded page for the member's current Modmail
// session. The command layer must require an administrator and a private reply.
func (s *Service) ReadTranscript(ctx context.Context, guildID, staffID, memberID, cursor string, limit int) (v1.ModmailTranscriptPage, uint64, error) {
	if s == nil || !s.transcriptsEnabled || s.sessions == nil || ctx == nil ||
		!decimalID(guildID) || !decimalID(staffID) || !decimalID(memberID) || staffID == memberID ||
		len(cursor) > 256 || limit < 1 || limit > 8 {
		return v1.ModmailTranscriptPage{}, 0, ErrUnavailable
	}
	reader, ok := s.store.(transcriptReader)
	if !ok {
		return v1.ModmailTranscriptPage{}, 0, ErrTranscriptUnavailable
	}
	session, _, err := s.sessions.ModmailSession(ctx, guildID, staffID, memberID, "get", "")
	if err != nil || session.GuildID != guildID || session.MemberID != memberID || session.Generation == 0 ||
		(session.State != "open" && session.State != "closed") {
		return v1.ModmailTranscriptPage{}, 0, ErrUnavailable
	}
	page, err := reader.ReadModmailTranscript(ctx, guildID, staffID, memberID, session.Generation, cursor, limit)
	if err != nil || len(page.Entries) > limit || len(page.Cursor) > 256 || (page.More && page.Cursor == "") {
		return v1.ModmailTranscriptPage{}, 0, ErrTranscriptUnavailable
	}
	for _, entry := range page.Entries {
		if entry.GuildID != guildID || entry.MemberID != memberID || entry.Generation != session.Generation ||
			!decimalID(entry.MessageID) || !decimalID(entry.ActorID) ||
			(entry.Direction != "member" && entry.Direction != "staff") || !utf8.ValidString(entry.Content) ||
			len(entry.Content) > 12<<10 || entry.CreatedAt.IsZero() || !entry.ExpiresAt.After(entry.CreatedAt) {
			return v1.ModmailTranscriptPage{}, 0, ErrTranscriptUnavailable
		}
	}
	return page, session.Generation, nil
}

// TransitionSession applies one durable, idempotent staff lifecycle action.
func (s *Service) TransitionSession(ctx context.Context, guildID, actorID, memberID, action, requestID string) (v1.ModmailSession, error) {
	if s == nil || s.sessions == nil || ctx == nil || !decimalID(guildID) || !decimalID(actorID) || !decimalID(memberID) ||
		!decimalID(requestID) || (action != "assign" && action != "release" && action != "close" && action != "reopen") {
		return v1.ModmailSession{}, ErrInvalidRequest
	}
	session, _, err := s.sessions.ModmailSession(ctx, guildID, actorID, memberID, action, requestID)
	if err != nil {
		return v1.ModmailSession{}, ErrUnavailable
	}
	return session, nil
}

func newClaimID() (string, error) {
	var random [16]byte
	if _, err := rand.Read(random[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(random[:]), nil
}

func (s *Service) loadConfig(ctx context.Context) (Config, bool, error) {
	data, found, err := s.store.Get(ctx, configKey)
	if err != nil || !found {
		return Config{}, found, err
	}
	var cfg Config
	if json.Unmarshal(data, &cfg) != nil || !decimalID(cfg.GuildID) || !decimalID(cfg.ChannelID) {
		return Config{}, false, ErrUnavailable
	}
	return cfg, true, nil
}

func (s *Service) confirmFailure(ctx context.Context, userID string) error {
	_ = s.transport.Confirm(ctx, userID, confirmationUnavailable)
	return ErrUnavailable
}

func (s *Service) allowSender(userID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	if last, exists := s.senderLastSent[userID]; exists && now.Sub(last) < s.cooldown {
		return ErrRateLimited
	}
	if len(s.senderLastSent) >= maxTrackedSenders {
		for id, last := range s.senderLastSent {
			if now.Sub(last) >= s.cooldown {
				delete(s.senderLastSent, id)
			}
		}
		if len(s.senderLastSent) >= maxTrackedSenders {
			return ErrRateLimited
		}
	}
	s.senderLastSent[userID] = now
	return nil
}

func (s *Service) lockMessage(id string) (func(), bool) {
	s.mu.Lock()
	entry := s.messageLocks[id]
	if entry == nil {
		if len(s.messageLocks) >= maxTrackedSenders {
			s.mu.Unlock()
			return nil, false
		}
		entry = &messageLock{}
		s.messageLocks[id] = entry
	}
	entry.refs++
	s.mu.Unlock()
	entry.mu.Lock()
	return func() {
		entry.mu.Unlock()
		s.mu.Lock()
		entry.refs--
		if entry.refs == 0 && s.messageLocks[id] == entry {
			delete(s.messageLocks, id)
		}
		s.mu.Unlock()
	}, true
}

func prepareForward(message IncomingMessage) (ForwardedMessage, error) {
	attachments := append([]Attachment(nil), message.Attachments...)
	attachmentBytes := 0
	for _, attachment := range attachments {
		parsed, err := url.Parse(attachment.URL)
		if err != nil || parsed.Scheme != "https" || parsed.User != nil ||
			(parsed.Hostname() != "cdn.discordapp.com" && parsed.Hostname() != "media.discordapp.net") ||
			parsed.Port() != "" || !strings.HasPrefix(parsed.Path, "/attachments/") ||
			len(attachment.Name) > 255 || !utf8.ValidString(attachment.Name) || len(attachment.Name)+len(attachment.URL) > 1000 {
			return ForwardedMessage{}, ErrInvalidRequest
		}
		attachmentBytes += len(attachment.Name) + len(attachment.URL) + 8
	}
	if attachmentBytes > maxAttachmentTextBytes {
		return ForwardedMessage{}, ErrInvalidRequest
	}
	content := strings.ReplaceAll(message.Content, "@", "@\u200b")
	username := strings.ReplaceAll(strings.ReplaceAll(message.Username, "@", "@\u200b"), "`", "ˋ")
	username = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, username)
	if message.Timestamp.IsZero() {
		message.Timestamp = time.Now().UTC()
	}
	return ForwardedMessage{MessageID: message.ID, UserID: message.UserID, Username: username,
		Content: content, Timestamp: message.Timestamp.UTC(), Attachments: attachments}, nil
}

func deliveryKey(messageID string) string {
	digest := sha256.Sum256([]byte(messageID))
	return deliveryKeyPrefix + hex.EncodeToString(digest[:])
}

func replyKey(requestID string) string {
	digest := sha256.Sum256([]byte(requestID))
	return replyKeyPrefix + hex.EncodeToString(digest[:])
}

func memberKey(guildID, userID string) string {
	digest := sha256.Sum256([]byte(guildID + ":" + userID))
	return memberKeyPrefix + hex.EncodeToString(digest[:])
}

func decimalID(value string) bool {
	if value == "" || len(value) > 20 {
		return false
	}
	for _, digit := range value {
		if digit < '0' || digit > '9' {
			return false
		}
	}
	return true
}
