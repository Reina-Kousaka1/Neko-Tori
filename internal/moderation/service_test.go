package moderation

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/Reina-Kousaka1/Neko-Tori/internal/commands"
	nekodbv1 "github.com/Reina-Kousaka1/NekoDB/protocol/v1"
	"github.com/bwmarrin/discordgo"
)

type moderationRESTRoundTripper func(*http.Request) (*http.Response, error)

func (f moderationRESTRoundTripper) RoundTrip(request *http.Request) (*http.Response, error) {
	return f(request)
}

func TestDiscordRESTModerationHistoryAuthorizationFailsClosed(t *testing.T) {
	const guildID, actorID = "100000000000000001", "200000000000000002"
	for _, test := range []struct {
		name      string
		roles     string
		status    int
		ownerID   string
		wantAllow bool
	}{
		{name: "manage messages role", roles: `[{"id":"100000000000000001","permissions":"0"},{"id":"300000000000000003","permissions":"8192"}]`, status: http.StatusOK, ownerID: "900000000000000009", wantAllow: true},
		{name: "administrator role", roles: `[{"id":"100000000000000001","permissions":"0"},{"id":"300000000000000003","permissions":"8"}]`, status: http.StatusOK, ownerID: "900000000000000009", wantAllow: true},
		{name: "guild owner", roles: `[{"id":"100000000000000001","permissions":"0"}]`, status: http.StatusOK, ownerID: actorID, wantAllow: true},
		{name: "insufficient permissions", roles: `[{"id":"100000000000000001","permissions":"0"},{"id":"300000000000000003","permissions":"0"}]`, status: http.StatusOK, ownerID: "900000000000000009"},
		{name: "missing role", roles: `[{"id":"100000000000000001","permissions":"0"}]`, status: http.StatusOK, ownerID: "900000000000000009"},
		{name: "REST failure", roles: `[]`, status: http.StatusInternalServerError, ownerID: "900000000000000009"},
	} {
		t.Run(test.name, func(t *testing.T) {
			session, err := discordgo.New("Bot synthetic-test-token")
			if err != nil {
				t.Fatal(err)
			}
			session.Client = &http.Client{Transport: moderationRESTRoundTripper(func(request *http.Request) (*http.Response, error) {
				body := "{}"
				memberRoles := `"300000000000000003"`
				if test.ownerID == actorID {
					memberRoles = ""
				}
				switch {
				case strings.HasSuffix(request.URL.Path, "/guilds/"+guildID):
					body = `{"id":"` + guildID + `","owner_id":"` + test.ownerID + `"}`
				case strings.HasSuffix(request.URL.Path, "/guilds/"+guildID+"/members/"+actorID):
					body = `{"user":{"id":"` + actorID + `"},"roles":[` + memberRoles + `]}`
				case strings.HasSuffix(request.URL.Path, "/guilds/"+guildID+"/roles"):
					body = test.roles
				default:
					return nil, errors.New("unexpected Discord REST route")
				}
				status := test.status
				if status == 0 {
					status = http.StatusOK
				}
				return &http.Response{StatusCode: status, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body)), Request: request}, nil
			})}
			api, err := NewDiscordGoAPI(session)
			if err != nil {
				t.Fatal(err)
			}
			err = api.CanViewModerationHistory(context.Background(), guildID, actorID)
			if test.wantAllow && err != nil {
				t.Fatalf("authorized REST snapshot denied: %v", err)
			}
			if !test.wantAllow && !errors.Is(err, ErrUnauthorized) {
				t.Fatalf("unauthorized REST snapshot returned %v", err)
			}
		})
	}
}

type moderationStoreStub struct {
	caseRecord  nekodbv1.ModerationCase
	history     []nekodbv1.ModerationCase
	historyErr  error
	duplicate   bool
	beginCalls  int
	complete    []string
	completeErr error
}

func (s *moderationStoreStub) ModerationHistory(_ context.Context, _ string, _ int) ([]nekodbv1.ModerationCase, error) {
	return append([]nekodbv1.ModerationCase(nil), s.history...), s.historyErr
}

func (s *moderationStoreStub) BeginModerationCase(_ context.Context, guild, actor, target, action, reason string,
	duration time.Duration, _ string) (nekodbv1.ModerationCase, bool, error) {
	s.beginCalls++
	if s.caseRecord.Number == 0 {
		s.caseRecord = nekodbv1.ModerationCase{Number: 7, GuildID: guild, ActorID: actor, TargetID: target,
			Action: action, Reason: reason, Duration: duration.Milliseconds(), Status: nekodbv1.ModerationCaseStatusPending}
	}
	return s.caseRecord, s.duplicate, nil
}

func (s *moderationStoreStub) CompleteModerationCase(_ context.Context, _, _, _, outcome string) (nekodbv1.ModerationCase, bool, error) {
	s.complete = append(s.complete, outcome)
	if s.completeErr != nil {
		return nekodbv1.ModerationCase{}, false, s.completeErr
	}
	s.caseRecord.Status = nekodbv1.ModerationCaseStatus(outcome)
	s.caseRecord.CompletedAt = time.Now().UTC()
	return s.caseRecord, false, nil
}

type moderationDiscordStub struct {
	input       AuthorizationInput
	snapshotErr error
	performErr  error
	historyErr  error
	historyOK   bool
	snapshots   int
	performed   []DiscordAction
}

func (s *moderationDiscordStub) CanViewModerationHistory(context.Context, string, string) error {
	if s.historyErr != nil {
		return s.historyErr
	}
	if !s.historyOK {
		return ErrUnauthorized
	}
	return nil
}

func (s *moderationDiscordStub) Snapshot(_ context.Context, guild, actor, target string, action Action) (AuthorizationInput, error) {
	s.snapshots++
	if s.snapshotErr != nil {
		return AuthorizationInput{}, s.snapshotErr
	}
	input := s.input
	input.GuildID, input.Actor.ID, input.Target.ID, input.Action = guild, actor, target, action
	return input, nil
}

func (s *moderationDiscordStub) Perform(_ context.Context, action DiscordAction) error {
	s.performed = append(s.performed, action)
	return s.performErr
}

func authorizedModerationSnapshot() AuthorizationInput {
	return AuthorizationInput{OwnerID: "900", Actor: Member{RoleIDs: []string{"mod"}},
		Bot: Member{ID: "800", RoleIDs: []string{"bot"}},
		Roles: []Role{{ID: "100", Position: 0},
			{ID: "member", Position: 1},
			{ID: "mod", Position: 2, Permissions: discordgo.PermissionKickMembers},
			{ID: "bot", Position: 3, Permissions: discordgo.PermissionKickMembers}},
	}
}

func TestServicePersistsIntentBeforeActionAndDoesNotRepeatReplay(t *testing.T) {
	store := &moderationStoreStub{}
	discordAPI := &moderationDiscordStub{input: authorizedModerationSnapshot()}
	service, err := NewService(store, discordAPI)
	if err != nil {
		t.Fatal(err)
	}
	call := func() string {
		response, err := service.ExecuteModeration(context.Background(), commands.Invocation{
			GuildID: "100", UserID: "200", RequestID: "300"}, string(ActionKick), "400", "careful reason", 0)
		if err != nil {
			t.Fatalf("ExecuteModeration() error = %v", err)
		}
		return response
	}
	if response := call(); response != "The kick completed and recorded as case #7." {
		t.Fatalf("success response = %q", response)
	}
	if store.beginCalls != 1 || len(discordAPI.performed) != 1 || len(store.complete) != 1 ||
		store.complete[0] != string(nekodbv1.ModerationCaseStatusSucceeded) || discordAPI.snapshots != 2 {
		t.Fatalf("begin=%d performed=%d completed=%v snapshots=%d", store.beginCalls, len(discordAPI.performed), store.complete, discordAPI.snapshots)
	}
	store.duplicate = true
	if response := call(); response != "That action is already recorded as case #7. It was not repeated." {
		t.Fatalf("replay response = %q", response)
	}
	if store.beginCalls != 2 || len(discordAPI.performed) != 1 {
		t.Fatalf("replayed action was performed: begin=%d performed=%d", store.beginCalls, len(discordAPI.performed))
	}
}

func TestModerationHistoryRequiresFreshPermissionAndReturnsSanitizedBoundedCases(t *testing.T) {
	store := &moderationStoreStub{history: []nekodbv1.ModerationCase{{GuildID: "100", Number: 4,
		ActorID: "200", TargetID: "300", Action: "warn", Reason: "@everyone `look`", CreatedAt: time.Now().UTC(),
		Status: nekodbv1.ModerationCaseStatusSucceeded, CompletedAt: time.Now().UTC()}}}
	discordAPI := &moderationDiscordStub{historyOK: true}
	service, err := NewService(store, discordAPI)
	if err != nil {
		t.Fatal(err)
	}
	invocation := commands.Invocation{GuildID: "100", UserID: "200", PrivateResponse: true}
	response, err := service.ExecuteModerationHistory(context.Background(), invocation, 1)
	if err != nil || !strings.Contains(response, "#4") || strings.Contains(response, "@everyone") || strings.Contains(response, "`look`") {
		t.Fatalf("history response=%q err=%v", response, err)
	}
	denied := &moderationDiscordStub{}
	deniedService, err := NewService(store, denied)
	if err != nil {
		t.Fatal(err)
	}
	response, err = deniedService.ExecuteModerationHistory(context.Background(), invocation, 1)
	if err != nil || strings.Contains(response, "#4") || !strings.Contains(response, "couldn't verify") {
		t.Fatalf("denied history response=%q err=%v", response, err)
	}
	publicInvocation := commands.Invocation{GuildID: "100", UserID: "200"}
	response, err = service.ExecuteModerationHistory(context.Background(), publicInvocation, 1)
	if err != nil || strings.Contains(response, "#4") || !strings.Contains(response, "private slash") {
		t.Fatalf("public history response=%q err=%v", response, err)
	}
	response, err = service.ExecuteModerationHistory(context.Background(), invocation, 9)
	if err != nil || !strings.Contains(response, "limit from 1 to 8") {
		t.Fatalf("unbounded history request response=%q err=%v", response, err)
	}
}

func TestServiceMarksDiscordTransportFailureUnknown(t *testing.T) {
	store := &moderationStoreStub{}
	discordAPI := &moderationDiscordStub{input: authorizedModerationSnapshot(), performErr: errors.New("network outcome uncertain")}
	service, err := NewService(store, discordAPI)
	if err != nil {
		t.Fatal(err)
	}
	response, err := service.ExecuteModeration(context.Background(), commands.Invocation{
		GuildID: "100", UserID: "200", RequestID: "300"}, string(ActionKick), "400", "", 0)
	if err != nil || response != "Discord's response was inconclusive. Case #7 is marked unknown; the action was not repeated." {
		t.Fatalf("response=%q err=%v", response, err)
	}
	if len(discordAPI.performed) != 1 || len(store.complete) != 1 || store.complete[0] != string(nekodbv1.ModerationCaseStatusUnknown) {
		t.Fatalf("performed=%d outcomes=%v", len(discordAPI.performed), store.complete)
	}
}

func TestServiceDeniesUnauthorizedBeforeDurableIntent(t *testing.T) {
	store := &moderationStoreStub{}
	discordAPI := &moderationDiscordStub{input: authorizedModerationSnapshot()}
	discordAPI.input.Roles[2].Permissions = 0
	service, err := NewService(store, discordAPI)
	if err != nil {
		t.Fatal(err)
	}
	response, err := service.ExecuteModeration(context.Background(), commands.Invocation{
		GuildID: "100", UserID: "200", RequestID: "300"}, string(ActionKick), "400", "", 0)
	if err != nil || response != "I couldn't verify the required server permissions and role hierarchy, so no action was taken." {
		t.Fatalf("response=%q err=%v", response, err)
	}
	if store.beginCalls != 0 || len(discordAPI.performed) != 0 {
		t.Fatalf("unauthorized request reached storage/action: begin=%d performed=%d", store.beginCalls, len(discordAPI.performed))
	}
}

func TestServiceKeepsIntentUnresolvedWhenOutcomeCannotBeStored(t *testing.T) {
	store := &moderationStoreStub{completeErr: errors.New("storage unavailable")}
	discordAPI := &moderationDiscordStub{input: authorizedModerationSnapshot()}
	service, err := NewService(store, discordAPI)
	if err != nil {
		t.Fatal(err)
	}
	response, err := service.ExecuteModeration(context.Background(), commands.Invocation{
		GuildID: "100", UserID: "200", RequestID: "300"}, string(ActionKick), "400", "", 0)
	if err != nil || response != "Case #7 has an unresolved outcome. No action was repeated; an authorized moderator must review the case." {
		t.Fatalf("response=%q err=%v", response, err)
	}
	if len(discordAPI.performed) != 1 || len(store.complete) != 1 {
		t.Fatalf("performed=%d completion attempts=%d", len(discordAPI.performed), len(store.complete))
	}
}
