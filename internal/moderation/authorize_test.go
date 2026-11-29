package moderation

import (
	"errors"
	"testing"

	"github.com/bwmarrin/discordgo"
)

func validInput(action Action) AuthorizationInput {
	return AuthorizationInput{
		GuildID: "guild", OwnerID: "owner", Action: action,
		Actor:  Member{ID: "moderator", RoleIDs: []string{"mod"}},
		Target: Member{ID: "member", RoleIDs: []string{"member-role"}},
		Bot:    Member{ID: "bot", RoleIDs: []string{"bot-role"}},
		Roles: []Role{
			{ID: "guild", Position: 0},
			{ID: "member-role", Position: 1},
			{ID: "mod", Position: 2, Permissions: discordgo.PermissionKickMembers | discordgo.PermissionBanMembers |
				discordgo.PermissionModerateMembers | discordgo.PermissionManageMessages},
			{ID: "bot-role", Position: 3, Permissions: discordgo.PermissionKickMembers | discordgo.PermissionBanMembers |
				discordgo.PermissionModerateMembers | discordgo.PermissionManageMessages},
		},
	}
}

func TestAuthorizeChecksPermissionsAndStrictHierarchy(t *testing.T) {
	for _, action := range []Action{ActionWarn, ActionTimeout, ActionTimeoutClear, ActionKick, ActionBan, ActionUnban} {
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

func TestAuthorizeRejectsUnknownActionsAndSelfActions(t *testing.T) {
	input := validInput(Action("purge"))
	if !errors.Is(Authorize(input), ErrUnauthorized) {
		t.Fatal("unknown action was authorized")
	}
	input = validInput(ActionTimeout)
	input.Target.ID = input.Actor.ID
	if !errors.Is(Authorize(input), ErrUnauthorized) {
		t.Fatal("self-targeted action was authorized")
	}
}
