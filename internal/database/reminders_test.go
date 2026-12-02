package database

import (
	"context"
	"testing"
	"time"

	nekodbv1 "github.com/Reina-Kousaka1/NekoDB/protocol/v1"
)

func TestReminderAdapterBindsGuildMemberAndStableRequest(t *testing.T) {
	const guildID, userID, reminderID = "223456789012345678", "323456789012345678", "423456789012345678"
	now := time.Now().UTC().Truncate(time.Millisecond)
	item := nekodbv1.ReminderItem{GuildID: guildID, UserID: userID, ID: reminderID, Text: "drink water",
		PayloadDigest: "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
		DueAt:         now.Add(time.Hour), CreatedAt: now, ExpiresAt: now.Add(31 * 24 * time.Hour), State: "pending"}
	requester := &responseRequester{response: nekodbv1.Response{Version: nekodbv1.Version, OK: true,
		CommandResult: &nekodbv1.CommandResult{Name: "reminder", Kind: "utility.reminder.v1", Reminders: []nekodbv1.ReminderItem{item}}}}
	db, err := newWithRequester("nekotori", requester)
	if err != nil {
		t.Fatal(err)
	}
	items, err := db.ListReminders(context.Background(), guildID, userID, 10)
	if err != nil || len(items) != 1 || items[0].ID != reminderID {
		t.Fatalf("items=%+v err=%v", items, err)
	}
	if requester.request.Operation != "command-execute" || requester.request.Command != "reminder" ||
		requester.request.Namespace != "nekotori" || requester.request.GuildID != guildID || requester.request.UserID != userID ||
		requester.request.ReminderAction != "list" || requester.request.ReminderLimit != 10 {
		t.Fatalf("list request escaped its owner scope: %+v", requester.request)
	}
	changed := item
	changed.UserID = "523456789012345678"
	requester.response.CommandResult.Reminders = []nekodbv1.ReminderItem{changed}
	if _, err := db.ListReminders(context.Background(), guildID, userID, 10); err != ErrInvalidResponse {
		t.Fatalf("cross-member reminder error=%v", err)
	}
}

func TestCreateReminderCarriesAbsoluteDueTimeAndInteractionIdentity(t *testing.T) {
	const guildID, userID, interactionID = "223456789012345678", "323456789012345678", "423456789012345678"
	dueAt := time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)
	requester := &responseRequester{response: nekodbv1.Response{Version: nekodbv1.Version, OK: true,
		CommandResult: &nekodbv1.CommandResult{Name: "reminder", Kind: "utility.reminder.v1"}}}
	db, _ := newWithRequester("nekotori", requester)
	if duplicate, err := db.CreateReminder(context.Background(), guildID, userID, interactionID, "call home", dueAt); err != nil || duplicate {
		t.Fatalf("duplicate=%v err=%v", duplicate, err)
	}
	request := requester.request
	if request.GuildID != guildID || request.UserID != userID || request.ReminderID != interactionID ||
		request.ReminderText != "call home" || request.ReminderDueAt == nil || !request.ReminderDueAt.Equal(dueAt) {
		t.Fatalf("create request lost identity or schedule: %+v", request)
	}
	requester.response.CommandResult.Reminder = &nekodbv1.ReminderItem{}
	if _, err := db.CreateReminder(context.Background(), guildID, userID, interactionID, "call home", dueAt); err != ErrInvalidResponse {
		t.Fatalf("malformed create response error=%v", err)
	}
}
