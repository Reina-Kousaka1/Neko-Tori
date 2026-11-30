// Package moderation contains fail-closed authorization rules for Discord moderation actions.
package moderation

import (
	"errors"
	"fmt"

	"github.com/bwmarrin/discordgo"
)

// ErrUnauthorized indicates that authorization failed or could not be verified.
var ErrUnauthorized = errors.New("moderation action is not authorized")

// Action identifies one supported moderation authorization policy.
type Action string

const (
	// ActionWarn requires Manage Messages.
	ActionWarn Action = "warn"
	// ActionTimeout requires Moderate Members.
	ActionTimeout Action = "timeout"
	// ActionTimeoutClear requires Moderate Members.
	ActionTimeoutClear Action = "timeout_clear"
	// ActionKick requires Kick Members.
	ActionKick Action = "kick"
	// ActionBan requires Ban Members.
	ActionBan Action = "ban"
	// ActionUnban requires Ban Members and does not require a current target member snapshot.
	ActionUnban Action = "unban"
	// ActionPurge requires Manage Messages for both the moderator and the bot.
	ActionPurge Action = "purge"
)

// Role contains the guild role fields used by the authorization policy.
type Role struct {
	ID          string
	Position    int
	Permissions int64
}

// Member contains one guild member identity and its assigned role IDs.
type Member struct {
	ID                    string
	RoleIDs               []string
	ChannelPermissions    int64
	HasChannelPermissions bool
}

// AuthorizationInput contains snapshots for one guild-scoped authorization decision.
type AuthorizationInput struct {
	GuildID string
	OwnerID string
	Actor   Member
	Target  Member
	Bot     Member
	Roles   []Role
	Action  Action
}

type actionPolicy struct {
	actorPermission       int64
	botPermission         int64
	requireActorHierarchy bool
	requireBotHierarchy   bool
}

// Authorize rejects incomplete or inconsistent role snapshots and enforces the
// action permission plus Discord's strict role hierarchy for actor and bot.
// Callers must obtain the guild, role, and member snapshots from Discord for
// the same guild and fail closed if any fetch fails.
func Authorize(input AuthorizationInput) error {
	if input.GuildID == "" || input.OwnerID == "" || input.Actor.ID == "" || input.Target.ID == "" || input.Bot.ID == "" ||
		(input.Action != ActionPurge && (input.Actor.ID == input.Target.ID || input.Bot.ID == input.Target.ID)) {
		return ErrUnauthorized
	}
	policy, ok := policyFor(input.Action)
	if !ok {
		return ErrUnauthorized
	}
	roles := make(map[string]Role, len(input.Roles))
	for _, role := range input.Roles {
		if role.ID == "" || role.Position < 0 {
			return ErrUnauthorized
		}
		if _, duplicate := roles[role.ID]; duplicate {
			return ErrUnauthorized
		}
		roles[role.ID] = role
	}
	if _, exists := roles[input.GuildID]; !exists {
		return ErrUnauthorized
	}
	botPermissions, botTop, err := memberAuthority(input.Bot, input.GuildID, roles)
	if err != nil {
		return err
	}
	ownerActor := input.Actor.ID == input.OwnerID
	var actorTop int
	if !ownerActor {
		actorPermissions, top, actorErr := memberAuthority(input.Actor, input.GuildID, roles)
		if actorErr != nil {
			return ErrUnauthorized
		}
		if input.Action == ActionPurge {
			if !input.Actor.HasChannelPermissions {
				return ErrUnauthorized
			}
			actorPermissions = input.Actor.ChannelPermissions
		}
		if actorPermissions&discordgo.PermissionAdministrator == 0 && actorPermissions&policy.actorPermission != policy.actorPermission {
			return ErrUnauthorized
		}
		actorTop = top
	}
	if input.Action == ActionPurge && botPermissions&discordgo.PermissionAdministrator == 0 {
		if !input.Bot.HasChannelPermissions {
			return ErrUnauthorized
		}
		botPermissions = input.Bot.ChannelPermissions
	}
	if policy.botPermission != 0 && botPermissions&discordgo.PermissionAdministrator == 0 && botPermissions&policy.botPermission != policy.botPermission {
		return ErrUnauthorized
	}
	if policy.requireActorHierarchy || policy.requireBotHierarchy {
		if input.Target.ID == input.OwnerID {
			return ErrUnauthorized
		}
		if policy.requireActorHierarchy && !ownerActor {
			_, actorTargetTop, targetErr := memberAuthority(input.Target, input.GuildID, roles)
			if targetErr != nil || actorTop <= actorTargetTop {
				return ErrUnauthorized
			}
		}
		if policy.requireBotHierarchy {
			if _, botTargetTop, targetErr := memberAuthority(input.Target, input.GuildID, roles); targetErr != nil || botTop <= botTargetTop {
				return ErrUnauthorized
			}
		}
	}
	return nil
}

func effectiveChannelPermissions(member Member, guildID string, base int64, roles map[string]Role,
	overwrites []*discordgo.PermissionOverwrite) (int64, error) {
	if base&discordgo.PermissionAdministrator != 0 {
		return discordgo.PermissionAllChannel, nil
	}
	roleIDs := make(map[string]struct{}, len(member.RoleIDs)+1)
	roleIDs[guildID] = struct{}{}
	for _, roleID := range member.RoleIDs {
		if _, exists := roles[roleID]; !exists {
			return 0, ErrUnauthorized
		}
		roleIDs[roleID] = struct{}{}
	}
	seen := make(map[string]struct{}, len(overwrites))
	var everyone *discordgo.PermissionOverwrite
	var roleDeny, roleAllow int64
	var memberOverwrite *discordgo.PermissionOverwrite
	for _, overwrite := range overwrites {
		if overwrite == nil || overwrite.ID == "" || (overwrite.Type != discordgo.PermissionOverwriteTypeRole &&
			overwrite.Type != discordgo.PermissionOverwriteTypeMember) {
			return 0, ErrUnauthorized
		}
		key := fmt.Sprintf("%d:%s", overwrite.Type, overwrite.ID)
		if _, duplicate := seen[key]; duplicate {
			return 0, ErrUnauthorized
		}
		seen[key] = struct{}{}
		if overwrite.Type == discordgo.PermissionOverwriteTypeRole {
			if _, exists := roles[overwrite.ID]; !exists {
				return 0, ErrUnauthorized
			}
			if overwrite.ID == guildID {
				everyone = overwrite
			} else if _, assigned := roleIDs[overwrite.ID]; assigned {
				roleDeny |= overwrite.Deny
				roleAllow |= overwrite.Allow
			}
		} else if overwrite.ID == member.ID {
			memberOverwrite = overwrite
		}
	}
	permissions := base
	if everyone != nil {
		permissions &^= everyone.Deny
		permissions |= everyone.Allow
	}
	permissions &^= roleDeny
	permissions |= roleAllow
	if memberOverwrite != nil {
		permissions &^= memberOverwrite.Deny
		permissions |= memberOverwrite.Allow
	}
	return permissions, nil
}

func policyFor(action Action) (actionPolicy, bool) {
	switch action {
	case ActionWarn:
		return actionPolicy{actorPermission: discordgo.PermissionManageMessages, requireActorHierarchy: true}, true
	case ActionTimeout, ActionTimeoutClear:
		return actionPolicy{actorPermission: discordgo.PermissionModerateMembers,
			botPermission: discordgo.PermissionModerateMembers, requireActorHierarchy: true, requireBotHierarchy: true}, true
	case ActionKick:
		return actionPolicy{actorPermission: discordgo.PermissionKickMembers,
			botPermission: discordgo.PermissionKickMembers, requireActorHierarchy: true, requireBotHierarchy: true}, true
	case ActionBan, ActionUnban:
		return actionPolicy{actorPermission: discordgo.PermissionBanMembers,
			botPermission: discordgo.PermissionBanMembers, requireActorHierarchy: action == ActionBan,
			requireBotHierarchy: action == ActionBan}, true
	case ActionPurge:
		return actionPolicy{actorPermission: discordgo.PermissionManageMessages | discordgo.PermissionViewChannel,
			botPermission: discordgo.PermissionManageMessages | discordgo.PermissionViewChannel | discordgo.PermissionReadMessageHistory}, true
	default:
		return actionPolicy{}, false
	}
}

func memberAuthority(member Member, everyoneID string, roles map[string]Role) (int64, int, error) {
	everyone, ok := roles[everyoneID]
	if !ok {
		return 0, 0, ErrUnauthorized
	}
	permissions, highest := everyone.Permissions, everyone.Position
	seen := map[string]struct{}{everyoneID: {}}
	for _, roleID := range member.RoleIDs {
		if roleID == "" {
			return 0, 0, ErrUnauthorized
		}
		if _, duplicate := seen[roleID]; duplicate {
			return 0, 0, ErrUnauthorized
		}
		seen[roleID] = struct{}{}
		role, exists := roles[roleID]
		if !exists {
			return 0, 0, ErrUnauthorized
		}
		permissions |= role.Permissions
		if role.Position > highest {
			highest = role.Position
		}
	}
	return permissions, highest, nil
}
