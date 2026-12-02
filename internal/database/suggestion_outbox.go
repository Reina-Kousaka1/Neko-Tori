package database

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Reina-Kousaka1/NekoDB/protocol/v1"
)

const suggestionDeliveryRetention = 7 * 24 * time.Hour

// SuggestionOutboxStore is the durable, guild-scoped NekoDB delivery contract.
// Its operations never retry a mutation after an unknown transport outcome.
type SuggestionOutboxStore interface {
	EnqueueSuggestion(context.Context, v1.SuggestionDeliveryMessage) (bool, error)
	GetSuggestion(context.Context, string, string, string) (v1.SuggestionDeliveryItem, bool, error)
	ClaimSuggestion(context.Context, string, string) (v1.SuggestionDeliveryItem, bool, error)
	ResolveSuggestion(context.Context, string, string, string, string, string) error
	MaintainSuggestions(context.Context, string, string, string, int) (int, error)
}

// EnqueueSuggestion persists a single suggestion before any Discord send.
func (db *Database) EnqueueSuggestion(ctx context.Context, message v1.SuggestionDeliveryMessage) (bool, error) {
	if db == nil || !validSuggestionMessage(message) {
		return false, ErrInvalidResponse
	}
	response, err := db.do(ctx, v1.Request{Operation: "command-execute", Command: "suggestion-outbox", Namespace: db.namespace,
		GuildID: message.GuildID, UserID: message.UserID, SuggestionAction: "enqueue", SuggestionDelivery: &message})
	if err != nil {
		return false, err
	}
	result := response.CommandResult
	if result == nil || result.Name != "suggestion-outbox" || result.Kind != "suggestion.delivery.v1" || result.SuggestionDelivery != nil || result.SuggestionAffected != 0 {
		return false, ErrInvalidResponse
	}
	return result.Duplicate, nil
}

// GetSuggestion reads one durable receipt by guild and Discord interaction ID.
func (db *Database) GetSuggestion(ctx context.Context, guildID, userID, interactionID string) (v1.SuggestionDeliveryItem, bool, error) {
	if db == nil || !validDiscordID(guildID) || !validDiscordID(userID) || !validDiscordID(interactionID) {
		return v1.SuggestionDeliveryItem{}, false, ErrInvalidResponse
	}
	response, err := db.do(ctx, v1.Request{Operation: "command-execute", Command: "suggestion-outbox", Namespace: db.namespace,
		GuildID: guildID, UserID: userID, SuggestionAction: "get", SuggestionMessageID: interactionID})
	if err != nil {
		return v1.SuggestionDeliveryItem{}, false, err
	}
	result := response.CommandResult
	if result == nil || result.Name != "suggestion-outbox" || result.Kind != "suggestion.delivery.v1" || result.SuggestionAffected != 0 {
		return v1.SuggestionDeliveryItem{}, false, ErrInvalidResponse
	}
	if result.SuggestionDelivery == nil {
		return v1.SuggestionDeliveryItem{}, false, nil
	}
	item := *result.SuggestionDelivery
	if !validSuggestionItem(item) || item.Message.GuildID != guildID || item.Message.UserID != userID || item.Message.RequestID != interactionID {
		return v1.SuggestionDeliveryItem{}, false, ErrInvalidResponse
	}
	return item, true, nil
}

// ClaimSuggestion leases the oldest pending suggestion in a guild for this bot process.
func (db *Database) ClaimSuggestion(ctx context.Context, guildID, workerID string) (v1.SuggestionDeliveryItem, bool, error) {
	if db == nil || !validDiscordID(guildID) || !validSuggestionClaimID(workerID) {
		return v1.SuggestionDeliveryItem{}, false, ErrInvalidResponse
	}
	response, err := db.do(ctx, v1.Request{Operation: "command-execute", Command: "suggestion-outbox", Namespace: db.namespace,
		GuildID: guildID, UserID: workerID, SuggestionAction: "claim", SuggestionClaimID: workerID})
	if err != nil {
		return v1.SuggestionDeliveryItem{}, false, err
	}
	result := response.CommandResult
	if result == nil || result.Name != "suggestion-outbox" || result.Kind != "suggestion.delivery.v1" || result.SuggestionAffected != 0 {
		return v1.SuggestionDeliveryItem{}, false, ErrInvalidResponse
	}
	if result.SuggestionDelivery == nil {
		return v1.SuggestionDeliveryItem{}, false, nil
	}
	item := *result.SuggestionDelivery
	if !validSuggestionItem(item) || item.State != "claimed" || item.ClaimID != workerID || item.Message.GuildID != guildID {
		return v1.SuggestionDeliveryItem{}, false, ErrInvalidResponse
	}
	return item, true, nil
}

// ResolveSuggestion stores a confirmed delivery, an ambiguous outcome, or a
// release that the caller can prove happened before any Discord send.
func (db *Database) ResolveSuggestion(ctx context.Context, guildID, interactionID, workerID, action, discordMessageID string) error {
	if db == nil || !validDiscordID(guildID) || !validDiscordID(interactionID) || !validSuggestionClaimID(workerID) {
		return ErrInvalidResponse
	}
	switch action {
	case "delivered":
		if !validDiscordID(discordMessageID) {
			return ErrInvalidResponse
		}
	case "unknown", "release":
		if discordMessageID != "" {
			return ErrInvalidResponse
		}
	default:
		return ErrInvalidResponse
	}
	response, err := db.do(ctx, v1.Request{Operation: "command-execute", Command: "suggestion-outbox", Namespace: db.namespace,
		GuildID: guildID, UserID: workerID, SuggestionAction: action, SuggestionMessageID: interactionID,
		SuggestionClaimID: workerID, SuggestionDiscordMessageID: discordMessageID})
	if err != nil {
		return err
	}
	result := response.CommandResult
	if result == nil || result.Name != "suggestion-outbox" || result.Kind != "suggestion.delivery.v1" || result.SuggestionDelivery != nil || result.SuggestionAffected != 0 {
		return ErrInvalidResponse
	}
	return nil
}

// MaintainSuggestions resolves expired claims conservatively and prunes only
// records whose configured retention has elapsed.
func (db *Database) MaintainSuggestions(ctx context.Context, guildID, actorID, action string, limit int) (int, error) {
	if db == nil || !validDiscordID(guildID) || !validDiscordID(actorID) || (action != "recover" && action != "prune") || limit < 1 || limit > 64 {
		return 0, ErrInvalidResponse
	}
	requestID, err := newRequestID()
	if err != nil {
		return 0, err
	}
	window := time.Now().UTC().Format("2006-01-02T15:04")
	key := sha256.Sum256([]byte(strings.Join([]string{db.namespace, guildID, action, window}, "\x00")))
	response, err := db.do(ctx, v1.Request{RequestID: requestID, Operation: "command-execute", Command: "suggestion-outbox", Namespace: db.namespace,
		GuildID: guildID, UserID: actorID, SuggestionAction: action, Limit: limit, IdempotencyKey: hex.EncodeToString(key[:])})
	if err != nil {
		return 0, err
	}
	result := response.CommandResult
	if result == nil || result.Name != "suggestion-outbox" || result.Kind != "suggestion.delivery.v1" || result.SuggestionDelivery != nil ||
		result.SuggestionAffected < 0 || result.SuggestionAffected > limit {
		return 0, fmt.Errorf("%w: malformed suggestion maintenance result", ErrInvalidResponse)
	}
	return result.SuggestionAffected, nil
}

func validSuggestionMessage(message v1.SuggestionDeliveryMessage) bool {
	return validDiscordID(message.GuildID) && validDiscordID(message.RequestID) && validDiscordID(message.UserID) &&
		validDiscordID(message.ChannelID) && utf8.ValidString(message.Content) && len(message.Content) > 0 && len(message.Content) <= 6<<10 &&
		utf8.RuneCountInString(message.Content) >= 8 && utf8.RuneCountInString(message.Content) <= 1500 && !message.CreatedAt.IsZero()
}

func validSuggestionItem(item v1.SuggestionDeliveryItem) bool {
	digest, err := hex.DecodeString(item.Digest)
	if err != nil || len(digest) != sha256.Size || !validDiscordID(item.Message.GuildID) || !validDiscordID(item.Message.RequestID) ||
		!validDiscordID(item.Message.UserID) || !validDiscordID(item.Message.ChannelID) || item.CreatedAt.IsZero() ||
		!item.CreatedAt.Equal(item.Message.CreatedAt) || !item.ExpiresAt.After(item.CreatedAt) ||
		item.ExpiresAt.Sub(item.CreatedAt) < 24*time.Hour || item.ExpiresAt.Sub(item.CreatedAt) > 30*24*time.Hour {
		return false
	}
	switch item.State {
	case "pending":
		return validSuggestionMessage(item.Message) && item.ClaimID == "" && item.ClaimUntil.IsZero() && item.DiscordMessageID == "" && item.DeliveredAt.IsZero()
	case "claimed":
		return validSuggestionMessage(item.Message) && validSuggestionClaimID(item.ClaimID) && item.ClaimUntil.After(item.CreatedAt) && item.DiscordMessageID == "" && item.DeliveredAt.IsZero()
	case "unknown":
		return validSuggestionMessage(item.Message) && item.ClaimID == "" && item.ClaimUntil.IsZero() && item.DiscordMessageID == "" && item.DeliveredAt.IsZero()
	case "delivered":
		return item.Message.Content == "" && item.ClaimID == "" && item.ClaimUntil.IsZero() && validDiscordID(item.DiscordMessageID) && !item.DeliveredAt.Before(item.CreatedAt)
	case "expired":
		return item.Message.Content == "" && item.ClaimID == "" && item.ClaimUntil.IsZero() && item.DiscordMessageID == "" && item.DeliveredAt.IsZero()
	default:
		return false
	}
}

func validSuggestionClaimID(value string) bool {
	if value == "" || len(value) > 64 {
		return false
	}
	for _, char := range value {
		if !(char >= 'a' && char <= 'z') && !(char >= 'A' && char <= 'Z') && !(char >= '0' && char <= '9') && char != '-' && char != '_' {
			return false
		}
	}
	return true
}
