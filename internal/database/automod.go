package database

import (
	"context"

	"github.com/Reina-Kousaka1/NekoDB/protocol/v1"
)

// AutoModConfig reads one guild's persisted, detection-only policy.
func (db *Database) AutoModConfig(ctx context.Context, guildID string) (v1.AutoModConfig, error) {
	if !validDiscordID(guildID) {
		return v1.AutoModConfig{}, ErrInvalidResponse
	}
	response, err := db.do(ctx, v1.Request{Operation: "moderation-automod", Namespace: db.namespace,
		GuildID: guildID, AutoModAction: "get-config"})
	if err != nil {
		return v1.AutoModConfig{}, err
	}
	if response.AutoModConfig == nil || !validAutoModConfigResponse(*response.AutoModConfig, guildID) {
		return v1.AutoModConfig{}, ErrInvalidResponse
	}
	return cloneAutoModConfig(*response.AutoModConfig), nil
}

// SetAutoModConfig writes an administrator-approved, versioned guild policy.
func (db *Database) SetAutoModConfig(ctx context.Context, config v1.AutoModConfig, expectedVersion uint64, idempotencyKey string) (v1.AutoModConfig, bool, error) {
	if !validDiscordID(config.GuildID) || idempotencyKey == "" || len(idempotencyKey) > 128 || len(config.Rules) > 3 {
		return v1.AutoModConfig{}, false, ErrInvalidResponse
	}
	response, err := db.do(ctx, v1.Request{Operation: "moderation-automod", Namespace: db.namespace,
		GuildID: config.GuildID, AutoModAction: "set-config", AutoModConfig: &config,
		ExpectedVersion: expectedVersion, IdempotencyKey: idempotencyKey})
	if err != nil {
		return v1.AutoModConfig{}, false, err
	}
	if response.AutoModConfig == nil || !validAutoModConfigResponse(*response.AutoModConfig, config.GuildID) || response.AutoModConfig.Version == 0 {
		return v1.AutoModConfig{}, false, ErrInvalidResponse
	}
	return cloneAutoModConfig(*response.AutoModConfig), response.Duplicate, nil
}

// RecordAutoModDetection persists a content-free event. Discord IDs and rule
// fields are validated by NekoDB; this adapter checks response completeness.
func (db *Database) RecordAutoModDetection(ctx context.Context, event v1.AutoModEvent) (v1.AutoModEvent, bool, error) {
	if !validDiscordID(event.GuildID) || !validDiscordID(event.MessageID) || !validDiscordID(event.ChannelID) ||
		!validDiscordID(event.UserID) || event.ObservedAt.IsZero() || event.RuleID == "" {
		return v1.AutoModEvent{}, false, ErrInvalidResponse
	}
	response, err := db.do(ctx, v1.Request{Operation: "moderation-automod", Namespace: db.namespace,
		GuildID: event.GuildID, AutoModAction: "record-detection", AutoModEvent: &event})
	if err != nil {
		return v1.AutoModEvent{}, false, err
	}
	if len(response.AutoModEvents) != 1 || response.AutoModEvents[0].GuildID != event.GuildID ||
		response.AutoModEvents[0].MessageID != event.MessageID || response.AutoModEvents[0].ChannelID != event.ChannelID ||
		response.AutoModEvents[0].UserID != event.UserID || response.AutoModEvents[0].RuleID != event.RuleID ||
		response.AutoModEvents[0].ObservedAt.IsZero() || (!response.Duplicate && response.AutoModEvents[0].Ordinal == 0) {
		return v1.AutoModEvent{}, false, ErrInvalidResponse
	}
	return response.AutoModEvents[0], response.Duplicate, nil
}

// RecentAutoModDetections returns a bounded newest-first guild history.
func (db *Database) RecentAutoModDetections(ctx context.Context, guildID string, limit int) ([]v1.AutoModEvent, error) {
	if !validDiscordID(guildID) || limit < 1 || limit > 20 {
		return nil, ErrInvalidResponse
	}
	response, err := db.do(ctx, v1.Request{Operation: "moderation-automod", Namespace: db.namespace,
		GuildID: guildID, AutoModAction: "history", Limit: limit})
	if err != nil {
		return nil, err
	}
	if len(response.AutoModEvents) > limit {
		return nil, ErrInvalidResponse
	}
	for _, event := range response.AutoModEvents {
		if !validAutoModEventResponse(event, guildID) {
			return nil, ErrInvalidResponse
		}
	}
	return append([]v1.AutoModEvent(nil), response.AutoModEvents...), nil
}

func validAutoModConfigResponse(config v1.AutoModConfig, guildID string) bool {
	if config.GuildID != guildID || len(config.Rules) > 3 ||
		(config.Version == 0 && !config.Updated.IsZero()) || (config.Version > 0 && config.Updated.IsZero()) {
		return false
	}
	seen := make(map[string]struct{}, len(config.Rules))
	for _, rule := range config.Rules {
		if _, duplicate := seen[rule.ID]; duplicate {
			return false
		}
		seen[rule.ID] = struct{}{}
		switch rule.ID {
		case "mention-burst":
			if rule.Threshold < 3 || rule.Threshold > 10 || rule.WindowMS != 0 {
				return false
			}
		case "repeated-message":
			if rule.Threshold < 2 || rule.Threshold > 10 || rule.WindowMS < 1_000 || rule.WindowMS > 600_000 {
				return false
			}
		case "invite-link":
			if rule.Threshold != 1 || rule.WindowMS != 0 {
				return false
			}
		default:
			return false
		}
	}
	return true
}

func validAutoModEventResponse(event v1.AutoModEvent, guildID string) bool {
	return event.GuildID == guildID && validDiscordID(event.MessageID) && validDiscordID(event.ChannelID) &&
		validDiscordID(event.UserID) && event.Ordinal > 0 && !event.ObservedAt.IsZero() &&
		(event.RuleID == "mention-burst" || event.RuleID == "repeated-message" || event.RuleID == "invite-link")
}

func cloneAutoModConfig(config v1.AutoModConfig) v1.AutoModConfig {
	config.Rules = append([]v1.AutoModRule(nil), config.Rules...)
	if config.Rules == nil {
		config.Rules = []v1.AutoModRule{}
	}
	return config
}
