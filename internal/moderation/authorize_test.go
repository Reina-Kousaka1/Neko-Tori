package moderation

import (
	"errors"
	"testing"

	"github.com/bwmarrin/discordgo"
)

func validInput(action Action) AuthorizationInput {
	return AuthorizationInput{
		GuildID: "guild", OwnerID: "owner", Action: action,
		Actor: Member{ID: "moderator", RoleIDs: []string{"mod"}, HasChannelPermissions: true,
			ChannelPermissions: discordgo.PermissionKickMembers | discordgo.PermissionBanMembers |
				discordgo.PermissionModerateMembers | discordgo.PermissionManageMessages | discordgo.PermissionViewChannel},
		Target: Member{ID: "member", RoleIDs: []string{"member-role"}},
		Bot: Member{ID: "bot", RoleIDs: []string{"bot-role"}, HasChannelPermissions: true,
			ChannelPermissions: discordgo.PermissionKickMembers | discordgo.PermissionBanMembers |
				discordgo.PermissionModerateMembers | discordgo.PermissionManageMessages | discordgo.PermissionViewChannel |
				discordgo.PermissionReadMessageHistory},
		Roles: []Role{
			{ID: "guild", Position: 0},
			{ID: "member-role", Position: 1},
			{ID: "mod", Position: 2, Permissions: discordgo.PermissionKickMembers | discordgo.PermissionBanMembers |
				discordgo.PermissionModerateMembers | discordgo.PermissionManageMessages | discordgo.PermissionViewChannel},
			{ID: "bot-role", Position: 3, Permissions: discordgo.PermissionKickMembers | discordgo.PermissionBanMembers |
				discordgo.PermissionModerateMembers | discordgo.PermissionManageMessages | discordgo.PermissionViewChannel |
				discordgo.PermissionReadMessageHistory},
		},
	}
}

func TestAuthorizeChecksPermissionsAndStrictHierarchy(t *testing.T) {
	for _, action := range []Action{ActionWarn, ActionTimeout, ActionTimeoutClear, ActionKick, ActionBan, ActionUnban, ActionPurge} {
		t.Run(string(action), func(t *testing.T) {
			if err := Authorize(validInput(action)); err != nil {
				t.Fatalf("Authorize() error = %v", err)
			}
		})
	}

	input := validInput(ActionKick)
	input.Roles[2].Permissions = 0
	if !errors.Is(Authorize(input), ErrUnauthorized) {
		t.Fatal("actor without kick permission was authorized")
	}

	input = validInput(ActionKick)
	input.Roles[3].Permissions = 0
	if !errors.Is(Authorize(input), ErrUnauthorized) {
		t.Fatal("bot without kick permission was authorized")
	}

	input = validInput(ActionKick)
	input.Roles[1].Position = 2
	if !errors.Is(Authorize(input), ErrUnauthorized) {
		t.Fatal("equal actor and target role positions were authorized")
	}
}

func TestAuthorizeProtectsOwnersAndRequiresCompleteSnapshots(t *testing.T) {
	input := validInput(ActionBan)
	input.Target.ID = input.OwnerID
	if !errors.Is(Authorize(input), ErrUnauthorized) {
		t.Fatal("guild owner was authorized as a target")
	}

	input = validInput(ActionKick)
	input.Actor.ID = input.OwnerID
	input.Actor.RoleIDs = nil
	if err := Authorize(input); err != nil {
		t.Fatalf("guild owner should bypass actor permission and hierarchy checks: %v", err)
	}

	input = validInput(ActionKick)
	input.Target.RoleIDs = []string{"missing-role"}
	if !errors.Is(Authorize(input), ErrUnauthorized) {
		t.Fatal("incomplete target role snapshot did not fail closed")
	}

	input = validInput(ActionKick)
	input.Roles = append(input.Roles, input.Roles[1])
	if !errors.Is(Authorize(input), ErrUnauthorized) {
		t.Fatal("duplicate role IDs did not fail closed")
	}
}

func TestAuthorizeUnbanDoesNotRequireTargetMembership(t *testing.T) {
	input := validInput(ActionUnban)
	input.Target.RoleIDs = nil
	if err := Authorize(input); err != nil {
		t.Fatalf("unban should authorize by ban permissions without a member role snapshot: %v", err)
	}

	input.Roles[2].Permissions = 0
	if !errors.Is(Authorize(input), ErrUnauthorized) {
		t.Fatal("actor without ban permission was authorized to unban")
	}
}

func TestWarnUsesModeratorPermissionWithoutRequiringBotGuildPermission(t *testing.T) {
	input := validInput(ActionWarn)
	input.Roles[3].Permissions = 0
	if err := Authorize(input); err != nil {
		t.Fatalf("warning should not require a Discord guild permission from the bot: %v", err)
	}

	input.Roles[2].Permissions = 0
	if !errors.Is(Authorize(input), ErrUnauthorized) {
		t.Fatal("warning without moderator permission was authorized")
	}
}

func TestPurgeRequiresManageMessagesForActorAndBot(t *testing.T) {
	input := validInput(ActionPurge)
	input.Target.RoleIDs = nil // Purge targets a channel, so no member hierarchy applies.
	if err := Authorize(input); err != nil {
		t.Fatalf("valid purge permissions were denied: %v", err)
	}
	input = validInput(ActionPurge)
	input.Actor.ChannelPermissions &^= discordgo.PermissionManageMessages
	if !errors.Is(Authorize(input), ErrUnauthorized) {
		t.Fatal("actor without Manage Messages was authorized to purge")
	}
	input = validInput(ActionPurge)
	input.Bot.ChannelPermissions &^= discordgo.PermissionManageMessages
	if !errors.Is(Authorize(input), ErrUnauthorized) {
		t.Fatal("bot without Manage Messages was authorized to purge")
	}
	input = validInput(ActionPurge)
	input.Actor.ChannelPermissions &^= discordgo.PermissionViewChannel
	if !errors.Is(Authorize(input), ErrUnauthorized) {
		t.Fatal("actor without View Channel was authorized to purge")
	}
	input = validInput(ActionPurge)
	input.Bot.ChannelPermissions &^= discordgo.PermissionReadMessageHistory
	if !errors.Is(Authorize(input), ErrUnauthorized) {
		t.Fatal("bot without Read Message History was authorized to purge")
	}
	input = validInput(ActionPurge)
	input.Actor.HasChannelPermissions = false
	if !errors.Is(Authorize(input), ErrUnauthorized) {
		t.Fatal("missing fresh channel permission snapshot was authorized to purge")
	}
}

func TestChannelOverwritePrecedenceMatchesDiscordRules(t *testing.T) {
	member := Member{ID: "moderator", RoleIDs: []string{"role-a", "role-b"}}
	roles := map[string]Role{"guild": {ID: "guild"}, "role-a": {ID: "role-a"}, "role-b": {ID: "role-b"}}
	base := int64(discordgo.PermissionManageMessages | discordgo.PermissionViewChannel | discordgo.PermissionReadMessageHistory)
	permissions, err := effectiveChannelPermissions(member, "guild", base, roles, []*discordgo.PermissionOverwrite{
		{ID: "guild", Type: discordgo.PermissionOverwriteTypeRole, Deny: discordgo.PermissionViewChannel},
		{ID: "role-a", Type: discordgo.PermissionOverwriteTypeRole, Deny: discordgo.PermissionManageMessages},
		{ID: "role-b", Type: discordgo.PermissionOverwriteTypeRole, Allow: discordgo.PermissionManageMessages | discordgo.PermissionViewChannel},
		{ID: "moderator", Type: discordgo.PermissionOverwriteTypeMember, Deny: discordgo.PermissionReadMessageHistory},
	})
	if err != nil || permissions != discordgo.PermissionManageMessages|discordgo.PermissionViewChannel {
		t.Fatalf("effective channel permissions=%b err=%v", permissions, err)
	}
}

func TestAuthorizeRejectsUnknownActionsAndSelfActions(t *testing.T) {
	input := validInput(Action("unknown"))
	if !errors.Is(Authorize(input), ErrUnauthorized) {
		t.Fatal("unknown action was authorized")
	}
	input = validInput(ActionTimeout)
	input.Target.ID = input.Actor.ID
	if !errors.Is(Authorize(input), ErrUnauthorized) {
		t.Fatal("self-targeted action was authorized")
	}
}
