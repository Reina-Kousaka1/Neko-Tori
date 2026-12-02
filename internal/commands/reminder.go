package commands

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/Reina-Kousaka1/NekoDB/protocol/v1"
)

type ReminderDatabase interface {
	CreateReminder(context.Context, string, string, string, string, time.Time) (bool, error)
	ListReminders(context.Context, string, string, int) ([]v1.ReminderItem, error)
	CancelReminder(context.Context, string, string, string, string) (bool, error)
}

func registerReminderCommands(registry *Registry, store ReminderDatabase) error {
	return registry.Register(Definition{Name: "remindme", Description: "Schedule and manage your private reminders.", Ephemeral: true,
		Subcommands: []SubcommandDefinition{
			{Name: "create", Description: "Send yourself a reminder after a delay.", Options: []OptionDefinition{
				{Name: "in", Description: "Delay such as 15m, 2h, or 24h.", Type: OptionString, Required: true},
				{Name: "text", Description: "Reminder message, up to 500 bytes.", Type: OptionString, Required: true},
			}},
			{Name: "list", Description: "List your reminders in this server."},
			{Name: "cancel", Description: "Cancel one pending reminder.", Options: []OptionDefinition{
				{Name: "id", Description: "Reminder ID shown by remindme list.", Type: OptionString, Required: true},
			}},
		},
		Handler: func(ctx context.Context, args []string) (string, error) {
			invocation, valid := InvocationFromContext(ctx)
			if !valid || invocation.GuildID == "" || invocation.UserID == "" || invocation.RequestID == "" {
				return "Reminders can only be managed from your own server account.", nil
			}
			if len(args) == 0 {
				return "Choose `remindme create <delay> <text>`, `remindme list`, or `remindme cancel <id>`.", nil
			}
			switch strings.ToLower(args[0]) {
			case "create":
				if len(args) < 3 {
					return "Use `remindme create <delay> <text>`; delays range from 2 minutes to 365 days.", nil
				}
				delay, err := time.ParseDuration(args[1])
				if err != nil || delay < 2*time.Minute || delay > 365*24*time.Hour {
					return "Choose a delay from 2 minutes to 365 days, such as `15m`, `2h`, or `24h`.", nil
				}
				text := strings.TrimSpace(strings.Join(args[2:], " "))
				if text == "" || len(text) > 500 || strings.ContainsAny(text, "\r\n\x00") {
					return "Reminder text must be one line and no longer than 500 bytes.", nil
				}
				createdAt := invocation.OccurredAt.UTC()
				if createdAt.IsZero() {
					return "I couldn't verify when this reminder request was created. Please try again.", nil
				}
				duplicate, err := store.CreateReminder(ctx, invocation.GuildID, invocation.UserID, invocation.RequestID,
					text, createdAt.Add(delay))
				if err != nil {
					return reminderFailure(err), nil
				}
				if duplicate {
					return fmt.Sprintf("That reminder is already safely saved for <t:%d:R>. I won't add it twice.", createdAt.Add(delay).Unix()), nil
				}
				return fmt.Sprintf("Got it. I'll remind you <t:%d:R>. ♡", createdAt.Add(delay).Unix()), nil
			case "list":
				if len(args) != 1 {
					return "Use `remindme list` without extra details.", nil
				}
				items, err := store.ListReminders(ctx, invocation.GuildID, invocation.UserID, 10)
				if err != nil {
					return reminderFailure(err), nil
				}
				var lines []string
				for _, item := range items {
					if item.State == "pending" || item.State == "claimed" || item.State == "unknown" {
						lines = append(lines, fmt.Sprintf("`%s` · %s · <t:%d:R>", item.ID, item.State, item.DueAt.Unix()))
					}
				}
				if len(lines) == 0 {
					return "You don't have any active reminders in this server.", nil
				}
				return "Your active reminders (text stays private):\n" + strings.Join(lines, "\n"), nil
			case "cancel":
				if len(args) != 2 {
					return "Use `remindme cancel <id>` with the ID from `remindme list`.", nil
				}
				changed, err := store.CancelReminder(ctx, invocation.GuildID, invocation.UserID, args[1], invocation.RequestID)
				if err != nil {
					return reminderFailure(err), nil
				}
				if !changed {
					return "That reminder is already cancelled or is no longer waiting to be sent.", nil
				}
				return "Your pending reminder has been cancelled.", nil
			default:
				return "Choose `create`, `list`, or `cancel` for remindme.", nil
			}
		},
	})
}

func reminderFailure(err error) string {
	var remote interface{ ErrorCode() string }
	if errors.As(err, &remote) {
		switch remote.ErrorCode() {
		case "LIMIT_REACHED":
			return "You've reached the reminder limit for this server. Clear an old one before adding another."
		case "IDEMPOTENCY_CONFLICT":
			return "That reminder request ID has a different saved payload. Nothing was duplicated."
		case "INVALID_REQUEST":
			return "That reminder is outside the allowed schedule range or has invalid text."
		case "DISABLED", "NOT_FOUND":
			return "Reminders aren't enabled for this server yet."
		case "COMMIT_UNKNOWN":
			return "NekoDB couldn't confirm the save. Check `remindme list` before trying again."
		}
	}
	return "I couldn't reach the reminder service right now; no successful save is assumed."
}
