package commands

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	nekodbv1 "github.com/Reina-Kousaka1/NekoDB/protocol/v1"
)

// AutoModExecutor persists guild policy through NekoDB. It cannot perform
// Discord moderation actions.
type AutoModExecutor interface {
	AutoModConfig(context.Context, string) (nekodbv1.AutoModConfig, error)
	SetAutoModConfig(context.Context, nekodbv1.AutoModConfig, uint64, string) (nekodbv1.AutoModConfig, bool, error)
	RecentAutoModDetections(context.Context, string, int) ([]nekodbv1.AutoModEvent, error)
}

var autoModRuleChoices = []OptionChoice{
	{Name: "Mention burst", Value: "mention-burst"},
	{Name: "Repeated message", Value: "repeated-message"},
	{Name: "Discord invite link", Value: "invite-link"},
}

// RegisterAutoModCommands adds administrator-only detection configuration.
// It is registered only when the configured database implements the adapter.
func (r *Registry) RegisterAutoModCommands(executor AutoModExecutor) error {
	if r == nil || executor == nil || r.commands["automod"].Name != "" {
		return ErrInvalidCommand
	}
	return r.Register(Definition{Name: "automod", Description: "Configure detection-only AutoMod rules.", Ephemeral: true,
		Subcommands: []SubcommandDefinition{
			{Name: "status", Description: "Show this server's AutoMod configuration."},
			{Name: "history", Description: "Show recent detection records privately.", Options: []OptionDefinition{
				{Name: "limit", Description: "Number of recent detections, from 1 to 20.", Type: OptionString},
			}},
			{Name: "enable", Description: "Enable configured detection rules for this server."},
			{Name: "disable", Description: "Disable AutoMod detection for this server."},
			{Name: "rule", Description: "Enable or configure one bounded detection rule.", Options: []OptionDefinition{
				{Name: "name", Description: "Detection rule.", Type: OptionString, Required: true, Choices: autoModRuleChoices},
				{Name: "enabled", Description: "Whether this rule is enabled.", Type: OptionString, Required: true,
					Choices: []OptionChoice{{Name: "Enabled", Value: "true"}, {Name: "Disabled", Value: "false"}}},
				{Name: "threshold", Description: "Rule threshold (bounded by rule type).", Type: OptionString},
				{Name: "window-seconds", Description: "Repeat window from 1 to 600 seconds.", Type: OptionString},
			}},
		},
		Handler: func(ctx context.Context, args []string) (string, error) {
			invocation, ok := InvocationFromContext(ctx)
			if !ok || invocation.GuildID == "" || invocation.UserID == "" || !invocation.Administrator {
				return "AutoMod settings are available only to server administrators.", nil
			}
			if len(args) == 0 {
				return "Choose `status`, `history`, `enable`, `disable`, or `rule`.", nil
			}
			if args[0] == "history" {
				if !invocation.PrivateResponse {
					return "Detection history is available only through a private slash command.", nil
				}
				if len(args) > 2 {
					return "Use `automod history` with an optional limit from 1 to 20.", nil
				}
				limit := 10
				if len(args) == 2 && args[1] != "" {
					parsed, parseErr := strconv.Atoi(args[1])
					if parseErr != nil || parsed < 1 || parsed > 20 {
						return "The history limit must be from 1 to 20.", nil
					}
					limit = parsed
				}
				events, historyErr := executor.RecentAutoModDetections(ctx, invocation.GuildID, limit)
				if historyErr != nil {
					return "I couldn't read this server's private detection history right now.", nil
				}
				return renderAutoModHistory(events), nil
			}
			current, err := executor.AutoModConfig(ctx, invocation.GuildID)
			if err != nil {
				return "I couldn't read this server's AutoMod settings right now.", nil
			}
			switch args[0] {
			case "status":
				if len(args) != 1 {
					return "Use `automod status` without extra options.", nil
				}
				return renderAutoModStatus(current), nil
			case "enable", "disable":
				if len(args) != 1 {
					return "Use `automod enable` or `automod disable` without extra options.", nil
				}
				current = ensureAutoModDefaults(current, invocation.GuildID)
				current.Enabled = args[0] == "enable"
			case "rule":
				if len(args) < 3 || len(args) > 5 || !validAutoModRule(args[1]) || (args[2] != "true" && args[2] != "false") {
					return "Choose a listed rule, set it to true or false, and optionally set its threshold and window.", nil
				}
				current = ensureAutoModDefaults(current, invocation.GuildID)
				index := autoModRuleIndex(current.Rules, args[1])
				rule := current.Rules[index]
				rule.Enabled = args[2] == "true"
				if len(args) >= 4 && args[3] != "" {
					threshold, parseErr := strconv.Atoi(args[3])
					if parseErr != nil {
						return "The threshold must be a whole number within the rule's allowed range.", nil
					}
					rule.Threshold = threshold
				}
				if len(args) == 5 && args[4] != "" {
					seconds, parseErr := strconv.ParseInt(args[4], 10, 64)
					if parseErr != nil || seconds < 1 || seconds > 600 {
						return "The repeat window must be from 1 to 600 seconds.", nil
					}
					rule.WindowMS = seconds * 1000
				}
				current.Rules[index] = rule
			default:
				return "Choose `status`, `enable`, `disable`, or `rule`.", nil
			}
			if invocation.RequestID == "" {
				return "I couldn't safely identify this settings change. Please try again.", nil
			}
			updated, _, err := executor.SetAutoModConfig(ctx, current, current.Version, invocation.RequestID+"-automod")
			if err != nil {
				return "I couldn't save this server's AutoMod settings. Detection remains unchanged.", nil
			}
			return renderAutoModStatus(updated), nil
		},
	})
}

func renderAutoModHistory(events []nekodbv1.AutoModEvent) string {
	if len(events) == 0 {
		return "There are no recent AutoMod detections for this server."
	}
	var text strings.Builder
	text.WriteString("Recent detection history (private to you):")
	for _, event := range events {
		fmt.Fprintf(&text, "\n• %s · <t:%d:R> · user ID `%s`", event.RuleID, event.ObservedAt.Unix(), event.UserID)
	}
	return text.String()
}

func renderAutoModStatus(config nekodbv1.AutoModConfig) string {
	state := "disabled"
	if config.Enabled {
		state = "enabled"
	}
	text := fmt.Sprintf("Detection-only AutoMod is **%s** for this server (configuration v%d).", state, config.Version)
	for _, rule := range config.Rules {
		ruleState := "off"
		if rule.Enabled {
			ruleState = "on"
		}
		text += fmt.Sprintf("\n• %s: %s (threshold %d", rule.ID, ruleState, rule.Threshold)
		if rule.WindowMS > 0 {
			text += fmt.Sprintf(", %ds window", rule.WindowMS/1000)
		}
		text += ")"
	}
	return text
}

func ensureAutoModDefaults(config nekodbv1.AutoModConfig, guildID string) nekodbv1.AutoModConfig {
	if config.Rules == nil {
		config.Rules = []nekodbv1.AutoModRule{}
	}
	config.GuildID = guildID
	defaults := []nekodbv1.AutoModRule{
		{ID: "mention-burst", Threshold: 5},
		{ID: "repeated-message", Threshold: 3, WindowMS: int64(30 * time.Second / time.Millisecond)},
		{ID: "invite-link", Threshold: 1},
	}
	for _, fallback := range defaults {
		if autoModRuleIndex(config.Rules, fallback.ID) < 0 {
			config.Rules = append(config.Rules, fallback)
		}
	}
	return config
}

func autoModRuleIndex(rules []nekodbv1.AutoModRule, id string) int {
	for index := range rules {
		if rules[index].ID == id {
			return index
		}
	}
	return -1
}

func validAutoModRule(id string) bool {
	return id == "mention-burst" || id == "repeated-message" || id == "invite-link"
}
