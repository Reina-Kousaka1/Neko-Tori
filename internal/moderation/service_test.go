package moderation

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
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

func TestDiscordAuditReconciliationRequiresUniqueExactBotEntryAndPermission(t *testing.T) {
	const guildID, botID, targetID = "100000000000000001", "200000000000000002", "300000000000000003"
	for _, test := range []struct {
		name        string
		action      string
		auditType   int
		entries     string
		permissions string
		wantID      string
	}{
		{name: "kick exact", action: "kick", auditType: 20, permissions: "128",
			entries: `[{"id":"400000000000000004","target_id":"` + targetID + `","user_id":"` + botID + `","action_type":20,"reason":"Neko-Tori moderation case #9"}]`, wantID: "400000000000000004"},
		{name: "ban exact", action: "ban", auditType: 22, permissions: "128",
			entries: `[{"id":"400000000000000004","target_id":"` + targetID + `","user_id":"` + botID + `","action_type":22,"reason":"Neko-Tori moderation case #9"}]`, wantID: "400000000000000004"},
		{name: "unban exact", action: "unban", auditType: 23, permissions: "128",
			entries: `[{"id":"400000000000000004","target_id":"` + targetID + `","user_id":"` + botID + `","action_type":23,"reason":"Neko-Tori moderation case #9"}]`, wantID: "400000000000000004"},
		{name: "timeout exact", action: "timeout", auditType: 24, permissions: "128",
			entries: `[{"id":"400000000000000004","target_id":"` + targetID + `","user_id":"` + botID + `","action_type":24,"reason":"Neko-Tori moderation case #9","changes":[{"key":"communication_disabled_until","new_value":"2026-12-01T12:00:00Z"}]}]`, wantID: "400000000000000004"},
		{name: "wrong executor", action: "kick", auditType: 20, permissions: "128",
			entries: `[{"id":"400000000000000004","target_id":"` + targetID + `","user_id":"900000000000000009","action_type":20,"reason":"Neko-Tori moderation case #9"}]`},
		{name: "wrong reason", action: "kick", auditType: 20, permissions: "128",
			entries: `[{"id":"400000000000000004","target_id":"` + targetID + `","user_id":"` + botID + `","action_type":20,"reason":"other case"}]`},
		{name: "duplicate exact entries", action: "kick", auditType: 20, permissions: "128",
			entries: `[{"id":"400000000000000004","target_id":"` + targetID + `","user_id":"` + botID + `","action_type":20,"reason":"Neko-Tori moderation case #9"},{"id":"500000000000000005","target_id":"` + targetID + `","user_id":"` + botID + `","action_type":20,"reason":"Neko-Tori moderation case #9"}]`},
		{name: "timeout without timeout change", action: "timeout", auditType: 24, permissions: "128",
			entries: `[{"id":"400000000000000004","target_id":"` + targetID + `","user_id":"` + botID + `","action_type":24,"reason":"Neko-Tori moderation case #9","changes":[]}]`},
		{name: "bot lacks audit permission", action: "kick", auditType: 20, permissions: "0",
			entries: `[{"id":"400000000000000004","target_id":"` + targetID + `","user_id":"` + botID + `","action_type":20,"reason":"Neko-Tori moderation case #9"}]`},
	} {
		t.Run(test.name, func(t *testing.T) {
			session, err := discordgo.New("Bot synthetic-test-token")
			if err != nil {
				t.Fatal(err)
			}
			auditRequests := 0
			var routes []string
			session.Client = &http.Client{Transport: moderationRESTRoundTripper(func(request *http.Request) (*http.Response, error) {
				body := "{}"
				routes = append(routes, request.Method+" "+request.URL.Path)
				switch {
				case request.Method == http.MethodGet && request.URL.Path == "/api/v9/guilds/"+guildID:
					body = `{"id":"` + guildID + `","owner_id":"900000000000000009"}`
				case request.Method == http.MethodGet && request.URL.Path == "/api/v9/users/@me":
					body = `{"id":"` + botID + `"}`
				case request.Method == http.MethodGet && request.URL.Path == "/api/v9/guilds/"+guildID+"/members/"+botID:
					body = `{"user":{"id":"` + botID + `"},"roles":["600000000000000006"]}`
				case request.Method == http.MethodGet && request.URL.Path == "/api/v9/guilds/"+guildID+"/roles":
					body = `[{"id":"` + guildID + `","permissions":"0"},{"id":"600000000000000006","permissions":"` + test.permissions + `"}]`
				case request.Method == http.MethodGet && request.URL.Path == "/api/v9/guilds/"+guildID+"/audit-logs":
					auditRequests++
					if request.URL.Query().Get("user_id") != targetID || request.URL.Query().Get("action_type") != fmt.Sprint(test.auditType) || request.URL.Query().Get("limit") != "100" {
						return nil, fmt.Errorf("unexpected audit log filters: %s", request.URL.RawQuery)
					}
					body = `{"audit_log_entries":` + test.entries + `,"integrations":[]}`
				default:
					return nil, fmt.Errorf("unexpected Discord REST route: %s", request.URL.Path)
				}
				return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body)), Request: request}, nil
			})}
			api, err := NewDiscordGoAPI(session)
			if err != nil {
				t.Fatal(err)
			}
			caseRecord := nekodbv1.ModerationCase{GuildID: guildID, Number: 9, TargetID: targetID, Action: test.action}
			gotID, err := api.FindModerationAuditEntry(context.Background(), guildID, targetID, caseRecord)
			if test.wantID != "" {
				if err != nil || gotID != test.wantID || auditRequests != 1 {
					t.Fatalf("audit id=%q err=%v requests=%d routes=%v", gotID, err, auditRequests, routes)
				}
				return
			}
			if err == nil || gotID != "" {
				t.Fatalf("unexpected audit match id=%q err=%v", gotID, err)
			}
			if test.permissions == "0" && auditRequests != 0 {
				t.Fatalf("audit endpoint queried without permission: %d", auditRequests)
			}
		})
	}
}

type moderationStoreStub struct {
	caseRecord      nekodbv1.ModerationCase
	history         []nekodbv1.ModerationCase
	historyErr      error
	duplicate       bool
	beginCalls      int
	complete        []string
	completeErr     error
	reviewCalls     int
	reviewNote      string
	reviewOutcome   string
	reviewKey       string
	reviewDuplicate bool
	reviewErr       error
	caseErr         error
}

func (s *moderationStoreStub) BeginModerationPurgeCase(_ context.Context, guild, actor, channel, reason string,
	limit int, _ string) (nekodbv1.ModerationCase, bool, error) {
	s.beginCalls++
	if s.caseRecord.Number == 0 {
		s.caseRecord = nekodbv1.ModerationCase{Number: 7, GuildID: guild, ActorID: actor, TargetID: channel,
			Action: string(ActionPurge), Reason: reason, PurgeLimit: limit, Status: nekodbv1.ModerationCaseStatusPending}
	}
	return s.caseRecord, s.duplicate, nil
}

func (s *moderationStoreStub) ModerationHistory(_ context.Context, _ string, _ int) ([]nekodbv1.ModerationCase, error) {
	return append([]nekodbv1.ModerationCase(nil), s.history...), s.historyErr
}

func (s *moderationStoreStub) ModerationCase(_ context.Context, guild string, number uint64) (nekodbv1.ModerationCase, error) {
	if s.caseErr != nil {
		return nekodbv1.ModerationCase{}, s.caseErr
	}
	if s.caseRecord.GuildID != guild || s.caseRecord.Number != number {
		return nekodbv1.ModerationCase{}, errors.New("case not found")
	}
	return s.caseRecord, nil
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

func (s *moderationStoreStub) ResolveModerationCase(_ context.Context, guild, actor string, number uint64,
	outcome, note, key string) (nekodbv1.ModerationCase, bool, error) {
	s.reviewCalls++
	s.reviewNote, s.reviewOutcome, s.reviewKey = note, outcome, key
	if s.reviewErr != nil {
		return nekodbv1.ModerationCase{}, false, s.reviewErr
	}
	if s.caseRecord.Number == 0 {
		s.caseRecord = nekodbv1.ModerationCase{Number: number, GuildID: guild, ActorID: "111", TargetID: "222",
			Action: "kick", Status: nekodbv1.ModerationCaseStatusUnknown, CompletedAt: time.Now().UTC()}
	}
	s.caseRecord.ResolutionOutcome, s.caseRecord.ResolvedBy = outcome, actor
	s.caseRecord.ResolutionNote, s.caseRecord.ResolvedAt = note, time.Now().UTC()
	return s.caseRecord, s.reviewDuplicate, nil
}

type moderationDiscordStub struct {
	input       AuthorizationInput
	snapshotErr error
	performErr  error
	historyErr  error
	historyOK   bool
	snapshots   int
	performed   []DiscordAction
	purgeCount  int
	purgeErr    error
	auditEntry  string
	auditErr    error
	auditReads  int
}

func (s *moderationDiscordStub) Purge(_ context.Context, action DiscordAction) (int, error) {
	s.performed = append(s.performed, action)
	return s.purgeCount, s.purgeErr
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

func (s *moderationDiscordStub) FindModerationAuditEntry(_ context.Context, _, _ string,
	_ nekodbv1.ModerationCase) (string, error) {
	s.auditReads++
	return s.auditEntry, s.auditErr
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
	return AuthorizationInput{OwnerID: "900", Actor: Member{ID: "200", RoleIDs: []string{"mod"},
		HasChannelPermissions: true, ChannelPermissions: discordgo.PermissionManageMessages | discordgo.PermissionViewChannel},
		Bot: Member{ID: "800", RoleIDs: []string{"bot"},
			HasChannelPermissions: true, ChannelPermissions: discordgo.PermissionManageMessages | discordgo.PermissionViewChannel | discordgo.PermissionReadMessageHistory},
		Roles: []Role{{ID: "100", Position: 0},
			{ID: "member", Position: 1},
			{ID: "mod", Position: 2, Permissions: discordgo.PermissionKickMembers | discordgo.PermissionManageMessages | discordgo.PermissionViewChannel},
			{ID: "bot", Position: 3, Permissions: discordgo.PermissionKickMembers | discordgo.PermissionManageMessages |
				discordgo.PermissionViewChannel | discordgo.PermissionReadMessageHistory}},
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

func TestModerationResolutionIsPrivateAuthorizedAppendOnlyAndNeverRepeatsAction(t *testing.T) {
	store := &moderationStoreStub{caseRecord: nekodbv1.ModerationCase{Number: 7, GuildID: "100", ActorID: "111",
		TargetID: "222", Action: "kick", Status: nekodbv1.ModerationCaseStatusUnknown, CompletedAt: time.Now().UTC()}}
	discordAPI := &moderationDiscordStub{historyOK: true}
	service, err := NewService(store, discordAPI)
	if err != nil {
		t.Fatal(err)
	}
	invocation := commands.Invocation{GuildID: "100", UserID: "200", RequestID: "300", PrivateResponse: true}
	response, err := service.ExecuteModerationResolution(context.Background(), invocation, 7, "succeeded", "Verified Discord audit entry")
	if err != nil || !strings.Contains(response, "Original case status remains unknown") || !strings.Contains(response, "no Discord action was repeated") ||
		store.reviewCalls != 1 || store.reviewOutcome != "succeeded" || store.reviewNote != "Verified Discord audit entry" ||
		store.reviewKey == "" || len(discordAPI.performed) != 0 || discordAPI.snapshots != 0 {
		t.Fatalf("response=%q err=%v reviews=%d outcome=%q note=%q actions=%d snapshots=%d", response, err,
			store.reviewCalls, store.reviewOutcome, store.reviewNote, len(discordAPI.performed), discordAPI.snapshots)
	}
	public := invocation
	public.PrivateResponse = false
	response, err = service.ExecuteModerationResolution(context.Background(), public, 7, "failed", "public")
	if err != nil || !strings.Contains(response, "private slash") || store.reviewCalls != 1 {
		t.Fatalf("public review response=%q err=%v calls=%d", response, err, store.reviewCalls)
	}
	denied := &moderationDiscordStub{}
	deniedService, _ := NewService(store, denied)
	response, err = deniedService.ExecuteModerationResolution(context.Background(), invocation, 7, "failed", "denied")
	if err != nil || !strings.Contains(response, "couldn't verify") || store.reviewCalls != 1 {
		t.Fatalf("unauthorized review response=%q err=%v calls=%d", response, err, store.reviewCalls)
	}
	for _, invalid := range []struct {
		number        uint64
		outcome, note string
	}{{0, "succeeded", "valid evidence"}, {7, "unknown", "valid evidence"}, {7, "failed", ""}, {7, "failed", strings.Repeat("x", 513)}} {
		if _, err := service.ExecuteModerationResolution(context.Background(), invocation, invalid.number, invalid.outcome, invalid.note); err != nil ||
			store.reviewCalls != 1 {
			t.Fatalf("invalid review %+v called store=%d err=%v", invalid, store.reviewCalls, err)
		}
	}
	pendingStore := &moderationStoreStub{caseRecord: nekodbv1.ModerationCase{Number: 8, GuildID: "100", ActorID: "111",
		TargetID: "222", Action: "ban", Status: nekodbv1.ModerationCaseStatusPending}}
	pendingService, _ := NewService(pendingStore, discordAPI)
	pendingInvocation := invocation
	pendingInvocation.RequestID = "301"
	response, err = pendingService.ExecuteModerationResolution(context.Background(), pendingInvocation, 8, "failed", "No request was sent")
	if err != nil || !strings.Contains(response, "Original case status remains pending") || pendingStore.reviewCalls != 1 ||
		!pendingStore.caseRecord.CompletedAt.IsZero() || pendingStore.caseRecord.ResolvedAt.IsZero() {
		t.Fatalf("pending review response=%q err=%v store=%+v", response, err, pendingStore)
	}
}

func TestModerationReconciliationRequiresUniqueEvidenceAndOnlyAppendsSuccess(t *testing.T) {
	caseRecord := nekodbv1.ModerationCase{Number: 7, GuildID: "100", ActorID: "111", TargetID: "222",
		Action: "kick", Status: nekodbv1.ModerationCaseStatusUnknown, CompletedAt: time.Now().UTC()}
	store := &moderationStoreStub{caseRecord: caseRecord}
	discordAPI := &moderationDiscordStub{historyOK: true, auditEntry: "987654321098765432"}
	service, err := NewService(store, discordAPI)
	if err != nil {
		t.Fatal(err)
	}
	invocation := commands.Invocation{GuildID: "100", UserID: "200", RequestID: "300", PrivateResponse: true}
	response, err := service.ExecuteModerationReconciliation(context.Background(), invocation, 7)
	if err != nil || !strings.Contains(response, "reconciled") || !strings.Contains(response, discordAPI.auditEntry) ||
		store.reviewCalls != 1 || store.reviewOutcome != "succeeded" || !strings.Contains(store.reviewNote, discordAPI.auditEntry) ||
		store.reviewKey == "" || discordAPI.auditReads != 1 || len(discordAPI.performed) != 0 || discordAPI.snapshots != 0 {
		t.Fatalf("response=%q err=%v reviews=%d outcome=%q note=%q auditReads=%d actions=%d", response, err,
			store.reviewCalls, store.reviewOutcome, store.reviewNote, discordAPI.auditReads, len(discordAPI.performed))
	}

	for _, test := range []struct {
		name   string
		item   nekodbv1.ModerationCase
		api    *moderationDiscordStub
		public bool
	}{
		{name: "no unique match", item: caseRecord, api: &moderationDiscordStub{historyOK: true, auditErr: ErrUnresolved}},
		{name: "empty audit id", item: caseRecord, api: &moderationDiscordStub{historyOK: true}},
		{name: "unsupported warning", item: func() nekodbv1.ModerationCase { item := caseRecord; item.Action = "warn"; return item }(), api: &moderationDiscordStub{historyOK: true, auditEntry: "987654321098765432"}},
		{name: "already resolved", item: func() nekodbv1.ModerationCase {
			item := caseRecord
			item.ResolutionOutcome = "failed"
			item.ResolvedBy = "200"
			item.ResolutionNote = "human review"
			item.ResolvedAt = time.Now().UTC()
			return item
		}(), api: &moderationDiscordStub{historyOK: true, auditEntry: "987654321098765432"}},
		{name: "public invocation", item: caseRecord, api: &moderationDiscordStub{historyOK: true, auditEntry: "987654321098765432"}, public: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			candidateStore := &moderationStoreStub{caseRecord: test.item}
			candidateAPI := test.api
			candidateService, _ := NewService(candidateStore, candidateAPI)
			call := invocation
			if test.public {
				call.PrivateResponse = false
			}
			response, callErr := candidateService.ExecuteModerationReconciliation(context.Background(), call, 7)
			if callErr != nil || candidateStore.reviewCalls != 0 || len(candidateAPI.performed) != 0 {
				t.Fatalf("response=%q err=%v review calls=%d actions=%d", response, callErr, candidateStore.reviewCalls, len(candidateAPI.performed))
			}
		})
	}
	deniedStore := &moderationStoreStub{caseRecord: caseRecord}
	deniedAPI := &moderationDiscordStub{auditEntry: "987654321098765432"}
	deniedService, _ := NewService(deniedStore, deniedAPI)
	if _, err := deniedService.ExecuteModerationReconciliation(context.Background(), invocation, 7); err != nil ||
		deniedAPI.auditReads != 0 || deniedStore.reviewCalls != 0 {
		t.Fatalf("denied reconciliation made progress: err=%v audit=%d writes=%d", err, deniedAPI.auditReads, deniedStore.reviewCalls)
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

func TestServicePurgePersistsIntentAndNeverRepeatsDuplicate(t *testing.T) {
	store := &moderationStoreStub{}
	discordAPI := &moderationDiscordStub{input: authorizedModerationSnapshot(), purgeCount: 12}
	service, err := NewService(store, discordAPI)
	if err != nil {
		t.Fatal(err)
	}
	invocation := commands.Invocation{GuildID: "100", UserID: "200", RequestID: "300"}
	response, err := service.ExecutePurge(context.Background(), invocation, "400", 25, "cleanup")
	if err != nil || response != "Removed 12 recent messages and recorded the purge as case #7." {
		t.Fatalf("response=%q err=%v", response, err)
	}
	if store.beginCalls != 1 || len(discordAPI.performed) != 1 || discordAPI.performed[0].PurgeLimit != 25 ||
		discordAPI.performed[0].Action != ActionPurge || len(store.complete) != 1 ||
		store.complete[0] != string(nekodbv1.ModerationCaseStatusSucceeded) {
		t.Fatalf("begin=%d actions=%+v outcomes=%v", store.beginCalls, discordAPI.performed, store.complete)
	}
	store.duplicate = true
	response, err = service.ExecutePurge(context.Background(), invocation, "400", 25, "cleanup")
	if err != nil || response != "That action is already recorded as case #7. It was not repeated." || len(discordAPI.performed) != 1 {
		t.Fatalf("duplicate response=%q err=%v performed=%d", response, err, len(discordAPI.performed))
	}
}

func TestServicePurgeFailsClosedAndRecordsUncertainDelete(t *testing.T) {
	invocation := commands.Invocation{GuildID: "100", UserID: "200", RequestID: "301"}
	store := &moderationStoreStub{}
	input := authorizedModerationSnapshot()
	input.Actor.ChannelPermissions = 0
	deniedDiscord := &moderationDiscordStub{input: input}
	service, err := NewService(store, deniedDiscord)
	if err != nil {
		t.Fatal(err)
	}
	response, err := service.ExecutePurge(context.Background(), invocation, "400", 25, "cleanup")
	if err != nil || !strings.Contains(response, "couldn't verify") || store.beginCalls != 0 {
		t.Fatalf("denied response=%q err=%v begin=%d", response, err, store.beginCalls)
	}

	store = &moderationStoreStub{}
	uncertainDiscord := &moderationDiscordStub{input: authorizedModerationSnapshot(), purgeErr: ErrUnresolved}
	service, err = NewService(store, uncertainDiscord)
	if err != nil {
		t.Fatal(err)
	}
	response, err = service.ExecutePurge(context.Background(), invocation, "400", 25, "cleanup")
	if err != nil || !strings.Contains(response, "marked unknown") || len(store.complete) != 1 ||
		store.complete[0] != string(nekodbv1.ModerationCaseStatusUnknown) || len(uncertainDiscord.performed) != 1 {
		t.Fatalf("uncertain response=%q err=%v outcomes=%v performed=%d", response, err, store.complete, len(uncertainDiscord.performed))
	}
}

func TestDiscordGoPurgeUsesOnlyRecentMessagesAndValidatesGuildChannel(t *testing.T) {
	const guildID, channelID = "100000000000000001", "400000000000000004"
	var deleteIDs []string
	session, err := discordgo.New("Bot synthetic-test-token")
	if err != nil {
		t.Fatal(err)
	}
	session.Client = &http.Client{Transport: moderationRESTRoundTripper(func(request *http.Request) (*http.Response, error) {
		var status int
		body := "{}"
		switch {
		case request.Method == http.MethodGet && strings.HasSuffix(request.URL.Path, "/channels/"+channelID):
			status, body = http.StatusOK, `{"id":"`+channelID+`","guild_id":"`+guildID+`","type":0}`
		case request.Method == http.MethodGet && strings.HasSuffix(request.URL.Path, "/channels/"+channelID+"/messages"):
			now := time.Now().UTC().Format(time.RFC3339Nano)
			status, body = http.StatusOK, `[{"id":"500000000000000005","timestamp":"`+now+`"},{"id":"510000000000000005","timestamp":"`+now+`"},{"id":"600000000000000006","timestamp":"2000-01-01T00:00:00Z"}]`
		case request.Method == http.MethodPost && strings.HasSuffix(request.URL.Path, "/channels/"+channelID+"/messages/bulk-delete"):
			status = http.StatusNoContent
			data, readErr := io.ReadAll(request.Body)
			if readErr != nil {
				return nil, readErr
			}
			var payload struct {
				Messages []string `json:"messages"`
			}
			if err := json.Unmarshal(data, &payload); err != nil {
				return nil, err
			}
			deleteIDs = payload.Messages
		default:
			return nil, errors.New("unexpected Discord purge route")
		}
		return &http.Response{StatusCode: status, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body)), Request: request}, nil
	})}
	api, err := NewDiscordGoAPI(session)
	if err != nil {
		t.Fatal(err)
	}
	removed, err := api.Purge(context.Background(), DiscordAction{GuildID: guildID, TargetID: channelID,
		Action: ActionPurge, PurgeLimit: 25, CaseNumber: 4})
	if err != nil || removed != 2 || len(deleteIDs) != 2 || deleteIDs[0] != "500000000000000005" || deleteIDs[1] != "510000000000000005" {
		t.Fatalf("purge removed=%d deleteIDs=%v err=%v", removed, deleteIDs, err)
	}
}

func TestDiscordGoSnapshotAcceptsOnlyGuildTextChannelsForPurge(t *testing.T) {
	const guildID, actorID, botID, channelID = "100000000000000001", "200000000000000002", "300000000000000003", "400000000000000004"
	channelGuildID := guildID
	channelOverwrites := `[]`
	session, err := discordgo.New("Bot synthetic-test-token")
	if err != nil {
		t.Fatal(err)
	}
	session.Client = &http.Client{Transport: moderationRESTRoundTripper(func(request *http.Request) (*http.Response, error) {
		body := "{}"
		switch {
		case request.Method == http.MethodGet && strings.HasSuffix(request.URL.Path, "/guilds/"+guildID):
			body = `{"id":"` + guildID + `","owner_id":"900000000000000009"}`
		case request.Method == http.MethodGet && strings.HasSuffix(request.URL.Path, "/guilds/"+guildID+"/roles"):
			body = `[{"id":"` + guildID + `","position":0,"permissions":"0"},{"id":"700000000000000007","position":2,"permissions":"74752"},{"id":"800000000000000008","position":3,"permissions":"76800"}]`
		case request.Method == http.MethodGet && strings.HasSuffix(request.URL.Path, "/users/@me"):
			body = `{"id":"` + botID + `"}`
		case request.Method == http.MethodGet && strings.HasSuffix(request.URL.Path, "/guilds/"+guildID+"/members/"+actorID):
			body = `{"user":{"id":"` + actorID + `"},"roles":["700000000000000007"]}`
		case request.Method == http.MethodGet && strings.HasSuffix(request.URL.Path, "/guilds/"+guildID+"/members/"+botID):
			body = `{"user":{"id":"` + botID + `"},"roles":["800000000000000008"]}`
		case request.Method == http.MethodGet && strings.HasSuffix(request.URL.Path, "/channels/"+channelID):
			body = `{"id":"` + channelID + `","guild_id":"` + channelGuildID + `","type":0,"permission_overwrites":` + channelOverwrites + `}`
		default:
			return nil, errors.New("unexpected Discord authorization route")
		}
		return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body)), Request: request}, nil
	})}
	api, err := NewDiscordGoAPI(session)
	if err != nil {
		t.Fatal(err)
	}
	snapshot, err := api.Snapshot(context.Background(), guildID, actorID, channelID, ActionPurge)
	if err != nil || snapshot.Target.ID != channelID || snapshot.Action != ActionPurge || Authorize(snapshot) != nil {
		t.Fatalf("valid purge authorization snapshot=%+v err=%v", snapshot, err)
	}
	channelGuildID = "900000000000000009"
	if _, err := api.Snapshot(context.Background(), guildID, actorID, channelID, ActionPurge); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("foreign-guild channel was accepted: %v", err)
	}
	channelGuildID = guildID
	channelOverwrites = `[{"id":"700000000000000007","type":0,"deny":"8192","allow":"0"}]`
	snapshot, err = api.Snapshot(context.Background(), guildID, actorID, channelID, ActionPurge)
	if err != nil && !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("actor-denied channel snapshot returned unexpected error: %v", err)
	}
	if err == nil && Authorize(snapshot) == nil {
		t.Fatal("role overwrite denying Manage Messages was ignored for the moderator")
	}
	channelOverwrites = `[{"id":"800000000000000008","type":0,"deny":"8192","allow":"0"}]`
	snapshot, err = api.Snapshot(context.Background(), guildID, actorID, channelID, ActionPurge)
	if err != nil && !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("bot-denied channel snapshot returned unexpected error: %v", err)
	}
	if err == nil && Authorize(snapshot) == nil {
		t.Fatal("role overwrite denying Manage Messages was ignored for the bot")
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
