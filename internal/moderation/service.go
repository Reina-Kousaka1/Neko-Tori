package moderation

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Reina-Kousaka1/Neko-Tori/internal/commands"
	nekodbv1 "github.com/Reina-Kousaka1/NekoDB/protocol/v1"
	"github.com/bwmarrin/discordgo"
)

var (
	ErrInvalidAction   = errors.New("invalid moderation request")
	ErrUnresolved      = errors.New("moderation action outcome is unresolved")
	ErrPurgeNotStarted = errors.New("moderation purge did not reach the delete request")
)

const maxTimeout = 28 * 24 * time.Hour
const auditLookupTimeout = 10 * time.Second

// CaseStore persists moderation intents and their final outcomes in NekoDB.
type CaseStore interface {
	BeginModerationCase(context.Context, string, string, string, string, string, time.Duration, string) (nekodbv1.ModerationCase, bool, error)
	CompleteModerationCase(context.Context, string, string, string, string) (nekodbv1.ModerationCase, bool, error)
}

type purgeCaseStore interface {
	BeginModerationPurgeCase(context.Context, string, string, string, string, int, string) (nekodbv1.ModerationCase, bool, error)
}

// DiscordAPI supplies fresh authorization snapshots and performs one action.
type DiscordAPI interface {
	Snapshot(context.Context, string, string, string, Action) (AuthorizationInput, error)
	Perform(context.Context, DiscordAction) error
}

type purgeDiscordAPI interface {
	Purge(context.Context, DiscordAction) (int, error)
}

type moderationHistoryStore interface {
	ModerationHistory(context.Context, string, int) ([]nekodbv1.ModerationCase, error)
}

type moderationResolutionStore interface {
	ResolveModerationCase(context.Context, string, string, uint64, string, string, string) (nekodbv1.ModerationCase, bool, error)
}

type moderationCaseReader interface {
	ModerationCase(context.Context, string, uint64) (nekodbv1.ModerationCase, error)
}

// ModerationAuditReader returns one uniquely matched Discord audit entry ID.
// It must fail closed when no exact or multiple exact entries are found.
type ModerationAuditReader interface {
	FindModerationAuditEntry(context.Context, string, string, nekodbv1.ModerationCase) (string, error)
}

type moderationHistoryAuthorizer interface {
	CanViewModerationHistory(context.Context, string, string) error
}

// DiscordAction describes one external action after NekoDB has reserved its case.
type DiscordAction struct {
	GuildID    string
	TargetID   string
	Action     Action
	Reason     string
	Duration   time.Duration
	CaseNumber uint64
	PurgeLimit int
}

// Service coordinates current authorization, durable intent, one Discord call,
// and durable outcome. It never repeats an action for a replayed intent.
type Service struct {
	store   CaseStore
	discord DiscordAPI
}

// NewService creates the moderation coordinator with its required dependencies.
func NewService(store CaseStore, discord DiscordAPI) (*Service, error) {
	if store == nil || discord == nil {
		return nil, ErrInvalidAction
	}
	return &Service{store: store, discord: discord}, nil
}

// ExecuteModeration validates and executes one shared slash/prefix/mention request.
func (s *Service) ExecuteModeration(ctx context.Context, invocation commands.Invocation, action, targetID, reason string,
	duration time.Duration) (string, error) {
	if s == nil || s.store == nil || s.discord == nil || ctx == nil || invocation.GuildID == "" ||
		invocation.UserID == "" || invocation.RequestID == "" || !decimalSnowflake(invocation.GuildID) ||
		!decimalSnowflake(invocation.UserID) || !decimalSnowflake(targetID) || !validAction(Action(action)) || Action(action) == ActionPurge ||
		!utf8.ValidString(reason) || len(reason) > 512 || strings.IndexFunc(reason, func(r rune) bool {
		return r < 0x20 && r != '\n' && r != '\t'
	}) >= 0 {
		return "Please check the moderation request and try again.", nil
	}
	if action == string(ActionTimeout) {
		if duration <= 0 || duration > maxTimeout || duration%time.Millisecond != 0 {
			return "Choose a timeout from 1ms to 28 days.", nil
		}
	} else if duration != 0 {
		return "This moderation action does not accept a duration.", nil
	}

	key := idempotencyKey(invocation.GuildID, invocation.RequestID)
	if err := s.authorize(ctx, invocation.GuildID, invocation.UserID, targetID, Action(action)); err != nil {
		return "I couldn't verify the required server permissions and role hierarchy, so no action was taken.", nil
	}
	intent, duplicate, err := s.store.BeginModerationCase(ctx, invocation.GuildID, invocation.UserID, targetID,
		action, reason, duration, key)
	if err != nil {
		return "I couldn't durably reserve a moderation case, so no Discord action was attempted.", nil
	}
	if duplicate {
		return replayMessage(intent), nil
	}
	if intent.Status != nekodbv1.ModerationCaseStatusPending || intent.Number == 0 {
		return "The moderation intent returned an unexpected state. No Discord action was attempted.", nil
	}
	if err := s.authorize(ctx, invocation.GuildID, invocation.UserID, targetID, Action(action)); err != nil {
		if _, _, completeErr := s.store.CompleteModerationCase(ctx, invocation.GuildID, invocation.UserID, key, string(nekodbv1.ModerationCaseStatusFailed)); completeErr != nil {
			return unresolvedMessage(intent.Number), nil
		}
		return fmt.Sprintf("Permissions changed before execution. No action was taken; case #%d is recorded as failed.", intent.Number), nil
	}
	if err := s.discord.Perform(ctx, DiscordAction{GuildID: invocation.GuildID, TargetID: targetID,
		Action: Action(action), Reason: reason, Duration: duration, CaseNumber: intent.Number}); err != nil {
		_, _, completeErr := s.store.CompleteModerationCase(ctx, invocation.GuildID, invocation.UserID, key,
			string(nekodbv1.ModerationCaseStatusUnknown))
		if completeErr != nil {
			return unresolvedMessage(intent.Number), nil
		}
		return fmt.Sprintf("Discord's response was inconclusive. Case #%d is marked unknown; the action was not repeated.", intent.Number), nil
	}
	completed, _, err := s.store.CompleteModerationCase(ctx, invocation.GuildID, invocation.UserID, key,
		string(nekodbv1.ModerationCaseStatusSucceeded))
	if err != nil || completed.Status != nekodbv1.ModerationCaseStatusSucceeded {
		return unresolvedMessage(intent.Number), nil
	}
	return fmt.Sprintf("%s completed and recorded as case #%d.", actionLabel(Action(action)), completed.Number), nil
}

// ExecutePurge performs one bounded, guild-validated channel purge after
// durably reserving its idempotent moderation case. It never repeats a Discord
// request after an ambiguous outcome.
func (s *Service) ExecutePurge(ctx context.Context, invocation commands.Invocation, channelID string, limit int, reason string) (string, error) {
	if s == nil || s.store == nil || s.discord == nil || ctx == nil || invocation.GuildID == "" ||
		invocation.UserID == "" || invocation.RequestID == "" || !decimalSnowflake(invocation.GuildID) ||
		!decimalSnowflake(invocation.UserID) || !decimalSnowflake(channelID) || limit < 1 || limit > 100 ||
		!validReason(reason) {
		return "Please provide a valid text channel and a purge limit from 1 to 100.", nil
	}
	store, storeOK := s.store.(purgeCaseStore)
	discord, discordOK := s.discord.(purgeDiscordAPI)
	if !storeOK || !discordOK {
		return "Message purge is unavailable because its durable case or Discord adapter is not configured.", nil
	}
	key := idempotencyKey(invocation.GuildID, invocation.RequestID)
	if err := s.authorize(ctx, invocation.GuildID, invocation.UserID, channelID, ActionPurge); err != nil {
		return "I couldn't verify the channel and required Manage Messages permissions, so no messages were removed.", nil
	}
	intent, duplicate, err := store.BeginModerationPurgeCase(ctx, invocation.GuildID, invocation.UserID, channelID, reason, limit, key)
	if err != nil {
		return "I couldn't durably reserve a purge case, so no Discord request was attempted.", nil
	}
	if duplicate {
		return replayMessage(intent), nil
	}
	if intent.Status != nekodbv1.ModerationCaseStatusPending || intent.Number == 0 || intent.PurgeLimit != limit {
		return "The purge intent returned an unexpected state. No Discord request was attempted.", nil
	}
	if err := s.authorize(ctx, invocation.GuildID, invocation.UserID, channelID, ActionPurge); err != nil {
		if _, _, completeErr := s.store.CompleteModerationCase(ctx, invocation.GuildID, invocation.UserID, key, string(nekodbv1.ModerationCaseStatusFailed)); completeErr != nil {
			return unresolvedMessage(intent.Number), nil
		}
		return fmt.Sprintf("Channel access or permissions changed before execution. No messages were removed; case #%d is recorded as failed.", intent.Number), nil
	}
	removed, err := discord.Purge(ctx, DiscordAction{GuildID: invocation.GuildID, TargetID: channelID,
		Action: ActionPurge, Reason: reason, PurgeLimit: limit, CaseNumber: intent.Number})
	if errors.Is(err, ErrPurgeNotStarted) {
		if _, _, completeErr := s.store.CompleteModerationCase(ctx, invocation.GuildID, invocation.UserID, key,
			string(nekodbv1.ModerationCaseStatusFailed)); completeErr != nil {
			return unresolvedMessage(intent.Number), nil
		}
		return fmt.Sprintf("Discord couldn't read this channel before deletion. No messages were removed; case #%d is recorded as failed.", intent.Number), nil
	}
	if err != nil || removed < 0 || removed > limit {
		if _, _, completeErr := s.store.CompleteModerationCase(ctx, invocation.GuildID, invocation.UserID, key,
			string(nekodbv1.ModerationCaseStatusUnknown)); completeErr != nil {
			return unresolvedMessage(intent.Number), nil
		}
		return fmt.Sprintf("Discord's response was inconclusive. Case #%d is marked unknown; the purge was not repeated.", intent.Number), nil
	}
	completed, _, err := s.store.CompleteModerationCase(ctx, invocation.GuildID, invocation.UserID, key,
		string(nekodbv1.ModerationCaseStatusSucceeded))
	if err != nil || completed.Status != nekodbv1.ModerationCaseStatusSucceeded {
		return unresolvedMessage(intent.Number), nil
	}
	return fmt.Sprintf("Removed %d recent messages and recorded the purge as case #%d.", removed, completed.Number), nil
}

// ExecuteModerationHistory returns recent cases only after fresh Discord REST
// authorization and a guild-scoped, bounded NekoDB read.
func (s *Service) ExecuteModerationHistory(ctx context.Context, invocation commands.Invocation, limit int) (string, error) {
	if s == nil || ctx == nil || !decimalSnowflake(invocation.GuildID) || !decimalSnowflake(invocation.UserID) ||
		limit < 1 || limit > 8 {
		return "Provide a valid server and a history limit from 1 to 8.", nil
	}
	if !invocation.PrivateResponse {
		return "Use the private slash command to view moderation history.", nil
	}
	authorizer, ok := s.discord.(moderationHistoryAuthorizer)
	if !ok || authorizer.CanViewModerationHistory(ctx, invocation.GuildID, invocation.UserID) != nil {
		return "I couldn't verify your permission to view moderation history, so no cases were shown.", nil
	}
	store, ok := s.store.(moderationHistoryStore)
	if !ok {
		return "Moderation history is unavailable right now.", nil
	}
	cases, err := store.ModerationHistory(ctx, invocation.GuildID, limit)
	if err != nil {
		return "Moderation history is unavailable right now.", nil
	}
	if len(cases) > limit {
		return "Moderation history returned an invalid result.", nil
	}
	if len(cases) == 0 {
		return "There are no moderation cases recorded for this server yet.", nil
	}
	var response strings.Builder
	response.WriteString("Recent moderation cases:\n")
	const maxHistoryResponseBytes = 1800
	for _, item := range cases {
		if item.GuildID != invocation.GuildID || item.Number == 0 || !validAction(Action(item.Action)) ||
			!decimalSnowflake(item.ActorID) || !decimalSnowflake(item.TargetID) || len(item.Reason) > 512 ||
			item.CreatedAt.IsZero() || !validResolution(item) {
			return "Moderation history returned an invalid result.", nil
		}
		reason := safeHistoryText(item.Reason, 80)
		var line strings.Builder
		targetLabel := "member"
		if item.Action == string(ActionPurge) {
			targetLabel = "channel"
		}
		fmt.Fprintf(&line, "#%d · %s · %s · %s `%s` · %s",
			item.Number, item.Action, item.Status, targetLabel, item.TargetID, item.CreatedAt.UTC().Format("2006-01-02 15:04 UTC"))
		if reason != "" {
			fmt.Fprintf(&line, " · %s", reason)
		}
		if item.ResolutionOutcome != "" {
			fmt.Fprintf(&line, " · reviewed %s by `%s` at %s", item.ResolutionOutcome,
				safeHistoryText(item.ResolvedBy, 24), item.ResolvedAt.UTC().Format("2006-01-02 15:04 UTC"))
			if note := safeHistoryText(item.ResolutionNote, 72); note != "" {
				fmt.Fprintf(&line, " · evidence: %s", note)
			}
		}
		if response.Len()+line.Len()+1 > maxHistoryResponseBytes {
			response.WriteString("… Additional cases omitted to keep this private reply within Discord's message limit.\n")
			break
		}
		response.WriteString(line.String())
		response.WriteByte('\n')
	}
	return strings.TrimSpace(response.String()), nil
}

// ExecuteModerationResolution records an authorized review of an unresolved
// outcome. It does not issue or retry any Discord moderation request.
func (s *Service) ExecuteModerationResolution(ctx context.Context, invocation commands.Invocation,
	caseNumber uint64, outcome, note string) (string, error) {
	if s == nil || ctx == nil || caseNumber == 0 || !decimalSnowflake(invocation.GuildID) ||
		!decimalSnowflake(invocation.UserID) || invocation.RequestID == "" ||
		(outcome != "succeeded" && outcome != "failed") || !validReason(note) || strings.TrimSpace(note) == "" {
		return "Provide a valid case number, review outcome, and evidence note.", nil
	}
	if !invocation.PrivateResponse {
		return "Use the private slash command to review a moderation case.", nil
	}
	authorizer, ok := s.discord.(moderationHistoryAuthorizer)
	if !ok || authorizer.CanViewModerationHistory(ctx, invocation.GuildID, invocation.UserID) != nil {
		return "I couldn't verify your permission to review moderation cases, so nothing was changed.", nil
	}
	store, ok := s.store.(moderationResolutionStore)
	if !ok {
		return "Case review is unavailable because its durable NekoDB operation is not configured.", nil
	}
	reviewed, duplicate, err := store.ResolveModerationCase(ctx, invocation.GuildID, invocation.UserID,
		caseNumber, outcome, strings.TrimSpace(note), idempotencyKey(invocation.GuildID, invocation.RequestID))
	if err != nil || reviewed.Number != caseNumber || reviewed.GuildID != invocation.GuildID ||
		(reviewed.Status != nekodbv1.ModerationCaseStatusPending && reviewed.Status != nekodbv1.ModerationCaseStatusUnknown) ||
		reviewed.ResolutionOutcome != outcome || reviewed.ResolvedBy != invocation.UserID ||
		reviewed.ResolutionNote != strings.TrimSpace(note) || !validResolution(reviewed) {
		return "The review could not be confirmed. The original Discord action was not repeated.", nil
	}
	verb := "recorded"
	if duplicate {
		verb = "already recorded"
	}
	return fmt.Sprintf("Review %s for case #%d: observed outcome %s. Original case status remains %s; no Discord action was repeated. Evidence: %s",
		verb, caseNumber, outcome, reviewed.Status, safeHistoryText(reviewed.ResolutionNote, 180)), nil
}

func validResolution(item nekodbv1.ModerationCase) bool {
	if item.ResolutionOutcome == "" {
		return item.ResolvedBy == "" && item.ResolutionNote == "" && item.ResolvedAt.IsZero()
	}
	return (item.Status == nekodbv1.ModerationCaseStatusPending || item.Status == nekodbv1.ModerationCaseStatusUnknown) &&
		(item.ResolutionOutcome == "succeeded" || item.ResolutionOutcome == "failed") &&
		decimalSnowflake(item.ResolvedBy) && validReason(item.ResolutionNote) && strings.TrimSpace(item.ResolutionNote) != "" &&
		!item.ResolvedAt.IsZero() &&
		(item.Status != nekodbv1.ModerationCaseStatusPending || item.CompletedAt.IsZero()) &&
		(item.Status != nekodbv1.ModerationCaseStatusUnknown || !item.CompletedAt.IsZero())
}

// ExecuteModerationReconciliation records success only when a unique Discord
// audit entry proves the bot performed the case's exact supported action.
// It never sends or retries a Discord moderation request.
func (s *Service) ExecuteModerationReconciliation(ctx context.Context, invocation commands.Invocation,
	caseNumber uint64) (string, error) {
	if s == nil || ctx == nil || caseNumber == 0 || !decimalSnowflake(invocation.GuildID) ||
		!decimalSnowflake(invocation.UserID) || invocation.RequestID == "" {
		return "Provide a valid server and moderation case number.", nil
	}
	if !invocation.PrivateResponse {
		return "Use the private slash command to verify a moderation case.", nil
	}
	authorizer, authorized := s.discord.(moderationHistoryAuthorizer)
	if !authorized || authorizer.CanViewModerationHistory(ctx, invocation.GuildID, invocation.UserID) != nil {
		return "I couldn't verify your permission to review moderation cases, so nothing was changed.", nil
	}
	reader, readable := s.store.(moderationCaseReader)
	resolver, resolvable := s.store.(moderationResolutionStore)
	auditReader, auditable := s.discord.(ModerationAuditReader)
	if !readable || !resolvable || !auditable {
		return "Audit reconciliation is unavailable because its NekoDB or Discord audit-log integration is not configured.", nil
	}
	item, err := reader.ModerationCase(ctx, invocation.GuildID, caseNumber)
	if err != nil || item.GuildID != invocation.GuildID || item.Number != caseNumber ||
		(item.Status != nekodbv1.ModerationCaseStatusPending && item.Status != nekodbv1.ModerationCaseStatusUnknown) ||
		!validResolution(item) {
		return "That case could not be verified as unresolved. Nothing was changed.", nil
	}
	if !supportsAuditReconciliation(item.Action) {
		return "This action type has no reliable matching Discord audit record. The case remains unchanged.", nil
	}
	entryID, err := auditReader.FindModerationAuditEntry(ctx, invocation.GuildID, item.TargetID, item)
	if err != nil || !decimalSnowflake(entryID) {
		return "I couldn't find exactly one matching Discord audit entry. The case remains unchanged; no action was repeated.", nil
	}
	note := fmt.Sprintf("Verified Discord audit entry %s for %s target %s", entryID, item.Action, item.TargetID)
	if item.ResolutionOutcome != "" {
		if item.ResolutionOutcome == "succeeded" && item.ResolvedBy == invocation.UserID && item.ResolutionNote == note {
			return fmt.Sprintf("Case #%d is already reconciled with Discord audit entry %s. No action was repeated.", caseNumber, entryID), nil
		}
		return "That case already has a different review. Nothing was changed.", nil
	}
	resolved, duplicate, err := resolver.ResolveModerationCase(ctx, invocation.GuildID, invocation.UserID,
		caseNumber, "succeeded", note, idempotencyKey(invocation.GuildID, invocation.RequestID))
	if err != nil || resolved.GuildID != invocation.GuildID || resolved.Number != caseNumber ||
		resolved.Status != item.Status || resolved.ResolutionOutcome != "succeeded" ||
		resolved.ResolvedBy != invocation.UserID || resolved.ResolutionNote != note || !validResolution(resolved) {
		return "The audit entry matched, but NekoDB could not confirm the durable case update. No Discord action was repeated.", nil
	}
	if duplicate {
		return fmt.Sprintf("Case #%d is already reconciled with Discord audit entry %s. No action was repeated.", caseNumber, entryID), nil
	}
	return fmt.Sprintf("Case #%d was reconciled with Discord audit entry %s. The original action was not repeated.", caseNumber, entryID), nil
}

func supportsAuditReconciliation(action string) bool {
	switch action {
	case string(ActionTimeout), string(ActionKick), string(ActionBan), string(ActionUnban):
		return true
	default:
		return false
	}
}

func safeHistoryText(value string, maxRunes int) string {
	value = strings.Map(func(r rune) rune {
		if r == '@' {
			return '\u200b'
		}
		if r == '`' {
			return 'ˋ'
		}
		if r < 0x20 && r != '\t' {
			return ' '
		}
		return r
	}, value)
	runes := []rune(strings.TrimSpace(value))
	if len(runes) > maxRunes {
		runes = append(runes[:maxRunes-1], '…')
	}
	return string(runes)
}

func validReason(reason string) bool {
	return utf8.ValidString(reason) && len(reason) <= 512 && strings.IndexFunc(reason, func(r rune) bool {
		return r < 0x20 && r != '\n' && r != '\t'
	}) < 0
}

func (s *Service) authorize(ctx context.Context, guildID, actorID, targetID string, action Action) error {
	input, err := s.discord.Snapshot(ctx, guildID, actorID, targetID, action)
	if err != nil {
		return ErrUnauthorized
	}
	if input.GuildID != guildID || input.Actor.ID != actorID || input.Target.ID != targetID || input.Action != action {
		return ErrUnauthorized
	}
	return Authorize(input)
}

func replayMessage(caseRecord nekodbv1.ModerationCase) string {
	switch caseRecord.Status {
	case nekodbv1.ModerationCaseStatusSucceeded:
		return fmt.Sprintf("That action is already recorded as case #%d. It was not repeated.", caseRecord.Number)
	case nekodbv1.ModerationCaseStatusFailed:
		return fmt.Sprintf("That action was already confirmed as failed in case #%d. It was not repeated.", caseRecord.Number)
	default:
		return unresolvedMessage(caseRecord.Number)
	}
}

func unresolvedMessage(number uint64) string {
	return fmt.Sprintf("Case #%d has an unresolved outcome. No action was repeated; an authorized moderator must review the case.", number)
}

func actionLabel(action Action) string {
	switch action {
	case ActionWarn:
		return "The warning"
	case ActionTimeout:
		return "The timeout"
	case ActionKick:
		return "The kick"
	case ActionBan:
		return "The ban"
	case ActionUnban:
		return "The unban"
	case ActionPurge:
		return "The purge"
	default:
		return "The moderation action"
	}
}

func idempotencyKey(guildID, requestID string) string {
	sum := sha256.Sum256([]byte(guildID + "\x00" + requestID))
	return hex.EncodeToString(sum[:])
}

func decimalSnowflake(value string) bool {
	if len(value) == 0 || len(value) > 20 {
		return false
	}
	for _, char := range value {
		if char < '0' || char > '9' {
			return false
		}
	}
	return true
}

func validAction(action Action) bool {
	switch action {
	case ActionWarn, ActionTimeout, ActionKick, ActionBan, ActionUnban, ActionPurge:
		return true
	default:
		return false
	}
}

// DiscordGoAPI adapts the pinned DiscordGo session to fresh moderation checks.
type DiscordGoAPI struct{ session *discordgo.Session }

// NewDiscordGoAPI wraps a DiscordGo session without opening a Gateway connection.
func NewDiscordGoAPI(session *discordgo.Session) (*DiscordGoAPI, error) {
	if session == nil {
		return nil, ErrInvalidAction
	}
	return &DiscordGoAPI{session: session}, nil
}

// Snapshot fetches guild, roles, and member identities directly from Discord REST.
func (d *DiscordGoAPI) Snapshot(ctx context.Context, guildID, actorID, targetID string, action Action) (AuthorizationInput, error) {
	if d == nil || d.session == nil || ctx == nil || !decimalSnowflake(guildID) ||
		!decimalSnowflake(actorID) || !decimalSnowflake(targetID) || !validAction(action) {
		return AuthorizationInput{}, ErrUnauthorized
	}
	options := []discordgo.RequestOption{discordgo.WithContext(ctx)}
	guild, err := d.session.Guild(guildID, options...)
	if err != nil || guild == nil || guild.ID != guildID || guild.OwnerID == "" {
		return AuthorizationInput{}, ErrUnauthorized
	}
	roles, err := d.session.GuildRoles(guildID, options...)
	if err != nil || len(roles) == 0 {
		return AuthorizationInput{}, ErrUnauthorized
	}
	botUser, err := d.session.User("@me", options...)
	if err != nil || botUser == nil || botUser.ID == "" {
		return AuthorizationInput{}, ErrUnauthorized
	}
	actor, err := d.session.GuildMember(guildID, actorID, options...)
	if err != nil || actor == nil || actor.User == nil || actor.User.ID != actorID {
		return AuthorizationInput{}, ErrUnauthorized
	}
	bot, err := d.session.GuildMember(guildID, botUser.ID, options...)
	if err != nil || bot == nil || bot.User == nil || bot.User.ID != botUser.ID {
		return AuthorizationInput{}, ErrUnauthorized
	}
	var target *discordgo.Member
	var purgeChannel *discordgo.Channel
	if action == ActionPurge {
		channel, channelErr := d.session.Channel(targetID, options...)
		if channelErr != nil || channel == nil || channel.ID != targetID || channel.GuildID != guildID ||
			(channel.Type != discordgo.ChannelTypeGuildText && channel.Type != discordgo.ChannelTypeGuildNews) {
			return AuthorizationInput{}, ErrUnauthorized
		}
		purgeChannel = channel
	} else if action != ActionUnban {
		target, err = d.session.GuildMember(guildID, targetID, options...)
		if err != nil || target == nil || target.User == nil || target.User.ID != targetID {
			return AuthorizationInput{}, ErrUnauthorized
		}
	}
	roleValues := make([]Role, 0, len(roles))
	for _, role := range roles {
		if role == nil || role.ID == "" {
			return AuthorizationInput{}, ErrUnauthorized
		}
		roleValues = append(roleValues, Role{ID: role.ID, Position: role.Position, Permissions: role.Permissions})
	}
	input := AuthorizationInput{GuildID: guildID, OwnerID: guild.OwnerID,
		Actor:  Member{ID: actorID, RoleIDs: append([]string(nil), actor.Roles...)},
		Target: Member{ID: targetID}, Bot: Member{ID: botUser.ID, RoleIDs: append([]string(nil), bot.Roles...)},
		Roles: roleValues, Action: action}
	if target != nil {
		input.Target.RoleIDs = append([]string(nil), target.Roles...)
	}
	if purgeChannel != nil {
		roleMap := make(map[string]Role, len(roleValues))
		for _, role := range roleValues {
			roleMap[role.ID] = role
		}
		actorBase, _, actorErr := memberAuthority(input.Actor, guildID, roleMap)
		botBase, _, botErr := memberAuthority(input.Bot, guildID, roleMap)
		if actorErr != nil || botErr != nil {
			return AuthorizationInput{}, ErrUnauthorized
		}
		actorPermissions, actorErr := effectiveChannelPermissions(input.Actor, guildID, actorBase, roleMap, purgeChannel.PermissionOverwrites)
		botPermissions, botErr := effectiveChannelPermissions(input.Bot, guildID, botBase, roleMap, purgeChannel.PermissionOverwrites)
		if actorErr != nil || botErr != nil {
			return AuthorizationInput{}, ErrUnauthorized
		}
		input.Actor.ChannelPermissions, input.Actor.HasChannelPermissions = actorPermissions, true
		input.Bot.ChannelPermissions, input.Bot.HasChannelPermissions = botPermissions, true
	}
	return input, nil
}

// CanViewModerationHistory checks a fresh guild, role, and member snapshot.
// Manage Messages, Manage Server, Administrator, or guild ownership is required.
func (d *DiscordGoAPI) CanViewModerationHistory(ctx context.Context, guildID, actorID string) error {
	if d == nil || d.session == nil || ctx == nil || !decimalSnowflake(guildID) || !decimalSnowflake(actorID) {
		return ErrUnauthorized
	}
	options := []discordgo.RequestOption{discordgo.WithContext(ctx)}
	guild, err := d.session.Guild(guildID, options...)
	if err != nil || guild == nil || guild.ID != guildID || guild.OwnerID == "" {
		return ErrUnauthorized
	}
	member, err := d.session.GuildMember(guildID, actorID, options...)
	if err != nil || member == nil || member.User == nil || member.User.ID != actorID {
		return ErrUnauthorized
	}
	roles, err := d.session.GuildRoles(guildID, options...)
	if err != nil {
		return ErrUnauthorized
	}
	roleByID := make(map[string]*discordgo.Role, len(roles))
	for _, role := range roles {
		if role == nil || role.ID == "" || roleByID[role.ID] != nil {
			return ErrUnauthorized
		}
		roleByID[role.ID] = role
	}
	everyone := roleByID[guildID]
	if everyone == nil {
		return ErrUnauthorized
	}
	permissions := everyone.Permissions
	for _, roleID := range member.Roles {
		role := roleByID[roleID]
		if role == nil {
			return ErrUnauthorized
		}
		permissions |= role.Permissions
	}
	if actorID == guild.OwnerID || permissions&discordgo.PermissionAdministrator != 0 ||
		permissions&(discordgo.PermissionManageMessages|discordgo.PermissionManageGuild) != 0 {
		return nil
	}
	return ErrUnauthorized
}

// FindModerationAuditEntry verifies one exact bot-authored audit record for a
// durable case. The bot must currently have View Audit Log permission.
func (d *DiscordGoAPI) FindModerationAuditEntry(ctx context.Context, guildID, targetID string,
	caseRecord nekodbv1.ModerationCase) (string, error) {
	if d == nil || d.session == nil || ctx == nil || !decimalSnowflake(guildID) ||
		!decimalSnowflake(targetID) || caseRecord.GuildID != guildID || caseRecord.TargetID != targetID || caseRecord.Number == 0 {
		return "", ErrUnauthorized
	}
	var actionType discordgo.AuditLogAction
	needTimeoutChange := false
	switch caseRecord.Action {
	case string(ActionTimeout):
		actionType, needTimeoutChange = discordgo.AuditLogActionMemberUpdate, true
	case string(ActionKick):
		actionType = discordgo.AuditLogActionMemberKick
	case string(ActionBan):
		actionType = discordgo.AuditLogActionMemberBanAdd
	case string(ActionUnban):
		actionType = discordgo.AuditLogActionMemberBanRemove
	default:
		return "", ErrInvalidAction
	}
	auditCtx, cancel := context.WithTimeout(ctx, auditLookupTimeout)
	defer cancel()
	options := []discordgo.RequestOption{discordgo.WithContext(auditCtx)}
	guild, err := d.session.Guild(guildID, options...)
	if err != nil || guild == nil || guild.ID != guildID || guild.OwnerID == "" {
		return "", ErrUnauthorized
	}
	botUser, err := d.session.User("@me", options...)
	if err != nil || botUser == nil || !decimalSnowflake(botUser.ID) {
		return "", ErrUnauthorized
	}
	botMember, err := d.session.GuildMember(guildID, botUser.ID, options...)
	if err != nil || botMember == nil || botMember.User == nil || botMember.User.ID != botUser.ID {
		return "", ErrUnauthorized
	}
	roles, err := d.session.GuildRoles(guildID, options...)
	if err != nil || len(roles) == 0 {
		return "", ErrUnauthorized
	}
	roleByID := make(map[string]*discordgo.Role, len(roles))
	for _, role := range roles {
		if role == nil || role.ID == "" || roleByID[role.ID] != nil {
			return "", ErrUnauthorized
		}
		roleByID[role.ID] = role
	}
	everyone := roleByID[guildID]
	if everyone == nil {
		return "", ErrUnauthorized
	}
	permissions := everyone.Permissions
	for _, roleID := range botMember.Roles {
		role := roleByID[roleID]
		if role == nil {
			return "", ErrUnauthorized
		}
		permissions |= role.Permissions
	}
	if botUser.ID != guild.OwnerID && permissions&discordgo.PermissionAdministrator == 0 &&
		permissions&discordgo.PermissionViewAuditLogs == 0 {
		return "", ErrUnauthorized
	}
	logs, err := d.session.GuildAuditLog(guildID, targetID, "", int(actionType), 100, options...)
	if err != nil || logs == nil {
		return "", ErrUnresolved
	}
	wantReason := fmt.Sprintf("Neko-Tori moderation case #%d", caseRecord.Number)
	matches := make([]string, 0, 1)
	for _, entry := range logs.AuditLogEntries {
		if entry == nil || entry.ActionType == nil || *entry.ActionType != actionType ||
			entry.TargetID != targetID || entry.UserID != botUser.ID || entry.Reason != wantReason ||
			!decimalSnowflake(entry.ID) {
			continue
		}
		if needTimeoutChange && !hasValidTimeoutAuditChange(entry.Changes) {
			continue
		}
		matches = append(matches, entry.ID)
	}
	if len(matches) != 1 {
		return "", ErrUnresolved
	}
	return matches[0], nil
}

func hasValidTimeoutAuditChange(changes []*discordgo.AuditLogChange) bool {
	for _, change := range changes {
		if change == nil || change.Key == nil || *change.Key != discordgo.AuditLogChangeKeyCommunicationDisabledUntil {
			continue
		}
		value, ok := change.NewValue.(string)
		if !ok || value == "" {
			return false
		}
		if _, err := time.Parse(time.RFC3339, value); err == nil {
			return true
		}
		if _, err := time.Parse(time.RFC3339Nano, value); err == nil {
			return true
		}
		return false
	}
	return false
}

// Perform sends one Discord REST action. Errors are deliberately opaque because
// the server may have applied a request before a network failure was observed.
func (d *DiscordGoAPI) Perform(ctx context.Context, request DiscordAction) error {
	if d == nil || d.session == nil || ctx == nil || !decimalSnowflake(request.GuildID) || !decimalSnowflake(request.TargetID) ||
		!validAction(request.Action) || !utf8.ValidString(request.Reason) || len(request.Reason) > 512 || request.CaseNumber == 0 {
		return ErrInvalidAction
	}
	if request.Action == ActionTimeout {
		if request.Duration <= 0 || request.Duration > maxTimeout || request.Duration%time.Millisecond != 0 {
			return ErrInvalidAction
		}
	} else if request.Duration != 0 {
		return ErrInvalidAction
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	options := []discordgo.RequestOption{discordgo.WithContext(ctx)}
	auditReason := fmt.Sprintf("Neko-Tori moderation case #%d", request.CaseNumber)
	switch request.Action {
	case ActionWarn:
		channel, err := d.session.UserChannelCreate(request.TargetID, options...)
		if err != nil || channel == nil || channel.ID == "" {
			return ErrUnresolved
		}
		content := fmt.Sprintf("A moderator issued a warning. Case #%d.", request.CaseNumber)
		if request.Reason != "" {
			content += " Reason: " + request.Reason
		}
		_, err = d.session.ChannelMessageSendComplex(channel.ID, &discordgo.MessageSend{Content: content,
			AllowedMentions: &discordgo.MessageAllowedMentions{}}, options...)
		if err != nil {
			return ErrUnresolved
		}
		return nil
	case ActionTimeout:
		until := time.Now().Add(request.Duration).UTC()
		return d.session.GuildMemberTimeout(request.GuildID, request.TargetID, &until,
			append(options, discordgo.WithAuditLogReason(auditReason))...)
	case ActionKick:
		return d.session.GuildMemberDeleteWithReason(request.GuildID, request.TargetID, auditReason, options...)
	case ActionBan:
		return d.session.GuildBanCreateWithReason(request.GuildID, request.TargetID, auditReason, 0, options...)
	case ActionUnban:
		return d.session.GuildBanDelete(request.GuildID, request.TargetID,
			append(options, discordgo.WithAuditLogReason(auditReason))...)
	default:
		return ErrInvalidAction
	}
}

// Purge deletes at most the requested number of recent messages in a guild
// text or announcement channel. Messages older than Discord's bulk-delete
// window are deliberately skipped.
func (d *DiscordGoAPI) Purge(ctx context.Context, request DiscordAction) (int, error) {
	if d == nil || d.session == nil || ctx == nil || !decimalSnowflake(request.GuildID) ||
		!decimalSnowflake(request.TargetID) || request.Action != ActionPurge || request.PurgeLimit < 1 || request.PurgeLimit > 100 ||
		request.CaseNumber == 0 || !utf8.ValidString(request.Reason) || len(request.Reason) > 512 {
		return 0, ErrInvalidAction
	}
	if err := ctx.Err(); err != nil {
		return 0, fmt.Errorf("%w: %v", ErrPurgeNotStarted, err)
	}
	options := []discordgo.RequestOption{discordgo.WithContext(ctx)}
	channel, err := d.session.Channel(request.TargetID, options...)
	if err != nil || channel == nil || channel.ID != request.TargetID || channel.GuildID != request.GuildID ||
		(channel.Type != discordgo.ChannelTypeGuildText && channel.Type != discordgo.ChannelTypeGuildNews) {
		return 0, fmt.Errorf("%w: channel verification failed", ErrPurgeNotStarted)
	}
	messages, err := d.session.ChannelMessages(request.TargetID, request.PurgeLimit, "", "", "", options...)
	if err != nil {
		return 0, fmt.Errorf("%w: channel history request failed", ErrPurgeNotStarted)
	}
	cutoff := time.Now().UTC().Add(-14 * 24 * time.Hour)
	ids := make([]string, 0, len(messages))
	for _, message := range messages {
		if message == nil || !decimalSnowflake(message.ID) || message.Timestamp.IsZero() || message.Timestamp.Before(cutoff) {
			continue
		}
		ids = append(ids, message.ID)
	}
	if len(ids) == 0 {
		return 0, nil
	}
	auditReason := fmt.Sprintf("Neko-Tori moderation case #%d", request.CaseNumber)
	if len(ids) == 1 {
		if err := d.session.ChannelMessageDelete(request.TargetID, ids[0], append(options, discordgo.WithAuditLogReason(auditReason))...); err != nil {
			return 0, ErrUnresolved
		}
		return 1, nil
	}
	if err := d.session.ChannelMessagesBulkDelete(request.TargetID, ids, append(options, discordgo.WithAuditLogReason(auditReason))...); err != nil {
		return 0, ErrUnresolved
	}
	return len(ids), nil
}
