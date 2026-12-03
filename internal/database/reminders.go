package database

import (
	"context"
	"encoding/hex"
	"errors"
	"io"
	"net"
	"strings"
	"time"

	"github.com/Reina-Kousaka1/NekoDB/protocol/v1"
)

const reminderCommand = "reminder"

// CreateReminder durably stores a reminder before the command confirms success.
// The Discord interaction ID is the stable reminder identity for retries.
func (db *Database) CreateReminder(ctx context.Context, guildID, userID, id, text string, dueAt time.Time) (bool, error) {
	if db == nil || !validDiscordID(guildID) || !validDiscordID(userID) || !validDiscordID(id) ||
		strings.TrimSpace(text) == "" || len(text) > 500 || !dueAt.After(time.Time{}) {
		return false, ErrInvalidResponse
	}
	response, err := db.do(ctx, v1.Request{Operation: "command-execute", Command: reminderCommand, Namespace: db.namespace,
		GuildID: guildID, UserID: userID, ReminderAction: "create", ReminderID: id, ReminderText: text, ReminderDueAt: &dueAt})
	if err != nil {
		return false, err
	}
	result := response.CommandResult
	if result == nil || result.Name != reminderCommand || result.Kind != "utility.reminder.v1" || result.Reminder != nil ||
		len(result.Reminders) != 0 || result.ReminderAffected != 0 {
		return false, ErrInvalidResponse
	}
	return result.Duplicate, nil
}

// ListReminders reads only the invoking member's guild-scoped bounded history.
func (db *Database) ListReminders(ctx context.Context, guildID, userID string, limit int) ([]v1.ReminderItem, error) {
	if db == nil || !validDiscordID(guildID) || !validDiscordID(userID) || limit < 1 || limit > 20 {
		return nil, ErrInvalidResponse
	}
	response, err := db.do(ctx, v1.Request{Operation: "command-execute", Command: reminderCommand, Namespace: db.namespace,
		GuildID: guildID, UserID: userID, ReminderAction: "list", ReminderLimit: limit})
	if err != nil {
		return nil, err
	}
	result := response.CommandResult
	if result == nil || result.Name != reminderCommand || result.Kind != "utility.reminder.v1" || result.Reminder != nil ||
		result.Duplicate || result.ReminderAffected != 0 || len(result.Reminders) > limit {
		return nil, ErrInvalidResponse
	}
	items := append([]v1.ReminderItem(nil), result.Reminders...)
	for _, item := range items {
		if !validReminderItem(item, guildID, userID) {
			return nil, ErrInvalidResponse
		}
	}
	return items, nil
}

// CancelReminder is owner-only at the NekoDB boundary and uses a stable
// interaction-derived transaction key.
func (db *Database) CancelReminder(ctx context.Context, guildID, userID, id, requestID string) (bool, error) {
	if db == nil || !validDiscordID(guildID) || !validDiscordID(userID) || !validDiscordID(id) || !validOutboxToken(requestID) {
		return false, ErrInvalidResponse
	}
	response, err := db.do(ctx, v1.Request{Operation: "command-execute", Command: reminderCommand, Namespace: db.namespace,
		GuildID: guildID, UserID: userID, ReminderAction: "cancel", ReminderID: id, IdempotencyKey: "reminder-cancel-" + requestID})
	if err != nil {
		return false, err
	}
	result := response.CommandResult
	if result == nil || result.Name != reminderCommand || result.Kind != "utility.reminder.v1" || result.Reminder != nil ||
		len(result.Reminders) != 0 || result.ReminderAffected != 0 {
		return false, ErrInvalidResponse
	}
	return !result.Duplicate, nil
}

// ClaimDueReminder atomically leases the next globally due reminder for this
// application/namespace. Worker identity is intentionally separate from guild
// and member ownership, which are returned with the leased item.
func (db *Database) ClaimDueReminder(ctx context.Context, claimID string) (v1.ReminderItem, bool, error) {
	if db == nil || !validOutboxToken(claimID) {
		return v1.ReminderItem{}, false, ErrInvalidResponse
	}
	request := v1.Request{Operation: "command-execute", Command: reminderCommand, Namespace: db.namespace,
		GuildID: "system", UserID: "nekotori-worker", ReminderAction: "claim", ReminderClaimID: claimID}
	response, err := db.do(ctx, request)
	// NekoDB closes idle connections after its configured read timeout. A
	// worker can therefore receive EOF when its pooled socket has gone stale.
	// The claim ID is a durable idempotency key in NekoDB, so one bounded retry
	// safely recovers both "request never arrived" and "response was lost".
	if isRetryableClaimTransportError(err) && ctx.Err() == nil {
		response, err = db.do(ctx, request)
	}
	if err != nil {
		return v1.ReminderItem{}, false, err
	}
	result := response.CommandResult
	if result == nil || result.Name != reminderCommand || result.Kind != "utility.reminder.v1" || result.Duplicate ||
		len(result.Reminders) != 0 || result.ReminderAffected != 0 {
		return v1.ReminderItem{}, false, ErrInvalidResponse
	}
	if result.Reminder == nil {
		return v1.ReminderItem{}, false, nil
	}
	item := *result.Reminder
	if !validReminderItem(item, item.GuildID, item.UserID) || item.State != "claimed" || item.ClaimID != claimID ||
		!item.ClaimUntil.After(item.DueAt) {
		return v1.ReminderItem{}, false, ErrInvalidResponse
	}
	return item, true, nil
}

func isRetryableClaimTransportError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, net.ErrClosed) {
		return true
	}
	var networkError *net.OpError
	return errors.As(err, &networkError)
}

// ResolveReminder records delivered, unknown, or conclusively unsent release.
// Callers must never mark an ambiguous Discord send as released.
func (db *Database) ResolveReminder(ctx context.Context, guildID, userID, id, claimID, action string) error {
	if db == nil || !validDiscordID(guildID) || !validDiscordID(userID) || !validDiscordID(id) || !validOutboxToken(claimID) ||
		(action != "delivered" && action != "unknown" && action != "release") {
		return ErrInvalidResponse
	}
	response, err := db.do(ctx, v1.Request{Operation: "command-execute", Command: reminderCommand, Namespace: db.namespace,
		GuildID: guildID, UserID: userID, ReminderAction: action, ReminderID: id, ReminderClaimID: claimID})
	if err != nil {
		return err
	}
	result := response.CommandResult
	if result == nil || result.Name != reminderCommand || result.Kind != "utility.reminder.v1" || result.Reminder != nil ||
		len(result.Reminders) != 0 || result.ReminderAffected != 0 {
		return ErrInvalidResponse
	}
	return nil
}

// MaintainReminders recovers expired claims or prunes retained records in one
// bounded page. The caller supplies a unique stable request token.
func (db *Database) MaintainReminders(ctx context.Context, action, requestID string, limit int) (int, error) {
	if db == nil || (action != "recover" && action != "prune") || !validOutboxToken(requestID) || limit < 1 || limit > 64 {
		return 0, ErrInvalidResponse
	}
	response, err := db.do(ctx, v1.Request{Operation: "command-execute", Command: reminderCommand, Namespace: db.namespace,
		GuildID: "system", UserID: "nekotori-worker", ReminderAction: action, ReminderLimit: limit,
		IdempotencyKey: "reminder-" + action + "-" + requestID})
	if err != nil {
		return 0, err
	}
	result := response.CommandResult
	if result == nil || result.Name != reminderCommand || result.Kind != "utility.reminder.v1" || result.Reminder != nil ||
		len(result.Reminders) != 0 || result.Duplicate || result.ReminderAffected < 0 || result.ReminderAffected > limit {
		return 0, ErrInvalidResponse
	}
	return result.ReminderAffected, nil
}

func validReminderItem(item v1.ReminderItem, guildID, userID string) bool {
	digest, err := hex.DecodeString(item.PayloadDigest)
	if !validDiscordID(item.GuildID) || item.GuildID != guildID || !validDiscordID(item.UserID) || item.UserID != userID ||
		!validDiscordID(item.ID) || strings.TrimSpace(item.Text) != item.Text || len(item.Text) > 500 ||
		!item.DueAt.After(time.Time{}) || !item.CreatedAt.After(time.Time{}) || !item.ExpiresAt.After(item.DueAt) ||
		err != nil || len(digest) != 32 {
		return false
	}
	switch item.State {
	case "pending":
		return item.Text != "" && item.ClaimID == "" && item.ClaimUntil.IsZero() && item.DeliveredAt.IsZero()
	case "claimed":
		return item.Text != "" && validOutboxToken(item.ClaimID) && item.ClaimUntil.After(item.DueAt) && item.DeliveredAt.IsZero()
	case "unknown":
		return item.Text != "" && item.ClaimID == "" && item.ClaimUntil.IsZero() && item.DeliveredAt.IsZero()
	case "delivered":
		return item.Text == "" && item.ClaimID == "" && item.ClaimUntil.IsZero() && !item.DeliveredAt.Before(item.DueAt)
	case "cancelled", "expired":
		return item.Text == "" && item.ClaimID == "" && item.ClaimUntil.IsZero() && item.DeliveredAt.IsZero()
	default:
		return false
	}
}
