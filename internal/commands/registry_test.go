package commands

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Reina-Kousaka1/Neko-Tori/internal/catalog"
	"github.com/Reina-Kousaka1/Neko-Tori/internal/community"
	"github.com/Reina-Kousaka1/Neko-Tori/internal/persona"
	nekodbv1 "github.com/Reina-Kousaka1/NekoDB/protocol/v1"
)

func FuzzParsePrefix(f *testing.F) {
	f.Add("nya!ping")
	f.Add("<@123456789012345678> shop")
	f.Add("<@!123456789012345678> modmail reply 42 hello")
	f.Add("ordinary text")
	f.Fuzz(func(t *testing.T, content string) {
		if len(content) > 16<<10 {
			t.Skip()
		}
		name, arguments, matched := ParsePrefix(content, "123456789012345678")
		if matched && name == "" {
			t.Fatalf("matched parse returned an empty command: arguments=%v", arguments)
		}
		if IsBotMentionOnly(content, "123456789012345678") && matched {
			t.Fatal("mention-only input was also parsed as a command")
		}
	})
}

type healthStub struct{ err error }

func (s healthStub) Health(context.Context) error { return s.err }

type bountyCommandStub struct {
	lastAction, lastGuild, lastUser, lastDescription string
	lastID                                           string
	lastAmount                                       int64
}

func (s *bountyCommandStub) Health(context.Context) error { return nil }
func (s *bountyCommandStub) Bounty(_ context.Context, guildID, userID, action, bountyID, description string, amount int64,
	requestID, idempotencyKey string) (nekodbv1.BountyResult, bool, error) {
	s.lastAction, s.lastGuild, s.lastUser, s.lastID, s.lastDescription, s.lastAmount = action, guildID, userID, bountyID, description, amount
	if amount == 0 {
		amount = 75
	}
	return nekodbv1.BountyResult{Action: action, GuildID: guildID, BountyID: "0123456789abcdef", CreatorID: userID,
		Description: description, State: "open", Reward: amount, UpdatedAt: time.Now().UTC()}, false, nil
}

type giveawayCommandStub struct {
	action, guild, user, id, title string
	amount                         int64
}

func (s *giveawayCommandStub) Health(context.Context) error { return nil }
func (s *giveawayCommandStub) Giveaway(_ context.Context, guildID, userID, action, giveawayID, title string, amount int64,
	requestID, idempotencyKey string) (nekodbv1.GiveawayResult, bool, error) {
	s.action, s.guild, s.user, s.id, s.title, s.amount = action, guildID, userID, giveawayID, title, amount
	state, winner := "open", ""
	if action == "end" {
		state, winner = "complete", "32345678901234567"
	}
	return nekodbv1.GiveawayResult{Action: action, GuildID: guildID, GiveawayID: "0123456789abcdef", CreatorID: userID,
		Title: title, State: state, Reward: 250, Participants: 1, WinnerID: winner, UpdatedAt: time.Now().UTC(), DefinitionVersion: 1}, false, nil
}

type readinessStub struct{ err error }

func (s readinessStub) Health(context.Context) error { return nil }
func (s readinessStub) Ready(context.Context) error  { return s.err }

type storageStatsStub struct {
	stats *nekodbv1.StorageStats
	err   error
	calls int
}

func (s *storageStatsStub) Health(context.Context) error { return nil }
func (s *storageStatsStub) Readiness(context.Context) (*nekodbv1.StorageStats, error) {
	s.calls++
	return s.stats, s.err
}

type fashionCalendarStub struct {
	guildID string
	userID  string
	active  catalog.ActiveCollection
}

type socialCommandStub struct {
	consents []string
	actions  []string
	err      error
}

type socialMemberCheck struct{ allowedGuild, allowedUser string }

func (m *socialMemberCheck) IsGuildMember(_ context.Context, guildID, userID string) (bool, error) {
	return guildID == m.allowedGuild && userID == m.allowedUser, nil
}

func (s *socialCommandStub) Health(context.Context) error { return nil }
func (s *socialCommandStub) SetSocialConsent(_ context.Context, guildID, userID string, enabled bool, requestID string) (bool, error) {
	s.consents = append(s.consents, fmt.Sprintf("%s/%s/%t/%s", guildID, userID, enabled, requestID))
	return false, s.err
}
func (s *socialCommandStub) ApplySocialAction(_ context.Context, guildID, actorID, recipientID, action, requestID string) (bool, error) {
	s.actions = append(s.actions, fmt.Sprintf("%s/%s/%s/%s/%s", guildID, actorID, recipientID, action, requestID))
	return false, s.err
}

type relationshipCommandStub struct {
	items map[string]nekodbv1.RelationshipResult
	calls []string
	err   error
}

func (s *relationshipCommandStub) Health(context.Context) error { return nil }
func (s *relationshipCommandStub) Relationship(_ context.Context, guildID, userID, recipientID, action, requestID string) (nekodbv1.RelationshipResult, bool, bool, error) {
	s.calls = append(s.calls, strings.Join([]string{guildID, userID, recipientID, action, requestID}, "/"))
	if s.err != nil {
		return nekodbv1.RelationshipResult{}, false, false, s.err
	}
	key := guildID + "/" + userID
	if action == "propose" {
		item := nekodbv1.RelationshipResult{ID: "synthetic-id", GuildID: guildID, ProposerID: userID, RecipientID: recipientID,
			Status: "pending", ProposedAt: time.Unix(1_800_000_000, 0).UTC()}
		s.items[guildID+"/"+userID], s.items[guildID+"/"+recipientID] = item, item
		return item, true, false, nil
	}
	item, found := s.items[key]
	if !found {
		return nekodbv1.RelationshipResult{}, false, false, nil
	}
	switch action {
	case "get":
		return item, true, false, nil
	case "accept":
		item.Status, item.RespondedAt = "married", time.Unix(1_800_000_001, 0).UTC()
		s.items[guildID+"/"+item.ProposerID], s.items[guildID+"/"+item.RecipientID] = item, item
	case "divorce":
		item.Status, item.EndedAt = "divorced", time.Unix(1_800_000_002, 0).UTC()
		delete(s.items, guildID+"/"+item.ProposerID)
		delete(s.items, guildID+"/"+item.RecipientID)
	}
	return item, true, false, nil
}

func TestSocialCommandsUseSharedPrefixAndMentionDispatchAndFailClosed(t *testing.T) {
	const actorID = "123456789012345678"
	const recipientID = "223456789012345678"
	database := &socialCommandStub{}
	registry, err := DefaultRegistry(database)
	if err != nil {
		t.Fatal(err)
	}
	definition, ok := registry.Definition("social")
	if !ok || !definition.Ephemeral || len(definition.Subcommands) != 5 {
		t.Fatalf("social command definition=%+v present=%v", definition, ok)
	}
	ctx := WithInvocation(context.Background(), Invocation{GuildID: "guild-1", UserID: actorID, RequestID: "request-1"})
	for _, input := range []struct{ content, botID string }{{"nya!social consent on", "bot"}, {"<@bot> social consent off", "bot"}} {
		name, args, matched := ParsePrefix(input.content, input.botID)
		response, found, err := registry.Execute(ctx, name, args)
		if !matched || !found || err != nil || !strings.Contains(response, "preference has been saved") {
			t.Fatalf("social consent dispatch %q => response=%q found=%v matched=%v err=%v", input.content, response, found, matched, err)
		}
	}
	if len(database.consents) != 2 || database.consents[0] != "guild-1/"+actorID+"/true/request-1" || database.consents[1] != "guild-1/"+actorID+"/false/request-1" {
		t.Fatalf("consent calls=%v", database.consents)
	}
	_, args, matched := ParsePrefix("nya!social hug <@!"+recipientID+">", "bot")
	if !matched {
		t.Fatal("social action prefix did not parse")
	}
	response, found, err := registry.Execute(ctx, "social", args)
	if err != nil || !found || !strings.Contains(response, "current member") || len(database.actions) != 0 {
		t.Fatalf("social action without verifier response=%q found=%v actions=%v err=%v", response, found, database.actions, err)
	}
	memberCtx := WithInvocation(context.Background(), Invocation{GuildID: "guild-1", UserID: actorID, RequestID: "request-2",
		GuildMemberCheck: &socialMemberCheck{allowedGuild: "guild-1", allowedUser: recipientID}})
	response, found, err = registry.Execute(memberCtx, "social", args)
	if err != nil || !found || response != "A hug was shared warmly." || len(database.actions) != 1 ||
		database.actions[0] != "guild-1/"+actorID+"/"+recipientID+"/hug/request-2" {
		t.Fatalf("verified social action response=%q found=%v actions=%v err=%v", response, found, database.actions, err)
	}
	outsideGuildCtx := WithInvocation(context.Background(), Invocation{GuildID: "guild-1", UserID: actorID, RequestID: "request-3",
		GuildMemberCheck: &socialMemberCheck{allowedGuild: "other-guild", allowedUser: recipientID}})
	response, _, err = registry.Execute(outsideGuildCtx, "social", args)
	if err != nil || !strings.Contains(response, "couldn't verify") || len(database.actions) != 1 {
		t.Fatalf("unverified social recipient response=%q actions=%v err=%v", response, database.actions, err)
	}
}

func TestRelationshipCommandsRequireGuildMembershipAndRecipientConsent(t *testing.T) {
	const guildID = "123456789012345678"
	const proposerID = "223456789012345678"
	const recipientID = "323456789012345678"
	database := &relationshipCommandStub{items: make(map[string]nekodbv1.RelationshipResult)}
	registry, err := DefaultRegistry(database)
	if err != nil {
		t.Fatal(err)
	}
	marry, ok := registry.Definition("marry")
	if !ok || !marry.Ephemeral || len(marry.Subcommands) != 4 || marry.Subcommands[0].Name != "propose" ||
		len(marry.Subcommands[0].Options) != 1 || marry.Subcommands[0].Options[0].Type != OptionUser {
		t.Fatalf("marry definition=%+v present=%v", marry, ok)
	}
	if definition, ok := registry.Definition("marriage"); !ok || !definition.Ephemeral {
		t.Fatalf("marriage status command missing or public: %+v present=%v", definition, ok)
	}
	proposerCtx := WithInvocation(context.Background(), Invocation{GuildID: guildID, UserID: proposerID, RequestID: "proposal-request",
		GuildMemberCheck: &socialMemberCheck{allowedGuild: guildID, allowedUser: recipientID}})
	name, args, matched := ParsePrefix("nya!marry propose <@!"+recipientID+">", "bot")
	response, handled, err := registry.Execute(proposerCtx, name, args)
	if !matched || !handled || err != nil || !strings.Contains(response, "must accept") {
		t.Fatalf("proposal response=%q handled=%v matched=%v err=%v", response, handled, matched, err)
	}
	if len(database.calls) != 1 || !strings.Contains(database.calls[0], guildID+"/"+proposerID+"/"+recipientID+"/propose/proposal-request") {
		t.Fatalf("proposal calls=%v", database.calls)
	}
	outsider := WithInvocation(context.Background(), Invocation{GuildID: guildID, UserID: proposerID, RequestID: "unverified-proposal"})
	response, handled, err = registry.Execute(outsider, "marry", []string{"propose", recipientID})
	if err != nil || !handled || !strings.Contains(response, "current member") || len(database.calls) != 1 {
		t.Fatalf("unverified proposal response=%q handled=%v calls=%v err=%v", response, handled, database.calls, err)
	}
	recipientCtx := WithInvocation(context.Background(), Invocation{GuildID: guildID, UserID: recipientID, RequestID: "accept-request"})
	response, handled, err = registry.Execute(recipientCtx, "marry", []string{"accept"})
	if err != nil || !handled || !strings.Contains(response, "now active") {
		t.Fatalf("accept response=%q handled=%v err=%v", response, handled, err)
	}
	response, handled, err = registry.Execute(recipientCtx, "marriage", nil)
	if err != nil || !handled || !strings.Contains(response, "active in this server") {
		t.Fatalf("status response=%q handled=%v err=%v", response, handled, err)
	}
	response, handled, err = registry.Execute(recipientCtx, "divorce", nil)
	if err != nil || !handled || !strings.Contains(response, "relationship has ended") {
		t.Fatalf("divorce response=%q handled=%v err=%v", response, handled, err)
	}
}

func (s *fashionCalendarStub) Health(context.Context) error { return nil }
func (s *fashionCalendarStub) CurrentCollection(_ context.Context, guildID, userID string) (catalog.ActiveCollection, error) {
	s.guildID, s.userID = guildID, userID
	return s.active, nil
}

func TestFashionCollectionCommandUsesSharedDispatchAndGuildScope(t *testing.T) {
	database := &fashionCalendarStub{active: catalog.ActiveCollection{GuildID: "guild-7", CollectionID: "frosted",
		Name: "Frosted Bells", LocalDate: "2026-01-02", TimeZone: "Europe/Berlin", Season: "winter", Segment: "night",
		EvaluatedAt: time.Date(2026, time.January, 2, 3, 0, 0, 0, time.UTC)}}
	registry, err := DefaultRegistry(database)
	if err != nil {
		t.Fatal(err)
	}
	definition, ok := registry.Definition("collection")
	if !ok || !definition.Ephemeral || len(definition.Options) != 0 {
		t.Fatalf("collection definition=%+v present=%v", definition, ok)
	}
	ctx := WithInvocation(context.Background(), Invocation{GuildID: "guild-7", UserID: "user-9"})
	name, args, matched := ParsePrefix("nya!collection", "bot")
	response, found, err := registry.Execute(ctx, name, args)
	if !matched || !found || err != nil || !strings.Contains(response, "Frosted Bells") ||
		!strings.Contains(response, "2026-01-02 · Europe/Berlin") || !strings.Contains(response, "Time of day: night") ||
		database.guildID != "guild-7" || database.userID != "user-9" {
		t.Fatalf("collection command response=%q found=%v matched=%v err=%v scope=(%q,%q)", response, found, matched,
			err, database.guildID, database.userID)
	}
}

type nailWardrobeStub struct {
	items      []catalog.WardrobeItem
	setSlot    string
	setItemID  string
	setRequest string
	setErr     error
	duplicate  bool
}

func (s *nailWardrobeStub) Health(context.Context) error { return nil }
func (s *nailWardrobeStub) Wardrobe(context.Context, string, string) ([]catalog.WardrobeItem, error) {
	return append([]catalog.WardrobeItem(nil), s.items...), nil
}
func (s *nailWardrobeStub) SetWardrobeSlot(_ context.Context, _, _, slot, itemID, requestID string) (catalog.WardrobeItem, bool, error) {
	s.setSlot, s.setItemID, s.setRequest = slot, itemID, requestID
	if s.setErr != nil {
		return catalog.WardrobeItem{}, false, s.setErr
	}
	if itemID == "" {
		s.items = nil
		return catalog.WardrobeItem{Slot: slot}, s.duplicate, nil
	}
	item := catalog.WardrobeItem{Slot: slot, ItemID: itemID, Name: "Moonlit Nails"}
	s.items = []catalog.WardrobeItem{item}
	return item, s.duplicate, nil
}

type notOwnedStub struct{}

func (notOwnedStub) Error() string        { return "not owned" }
func (notOwnedStub) IsItemNotOwned() bool { return true }

func TestNailStudioCommandsUseGuildScopedWardrobeAndStableRequestID(t *testing.T) {
	database := &nailWardrobeStub{}
	registry, err := DefaultRegistry(database)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"nails", "nail-set", "nail-clear"} {
		definition, ok := registry.Definition(name)
		if !ok || !definition.Ephemeral {
			t.Fatalf("nail command %q definition=%+v present=%v", name, definition, ok)
		}
	}
	ctx := WithInvocation(context.Background(), Invocation{GuildID: "guild-7", UserID: "user-9", RequestID: "interaction-51"})
	name, args, matched := ParsePrefix("nya!nail-set moonlit", "bot")
	if !matched || name != "nail-set" || !reflect.DeepEqual(args, []string{"moonlit"}) {
		t.Fatalf("prefix parse name=%q args=%v matched=%v", name, args, matched)
	}
	response, found, err := registry.Execute(ctx, name, args)
	if err != nil || !found || response != "Your nails now feature **Moonlit Nails**. Lovely choice." ||
		database.setSlot != "nails" || database.setItemID != "moonlit" || database.setRequest != "interaction-51" {
		t.Fatalf("set response=%q found=%v err=%v call=(%q,%q,%q)", response, found, err,
			database.setSlot, database.setItemID, database.setRequest)
	}
	response, found, err = registry.Execute(ctx, "nails", nil)
	if err != nil || !found || response != "Your current nail design is **Moonlit Nails** (`moonlit`)." {
		t.Fatalf("view response=%q found=%v err=%v", response, found, err)
	}
	database.setErr = notOwnedStub{}
	response, found, err = registry.Execute(ctx, "nail-set", []string{"unowned"})
	if err != nil || !found || response != "You need to own that nail design in this server before wearing it." {
		t.Fatalf("ownership response=%q found=%v err=%v", response, found, err)
	}
	database.setErr = nil
	response, found, err = registry.Execute(ctx, "nail-clear", nil)
	if err != nil || !found || response != "Your nail design is clear and ready for another look." ||
		database.setSlot != "nails" || database.setItemID != "" {
		t.Fatalf("clear response=%q found=%v err=%v call=(%q,%q)", response, found, err, database.setSlot, database.setItemID)
	}
}

type musicStub struct {
	called     bool
	invocation Invocation
	action     string
	args       []string
}

func (s *musicStub) ExecuteMusic(_ context.Context, invocation Invocation, action string, args []string) (string, error) {
	s.called, s.invocation, s.action, s.args = true, invocation, action, args
	return "music ok", nil
}

func TestMusicCommandsShareRegistryAndPassInvocation(t *testing.T) {
	registry := NewRegistry()
	executor := &musicStub{}
	if err := registry.RegisterMusicCommands(executor); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"play", "skip", "stop", "pause", "resume", "queue", "nowplaying", "leave", "volume",
		"shuffle", "repeat", "seek", "remove", "move", "clear"} {
		if _, ok := registry.Definition(name); !ok {
			t.Errorf("music command %q is missing", name)
		}
	}
	invocation := Invocation{GuildID: "guild", UserID: "user", RequestID: "request", VoiceChannelID: "voice"}
	name, args, matched := ParsePrefix("nya!play gentle song", "bot")
	if !matched || name != "play" {
		t.Fatalf("prefix parse name=%q matched=%v", name, matched)
	}
	response, found, err := registry.Execute(WithInvocation(context.Background(), invocation), name, args)
	if err != nil || !found || response != "music ok" || !executor.called || executor.invocation != invocation ||
		executor.action != "play" || !reflect.DeepEqual(executor.args, []string{"gentle song"}) {
		t.Fatalf("music invocation response=%q found=%v err=%v executor=%+v", response, found, err, executor)
	}
}

func TestMusicCommandsValidateBeforeCallingExecutor(t *testing.T) {
	registry := NewRegistry()
	executor := &musicStub{}
	if err := registry.RegisterMusicCommands(executor); err != nil {
		t.Fatal(err)
	}
	ctx := WithInvocation(context.Background(), Invocation{GuildID: "guild", UserID: "user"})
	for _, test := range []struct {
		name string
		args []string
	}{
		{name: "play"}, {name: "play", args: []string{"a\nmalicious query"}},
		{name: "volume", args: []string{"101"}}, {name: "volume", args: []string{"loud"}},
		{name: "skip", args: []string{"unexpected"}},
	} {
		executor.called = false
		_, found, err := registry.Execute(ctx, test.name, test.args)
		if err != nil || !found || executor.called {
			t.Errorf("invalid %s args %q reached executor: found=%v err=%v", test.name, test.args, found, err)
		}
	}
}

type economyStub struct {
	cooldown, conflict bool
	err                error
}

func (economyStub) Health(context.Context) error { return nil }
func (s economyStub) Daily(context.Context, string, string, string) (int64, int64, uint64, bool, error) {
	if s.cooldown {
		return 0, 0, 0, false, cooldownStub{}
	}
	if s.conflict {
		return 0, 0, 0, false, conflictStub{}
	}
	if s.err != nil {
		return 0, 0, 0, false, s.err
	}
	return 100, 250, 3, false, nil
}
func (economyStub) Balance(context.Context, string, string) (int64, error) { return 250, nil }

type cooldownStub struct{}

func (cooldownStub) Error() string    { return "cooldown" }
func (cooldownStub) IsCooldown() bool { return true }

type conflictStub struct{}

func (conflictStub) Error() string               { return "transaction conflict" }
func (conflictStub) IsTransactionConflict() bool { return true }

type insufficientFundsStub struct{}

func (insufficientFundsStub) Error() string             { return "insufficient synthetic funds" }
func (insufficientFundsStub) IsInsufficientFunds() bool { return true }

type remoteCodeStub string

func (e remoteCodeStub) Error() string     { return string(e) }
func (e remoteCodeStub) ErrorCode() string { return string(e) }

type rewardStub struct {
	cooldown bool
	conflict bool
	err      error
	kind     string
	guild    string
	user     string
	key      string
}

type gatheringStub struct {
	kind, guild, user, key string
	outcome                string
	amount, balance        int64
	duplicate              bool
	cooldown, conflict     bool
	err                    error
}

type robStub struct {
	result    nekodbv1.RobResult
	duplicate bool
	err       error
	guild     string
	actor     string
	target    string
	key       string
}

type treeWaterStub struct {
	count      int64
	duplicate  bool
	err        error
	guild, key string
}

func (*treeWaterStub) Health(context.Context) error { return nil }
func (s *treeWaterStub) WaterTreeCount(_ context.Context, guild, key string) (int64, bool, error) {
	s.guild, s.key = guild, key
	return s.count, s.duplicate, s.err
}

func (*robStub) Health(context.Context) error { return nil }
func (s *robStub) Rob(_ context.Context, guild, actor, target, key string) (nekodbv1.RobResult, bool, error) {
	s.guild, s.actor, s.target, s.key = guild, actor, target, key
	return s.result, s.duplicate, s.err
}

type slotsStub struct {
	spin      nekodbv1.SlotsResult
	duplicate bool
	err       error
	guild     string
	user      string
	bet       int64
	key       string
}

type coinflipStub struct {
	flip                     nekodbv1.CoinflipResult
	duplicate                bool
	err                      error
	guild, user, choice, key string
	bet                      int64
}

type coinflipRemoteError string

func (e coinflipRemoteError) Error() string     { return string(e) }
func (e coinflipRemoteError) ErrorCode() string { return string(e) }

func (*coinflipStub) Health(context.Context) error { return nil }
func (s *coinflipStub) Coinflip(_ context.Context, guild, user, choice string, bet int64, key string) (nekodbv1.CoinflipResult, bool, error) {
	s.guild, s.user, s.choice, s.bet, s.key = guild, user, choice, bet, key
	return s.flip, s.duplicate, s.err
}

type rpsStub struct {
	result      nekodbv1.RockPaperScissorsResult
	duplicate   bool
	err         error
	guild, user string
	choice, key string
	bet         int64
}

func (*rpsStub) Health(context.Context) error { return nil }
func (s *rpsStub) RockPaperScissors(_ context.Context, guild, user, choice string, bet int64, key string) (nekodbv1.RockPaperScissorsResult, bool, error) {
	s.guild, s.user, s.choice, s.bet, s.key = guild, user, choice, bet, key
	return s.result, s.duplicate, s.err
}

type cratesStub struct {
	result    nekodbv1.CrateOpenResult
	duplicate bool
	err       error
	amount    int64
	guild     string
	user      string
	key       string
}

func (*cratesStub) Health(context.Context) error { return nil }

func (s *cratesStub) OpenCrates(_ context.Context, guild, user string, amount int64, key string) (nekodbv1.CrateOpenResult, bool, error) {
	s.guild, s.user, s.amount, s.key = guild, user, amount, key
	return s.result, s.duplicate, s.err
}

func (*slotsStub) Health(context.Context) error { return nil }

func (s *slotsStub) Slots(_ context.Context, guild, user string, bet int64, key string) (nekodbv1.SlotsResult, bool, error) {
	s.guild, s.user, s.bet, s.key = guild, user, bet, key
	return s.spin, s.duplicate, s.err
}

func (s *gatheringStub) Health(context.Context) error { return nil }
func (s *gatheringStub) GatheringReward(_ context.Context, kind, guild, user, key string) (string, int64, int64, bool, error) {
	s.kind, s.guild, s.user, s.key = kind, guild, user, key
	if s.cooldown {
		return "", 0, 0, false, cooldownStub{}
	}
	if s.conflict {
		return "", 0, 0, false, conflictStub{}
	}
	if s.err != nil {
		return "", 0, 0, false, s.err
	}
	return s.outcome, s.amount, s.balance, s.duplicate, nil
}

type errorCodeStub string

func (e errorCodeStub) Error() string     { return string(e) }
func (e errorCodeStub) ErrorCode() string { return string(e) }

func TestSafeEconomyErrorClassNeverUsesUntrustedRemoteText(t *testing.T) {
	if got := safeEconomyErrorClass(errorCodeStub("DISABLED")); got != "DISABLED" {
		t.Fatalf("known error class=%q", got)
	}
	if got := safeEconomyErrorClass(errorCodeStub("secret-user-data")); got != "remote_error" {
		t.Fatalf("unrecognized remote error class=%q", got)
	}
	if got := safeEconomyErrorClass(context.DeadlineExceeded); got != "timeout" {
		t.Fatalf("deadline error class=%q", got)
	}
}

type profileStub struct {
	balance int64
	streak  uint64
	guild   string
	user    string
}

type bankStub struct {
	wallet, bank int64
	action       string
	amount       int64
	key          string
	duplicate    bool
	err          error
}

type loanStub struct {
	result    nekodbv1.LoanResult
	duplicate bool
	err       error
	action    string
	amount    int64
	request   string
	key       string
}

type loanRemoteError string

func (e loanRemoteError) Error() string     { return string(e) }
func (e loanRemoteError) ErrorCode() string { return string(e) }

func (s *loanStub) Health(context.Context) error { return nil }
func (s *loanStub) Loan(_ context.Context, guild, user, action string, amount int64, request, key string) (nekodbv1.LoanResult, bool, error) {
	s.action, s.amount, s.request, s.key = action, amount, request, key
	if s.err != nil {
		return nekodbv1.LoanResult{}, false, s.err
	}
	result := s.result
	result.Action, result.GuildID, result.UserID = action, guild, user
	result.Amount = amount
	return result, s.duplicate, nil
}

func (s *bankStub) Health(context.Context) error { return nil }
func (s *bankStub) Profile(context.Context, string, string) (int64, uint64, error) {
	return s.wallet, 2, nil
}
func (s *bankStub) Bank(_ context.Context, guild, user, action string, amount int64, key string) (int64, int64, bool, error) {
	s.action, s.amount, s.key = action, amount, key
	if s.err != nil {
		return 0, 0, false, s.err
	}
	if !s.duplicate {
		if action == "deposit" {
			s.wallet -= amount
			s.bank += amount
		} else {
			s.wallet += amount
			s.bank -= amount
		}
	}
	return s.wallet, s.bank, s.duplicate, nil
}
func (s *bankStub) BankProgress(context.Context, string, string) (int64, int64, uint64, int64, uint64, error) {
	return s.wallet, s.bank, 2, 30, 2, nil
}

func (s *profileStub) Health(context.Context) error { return nil }
func (s *profileStub) Profile(_ context.Context, guild, user string) (int64, uint64, error) {
	s.guild, s.user = guild, user
	return s.balance, s.streak, nil
}

func (s *rewardStub) Health(context.Context) error { return nil }
func (s *rewardStub) Reward(_ context.Context, kind, guild, user, key string) (int64, int64, bool, error) {
	s.kind, s.guild, s.user, s.key = kind, guild, user, key
	if s.cooldown {
		return 0, 0, false, cooldownStub{}
	}
	if s.conflict {
		return 0, 0, false, conflictStub{}
	}
	if s.err != nil {
		return 0, 0, false, s.err
	}
	return 500, 500, false, nil
}

type transferStub struct {
	insufficient bool
	conflict     bool
	err          error
	called       bool
	guild        string
	sender       string
	recipient    string
	amount       int64
	key          string
}

type economyHistoryStub struct {
	calls  int
	guild  string
	user   string
	cursor string
	limit  int
	page   catalog.EconomyHistoryPage
	err    error
}

type walletAuditStub struct {
	report nekodbv1.EconomyAudit
	calls  int
	guild  string
	user   string
	err    error
}

func (s *walletAuditStub) ReconcileWallet(_ context.Context, guild, user string) (nekodbv1.EconomyAudit, error) {
	s.calls++
	s.guild, s.user = guild, user
	return s.report, s.err
}

func (s *walletAuditStub) Health(context.Context) error { return nil }

func (s *economyHistoryStub) Health(context.Context) error { return nil }
func (s *economyHistoryStub) HistoryPage(_ context.Context, guild, user, cursor string, limit int) (catalog.EconomyHistoryPage, error) {
	s.calls++
	s.guild, s.user, s.cursor, s.limit = guild, user, cursor, limit
	return s.page, s.err
}

func (transferStub) Health(context.Context) error { return nil }
func (transferStub) Daily(context.Context, string, string, string) (int64, int64, uint64, bool, error) {
	return 100, 100, 1, false, nil
}
func (transferStub) Balance(context.Context, string, string) (int64, error) { return 100, nil }
func (s *transferStub) Transfer(_ context.Context, guild, sender, recipient string, amount int64, key string) (int64, int64, bool, error) {
	s.called, s.guild, s.sender, s.recipient, s.amount, s.key = true, guild, sender, recipient, amount, key
	if s.insufficient {
		return 0, 0, false, insufficientStub{}
	}
	if s.conflict {
		return 0, 0, false, conflictStub{}
	}
	if s.err != nil {
		return 0, 0, false, s.err
	}
	return 75, 25, false, nil
}

type insufficientStub struct{}

func (insufficientStub) Error() string             { return "insufficient" }
func (insufficientStub) IsInsufficientFunds() bool { return true }

func TestPrefixAndMentionUseSharedCommandNames(t *testing.T) {
	tests := []struct {
		content string
		name    string
		args    []string
		matched bool
	}{
		{"nya!ping", "ping", nil, true},
		{" nya!db-health now ", "db-health", []string{"now"}, true},
		{"<@123> ping", "ping", nil, true},
		{"<@!123> DB-HEALTH", "db-health", nil, true},
		{"<@124> ping", "", nil, false},
		{"unrelated", "", nil, false},
		{"nya!", "", nil, false},
		{"j!ping", "", nil, false},
	}
	for _, test := range tests {
		name, args, matched := ParsePrefix(test.content, "123")
		if name != test.name || !reflect.DeepEqual(args, test.args) || matched != test.matched {
			t.Errorf("ParsePrefix(%q)=(%q,%v,%v)", test.content, name, args, matched)
		}
	}
}

type marketplaceCommandStub struct {
	result nekodbv1.CommandResult
	err    error
	calls  []marketplaceCommandCall
}

type marketplaceCommandCall struct {
	guild, user, action, cursor, item, listing, requestID, idempotency string
	quantity, price                                                    int64
}

func (s *marketplaceCommandStub) Health(context.Context) error { return nil }
func (s *marketplaceCommandStub) Marketplace(_ context.Context, guild, user, action, cursor, item, listing string,
	quantity, price int64, requestID, idempotency string) (nekodbv1.CommandResult, error) {
	s.calls = append(s.calls, marketplaceCommandCall{guild: guild, user: user, action: action, cursor: cursor, item: item,
		listing: listing, quantity: quantity, price: price, requestID: requestID, idempotency: idempotency})
	return s.result, s.err
}

func TestMarketplaceCommandsUseGuildScopeAndStableInvocationID(t *testing.T) {
	const listingID = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	database := &marketplaceCommandStub{result: nekodbv1.CommandResult{
		Name: "market", Kind: "economy.marketplace.v1",
		MarketListing: &nekodbv1.MarketListingResult{Listing: nekodbv1.MarketListing{ID: listingID,
			GuildID: "223456789012345678", SellerID: "323456789012345678", ItemID: "moon-bow", Name: "Moon Bow",
			UnitPrice: 15, Quantity: 2, CreatedAt: time.Now().UTC()}},
	}}
	registry, err := DefaultRegistry(database)
	if err != nil {
		t.Fatal(err)
	}
	definition, ok := registry.Definition("market")
	if !ok || !definition.Ephemeral || len(definition.Subcommands) != 4 {
		t.Fatalf("market definition=%+v present=%v", definition, ok)
	}
	ctx := WithInvocation(context.Background(), Invocation{GuildID: "223456789012345678", UserID: "323456789012345678", RequestID: "request-1"})
	for _, content := range []string{"nya!market list moon-bow 2 15", "<@!bot> market list moon-bow 2 15"} {
		name, args, matched := ParsePrefix(content, "bot")
		response, found, executeErr := registry.Execute(ctx, name, args)
		if !matched || !found || executeErr != nil || !strings.Contains(response, "held safely in marketplace escrow") {
			t.Fatalf("market dispatch %q => response=%q found=%v matched=%v err=%v", content, response, found, matched, executeErr)
		}
	}
	if len(database.calls) != 2 {
		t.Fatalf("market calls=%+v", database.calls)
	}
	for _, call := range database.calls {
		if call.guild != "223456789012345678" || call.user != "323456789012345678" || call.action != "list" ||
			call.item != "moon-bow" || call.quantity != 2 || call.price != 15 || call.requestID != "request-1" ||
			call.idempotency != "market-request-1" {
			t.Fatalf("market call was not guild scoped/idempotent: %+v", call)
		}
	}
	response, found, executeErr := registry.Execute(context.Background(), "market", []string{"list", "moon-bow", "2", "15"})
	if executeErr != nil || !found || !strings.Contains(response, "available only inside a server") || len(database.calls) != 2 {
		t.Fatalf("guildless market invocation response=%q found=%v calls=%d err=%v", response, found, len(database.calls), executeErr)
	}
}

type stockMarketCommandStub struct {
	err   error
	calls []struct {
		guild, user, action, asset, requestID, idempotency string
		shares                                             int64
	}
}

type cryptoCommandStub struct {
	action, guild, user, asset, requestID, idempotency string
	units                                              int64
	err                                                error
}

func (s *cryptoCommandStub) Health(context.Context) error { return nil }
func (s *cryptoCommandStub) CryptoMarket(_ context.Context, guild, user, action, asset string, units int64,
	requestID, idempotency string) (nekodbv1.CommandResult, error) {
	s.action, s.guild, s.user, s.asset, s.units, s.requestID, s.idempotency = action, guild, user, asset, units, requestID, idempotency
	if s.err != nil {
		return nekodbv1.CommandResult{}, s.err
	}
	market := &nekodbv1.CryptoMarketResult{Action: action, GuildID: guild, UserID: user,
		TransactedAt: time.Now().UTC(), DefinitionVersion: 1}
	switch action {
	case "market":
		market.Quotes = []nekodbv1.CryptoQuote{{AssetID: "moonstone", Name: "Moonstone", PriceNekoCoins: 20}}
	case "wallet":
		market.NekoCoinBalance = 100
		market.Holdings = []nekodbv1.CryptoHolding{{AssetID: "moonstone", Name: "Moonstone", Units: 3}}
	case "buy", "sell":
		market.AssetID, market.Units, market.UnitPrice, market.Total, market.NekoCoinBalance, market.Holding = asset, units, 20, 20*units, 40, 3
	}
	return nekodbv1.CommandResult{Name: "crypto", Kind: "economy.crypto.v1", CryptoMarket: market}, nil
}

func TestCryptoReportsMissingOrDisabledNekoDBDefinition(t *testing.T) {
	for _, code := range []string{"NOT_FOUND", "DISABLED"} {
		database := &cryptoCommandStub{err: errorCodeStub(code)}
		registry, err := DefaultRegistry(database)
		if err != nil {
			t.Fatal(err)
		}
		ctx := WithInvocation(context.Background(), Invocation{GuildID: "223456789012345678", UserID: "323456789012345678", RequestID: "crypto-config-check"})
		response, found, err := registry.Execute(ctx, "crypto", []string{"market"})
		if err != nil || !found || !strings.Contains(response, "not configured or enabled") || database.action != "market" {
			t.Fatalf("code=%s response=%q found=%v err=%v adapter=%+v", code, response, found, err, database)
		}
	}
}

func TestCryptoTradeReportsKnownTransactionConflictPrecisely(t *testing.T) {
	response := cryptoFailure(errorCodeStub("TRANSACTION_CONFLICT"))
	if !strings.Contains(response, "database update conflict") || !strings.Contains(response, "Retry the same interaction") ||
		!strings.Contains(response, "no trade was recorded") {
		t.Fatalf("transaction conflict response=%q", response)
	}
	if got := safeEconomyErrorClass(errorCodeStub("TRANSACTION_CONFLICT")); got != "TRANSACTION_CONFLICT" {
		t.Fatalf("safe transaction conflict log class=%q", got)
	}
}

func TestCryptoCommandsUseSharedRoutingAndSeparateVirtualAssets(t *testing.T) {
	database := &cryptoCommandStub{}
	registry, err := DefaultRegistry(database)
	if err != nil {
		t.Fatal(err)
	}
	definition, ok := registry.Definition("crypto")
	if !ok || !definition.Ephemeral || len(definition.Subcommands) != 4 {
		t.Fatalf("crypto definition=%+v present=%v", definition, ok)
	}
	if got := helpCategoryFor("crypto"); got != "economy" {
		t.Fatalf("crypto help category=%q, want economy", got)
	}
	ctx := WithInvocation(context.Background(), Invocation{GuildID: "223456789012345678", UserID: "323456789012345678", RequestID: "interaction-17"})
	for _, content := range []string{"nya!crypto market", "<@!bot> crypto market"} {
		name, args, matched := ParsePrefix(content, "bot")
		response, found, executeErr := registry.Execute(ctx, name, args)
		if !matched || !found || executeErr != nil || !strings.Contains(response, "no real-world value") && !strings.Contains(response, "Moonstone") {
			t.Fatalf("market %q: response=%q found=%v matched=%v err=%v", content, response, found, matched, executeErr)
		}
	}
	response, found, err := registry.Execute(ctx, "crypto", []string{"buy", "moonstone", "2"})
	if err != nil || !found || !strings.Contains(response, "2 units") || database.action != "buy" || database.guild != "223456789012345678" ||
		database.user != "323456789012345678" || database.asset != "moonstone" || database.units != 2 || database.idempotency != "crypto-interaction-17" {
		t.Fatalf("buy response=%q found=%v err=%v adapter=%+v", response, found, err, database)
	}
	_, found, err = registry.Execute(ctx, "crypto", []string{"wallet"})
	if err != nil || !found || database.action != "wallet" || database.idempotency != "" {
		t.Fatalf("wallet should be a read without receipt key: found=%v err=%v adapter=%+v", found, err, database)
	}
	_, found, err = registry.Execute(ctx, "crypto", []string{"sell", "moonstone", "1.5"})
	if err != nil || !found || database.action != "wallet" {
		t.Fatalf("fractional units should be rejected before the adapter: found=%v err=%v adapter=%+v", found, err, database)
	}
}

type upgradeCommandStub struct {
	result     nekodbv1.UpgradeResult
	duplicate  bool
	actions    []string
	requestIDs []string
	keys       []string
	guilds     []string
	users      []string
}

func (s *upgradeCommandStub) Health(context.Context) error { return nil }
func (s *upgradeCommandStub) Upgrade(_ context.Context, guildID, userID, action, requestID, key string) (nekodbv1.UpgradeResult, bool, error) {
	s.actions = append(s.actions, action)
	s.requestIDs = append(s.requestIDs, requestID)
	s.keys = append(s.keys, key)
	s.guilds = append(s.guilds, guildID)
	s.users = append(s.users, userID)
	return s.result, s.duplicate, nil
}

func TestUpgradeCommandSharesSlashPrefixAndMentionDispatch(t *testing.T) {
	database := &upgradeCommandStub{result: nekodbv1.UpgradeResult{Action: "status", GuildID: "223456789012345678",
		UserID: "323456789012345678", Level: 0, MaxLevel: 5, BonusPerLevelBPS: 500, NextCost: 250, Balance: 700,
		TransactedAt: time.Now().UTC(), DefinitionVersion: 1}}
	registry, err := DefaultRegistry(database)
	if err != nil {
		t.Fatal(err)
	}
	definition, found := registry.Definition("upgrade")
	if !found || !definition.Ephemeral || len(definition.Subcommands) != 2 || definition.Subcommands[0].Name != "status" || definition.Subcommands[1].Name != "buy" {
		t.Fatalf("upgrade slash definition=%+v found=%v", definition, found)
	}
	ctx := WithInvocation(context.Background(), Invocation{GuildID: "223456789012345678", UserID: "323456789012345678", RequestID: "upgrade-interaction"})
	for _, text := range []string{"nya!upgrade status", "<@!bot> upgrade status"} {
		name, args, matched := ParsePrefix(text, "bot")
		response, handled, err := registry.Execute(ctx, name, args)
		if !matched || !handled || err != nil || !strings.Contains(response, "level 0/5") || !strings.Contains(response, "250 Neko Coins") {
			t.Fatalf("upgrade status %q response=%q handled=%v matched=%v err=%v", text, response, handled, matched, err)
		}
	}
	database.result.Action, database.result.Level, database.result.Cost, database.result.Balance = "buy", 1, 250, 450
	response, handled, err := registry.Execute(ctx, "upgrade", []string{"buy"})
	if err != nil || !handled || !strings.Contains(response, "raised to level 1/5") || !strings.Contains(response, "250 Neko Coins") {
		t.Fatalf("upgrade buy response=%q handled=%v err=%v", response, handled, err)
	}
	if len(database.actions) != 3 || database.actions[0] != "status" || database.actions[2] != "buy" ||
		database.keys[0] != "" || database.keys[2] != "upgrade-upgrade-interaction" ||
		database.guilds[2] != "223456789012345678" || database.users[2] != "323456789012345678" {
		t.Fatalf("upgrade calls not guild-scoped/idempotent: %+v", database)
	}
	for _, name := range []string{"upgrade"} {
		if got := helpCategoryFor(name); got != "economy" {
			t.Errorf("help category for %q=%q", name, got)
		}
	}
}

type companyCommandStub struct {
	result    nekodbv1.CompanyResult
	duplicate bool
	actions   []string
	names     []string
	keys      []string
	guilds    []string
	users     []string
}

func (s *companyCommandStub) Health(context.Context) error { return nil }
func (s *companyCommandStub) Company(_ context.Context, guildID, userID, action, name, requestID, key string) (nekodbv1.CompanyResult, bool, error) {
	s.actions = append(s.actions, action+"/"+requestID)
	s.names = append(s.names, name)
	s.keys = append(s.keys, key)
	s.guilds = append(s.guilds, guildID)
	s.users = append(s.users, userID)
	return s.result, s.duplicate, nil
}

func TestCompanyCommandSharesSlashPrefixAndMentionDispatch(t *testing.T) {
	const guild, owner = "223456789012345678", "323456789012345678"
	now := time.Now().UTC()
	database := &companyCommandStub{result: nekodbv1.CompanyResult{Action: "status", GuildID: guild, OwnerID: owner,
		Name: "Moonlight Tea", Balance: 700, FoundedAt: now.Add(-24 * time.Hour),
		NextCollectionAt: now, DefinitionVersion: 1}}
	registry, err := DefaultRegistry(database)
	if err != nil {
		t.Fatal(err)
	}
	definition, found := registry.Definition("firma")
	if !found || !definition.Ephemeral || len(definition.Subcommands) != 5 || definition.Subcommands[0].Name != "status" ||
		definition.Subcommands[1].Name != "gruenden" || definition.Subcommands[2].Name != "rename" ||
		definition.Subcommands[3].Name != "collect" || definition.Subcommands[4].Name != "upgrade" {
		t.Fatalf("company slash definition=%+v found=%v", definition, found)
	}
	ctx := WithInvocation(context.Background(), Invocation{GuildID: guild, UserID: owner, RequestID: "company-request"})
	for _, input := range []string{"nya!firma status", "<@!bot> firma status"} {
		name, args, matched := ParsePrefix(input, "bot")
		response, handled, executeErr := registry.Execute(ctx, name, args)
		if !matched || !handled || executeErr != nil || !strings.Contains(response, "Moonlight Tea") || !strings.Contains(response, "Neko Coins") {
			t.Fatalf("company status %q response=%q handled=%v matched=%v err=%v", input, response, handled, matched, executeErr)
		}
	}
	database.result.Action, database.result.Name, database.result.FoundingCost, database.result.Balance = "found", "Midnight Library", 250, 450
	response, handled, err := registry.Execute(ctx, "firma", []string{"gründen", "Midnight", "Library"})
	if err != nil || !handled || !strings.Contains(response, "Midnight Library") || !strings.Contains(response, "250 Neko Coins") {
		t.Fatalf("company found response=%q handled=%v err=%v", response, handled, err)
	}
	database.result.Action, database.result.Level, database.result.DailyRevenue, database.result.UpgradeCost = "upgrade", 1, 25, 100
	response, handled, err = registry.Execute(ctx, "firma", []string{"upgrade"})
	if err != nil || !handled || !strings.Contains(response, "upgrade complete: level 1") || !strings.Contains(response, "25 Neko Coins") {
		t.Fatalf("company upgrade response=%q handled=%v err=%v", response, handled, err)
	}
	database.result.Action, database.result.Name = "rename", "Moonlight Tea Rebranded"
	response, handled, err = registry.Execute(ctx, "firma", []string{"rename", "Moonlight", "Tea", "Rebranded"})
	if err != nil || !handled || !strings.Contains(response, "Moonlight Tea Rebranded") || !strings.Contains(response, "level, revenue, and Neko Coins balance are unchanged") {
		t.Fatalf("company rename response=%q handled=%v err=%v", response, handled, err)
	}
	if len(database.actions) != 5 || database.actions[0] != "status/company-request" || database.actions[2] != "found/company-request" ||
		database.actions[3] != "upgrade/company-request" || database.actions[4] != "rename/company-request" ||
		database.names[2] != "Midnight Library" || database.keys[0] != "" || database.keys[2] != "company-company-request" ||
		database.keys[3] != "company-company-request" || database.keys[4] != "company-company-request" || database.names[4] != "Moonlight Tea Rebranded" ||
		database.guilds[2] != guild || database.users[2] != owner {
		t.Fatalf("company calls were not scoped/idempotent: %+v", database)
	}
	for index, input := range []string{"nya!firma rename Twilight Tea", "<@!bot> firma rename Dawn Tea"} {
		name, args, matched := ParsePrefix(input, "bot")
		requestID := fmt.Sprintf("company-alias-%d", index)
		aliasCtx := WithInvocation(context.Background(), Invocation{GuildID: guild, UserID: owner, RequestID: requestID})
		response, handled, executeErr := registry.Execute(aliasCtx, name, args)
		if !matched || !handled || executeErr != nil || !strings.Contains(response, "new name") {
			t.Fatalf("company rename alias %q response=%q handled=%v matched=%v err=%v", input, response, handled, matched, executeErr)
		}
		if got := database.actions[len(database.actions)-1]; got != "rename/"+requestID {
			t.Fatalf("company rename alias %q routed as %q", input, got)
		}
	}
	for _, test := range [][]string{{"found"}, {"collect", "unexpected"}, {"found", strings.Repeat("x", 49)}} {
		if response, handled, err := registry.Execute(ctx, "firma", test); err != nil || !handled || strings.Contains(response, "I couldn't reach") {
			t.Fatalf("invalid company command %v response=%q handled=%v err=%v", test, response, handled, err)
		}
	}
}

type companyPortfolioCommandStub struct {
	result    nekodbv1.CompanyPortfolioResult
	duplicate bool
	actions   []string
	ids       []string
	names     []string
	keys      []string
	guilds    []string
	users     []string
}

func (s *companyPortfolioCommandStub) Health(context.Context) error { return nil }

func (s *companyPortfolioCommandStub) CompanyPortfolio(_ context.Context, guildID, userID, action, companyID, name, requestID, key string) (nekodbv1.CompanyPortfolioResult, bool, error) {
	s.actions = append(s.actions, action+"/"+requestID)
	s.ids, s.names, s.keys = append(s.ids, companyID), append(s.names, name), append(s.keys, key)
	s.guilds, s.users = append(s.guilds, guildID), append(s.users, userID)
	result := s.result
	result.Action, result.GuildID, result.OwnerID, result.CompanyID = "status", guildID, userID, companyID
	return result, s.duplicate, nil
}

func TestCompanyPortfolioCommandSharesSlashPrefixAndMentionDispatch(t *testing.T) {
	const guild, owner = "223456789012345678", "323456789012345678"
	now := time.Now().UTC()
	database := &companyPortfolioCommandStub{result: nekodbv1.CompanyPortfolioResult{Balance: 700, DefinitionVersion: 3,
		Assets: []nekodbv1.CompanyAssetState{
			{ID: "moon-bakery", Name: "Moon Bakery", FoundingCost: 300, DailyRevenue: 40},
			{ID: "tea-house", Name: "Tea House", CompanyName: "Moonlight Tea", FoundingCost: 200, DailyRevenue: 25,
				Level: 1, Owned: true, FoundedAt: now.Add(-24 * time.Hour), NextCollectionAt: now},
		}}}
	registry, err := DefaultRegistry(database)
	if err != nil {
		t.Fatal(err)
	}
	definition, found := registry.Definition("firmen")
	if !found || !definition.Ephemeral || len(definition.Subcommands) != 6 || definition.Subcommands[0].Name != "katalog" ||
		definition.Subcommands[1].Name != "status" || definition.Subcommands[2].Name != "gruenden" {
		t.Fatalf("company portfolio slash definition=%+v found=%v", definition, found)
	}
	ctx := WithInvocation(context.Background(), Invocation{GuildID: guild, UserID: owner, RequestID: "portfolio-catalog"})
	for _, input := range []string{"nya!firmen katalog", "<@!bot> firmen katalog"} {
		name, args, matched := ParsePrefix(input, "bot")
		response, handled, executeErr := registry.Execute(ctx, name, args)
		if !matched || !handled || executeErr != nil || !strings.Contains(response, "Moon Bakery") || !strings.Contains(response, "Moonlight Tea") {
			t.Fatalf("company portfolio catalog %q response=%q handled=%v matched=%v err=%v", input, response, handled, matched, executeErr)
		}
	}
	foundCtx := WithInvocation(context.Background(), Invocation{GuildID: guild, UserID: owner, RequestID: "portfolio-found"})
	database.result.Action, database.result.CompanyID, database.result.CompanyName, database.result.FoundingCost = "found", "moon-bakery", "Velvet Moon Bakery", 300
	database.result.Assets = []nekodbv1.CompanyAssetState{{ID: "moon-bakery", Name: "Moon Bakery", CompanyName: "Velvet Moon Bakery",
		FoundingCost: 300, DailyRevenue: 40, Owned: true, FoundedAt: now, NextCollectionAt: now}}
	response, handled, err := registry.Execute(foundCtx, "firmen", []string{"gründen", "moon-bakery", "Velvet", "Moon", "Bakery"})
	if err != nil || !handled || !strings.Contains(response, "Velvet Moon Bakery") || !strings.Contains(response, "300 Neko Coins") {
		t.Fatalf("company portfolio found response=%q handled=%v err=%v", response, handled, err)
	}
	database.duplicate = true
	response, handled, err = registry.Execute(foundCtx, "firmen", []string{"found", "moon-bakery", "Velvet", "Moon", "Bakery"})
	if err != nil || !handled || !strings.Contains(response, "already recorded") {
		t.Fatalf("company portfolio duplicate response=%q handled=%v err=%v", response, handled, err)
	}
	if len(database.actions) != 4 || database.actions[0] != "catalog/portfolio-catalog" || database.actions[2] != "found/portfolio-found" ||
		database.ids[2] != "moon-bakery" || database.names[2] != "Velvet Moon Bakery" || database.keys[0] != "" ||
		database.keys[2] != "company-portfolio-portfolio-found" || database.guilds[2] != guild || database.users[2] != owner {
		t.Fatalf("company portfolio calls were not scoped and idempotent: %+v", database)
	}
	for _, args := range [][]string{{"found", "moon-bakery"}, {"collect", "../wallet"}, {"catalog", "unexpected"}, {"found", "moon-bakery", strings.Repeat("x", 49)}} {
		if message, handled, err := registry.Execute(ctx, "firmen", args); err != nil || !handled || strings.Contains(message, "couldn't reach") {
			t.Fatalf("invalid company portfolio args=%v response=%q handled=%v err=%v", args, message, handled, err)
		}
	}
}

type propertyCommandStub struct {
	result          nekodbv1.PropertyResult
	portfolioResult nekodbv1.PropertyPortfolioResult
	actions, keys   []string
	portfolioCalls  []string
	duplicate       bool
}

func (s *propertyCommandStub) Health(context.Context) error { return nil }
func (s *propertyCommandStub) Property(_ context.Context, guild, user, action, request, key string) (nekodbv1.PropertyResult, bool, error) {
	s.actions = append(s.actions, action+"/"+guild+"/"+user+"/"+request)
	s.keys = append(s.keys, key)
	return s.result, s.duplicate, nil
}
func (s *propertyCommandStub) PropertyPortfolio(_ context.Context, guild, user, action, propertyID, request, key string) (nekodbv1.PropertyPortfolioResult, bool, error) {
	s.portfolioCalls = append(s.portfolioCalls, action+"/"+propertyID+"/"+guild+"/"+user+"/"+request)
	s.keys = append(s.keys, key)
	result := s.portfolioResult
	result.Action, result.GuildID, result.OwnerID, result.PropertyID = "status", guild, user, propertyID
	if action != "catalog" {
		result.Action = action
	}
	if propertyID != "" {
		for _, asset := range result.Assets {
			if asset.ID == propertyID {
				result.Assets = []nekodbv1.PropertyAssetState{asset}
				if action == "buy" {
					result.PurchaseCost = asset.PurchaseCost
				}
				break
			}
		}
	}
	return result, false, nil
}

func TestPropertyCommandUsesSharedSlashPrefixAndMentionRouting(t *testing.T) {
	const guild, owner = "223456789012345678", "323456789012345678"
	now := time.Now().UTC()
	database := &propertyCommandStub{result: nekodbv1.PropertyResult{Action: "status", GuildID: guild, OwnerID: owner,
		Balance: 700, PurchasedAt: now.Add(-24 * time.Hour), NextCollectionAt: now, DefinitionVersion: 1}}
	registry, err := DefaultRegistry(database)
	if err != nil {
		t.Fatal(err)
	}
	definition, found := registry.Definition("immobilie")
	if !found || !definition.Ephemeral || len(definition.Subcommands) != 4 || definition.Subcommands[0].Name != "status" ||
		definition.Subcommands[1].Name != "katalog" || definition.Subcommands[2].Name != "kaufen" || definition.Subcommands[3].Name != "collect" ||
		len(definition.Subcommands[2].Options) != 1 || definition.Subcommands[2].Options[0].Name != "property_id" {
		t.Fatalf("property slash definition=%+v found=%v", definition, found)
	}
	ctx := WithInvocation(context.Background(), Invocation{GuildID: guild, UserID: owner, RequestID: "property-request"})
	for _, input := range []string{"nya!immobilie status", "<@!bot> immobilie status"} {
		name, args, matched := ParsePrefix(input, "bot")
		response, handled, executeErr := registry.Execute(ctx, name, args)
		if !matched || !handled || executeErr != nil || !strings.Contains(response, "Virtual property") || !strings.Contains(response, "Neko Coins") {
			t.Fatalf("property status %q response=%q handled=%v matched=%v err=%v", input, response, handled, matched, executeErr)
		}
	}
	database.result.Action, database.result.PurchaseCost, database.result.Balance = "buy", 250, 450
	response, handled, err := registry.Execute(ctx, "immobilie", []string{"kaufen"})
	if err != nil || !handled || !strings.Contains(response, "acquired") || !strings.Contains(response, "250 Neko Coins") {
		t.Fatalf("property buy response=%q handled=%v err=%v", response, handled, err)
	}
	if len(database.actions) != 3 || database.actions[0] != "status/"+guild+"/"+owner+"/property-request" ||
		database.actions[2] != "buy/"+guild+"/"+owner+"/property-request" || database.keys[0] != "" || database.keys[2] != "property-property-request" {
		t.Fatalf("property calls were not scoped/idempotent: actions=%v keys=%v", database.actions, database.keys)
	}
	for _, args := range [][]string{{"buy", "extra", "more"}, {"unknown"}} {
		if response, handled, err := registry.Execute(ctx, "immobilie", args); err != nil || !handled || strings.Contains(response, "couldn't reach") {
			t.Fatalf("invalid property command %v response=%q handled=%v err=%v", args, response, handled, err)
		}
	}
	database.portfolioResult = nekodbv1.PropertyPortfolioResult{Assets: []nekodbv1.PropertyAssetState{
		{ID: "cottage", Name: "Moon Cottage", PurchaseCost: 200, DailyIncome: 25},
		{ID: "manor", Name: "Rose Manor", PurchaseCost: 500, DailyIncome: 60, Owned: true,
			PurchasedAt: now.Add(-time.Hour), NextCollectionAt: now.Add(time.Hour)},
	}, Balance: 450, DefinitionVersion: 2}
	response, handled, err = registry.Execute(ctx, "immobilie", []string{"katalog"})
	if err != nil || !handled || !strings.Contains(response, "cottage") || !strings.Contains(response, "Rose Manor") ||
		len(database.portfolioCalls) != 1 || database.portfolioCalls[0] != "catalog//"+guild+"/"+owner+"/property-request" {
		t.Fatalf("property catalog response=%q calls=%v handled=%v err=%v", response, database.portfolioCalls, handled, err)
	}
	for _, input := range []string{"nya!immobilie katalog", "<@!bot> immobilie katalog"} {
		name, args, matched := ParsePrefix(input, "bot")
		response, handled, err = registry.Execute(ctx, name, args)
		if !matched || !handled || err != nil || !strings.Contains(response, "Moon Cottage") {
			t.Fatalf("property portfolio route %q response=%q matched=%v handled=%v err=%v", input, response, matched, handled, err)
		}
	}
	response, handled, err = registry.Execute(ctx, "immobilie", []string{"kaufen", "cottage"})
	if err != nil || !handled || !strings.Contains(response, "acquired") || !strings.Contains(response, "200 Neko Coins") ||
		database.portfolioCalls[3] != "buy/cottage/"+guild+"/"+owner+"/property-request" || database.keys[len(database.keys)-1] != "property-property-request" {
		t.Fatalf("property portfolio buy response=%q calls=%v keys=%v handled=%v err=%v", response, database.portfolioCalls, database.keys, handled, err)
	}
}

type miningRigCommandStub struct {
	result    nekodbv1.MiningRigResult
	actions   []string
	keys      []string
	duplicate bool
}

func (s *miningRigCommandStub) Health(context.Context) error { return nil }
func (s *miningRigCommandStub) MiningRig(_ context.Context, guild, user, action, request, key string) (nekodbv1.MiningRigResult, bool, error) {
	s.actions = append(s.actions, action+"/"+guild+"/"+user+"/"+request)
	s.keys = append(s.keys, key)
	s.result.Action, s.result.GuildID, s.result.OwnerID = action, guild, user
	return s.result, s.duplicate, nil
}

func TestMiningRigCommandRoutesRigAndElectricityAliases(t *testing.T) {
	const guild, owner = "223456789012345678", "323456789012345678"
	now := time.Now().UTC()
	database := &miningRigCommandStub{result: nekodbv1.MiningRigResult{AssetID: "moonstone", AssetBalance: 3,
		WalletBalance: 80, PurchasedAt: now, DefinitionVersion: 1}}
	registry, err := DefaultRegistry(database)
	if err != nil {
		t.Fatal(err)
	}
	rigDefinition, found := registry.Definition("rig")
	if !found || len(rigDefinition.Subcommands) != 4 {
		t.Fatalf("rig definition=%+v found=%v", rigDefinition, found)
	}
	powerDefinition, found := registry.Definition("strom")
	if !found || len(powerDefinition.Subcommands) != 1 || powerDefinition.Subcommands[0].Name != "zahlen" {
		t.Fatalf("electricity definition=%+v found=%v", powerDefinition, found)
	}
	ctx := WithInvocation(context.Background(), Invocation{GuildID: guild, UserID: owner, RequestID: "rig-interaction"})
	for _, input := range []string{"nya!rig status", "<@!bot> rig status"} {
		name, args, matched := ParsePrefix(input, "bot")
		response, handled, executeErr := registry.Execute(ctx, name, args)
		if !matched || !handled || executeErr != nil || !strings.Contains(response, "Rig idle") || !strings.Contains(response, "Neko Coins") {
			t.Fatalf("rig status %q response=%q handled=%v matched=%v err=%v", input, response, handled, matched, executeErr)
		}
	}
	database.result.Cost, database.result.PowerPaid, database.result.ProductionReadyAt = 5, true, now.Add(24*time.Hour)
	response, handled, err := registry.Execute(ctx, "strom", []string{"zahlen"})
	if err != nil || !handled || !strings.Contains(response, "Electricity paid") || database.actions[len(database.actions)-1][:5] != "power" {
		t.Fatalf("power response=%q actions=%v handled=%v err=%v", response, database.actions, handled, err)
	}
	database.duplicate = true
	response, handled, err = registry.Execute(ctx, "rig", []string{"collect"})
	if err != nil || !handled || !strings.Contains(response, "already recorded") || database.keys[len(database.keys)-1] != "rig-rig-interaction" {
		t.Fatalf("duplicate response=%q keys=%v handled=%v err=%v", response, database.keys, handled, err)
	}
	if name, _, matched := ParsePrefix("tori!rig status", "bot"); matched || name != "" {
		t.Fatalf("removed tori! prefix accepted: name=%q matched=%v", name, matched)
	}
}

type prestigeCommandStub struct {
	result    nekodbv1.PrestigeResult
	duplicate bool
	request   string
	key       string
}

func (s *prestigeCommandStub) Health(context.Context) error { return nil }
func (s *prestigeCommandStub) Prestige(_ context.Context, guild, user, request, key string) (nekodbv1.PrestigeResult, bool, error) {
	s.result.GuildID, s.result.UserID = guild, user
	s.request, s.key = request, key
	return s.result, s.duplicate, nil
}

func TestPrestigeCommandUsesSharedPrefixAndMentionRouting(t *testing.T) {
	const guild, user = "223456789012345678", "323456789012345678"
	database := &prestigeCommandStub{result: nekodbv1.PrestigeResult{PreviousExperience: 900, PreviousLevel: 4,
		Prestige: 1, ClaimedAt: time.Now().UTC(), DefinitionVersion: 1}}
	registry, err := DefaultRegistry(database)
	if err != nil {
		t.Fatal(err)
	}
	definition, found := registry.Definition("prestige")
	if !found || len(definition.Options) != 0 || len(definition.Subcommands) != 0 {
		t.Fatalf("prestige definition=%+v found=%v", definition, found)
	}
	for _, input := range []string{"nya!prestige", "<@!bot> prestige"} {
		name, args, matched := ParsePrefix(input, "bot")
		ctx := WithInvocation(context.Background(), Invocation{GuildID: guild, UserID: user, RequestID: "discord-interaction"})
		response, handled, executeErr := registry.Execute(ctx, name, args)
		if !matched || !handled || executeErr != nil || !strings.Contains(response, "Prestige 1") ||
			database.request != "discord-interaction" || database.key != "prestige-discord-interaction" {
			t.Fatalf("input=%q response=%q handled=%v matched=%v request=%q key=%q err=%v",
				input, response, handled, matched, database.request, database.key, executeErr)
		}
	}
	database.duplicate = true
	ctx := WithInvocation(context.Background(), Invocation{GuildID: guild, UserID: user, RequestID: "retry"})
	response, handled, err := registry.Execute(ctx, "prestige", nil)
	if err != nil || !handled || !strings.Contains(response, "already recorded") {
		t.Fatalf("duplicate response=%q handled=%v err=%v", response, handled, err)
	}
}

func (s *stockMarketCommandStub) Health(context.Context) error { return nil }
func (s *stockMarketCommandStub) StockMarket(_ context.Context, guild, user, action, asset string, shares int64,
	requestID, idempotency string) (nekodbv1.CommandResult, error) {
	s.calls = append(s.calls, struct {
		guild, user, action, asset, requestID, idempotency string
		shares                                             int64
	}{guild, user, action, asset, requestID, idempotency, shares})
	if s.err != nil {
		return nekodbv1.CommandResult{}, s.err
	}
	market := &nekodbv1.StockMarketResult{Action: action, GuildID: guild, UserID: user,
		TransactedAt: time.Now().UTC(), DefinitionVersion: 1}
	switch action {
	case "quote":
		market.Quotes = []nekodbv1.StockQuote{{AssetID: "moon", Name: "Moonlight Co.", Price: 100,
			AsOf: time.Now().UTC(), GuildID: guild}}
	case "portfolio":
		market.Portfolio = []nekodbv1.StockPosition{{AssetID: "moon", Name: "Moonlight Co.", Shares: 2}}
	case "buy", "sell":
		market.AssetID, market.Shares, market.UnitPrice, market.Total, market.Balance, market.Position = asset, shares, 100, 100*shares, 800, shares
	case "dividend":
		market.Dividend, market.DividendDay, market.Balance = 25, time.Now().UTC().Format("2006-01-02"), 825
	}
	return nekodbv1.CommandResult{Name: "stocks", Kind: "economy.stockmarket.v1", StockMarket: market}, nil
}

func TestStockMarketExplainsMissingDefinitionAndHidesUnknownRemoteDetails(t *testing.T) {
	for _, code := range []string{"NOT_FOUND", "DISABLED", "untrusted-detail"} {
		database := &stockMarketCommandStub{err: errorCodeStub(code)}
		registry, err := DefaultRegistry(database)
		if err != nil {
			t.Fatal(err)
		}
		ctx := WithInvocation(context.Background(), Invocation{GuildID: "223456789012345678", UserID: "323456789012345678", RequestID: "stock-error-check"})
		response, found, err := registry.Execute(ctx, "börse", nil)
		if err != nil || !found || len(database.calls) != 1 || database.calls[0].action != "quote" {
			t.Fatalf("code=%s response=%q found=%v err=%v calls=%+v", code, response, found, err, database.calls)
		}
		if code == "untrusted-detail" && response != "I couldn't reach the Royal Exchange just now. No trade success is assumed." {
			t.Fatalf("unknown remote code exposed detail or changed fallback: %q", response)
		}
		if code != "untrusted-detail" && !strings.Contains(response, "not configured or enabled") {
			t.Fatalf("code=%s response=%q", code, response)
		}
	}
}

func TestStockMarketCommandsSharePrefixMentionAndGuildScopedDatabasePath(t *testing.T) {
	database := &stockMarketCommandStub{}
	registry, err := DefaultRegistry(database)
	if err != nil {
		t.Fatal(err)
	}
	marketDefinition, ok := registry.Definition("börse")
	if !ok || !marketDefinition.Ephemeral {
		t.Fatalf("/börse definition=%+v present=%v", marketDefinition, ok)
	}
	investDefinition, ok := registry.Definition("invest")
	if !ok || !investDefinition.Ephemeral || len(investDefinition.Subcommands) != 4 || investDefinition.Subcommands[0].Name != "portfolio" {
		t.Fatalf("/invest definition=%+v present=%v", investDefinition, ok)
	}
	if dividendDefinition, exists := registry.Definition("dividende"); !exists || !dividendDefinition.Ephemeral {
		t.Fatalf("/dividende definition=%+v present=%v", dividendDefinition, exists)
	}
	ctx := WithInvocation(context.Background(), Invocation{GuildID: "223456789012345678", UserID: "323456789012345678", RequestID: "interaction-17"})
	for _, content := range []string{"nya!börse", "<@!bot> börse"} {
		name, args, matched := ParsePrefix(content, "bot")
		response, found, executeErr := registry.Execute(ctx, name, args)
		if !matched || !found || executeErr != nil || !strings.Contains(response, "100 Neko Coins per share") {
			t.Fatalf("market quote %q: response=%q found=%v matched=%v err=%v", content, response, found, matched, executeErr)
		}
	}
	for _, command := range []struct{ text, want string }{
		{"nya!invest portfolio", "2 shares"},
		{"<@bot> invest buy moon 3", "Bought 3 shares"},
		{"nya!invest sell moon 1", "Sold 1 shares"},
		{"nya!dividende", "earned 25 Neko Coins in dividends"},
		{"<@bot> invest dividend", "earned 25 Neko Coins in dividends"},
	} {
		name, args, matched := ParsePrefix(command.text, "bot")
		response, found, executeErr := registry.Execute(ctx, name, args)
		if !matched || !found || executeErr != nil || !strings.Contains(response, command.want) {
			t.Fatalf("investment %q: response=%q found=%v matched=%v err=%v", command.text, response, found, matched, executeErr)
		}
	}
	if len(database.calls) != 7 {
		t.Fatalf("NekoDB market calls=%+v", database.calls)
	}
	for _, call := range database.calls {
		if call.guild != "223456789012345678" || call.user != "323456789012345678" || call.requestID != "interaction-17" ||
			call.idempotency != "stocks-interaction-17" {
			t.Fatalf("market call was not guild scoped/idempotent: %+v", call)
		}
	}
	if database.calls[0].action != "quote" || database.calls[2].action != "portfolio" ||
		database.calls[3].action != "buy" || database.calls[3].asset != "moon" || database.calls[3].shares != 3 ||
		database.calls[4].action != "sell" || database.calls[4].shares != 1 {
		t.Fatalf("market action mapping=%+v", database.calls)
	}
}

func TestUnprefixedMessageIsNotACommandWithoutKnownBotID(t *testing.T) {
	if name, args, matched := ParsePrefix("ordinary conversation", ""); matched || name != "" || len(args) != 0 {
		t.Fatalf("unprefixed message parsed as command: name=%q args=%v matched=%v", name, args, matched)
	}
}

func TestIsBotMentionOnly(t *testing.T) {
	for _, test := range []struct {
		content string
		botID   string
		want    bool
	}{
		{" <@123> ", "123", true},
		{"<@!123>", "123", true},
		{"<@123> hello", "123", false},
		{"<@124>", "123", false},
		{"<@123>", "", false},
	} {
		if got := IsBotMentionOnly(test.content, test.botID); got != test.want {
			t.Errorf("IsBotMentionOnly(%q, %q)=%v want %v", test.content, test.botID, got, test.want)
		}
	}
}

func TestDefaultCommandsHandleDatabaseSuccessAndFailureSafely(t *testing.T) {
	registry, err := DefaultRegistry(healthStub{})
	if err != nil {
		t.Fatal(err)
	}
	response, found, err := registry.Execute(context.Background(), "db-health", nil)
	if err != nil || !found || response != "NekoDB is reachable and authenticated." {
		t.Fatalf("healthy response=%q found=%v err=%v", response, found, err)
	}
	registry, err = DefaultRegistry(healthStub{err: errors.New("synthetic transport failure")})
	if err != nil {
		t.Fatal(err)
	}
	response, found, err = registry.Execute(context.Background(), "db-health", nil)
	if err != nil || !found || response != "NekoDB is unavailable right now." {
		t.Fatalf("failure response=%q found=%v err=%v", response, found, err)
	}
	response, found, err = registry.Execute(context.Background(), "ping", nil)
	if err != nil || !found || response == "" {
		t.Fatalf("ping response=%q found=%v err=%v", response, found, err)
	}
	if _, found, err := registry.Execute(context.Background(), "unknown", nil); err != nil || found {
		t.Fatalf("unknown command found=%v err=%v", found, err)
	}
}

func TestDBHealthPrefersStoreReadinessWhenAvailable(t *testing.T) {
	for _, test := range []struct {
		name string
		err  error
		want string
	}{
		{name: "ready", want: "NekoDB is reachable, authenticated, and ready."},
		{name: "unready", err: errors.New("synthetic store failure"), want: "NekoDB is unavailable or not ready right now."},
	} {
		t.Run(test.name, func(t *testing.T) {
			registry, err := DefaultRegistry(readinessStub{err: test.err})
			if err != nil {
				t.Fatal(err)
			}
			response, found, err := registry.Execute(context.Background(), "db-health", nil)
			if err != nil || !found || response != test.want {
				t.Fatalf("response=%q found=%v err=%v; want %q", response, found, err, test.want)
			}
		})
	}
}

func TestDBStatsIsPrivateAndAdministratorOnly(t *testing.T) {
	database := &storageStatsStub{stats: &nekodbv1.StorageStats{Sequence: 9, LiveKeys: 2, MaxLiveKeys: 10,
		Receipts: 3, MaxReceipts: 20, WALBytes: 512, MaxWALBytes: 1024, Ready: true}}
	registry, err := DefaultRegistry(database)
	if err != nil {
		t.Fatal(err)
	}
	definition, ok := registry.Definition("db-stats")
	if !ok || !definition.Ephemeral {
		t.Fatalf("db-stats definition=%+v exists=%v; command must be ephemeral", definition, ok)
	}
	userContext := WithInvocation(context.Background(), Invocation{GuildID: "guild-1", UserID: "user-1"})
	response, found, err := registry.Execute(userContext, "db-stats", nil)
	if err != nil || !found || !strings.Contains(response, "only to server administrators") || database.calls != 0 {
		t.Fatalf("unauthorized stats response=%q found=%v calls=%d err=%v", response, found, database.calls, err)
	}

	adminContext := WithInvocation(context.Background(), Invocation{GuildID: "guild-1", UserID: "admin-1", Administrator: true})
	response, found, err = registry.Execute(adminContext, "db-stats", nil)
	if err != nil || !found || database.calls != 1 ||
		!strings.Contains(response, "Live keys: 2/10 (20.0%)") ||
		!strings.Contains(response, "Receipts: 3/20 (15.0%)") ||
		!strings.Contains(response, "WAL: 512/1024 bytes (50.0%)") ||
		strings.Contains(response, "guild-1") || strings.Contains(response, "user-1") {
		t.Fatalf("admin stats response=%q found=%v calls=%d err=%v", response, found, database.calls, err)
	}
}

func TestDBStatsFailsClosedForInvalidStorageResponse(t *testing.T) {
	for _, stats := range []*nekodbv1.StorageStats{
		nil,
		{Ready: true, MaxLiveKeys: 10, MaxReceipts: 10, MaxWALBytes: 10, LiveKeys: 11},
		{Ready: false, MaxLiveKeys: 10, MaxReceipts: 10, MaxWALBytes: 10},
	} {
		database := &storageStatsStub{stats: stats}
		registry, err := DefaultRegistry(database)
		if err != nil {
			t.Fatal(err)
		}
		ctx := WithInvocation(context.Background(), Invocation{GuildID: "guild-1", UserID: "admin-1", Administrator: true})
		response, found, err := registry.Execute(ctx, "db-stats", nil)
		if err != nil || !found || response != "NekoDB storage statistics are unavailable right now." {
			t.Errorf("invalid stats response=%q found=%v err=%v", response, found, err)
		}
	}
}

func TestRegistryRejectsDuplicateDefinitions(t *testing.T) {
	registry := NewRegistry()
	definition := Definition{Name: "ping", Description: "health", Handler: func(context.Context, []string) (string, error) { return "ok", nil }}
	if err := registry.Register(definition); err != nil {
		t.Fatal(err)
	}
	if err := registry.Register(definition); !errors.Is(err, ErrInvalidCommand) {
		t.Fatalf("duplicate registration error=%v", err)
	}
}

func TestEconomyCommandsRequireGuildIdentityAndUseDurableInvocationID(t *testing.T) {
	registry, err := DefaultRegistry(economyStub{})
	if err != nil {
		t.Fatal(err)
	}
	if definition, ok := registry.Definition("daily"); !ok || definition.Ephemeral {
		t.Fatalf("daily definition=%+v present=%v; successful claims must be public", definition, ok)
	}
	if definition, ok := registry.Definition("balance"); !ok || !definition.Ephemeral {
		t.Fatalf("balance definition=%+v present=%v; balance reads remain private", definition, ok)
	}
	response, found, err := registry.Execute(context.Background(), "daily", nil)
	if err != nil || !found || response != "Daily rewards are available only in a server." {
		t.Fatalf("missing identity response=%q found=%v err=%v", response, found, err)
	}
	ctx := WithInvocation(context.Background(), Invocation{GuildID: "guild-1", UserID: "user-1", RequestID: "discord-interaction-1"})
	response, found, err = registry.Execute(ctx, "daily", nil)
	if err != nil || !found || response != persona.DailyReward("discord-interaction-1", 100, 250, 3) {
		t.Fatalf("daily response=%q found=%v err=%v", response, found, err)
	}
	response, found, err = registry.Execute(ctx, "balance", nil)
	if err != nil || !found || response != "Your balance in this server is 250 Neko Coins." {
		t.Fatalf("balance response=%q found=%v err=%v", response, found, err)
	}
	registry, err = DefaultRegistry(economyStub{cooldown: true})
	if err != nil {
		t.Fatal(err)
	}
	response, found, err = registry.Execute(ctx, "daily", nil)
	if err != nil || !found || response != "Your daily reward is not ready yet. Please come back after the cooldown." {
		t.Fatalf("cooldown response=%q found=%v err=%v", response, found, err)
	}
	registry, err = DefaultRegistry(economyStub{conflict: true})
	if err != nil {
		t.Fatal(err)
	}
	response, found, err = registry.Execute(ctx, "daily", nil)
	var privateResponse *PrivateResponseError
	if !found || !errors.As(err, &privateResponse) || privateResponse.Message != "Your daily claim couldn't be confirmed. No reward was recorded; please try again shortly." {
		t.Fatalf("transaction-conflict response=%q found=%v err=%v", response, found, err)
	}
	registry, err = DefaultRegistry(economyStub{err: remoteCodeStub("COMMIT_UNKNOWN")})
	if err != nil {
		t.Fatal(err)
	}
	response, found, err = registry.Execute(ctx, "daily", nil)
	if !found || !errors.As(err, &privateResponse) || !strings.Contains(privateResponse.Message, "Check your balance") {
		t.Fatalf("unknown daily outcome response=%q found=%v err=%v", response, found, err)
	}
}

func TestWalletHistoryIsPrivateGuildScopedAndBounded(t *testing.T) {
	database := &economyHistoryStub{page: catalog.EconomyHistoryPage{Entries: []catalog.EconomyLedgerEntry{
		{Sequence: 2, ID: "second", GuildID: "guild-1", UserID: "user-1", Kind: "purchase", WalletDelta: -25,
			WalletBalance: 75, OccurredAt: time.Date(2026, 11, 29, 12, 30, 0, 0, time.UTC)},
		{Sequence: 1, ID: "first", GuildID: "guild-1", UserID: "user-1", Kind: "daily", WalletDelta: 100,
			WalletBalance: 100, OccurredAt: time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)},
	}}}
	registry, err := DefaultRegistry(database)
	if err != nil {
		t.Fatal(err)
	}
	definition, ok := registry.Definition("wallet-history")
	if !ok || !definition.Ephemeral {
		t.Fatalf("wallet history definition=%+v found=%v", definition, ok)
	}
	ctx := WithInvocation(context.Background(), Invocation{GuildID: "guild-1", UserID: "user-1", PrivateResponse: true})
	response, handled, err := registry.Execute(ctx, "wallet-history", nil)
	if err != nil || !handled || !strings.Contains(response, "purchase: -25 Neko Coins") || !strings.Contains(response, "daily: +100 Neko Coins") ||
		database.calls != 1 || database.guild != "guild-1" || database.user != "user-1" || database.cursor != "" || database.limit != 5 {
		t.Fatalf("wallet-history response=%q handled=%v err=%v call=%+v", response, handled, err, database)
	}
	callCount := database.calls
	response, handled, err = registry.Execute(context.Background(), "wallet-history", nil)
	if err != nil || !handled || !strings.Contains(response, "only in a server") || database.calls != callCount {
		t.Fatalf("guild-less history response=%q handled=%v err=%v calls=%d", response, handled, err, database.calls)
	}
	publicCtx := WithInvocation(context.Background(), Invocation{GuildID: "guild-1", UserID: "user-1"})
	response, handled, err = registry.Execute(publicCtx, "wallet-history", nil)
	if err != nil || !handled || !strings.Contains(response, "use the private /wallet-history") || database.calls != callCount {
		t.Fatalf("public history response=%q handled=%v err=%v calls=%d", response, handled, err, database.calls)
	}
}

func TestWalletAuditIsAdminOnlyPrivateAndSelfScoped(t *testing.T) {
	database := &walletAuditStub{report: nekodbv1.EconomyAudit{GuildID: "guild-1", UserID: "user-1", LedgerEntries: 3, Consistent: true}}
	registry, err := DefaultRegistry(database)
	if err != nil {
		t.Fatal(err)
	}
	definition, ok := registry.Definition("wallet-audit")
	if !ok || !definition.Ephemeral || len(definition.Options) != 0 {
		t.Fatalf("wallet audit definition=%+v found=%v", definition, ok)
	}
	ordinaryUser := WithInvocation(context.Background(), Invocation{GuildID: "guild-1", UserID: "user-1", PrivateResponse: true})
	response, handled, err := registry.Execute(ordinaryUser, "wallet-audit", nil)
	if err != nil || !handled || !strings.Contains(response, "only to server administrators") || database.calls != 0 {
		t.Fatalf("unauthorized audit response=%q handled=%v calls=%d err=%v", response, handled, database.calls, err)
	}
	admin := WithInvocation(context.Background(), Invocation{GuildID: "guild-1", UserID: "user-1", Administrator: true, PrivateResponse: true})
	response, handled, err = registry.Execute(admin, "wallet-audit", nil)
	if err != nil || !handled || response != "Your Neko Coins ledger is consistent. Verified entries: 3. No data was changed." ||
		database.calls != 1 || database.guild != "guild-1" || database.user != "user-1" {
		t.Fatalf("audit response=%q handled=%v calls=%d scope=%s/%s err=%v", response, handled, database.calls, database.guild, database.user, err)
	}
	publicAdmin := WithInvocation(context.Background(), Invocation{GuildID: "guild-1", UserID: "user-1", Administrator: true})
	response, handled, err = registry.Execute(publicAdmin, "wallet-audit", nil)
	if err != nil || !handled || !strings.Contains(response, "private /wallet-audit") || database.calls != 1 {
		t.Fatalf("public audit response=%q handled=%v calls=%d err=%v", response, handled, database.calls, err)
	}
	incorrectScope := &walletAuditStub{report: nekodbv1.EconomyAudit{GuildID: "guild-other", UserID: "user-1", Consistent: true}}
	registry, err = DefaultRegistry(incorrectScope)
	if err != nil {
		t.Fatal(err)
	}
	response, handled, err = registry.Execute(admin, "wallet-audit", nil)
	if err != nil || !handled || !strings.Contains(response, "couldn't verify") {
		t.Fatalf("mismatched audit response=%q handled=%v err=%v", response, handled, err)
	}
	inconsistent := &walletAuditStub{report: nekodbv1.EconomyAudit{GuildID: "guild-1", UserID: "user-1", LedgerEntries: 2},
		err: errors.New("audit did not verify")}
	registry, err = DefaultRegistry(inconsistent)
	if err != nil {
		t.Fatal(err)
	}
	response, handled, err = registry.Execute(admin, "wallet-audit", nil)
	if err != nil || !handled || !strings.Contains(response, "could not be fully verified") || strings.Contains(response, "audit did not verify") {
		t.Fatalf("inconsistent audit response=%q handled=%v err=%v", response, handled, err)
	}
}

func TestPayUsesSharedMentionAndPrefixPathWithStableInvocationID(t *testing.T) {
	database := &transferStub{}
	registry, err := DefaultRegistry(database)
	if err != nil {
		t.Fatal(err)
	}
	definition, ok := registry.Definition("pay")
	if !ok || len(definition.Options) != 2 || definition.Options[0].Type != OptionUser || !definition.Options[0].Required ||
		definition.Options[1].Type != OptionString || !definition.Options[1].Required || !definition.Ephemeral {
		t.Fatalf("pay slash definition=%+v present=%v", definition, ok)
	}
	name, args, matched := ParsePrefix("nya!pay <@!123456789012345678> 25", "999")
	if !matched || name != "pay" || len(args) != 2 {
		t.Fatalf("prefix parse name=%q args=%v matched=%v", name, args, matched)
	}
	ctx := WithInvocation(context.Background(), Invocation{GuildID: "guild-7", UserID: "987654321098765432", RequestID: "discord-message-42"})
	response, found, err := registry.Execute(ctx, name, args)
	if err != nil || !found || response != "Sent 25 Neko Coins to member `123456789012345678`. Your balance is 75." {
		t.Fatalf("pay response=%q found=%v err=%v", response, found, err)
	}
	if !database.called || database.guild != "guild-7" || database.sender != "987654321098765432" ||
		database.recipient != "123456789012345678" || database.amount != 25 || database.key != "discord-message-42" {
		t.Fatalf("transfer request=%+v", database)
	}
}

func TestPayRejectsInvalidOrUnsafeTransfers(t *testing.T) {
	database := &transferStub{}
	registry, err := DefaultRegistry(database)
	if err != nil {
		t.Fatal(err)
	}
	ctx := WithInvocation(context.Background(), Invocation{GuildID: "guild", UserID: "12345", RequestID: "request"})
	for _, args := range [][]string{{"abc", "2"}, {"12345", "2"}, {"23456", "0"}, {"23456", "-1"}, {"23456", "9223372036854775808"}} {
		response, found, err := registry.Execute(ctx, "pay", args)
		if err != nil || !found || response != "Choose another server member and a positive whole-number amount." {
			t.Errorf("invalid pay args=%v response=%q found=%v err=%v", args, response, found, err)
		}
	}
	if database.called {
		t.Fatal("invalid transfer arguments reached the database")
	}
	if _, found, err := registry.Execute(context.Background(), "pay", []string{"23456", "2"}); err != nil || !found {
		t.Fatalf("missing guild response found=%v err=%v", found, err)
	}
	if database.called {
		t.Fatal("serverless transfer reached the database")
	}
	database.insufficient = true
	response, _, err := registry.Execute(ctx, "pay", []string{"23456", "2"})
	if err != nil || response != "Your wallet does not have enough Neko Coins for that transfer." {
		t.Fatalf("insufficient response=%q err=%v", response, err)
	}
	database.insufficient, database.conflict = false, true
	response, _, err = registry.Execute(ctx, "pay", []string{"23456", "2"})
	if err != nil || response != "A wallet update happened at the same time. Please retry; this transfer was not recorded." {
		t.Fatalf("transaction-conflict response=%q err=%v", response, err)
	}
	database.conflict = false
	database.err = remoteCodeStub("COMMIT_UNKNOWN")
	response, _, err = registry.Execute(ctx, "pay", []string{"23456", "2"})
	if err != nil || !strings.Contains(response, "Check both wallets") {
		t.Fatalf("unknown transfer outcome response=%q err=%v", response, err)
	}
}

func TestWeeklyAndWorkCommandsUseSeparateNekoDBRules(t *testing.T) {
	database := &rewardStub{}
	registry, err := DefaultRegistry(database)
	if err != nil {
		t.Fatal(err)
	}
	ctx := WithInvocation(context.Background(), Invocation{GuildID: "guild-7", UserID: "user-9", RequestID: "interaction-51"})
	for _, name := range []string{"weekly", "work"} {
		definition, ok := registry.Definition(name)
		if !ok || !definition.Ephemeral || len(definition.Options) != 0 {
			t.Fatalf("%s definition=%+v present=%v", name, definition, ok)
		}
		response, found, err := registry.Execute(ctx, name, nil)
		want := "You received 500 Neko Coins from your " + name + " reward! Your balance is 500."
		if err != nil || !found || response != want {
			t.Fatalf("%s response=%q found=%v err=%v", name, response, found, err)
		}
		if database.kind != name || database.guild != "guild-7" || database.user != "user-9" || database.key != "interaction-51" {
			t.Fatalf("%s reward request kind=%q guild=%q user=%q key=%q", name, database.kind, database.guild, database.user, database.key)
		}
	}
	database.cooldown = true
	response, found, err := registry.Execute(ctx, "weekly", nil)
	if err != nil || !found || response != "Your weekly reward is not ready yet. Please come back after its cooldown." {
		t.Fatalf("weekly cooldown response=%q found=%v err=%v", response, found, err)
	}
	database.cooldown, database.conflict = false, true
	response, found, err = registry.Execute(ctx, "weekly", nil)
	if err != nil || !found || response != "Your weekly reward met a brief update conflict. Please try again; no reward was recorded." {
		t.Fatalf("weekly transaction-conflict response=%q found=%v err=%v", response, found, err)
	}
	database.conflict = false
	database.err = remoteCodeStub("COMMIT_UNKNOWN")
	response, found, err = registry.Execute(ctx, "work", nil)
	if err != nil || !found || !strings.Contains(response, "Check your Neko Coins balance") {
		t.Fatalf("unknown work outcome response=%q found=%v err=%v", response, found, err)
	}
}

func TestFishingAndMiningUseConfiguredIdempotentNekoDBRewards(t *testing.T) {
	database := &gatheringStub{outcome: "Moon Carp", amount: 20, balance: 120}
	registry, err := DefaultRegistry(database)
	if err != nil {
		t.Fatal(err)
	}
	ctx := WithInvocation(context.Background(), Invocation{GuildID: "guild-7", UserID: "user-9", RequestID: "interaction-51"})
	for _, name := range []string{"fishing", "mining", "crime"} {
		definition, ok := registry.Definition(name)
		if !ok || !definition.Ephemeral || len(definition.Options) != 0 {
			t.Fatalf("%s definition=%+v present=%v", name, definition, ok)
		}
		response, found, err := registry.Execute(ctx, name, nil)
		want := "Your " + name + " trip found Moon Carp! You earned 20 Neko Coins; your balance is 120."
		if name == "crime" {
			want = "You pulled off **Moon Carp** and pocketed 20 Neko Coins. Your balance is 120. This is only a virtual Neko-Tori reward."
		}
		if err != nil || !found || response != want || database.kind != name || database.guild != "guild-7" ||
			database.user != "user-9" || database.key != "interaction-51" {
			t.Fatalf("%s response=%q found=%v request=%+v err=%v", name, response, found, database, err)
		}
	}
	database.duplicate = true
	response, found, err := registry.Execute(ctx, "fishing", nil)
	if err != nil || !found || response != "That fishing result was already recorded: Moon Carp, 20 Neko Coins. Your balance is 120." {
		t.Fatalf("fishing replay response=%q found=%v err=%v", response, found, err)
	}
	database.cooldown = true
	response, found, err = registry.Execute(ctx, "mining", nil)
	if err != nil || !found || response != "Your mining cooldown is still active. Please try again later." {
		t.Fatalf("mining cooldown response=%q found=%v err=%v", response, found, err)
	}
	database.cooldown, database.conflict = false, true
	response, found, err = registry.Execute(ctx, "fishing", nil)
	if err != nil || !found || response != "Your fishing activity met a brief update conflict. Please try again; no reward was recorded." {
		t.Fatalf("fishing conflict response=%q found=%v err=%v", response, found, err)
	}
	name, args, matched := ParsePrefix("nya!fishing", "bot-1")
	if !matched || name != "fishing" || len(args) != 0 {
		t.Fatalf("fishing prefix parse name=%q args=%v matched=%v", name, args, matched)
	}
}

func TestGatheringConfigurationAndUnknownCommitFailuresAreSafe(t *testing.T) {
	for _, test := range []struct{ kind, code, want string }{
		{"crime", "NOT_FOUND", "Crime rewards are not configured or enabled"},
		{"crime", "DISABLED", "Crime rewards are not configured or enabled"},
		{"crime", "COMMIT_UNKNOWN", "Check your Neko Coin balance before trying again"},
		{"fishing", "DISABLED", "Fishing rewards are not configured or enabled"},
		{"mining", "COMMIT_UNKNOWN", "your mining reward was saved"},
	} {
		database := &gatheringStub{err: errorCodeStub(test.code)}
		registry, err := DefaultRegistry(database)
		if err != nil {
			t.Fatal(err)
		}
		ctx := WithInvocation(context.Background(), Invocation{GuildID: "223456789012345678", UserID: "323456789012345678", RequestID: "crime-failure-check"})
		response, found, err := registry.Execute(ctx, test.kind, nil)
		if err != nil || !found || !strings.Contains(response, test.want) || database.kind != test.kind {
			t.Fatalf("code=%s response=%q found=%v err=%v adapter=%+v", test.code, response, found, err, database)
		}
	}
}

func TestRobRequiresVerifiedGuildMemberAndUsesIdempotentNekoDBResult(t *testing.T) {
	const guildID, actorID, targetID = "123456789012345678", "223456789012345678", "323456789012345678"
	database := &robStub{result: nekodbv1.RobResult{GuildID: guildID, ActorID: actorID, TargetID: targetID,
		Succeeded: true, Amount: 25, ActorBalance: 25, TargetBalance: 75, AttemptedAt: time.Now().UTC(), DefinitionVersion: 1}}
	registry, err := DefaultRegistry(database)
	if err != nil {
		t.Fatal(err)
	}
	definition, ok := registry.Definition("rob")
	if !ok || !definition.Ephemeral || len(definition.Options) != 1 || definition.Options[0].Type != OptionUser || !definition.Options[0].Required {
		t.Fatalf("rob definition=%+v present=%v", definition, ok)
	}
	name, args, matched := ParsePrefix("nya!rob <@!"+targetID+">", "bot")
	if !matched {
		t.Fatal("rob prefix did not parse")
	}
	ctx := WithInvocation(context.Background(), Invocation{GuildID: guildID, UserID: actorID, RequestID: "423456789012345678"})
	response, handled, err := registry.Execute(ctx, name, args)
	if err != nil || !handled || !strings.Contains(response, "can't verify") || database.key != "" {
		t.Fatalf("unverified target response=%q handled=%v key=%q err=%v", response, handled, database.key, err)
	}
	ctx = WithInvocation(context.Background(), Invocation{GuildID: guildID, UserID: actorID, RequestID: "423456789012345678",
		GuildMemberCheck: &socialMemberCheck{allowedGuild: guildID, allowedUser: targetID}})
	response, handled, err = registry.Execute(ctx, name, args)
	if err != nil || !handled || !strings.Contains(response, "got away with 25 Neko Coins") ||
		database.guild != guildID || database.actor != actorID || database.target != targetID || database.key != "423456789012345678" {
		t.Fatalf("verified rob response=%q handled=%v call=%+v err=%v", response, handled, database, err)
	}
	database.duplicate = true
	response, handled, err = registry.Execute(ctx, name, args)
	if err != nil || !handled || !strings.Contains(response, "already recorded") {
		t.Fatalf("rob replay response=%q handled=%v err=%v", response, handled, err)
	}
	database.duplicate, database.err = false, remoteCodeStub("COMMIT_UNKNOWN")
	response, handled, err = registry.Execute(ctx, name, args)
	if err != nil || !handled || !strings.Contains(response, "Check your wallet") {
		t.Fatalf("unknown robbery outcome response=%q handled=%v err=%v", response, handled, err)
	}
}

func TestWaterAtreeUsesGuildScopedDurableCounterAndReplay(t *testing.T) {
	database := &treeWaterStub{count: 1}
	registry, err := DefaultRegistry(database)
	if err != nil {
		t.Fatal(err)
	}
	definition, ok := registry.Definition("wateratree")
	if !ok || definition.Ephemeral || len(definition.Options) != 0 {
		t.Fatalf("wateratree definition=%+v present=%v", definition, ok)
	}
	name, args, matched := ParsePrefix("nya!wateratree", "bot")
	if !matched {
		t.Fatal("wateratree prefix did not parse")
	}
	ctx := WithInvocation(context.Background(), Invocation{GuildID: "guild-water", UserID: "member-water", RequestID: "request-water-1"})
	response, handled, err := registry.Execute(ctx, name, args)
	if err != nil || !handled || !strings.Contains(response, "received 1 waterings") || database.guild != "guild-water" || database.key != "request-water-1" {
		t.Fatalf("wateratree response=%q handled=%v call=%+v err=%v", response, handled, database, err)
	}
	database.duplicate = true
	response, handled, err = registry.Execute(ctx, name, args)
	if err != nil || !handled || !strings.Contains(response, "already counted") {
		t.Fatalf("wateratree replay response=%q handled=%v err=%v", response, handled, err)
	}
	if _, handled, err := registry.Execute(context.Background(), name, args); err != nil || !handled {
		t.Fatalf("guildless wateratree should be handled safely: handled=%v err=%v", handled, err)
	}
}

func TestSlotsCommandUsesNekoDBAndValidatesWagers(t *testing.T) {
	database := &slotsStub{spin: nekodbv1.SlotsResult{GuildID: "guild-7", UserID: "user-9", Bet: 25, Payout: 50,
		Net: 25, Balance: 125, Symbols: [3]string{"moon", "moon", "moon"},
		PlayedAt: time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC), DefinitionVersion: 3}}
	registry, err := DefaultRegistry(database)
	if err != nil {
		t.Fatal(err)
	}
	definition, ok := registry.Definition("slots")
	if !ok || !definition.Ephemeral || len(definition.Options) != 1 || definition.Options[0].Name != "bet" || !definition.Options[0].Required {
		t.Fatalf("slots definition=%+v present=%v", definition, ok)
	}
	ctx := WithInvocation(context.Background(), Invocation{GuildID: "guild-7", UserID: "user-9", RequestID: "interaction-51"})
	response, found, err := registry.Execute(ctx, "slots", []string{"25"})
	if err != nil || !found || response != "The reels stop on **moon · moon · moon**! Your 25 Neko Coins wager paid 50 Neko Coins (+25 net). Wallet: 125." ||
		database.guild != "guild-7" || database.user != "user-9" || database.bet != 25 || database.key != "interaction-51" {
		t.Fatalf("slots response=%q found=%v request=%+v err=%v", response, found, database, err)
	}
	database.duplicate = true
	response, found, err = registry.Execute(ctx, "slots", []string{"25"})
	if err != nil || !found || !strings.Contains(response, "already on record") {
		t.Fatalf("slots duplicate response=%q found=%v err=%v", response, found, err)
	}
	for _, wager := range [][]string{{}, {"0"}, {"-1"}, {"1.5"}, {"1000000001"}, {"25", "25"}} {
		_, found, err := registry.Execute(ctx, "slots", wager)
		if err != nil || !found || database.bet != 25 {
			t.Errorf("invalid wager %q reached database or failed routing: found=%v request=%+v err=%v", wager, found, database, err)
		}
	}
	_, args, matched := ParsePrefix("nya!slots 25", "bot-1")
	if !matched || len(args) != 1 || args[0] != "25" {
		t.Fatalf("slots prefix parse args=%q matched=%v", args, matched)
	}
	database.err = cooldownStub{}
	response, found, err = registry.Execute(ctx, "slots", []string{"25"})
	if err != nil || !found || response != "The reels need a little rest. Your slots cooldown is still active." {
		t.Fatalf("slots cooldown response=%q found=%v err=%v", response, found, err)
	}
	database.err = insufficientFundsStub{}
	response, found, err = registry.Execute(ctx, "slots", []string{"25"})
	if err != nil || !found || response != "Your Neko Coins wallet does not cover that wager. No coins were changed." {
		t.Fatalf("slots insufficient-funds response=%q found=%v err=%v", response, found, err)
	}
	for code, want := range map[string]string{
		"INVALID_REQUEST":      "That wager exceeds this server's configured slots limit. No coins were changed.",
		"IDEMPOTENCY_CONFLICT": "That interaction ID was already used for a different wager. No new spin was made.",
		"COMMIT_UNKNOWN":       "NekoDB could not confirm whether that spin committed. Please do not place another wager until this interaction is reconciled.",
	} {
		database.err = remoteCodeStub(code)
		response, found, err = registry.Execute(ctx, "slots", []string{"25"})
		if err != nil || !found || response != want {
			t.Errorf("slots %s response=%q found=%v err=%v", code, response, found, err)
		}
	}
}

func TestOpenCratesCommandUsesDurableNekoDBResult(t *testing.T) {
	database := &cratesStub{result: nekodbv1.CrateOpenResult{GuildID: "guild-7", UserID: "user-9", CrateID: "mystery-crate",
		CrateName: "Mystery Crate", Opened: 2, Rewards: []nekodbv1.CrateReward{{ID: "moon-gem", Name: "Moon Gem", Count: 4}},
		OpenedAt: time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC), DefinitionVersion: 5}}
	registry, err := DefaultRegistry(database)
	if err != nil {
		t.Fatal(err)
	}
	definition, ok := registry.Definition("opencrates")
	if !ok || !definition.Ephemeral || len(definition.Options) != 1 || definition.Options[0].Name != "amount" || definition.Options[0].Required {
		t.Fatalf("opencrates definition=%+v present=%v", definition, ok)
	}
	ctx := WithInvocation(context.Background(), Invocation{GuildID: "guild-7", UserID: "user-9", RequestID: "interaction-52"})
	_, found, err := registry.Execute(ctx, "opencrates", []string{""})
	if err != nil || !found || database.amount != 1 {
		t.Fatalf("omitted optional amount should default to one crate: amount=%d found=%v err=%v", database.amount, found, err)
	}
	response, found, err := registry.Execute(ctx, "opencrates", []string{"2"})
	if err != nil || !found || response != "You opened 2 Mystery Crate and found Moon Gem × 4." || database.guild != "guild-7" ||
		database.user != "user-9" || database.amount != 2 || database.key != "interaction-52" {
		t.Fatalf("open response=%q found=%v request=%+v err=%v", response, found, database, err)
	}
	for _, args := range [][]string{{"0"}, {"11"}, {"two"}, {"1", "2"}} {
		_, found, err := registry.Execute(ctx, "opencrates", args)
		if err != nil || !found || database.amount != 2 {
			t.Errorf("invalid args %q reached database or failed routing: found=%v request=%+v err=%v", args, found, database, err)
		}
	}
	name, args, matched := ParsePrefix("nya!opencrates 2", "bot-1")
	if !matched || name != "opencrates" || len(args) != 1 || args[0] != "2" {
		t.Fatalf("opencrates prefix name=%q args=%q matched=%v", name, args, matched)
	}
}

func TestProfileCommandReadsGuildScopedNekoDBProfilePrivately(t *testing.T) {
	database := &profileStub{balance: 625, streak: 3}
	registry, err := DefaultRegistry(database)
	if err != nil {
		t.Fatal(err)
	}
	definition, ok := registry.Definition("profile")
	if !ok || !definition.Ephemeral || len(definition.Options) != 0 {
		t.Fatalf("profile definition=%+v present=%v", definition, ok)
	}
	ctx := WithInvocation(context.Background(), Invocation{GuildID: "guild-7", UserID: "user-9"})
	response, found, err := registry.Execute(ctx, "profile", nil)
	if err != nil || !found || response != "Your Neko Coins profile: 625 Neko Coins. Daily streak: 3." {
		t.Fatalf("profile response=%q found=%v err=%v", response, found, err)
	}
	if database.guild != "guild-7" || database.user != "user-9" {
		t.Fatalf("profile request guild=%q user=%q", database.guild, database.user)
	}
}

type fullProfileStub struct {
	profileStub
	full nekodbv1.ProfileResult
}

func (s *fullProfileStub) FullProfile(_ context.Context, guildID, userID string) (nekodbv1.ProfileResult, error) {
	s.guild, s.user = guildID, userID
	return s.full, nil
}

func TestProfileEmbedIncludesPrestigeFromOneVerifiedSnapshot(t *testing.T) {
	const guildID, userID = "12345678901234567", "22345678901234567"
	database := &fullProfileStub{full: nekodbv1.ProfileResult{GuildID: guildID, UserID: userID, Balance: 850,
		BankBalance: 120, DailyStreak: 4, Experience: 0, Level: 1, Prestige: 2}}
	registry, err := DefaultRegistry(database)
	if err != nil {
		t.Fatal(err)
	}
	ctx := WithInvocation(context.Background(), Invocation{GuildID: guildID, UserID: userID})
	response, found, err := registry.ExecuteRich(ctx, "profile", nil)
	if err != nil || !found || response.Embed == nil || !strings.Contains(response.Embed.Description, "Prestige: 2") {
		t.Fatalf("profile=%+v found=%v err=%v", response, found, err)
	}
	if database.guild != guildID || database.user != userID || len(response.Embed.Fields) != 5 ||
		response.Embed.Fields[3].Name != "Prestige" || response.Embed.Fields[3].Value != "2" {
		t.Fatalf("profile fields=%+v scope=%s/%s", response.Embed.Fields, database.guild, database.user)
	}
	bad := database.full
	bad.GuildID = "32345678901234567"
	database.full = bad
	response, found, err = registry.ExecuteRich(ctx, "profile", nil)
	if err != nil || !found || response.Embed == nil || !strings.Contains(response.Embed.Description, "couldn't verify") {
		t.Fatalf("unverified profile=%+v found=%v err=%v", response, found, err)
	}
}

type profilePreferencesStub struct {
	*bankStub
	zone, guild, user, request string
	birthday                   string
	readErr, writeErr          error
}

func (s *profilePreferencesStub) ProfileTimezone(_ context.Context, guild, user string) (string, bool, error) {
	s.guild, s.user = guild, user
	return s.zone, s.zone != "", s.readErr
}

func (s *profilePreferencesStub) SetProfileTimezone(_ context.Context, guild, user, zone, request string) error {
	s.guild, s.user, s.zone, s.request = guild, user, zone, request
	return s.writeErr
}

func (s *profilePreferencesStub) ProfileBirthday(_ context.Context, guild, user string) (string, bool, error) {
	s.guild, s.user = guild, user
	return s.birthday, s.birthday != "", s.readErr
}

func (s *profilePreferencesStub) SetProfileBirthday(_ context.Context, guild, user, date, request string) error {
	s.guild, s.user, s.birthday, s.request = guild, user, date, request
	return s.writeErr
}

func (s *profilePreferencesStub) ClearProfileBirthday(_ context.Context, guild, user, request string) error {
	s.guild, s.user, s.birthday, s.request = guild, user, "", request
	return s.writeErr
}

func TestProfileEmbedTimezoneCommandBankAndPrefixTransferAlias(t *testing.T) {
	database := &profilePreferencesStub{bankStub: &bankStub{wallet: 100, bank: 25}, zone: "Europe/Berlin"}
	registry, err := DefaultRegistry(database)
	if err != nil {
		t.Fatal(err)
	}
	ctx := WithInvocation(context.Background(), Invocation{GuildID: "12345678901234567", UserID: "22345678901234567", RequestID: "request-1"})
	profile, found, err := registry.ExecuteRich(ctx, "profile", nil)
	if err != nil || !found || profile.Embed == nil || profile.Embed.Title != "Neko-Tori profile" || len(profile.Embed.Fields) != 4 {
		t.Fatalf("profile embed=%+v found=%v err=%v", profile, found, err)
	}
	if profile.Embed.Fields[3].Name != "Timezone" || profile.Embed.Fields[3].Value != "Europe/Berlin" {
		t.Fatalf("profile timezone field=%+v", profile.Embed.Fields[3])
	}
	definition, ok := registry.Definition("bank")
	if !ok || !definition.Ephemeral || len(definition.Subcommands) != 3 || definition.Subcommands[0].Name != "balance" {
		t.Fatalf("bank command definition=%+v present=%v", definition, ok)
	}
	response, found, err := registry.Execute(ctx, "bank", []string{"balance"})
	if err != nil || !found || response != "Your Neko Coins: 100 in your wallet and 25 in this server's bank." {
		t.Fatalf("bank balance response=%q found=%v err=%v", response, found, err)
	}
	response, found, err = registry.Execute(ctx, "timezone", []string{"Europe/Paris"})
	if err != nil || !found || response != "Your profile timezone for this server is now Europe/Paris." || database.zone != "Europe/Paris" ||
		database.guild != "12345678901234567" || database.user != "22345678901234567" || database.request != "request-1" {
		t.Fatalf("timezone response=%q found=%v saved=%+v err=%v", response, found, database, err)
	}
	for _, invalid := range []string{"Local", "Not/AZone", " Europe/Berlin"} {
		response, found, err = registry.Execute(ctx, "timezone", []string{invalid})
		if err != nil || !found || !strings.Contains(response, "timezone") {
			t.Fatalf("invalid timezone %q response=%q found=%v err=%v", invalid, response, found, err)
		}
	}
	transfer := &transferStub{}
	transferRegistry, err := DefaultRegistry(transfer)
	if err != nil {
		t.Fatal(err)
	}
	transferContext := WithInvocation(context.Background(), Invocation{GuildID: "12345678901234567", UserID: "22345678901234567", RequestID: "transfer-1"})
	for _, input := range []struct{ content, botID string }{{"nya!givemoney <@32345678901234567> 5", "bot"}, {"<@bot> givemoney <@32345678901234567> 5", "bot"}} {
		name, args, matched := ParsePrefix(input.content, input.botID)
		if !matched || name != "pay" || !reflect.DeepEqual(args, []string{"<@32345678901234567>", "5"}) {
			t.Fatalf("transfer alias %q => name=%q args=%v matched=%v", input.content, name, args, matched)
		}
		if _, handled, executeErr := transferRegistry.Execute(transferContext, name, args); executeErr != nil || !handled ||
			!transfer.called || transfer.guild != "12345678901234567" || transfer.sender != "22345678901234567" ||
			transfer.recipient != "32345678901234567" || transfer.amount != 5 || transfer.key != "transfer-1" {
			t.Fatalf("transfer alias execution=%+v handled=%v err=%v", transfer, handled, executeErr)
		}
	}
	if _, exists := transferRegistry.Definition("givemoney"); exists {
		t.Fatal("givemoney must remain a prefix/mention alias, not a slash command")
	}
	if _, exists := transferRegistry.Definition("pay"); !exists {
		t.Fatal("pay slash command is missing")
	}
}

func TestBountySlashAndPrefixShareEscrowCommand(t *testing.T) {
	database := &bountyCommandStub{}
	registry, err := DefaultRegistry(database)
	if err != nil {
		t.Fatal(err)
	}
	definition, ok := registry.Definition("bounty")
	if !ok || !definition.Ephemeral || len(definition.Subcommands) != 7 {
		t.Fatalf("bounty definition=%+v present=%v", definition, ok)
	}
	ctx := WithInvocation(context.Background(), Invocation{GuildID: "12345678901234567", UserID: "22345678901234567", RequestID: "interaction-1"})
	name, args, matched := ParsePrefix("nya!bounty create 75 Find the silver bell", "bot")
	response, found, err := registry.Execute(ctx, name, args)
	if !matched || !found || err != nil || !strings.Contains(response, "escrowed") ||
		database.lastAction != "create" || database.lastGuild != "12345678901234567" || database.lastUser != "22345678901234567" ||
		database.lastAmount != 75 || database.lastDescription != "Find the silver bell" {
		t.Fatalf("prefix bounty response=%q found=%v matched=%v args=%v request=%+v err=%v", response, found, matched, args, database, err)
	}
	response, found, err = registry.Execute(ctx, "bounty", []string{"claim", "0123456789abcdef"})
	if err != nil || !found || !strings.Contains(response, "claimed") || database.lastAction != "claim" || database.lastID != "0123456789abcdef" {
		t.Fatalf("slash bounty response=%q found=%v request=%+v err=%v", response, found, database, err)
	}
}

func TestBountyTaskTextCannotTriggerDiscordMentions(t *testing.T) {
	got := neutralizeBountyMentions("@everyone <@123456789012345678>")
	if got != "@\u200beveryone <@\u200b123456789012345678>" {
		t.Fatalf("unsafe bounty mention text=%q", got)
	}
}

func TestGiveawaySlashPrefixAndMentionShareNekoDBCommand(t *testing.T) {
	database := &giveawayCommandStub{}
	registry, err := DefaultRegistry(database)
	if err != nil {
		t.Fatal(err)
	}
	definition, ok := registry.Definition("giveaway")
	if !ok || !definition.Ephemeral || len(definition.Subcommands) != 6 {
		t.Fatalf("giveaway definition=%+v present=%v", definition, ok)
	}
	ctx := WithInvocation(context.Background(), Invocation{GuildID: "12345678901234567", UserID: "22345678901234567", RequestID: "interaction-1"})
	name, args, matched := ParsePrefix("nya!giveaway create 250 @everyone tea", "bot")
	response, found, err := registry.Execute(ctx, name, args)
	if !matched || !found || err != nil || !strings.Contains(response, "escrow") || strings.Contains(response, "@everyone") || database.action != "create" ||
		database.guild != "12345678901234567" || database.user != "22345678901234567" || database.amount != 250 || database.title != "@everyone tea" {
		t.Fatalf("prefix response=%q found=%v matched=%v args=%v database=%+v err=%v", response, found, matched, args, database, err)
	}
	name, args, matched = ParsePrefix("<@12345678901234567> giveaway enter 0123456789abcdef", "12345678901234567")
	response, found, err = registry.Execute(ctx, name, args)
	if !matched || !found || err != nil || !strings.Contains(response, "entered") || database.action != "enter" || database.id != "0123456789abcdef" {
		t.Fatalf("mention response=%q found=%v matched=%v args=%v database=%+v err=%v", response, found, matched, args, database, err)
	}
	response, found, err = registry.Execute(ctx, "giveaway", []string{"end", "0123456789abcdef"})
	if err != nil || !found || !strings.Contains(response, "32345678901234567") || database.action != "end" {
		t.Fatalf("slash response=%q found=%v database=%+v err=%v", response, found, database, err)
	}
}

func TestGiveawayTitleMentionsAreNeutralizedInReplies(t *testing.T) {
	if got := neutralizeBountyMentions("@everyone"); got != "@\u200beveryone" {
		t.Fatalf("mention-safe title=%q", got)
	}
}

func TestBirthdayPreferenceCommandIsPrivateAndGuildScoped(t *testing.T) {
	database := &profilePreferencesStub{bankStub: &bankStub{}}
	registry, err := DefaultRegistry(database)
	if err != nil {
		t.Fatal(err)
	}
	definition, ok := registry.Definition("birthday")
	if !ok || !definition.Ephemeral || len(definition.Subcommands) != 3 || definition.Subcommands[0].Name != "set" {
		t.Fatalf("birthday command definition=%+v exists=%v", definition, ok)
	}
	ctx := WithInvocation(context.Background(), Invocation{GuildID: "12345678901234567", UserID: "22345678901234567", RequestID: "birthday-request-1", PrivateResponse: true})
	response, found, err := registry.Execute(ctx, "birthday", []string{"set", "02-29"})
	if err != nil || !found || !strings.Contains(response, "don't store a birth year") || database.birthday != "02-29" ||
		database.guild != "12345678901234567" || database.user != "22345678901234567" || database.request != "birthday-request-1" {
		t.Fatalf("birthday set response=%q found=%v data=%+v err=%v", response, found, database, err)
	}
	response, found, err = registry.Execute(ctx, "birthday", []string{"view"})
	if err != nil || !found || !strings.Contains(response, "02-29") {
		t.Fatalf("birthday view response=%q found=%v err=%v", response, found, err)
	}
	for _, value := range []string{"02-30", "13-01", "1-01", "2020-01-02"} {
		response, found, err = registry.Execute(ctx, "birthday", []string{"set", value})
		if err != nil || !found || !strings.Contains(response, "MM-DD") || database.birthday != "02-29" {
			t.Fatalf("invalid birthday %q response=%q found=%v retained=%q err=%v", value, response, found, database.birthday, err)
		}
	}
	name, args, matched := ParsePrefix("nya!birthday set 04-23", "900")
	if !matched || name != "birthday" || !reflect.DeepEqual(args, []string{"set", "04-23"}) {
		t.Fatalf("birthday prefix=%q args=%v matched=%v", name, args, matched)
	}
	publicContext := WithInvocation(context.Background(), Invocation{GuildID: "12345678901234567", UserID: "22345678901234567", RequestID: "public-birthday-request"})
	response, found, err = registry.Execute(publicContext, "birthday", []string{"view"})
	if err != nil || !found || !strings.Contains(response, "use the private /birthday") || strings.Contains(response, "02-29") {
		t.Fatalf("public birthday view leaked preference: response=%q found=%v err=%v", response, found, err)
	}
	response, found, err = registry.Execute(ctx, "birthday", []string{"clear"})
	if err != nil || !found || !strings.Contains(response, "removed") || database.birthday != "" {
		t.Fatalf("birthday clear response=%q found=%v data=%+v err=%v", response, found, database, err)
	}
}

type achievementProfileStub struct {
	wallet int64
	streak uint64
	xp     int64
	level  uint64
	err    error
	guild  string
	user   string
}

func (s *achievementProfileStub) Health(context.Context) error { return nil }
func (s *achievementProfileStub) BankProgress(_ context.Context, guild, user string) (int64, int64, uint64, int64, uint64, error) {
	s.guild, s.user = guild, user
	return s.wallet, 0, s.streak, s.xp, s.level, s.err
}

func TestAchievementsAreGuildScopedReadOnlyCurrentProfileMilestones(t *testing.T) {
	database := &achievementProfileStub{wallet: 1000, streak: 7, xp: 1, level: 5}
	registry, err := DefaultRegistry(database)
	if err != nil {
		t.Fatal(err)
	}
	definition, ok := registry.Definition("achievements")
	if !ok || !definition.Ephemeral || definition.EmbedHandler == nil {
		t.Fatalf("achievements definition=%+v exists=%v", definition, ok)
	}
	ctx := WithInvocation(context.Background(), Invocation{GuildID: "guild-a", UserID: "user-a"})
	result, found, err := registry.ExecuteRich(ctx, "achievements", nil)
	if err != nil || !found || result.Embed == nil || len(result.Embed.Fields) != 4 {
		t.Fatalf("achievement result=%+v found=%v err=%v", result, found, err)
	}
	for _, field := range result.Embed.Fields {
		if field.Value != "Unlocked" {
			t.Errorf("milestone %q should be unlocked at its threshold, got %q", field.Name, field.Value)
		}
	}
	if database.guild != "guild-a" || database.user != "user-a" ||
		!strings.Contains(result.Embed.Description, "not permanent historical unlocks") {
		t.Fatalf("achievement profile scope or semantics incorrect: guild=%q user=%q description=%q", database.guild, database.user, result.Embed.Description)
	}
	database.wallet, database.streak, database.xp, database.level = 999, 6, 0, 4
	result, found, err = registry.ExecuteRich(ctx, "achievements", nil)
	if err != nil || !found || result.Embed == nil {
		t.Fatalf("locked achievement result=%+v found=%v err=%v", result, found, err)
	}
	for _, field := range result.Embed.Fields {
		if !strings.HasPrefix(field.Value, "Locked — ") {
			t.Errorf("milestone %q should remain locked below threshold, got %q", field.Name, field.Value)
		}
	}
	failedDB := &achievementProfileStub{err: errors.New("synthetic failure")}
	failedRegistry, err := DefaultRegistry(failedDB)
	if err != nil {
		t.Fatal(err)
	}
	failed, found, err := failedRegistry.ExecuteRich(ctx, "achievements", nil)
	if err != nil || !found || failed.Embed == nil || failed.Embed.Description != "I couldn't read your guild profile right now." {
		t.Fatalf("database failure leaked details or failed command handling: result=%+v found=%v err=%v", failed, found, err)
	}
}

type durableAchievementStub struct {
	result nekodbv1.AchievementsResult
	action string
	key    string
}

func (s *durableAchievementStub) Health(context.Context) error { return nil }
func (s *durableAchievementStub) Achievement(_ context.Context, guild, user, action, achievementID, requestID, idempotencyKey string) (nekodbv1.AchievementsResult, bool, error) {
	s.action, s.key = action, idempotencyKey
	s.result.GuildID, s.result.UserID, s.result.Action = guild, user, action
	if action == "claim" {
		s.result.AchievementID, s.result.RewardNekoCoins, s.result.Balance = achievementID, 40, 140
		s.result.ClaimedAt = time.Now().UTC()
	}
	return s.result, false, nil
}

func TestAchievementsCommandReadsAndClaimsThroughDurableDatabase(t *testing.T) {
	database := &durableAchievementStub{result: nekodbv1.AchievementsResult{DefinitionVersion: 2, Balance: 100,
		Items: []nekodbv1.AchievementItem{{ID: "first-steps", Name: "First Steps", RewardNekoCoins: 40, Unlocked: true}}}}
	registry, err := DefaultRegistry(database)
	if err != nil {
		t.Fatal(err)
	}
	definition, ok := registry.Definition("achievements")
	if !ok || definition.EmbedHandler == nil || len(definition.Options) != 1 || definition.Options[0].Name != "claim" {
		t.Fatalf("durable achievements command definition=%+v exists=%v", definition, ok)
	}
	ctx := WithInvocation(context.Background(), Invocation{GuildID: "guild-a", UserID: "member-a", RequestID: "request-99"})
	listed, found, err := registry.ExecuteRich(ctx, "achievements", nil)
	if err != nil || !found || listed.Embed == nil || len(listed.Embed.Fields) != 1 || database.action != "list" {
		t.Fatalf("achievements list=%+v found=%v err=%v", listed, found, err)
	}
	claimed, found, err := registry.ExecuteRich(ctx, "achievements", []string{"first-steps"})
	if err != nil || !found || claimed.Embed == nil || database.action != "claim" || database.key != "request-99" ||
		!strings.Contains(claimed.Embed.Description, "40 Neko Coins") || !strings.Contains(claimed.Embed.Description, "140 Neko Coins") {
		t.Fatalf("achievement claim=%+v found=%v action=%q idempotency=%q err=%v", claimed, found, database.action, database.key, err)
	}
}

func TestPingReportsOnlyMeasuredGatewayLatency(t *testing.T) {
	registry, err := DefaultRegistry(healthStub{})
	if err != nil {
		t.Fatal(err)
	}
	ctx := WithInvocation(context.Background(), Invocation{GatewayLatency: 42 * time.Millisecond})
	response, found, err := registry.Execute(ctx, "ping", nil)
	if err != nil || !found || response != "Pong! Neko-Tori is responding. Discord gateway latency: 42 ms." {
		t.Fatalf("measured ping=%q found=%v err=%v", response, found, err)
	}
	response, found, err = registry.Execute(context.Background(), "ping", nil)
	if err != nil || !found || !strings.Contains(response, "latency is not available") {
		t.Fatalf("unknown ping=%q found=%v err=%v", response, found, err)
	}
}

func TestNoStakesMinigamesRegisterAndValidateInputs(t *testing.T) {
	registry, err := DefaultRegistry(healthStub{})
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"coinflip", "rockpaperscissors", "8ball"} {
		if _, ok := registry.Definition(name); !ok {
			t.Fatalf("minigame %q was not registered", name)
		}
	}
	name, args, matched := ParsePrefix("nya!coinflip", "bot")
	if !matched || name != "coinflip" || len(args) != 0 {
		t.Fatalf("coinflip prefix name=%q args=%v matched=%v", name, args, matched)
	}
	for _, input := range []struct {
		name  string
		args  []string
		valid func(string) bool
	}{
		{"coinflip", nil, func(response string) bool { return response == "Heads!" || response == "Tails!" }},
		{"rockpaperscissors", []string{"rock"}, func(response string) bool { return strings.Contains(response, "chose rock") }},
		{"8ball", []string{"Will", "this", "work?"}, func(response string) bool { return response != "" && !strings.Contains(response, "question") }},
	} {
		response, found, executeErr := registry.Execute(context.Background(), input.name, input.args)
		if executeErr != nil || !found || !input.valid(response) {
			t.Fatalf("%s response=%q found=%v err=%v", input.name, response, found, executeErr)
		}
	}
	response, found, err := registry.Execute(context.Background(), "rockpaperscissors", []string{"lizard"})
	if err != nil || !found || !strings.Contains(response, "Choose rock, paper, or scissors") {
		t.Fatalf("invalid RPS response=%q found=%v err=%v", response, found, err)
	}
	response, found, err = registry.Execute(context.Background(), "8ball", []string{strings.Repeat("x", 501)})
	if err != nil || !found || !strings.Contains(response, "500") {
		t.Fatalf("oversized 8ball response=%q found=%v err=%v", response, found, err)
	}
}

func TestRockPaperScissorsSupportsFreeAndNekoDBWagerModes(t *testing.T) {
	stub := &rpsStub{result: nekodbv1.RockPaperScissorsResult{GuildID: "223456789012345678", UserID: "323456789012345678",
		Choice: "rock", Outcome: "scissors", Won: true, Bet: 25, Payout: 50, Net: 25, Balance: 75,
		PlayedAt: time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC), DefinitionVersion: 1}}
	registry, err := DefaultRegistry(stub)
	if err != nil {
		t.Fatal(err)
	}
	definition, ok := registry.Definition("rockpaperscissors")
	if !ok || len(definition.Options) != 2 || !definition.Options[0].Required || definition.Options[1].Required {
		t.Fatalf("RPS registration=%+v found=%v", definition, ok)
	}
	free, found, err := registry.Execute(context.Background(), "rockpaperscissors", []string{"rock"})
	if err != nil || !found || !strings.Contains(free, "chose rock") || stub.key != "" {
		t.Fatalf("free RPS=%q found=%v err=%v", free, found, err)
	}
	slashFree, found, err := registry.Execute(context.Background(), "rockpaperscissors", []string{"rock", ""})
	if err != nil || !found || !strings.Contains(slashFree, "chose rock") || stub.key != "" {
		t.Fatalf("free RPS with omitted slash wager=%q found=%v err=%v", slashFree, found, err)
	}
	ctx := WithInvocation(context.Background(), Invocation{GuildID: stub.result.GuildID, UserID: stub.result.UserID, RequestID: "stable-rps-id"})
	response, found, err := registry.Execute(ctx, "rockpaperscissors", []string{"rock", "25"})
	if err != nil || !found || !strings.Contains(response, "payout: 50") || stub.guild != stub.result.GuildID ||
		stub.user != stub.result.UserID || stub.choice != "rock" || stub.bet != 25 || stub.key != "stable-rps-id" {
		t.Fatalf("RPS wager response=%q found=%v stub=%+v err=%v", response, found, stub, err)
	}
	tie := stub.result
	tie.Outcome, tie.Won, tie.Tie, tie.Payout, tie.Net = "rock", false, true, 25, 0
	stub.result = tie
	draw, found, err := registry.Execute(ctx, "rockpaperscissors", []string{"rock", "25"})
	if err != nil || !found || !strings.Contains(draw, "You tied") || !strings.Contains(draw, "payout: 25") {
		t.Fatalf("RPS tie response=%q found=%v err=%v", draw, found, err)
	}
	invalid, _, err := registry.Execute(ctx, "rockpaperscissors", []string{"lizard", "25"})
	if err != nil || !strings.Contains(invalid, "Choose rock") {
		t.Fatalf("invalid RPS response=%q err=%v", invalid, err)
	}
	withoutDB, err := DefaultRegistry(healthStub{})
	if err != nil {
		t.Fatal(err)
	}
	blocked, _, err := withoutDB.Execute(ctx, "rockpaperscissors", []string{"rock", "25"})
	if err != nil || !strings.Contains(blocked, "not configured") || !strings.Contains(blocked, "No coins were changed") {
		t.Fatalf("missing NekoDB response=%q err=%v", blocked, err)
	}
}

func TestCoinflipSupportsFreeAndNekoDBWagerModes(t *testing.T) {
	stub := &coinflipStub{flip: nekodbv1.CoinflipResult{GuildID: "223456789012345678", UserID: "323456789012345678",
		Choice: "heads", Outcome: "heads", Won: true, Bet: 25, Payout: 50, Net: 25, Balance: 75,
		PlayedAt: time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC), DefinitionVersion: 1}}
	registry, err := DefaultRegistry(stub)
	if err != nil {
		t.Fatal(err)
	}
	definition, ok := registry.Definition("coinflip")
	if !ok || len(definition.Options) != 2 || definition.Options[0].Required || definition.Options[1].Required {
		t.Fatalf("coinflip registration=%+v found=%v", definition, ok)
	}
	free, found, err := registry.Execute(context.Background(), "coinflip", nil)
	if err != nil || !found || (free != "Heads!" && free != "Tails!") || stub.key != "" {
		t.Fatalf("free flip=%q found=%v err=%v", free, found, err)
	}
	emptyOptions, found, err := registry.Execute(context.Background(), "coinflip", []string{"", ""})
	if err != nil || !found || (emptyOptions != "Heads!" && emptyOptions != "Tails!") || stub.key != "" {
		t.Fatalf("empty optional slash options should be a free flip: response=%q found=%v err=%v", emptyOptions, found, err)
	}
	ctx := WithInvocation(context.Background(), Invocation{GuildID: stub.flip.GuildID, UserID: stub.flip.UserID, RequestID: "stable-flip-id"})
	response, found, err := registry.Execute(ctx, "coinflip", []string{"heads", "25"})
	if err != nil || !found || !strings.Contains(response, "payout: 50") || stub.guild != stub.flip.GuildID ||
		stub.user != stub.flip.UserID || stub.choice != "heads" || stub.bet != 25 || stub.key != "stable-flip-id" {
		t.Fatalf("wager response=%q found=%v stub=%+v err=%v", response, found, stub, err)
	}
	invalid, _, err := registry.Execute(ctx, "coinflip", []string{"heads"})
	if err != nil || !strings.Contains(invalid, "both a choice and wager") {
		t.Fatalf("partial wager response=%q err=%v", invalid, err)
	}
	withoutDB, err := DefaultRegistry(healthStub{})
	if err != nil {
		t.Fatal(err)
	}
	blocked, _, err := withoutDB.Execute(ctx, "coinflip", []string{"heads", "25"})
	if err != nil || !strings.Contains(blocked, "not configured") {
		t.Fatalf("missing NekoDB response=%q err=%v", blocked, err)
	}
	stub.err = coinflipRemoteError("DISABLED")
	disabled, _, err := registry.Execute(ctx, "coinflip", []string{"heads", "25"})
	if err != nil || !strings.Contains(disabled, "not enabled") || !strings.Contains(disabled, "No coins were changed") {
		t.Fatalf("disabled NekoDB definition response=%q err=%v", disabled, err)
	}
}

func TestQuestionOfTheDayIsPubliclyRoutedAndStableForUTCDate(t *testing.T) {
	day := time.Date(2026, 12, 2, 23, 59, 0, 0, time.UTC)
	first := questionForUTCDate(day)
	if first == "" || first != questionForUTCDate(day.Add(-time.Hour)) {
		t.Fatalf("question changed during same UTC day: %q vs %q", first, questionForUTCDate(day.Add(-time.Hour)))
	}
	if next := questionForUTCDate(day.Add(2 * time.Minute)); next == first {
		t.Fatalf("question did not rotate at UTC midnight: %q", first)
	}
	registry, err := DefaultRegistry(healthStub{})
	if err != nil {
		t.Fatal(err)
	}
	definition, ok := registry.Definition("questionoftheday")
	if !ok || definition.Ephemeral || definition.EmbedHandler == nil || len(definition.Options) != 0 {
		t.Fatalf("questionoftheday definition=%+v exists=%v", definition, ok)
	}
	name, args, matched := ParsePrefix("<@!123> questionoftheday", "123")
	if !matched || name != "questionoftheday" || len(args) != 0 {
		t.Fatalf("mention route name=%q args=%v matched=%v", name, args, matched)
	}
	response, found, err := registry.ExecuteRich(context.Background(), name, args)
	want := questionForUTCDate(time.Now().UTC()) + "\n\nShare your answer with the server!"
	if err != nil || !found || response.Embed == nil || response.Embed.Description != want {
		t.Fatalf("question response=%+v found=%v err=%v; want description %q", response, found, err, want)
	}
}

func TestTriviaUsesDailyQuestionAndValidatesNoStakesAnswers(t *testing.T) {
	day := time.Date(2026, 12, 2, 23, 59, 0, 0, time.UTC)
	dayQuestion := triviaForUTCDate(day)
	if dayQuestion.prompt == "" || dayQuestion.answer < 0 || dayQuestion.answer >= len(dayQuestion.choices) ||
		dayQuestion != triviaForUTCDate(day.Add(-time.Hour)) || dayQuestion == triviaForUTCDate(day.Add(2*time.Minute)) {
		t.Fatalf("daily trivia rotation or answer definition is invalid: %+v", dayQuestion)
	}
	question := triviaForUTCDate(time.Now().UTC())
	registry, err := DefaultRegistry(healthStub{})
	if err != nil {
		t.Fatal(err)
	}
	definition, ok := registry.Definition("trivia")
	if !ok || definition.Ephemeral || definition.EmbedHandler == nil || len(definition.Options) != 1 ||
		definition.Options[0].Name != "answer" || definition.Options[0].Required {
		t.Fatalf("trivia definition=%+v exists=%v", definition, ok)
	}
	questionResult, found, err := registry.ExecuteRich(context.Background(), "trivia", nil)
	if err != nil || !found || questionResult.Embed == nil || !strings.Contains(questionResult.Embed.Description, question.prompt) ||
		!strings.Contains(questionResult.Embed.Description, "A. ") || !strings.Contains(questionResult.Embed.Description, "D. ") ||
		!strings.Contains(questionResult.Embed.Description, "No Neko Coins") {
		t.Fatalf("trivia question=%+v description=%q expected_prompt=%q found=%v err=%v", questionResult, questionResult.Embed.Description, question.prompt, found, err)
	}
	correct := string(rune('A' + question.answer))
	correctResult, found, err := registry.ExecuteRich(context.Background(), "trivia", []string{strings.ToLower(correct)})
	if err != nil || !found || correctResult.Embed == nil || !strings.Contains(correctResult.Embed.Description, "Correct!") {
		t.Fatalf("correct trivia answer=%+v found=%v err=%v", correctResult, found, err)
	}
	wrong := string(rune('A' + (question.answer+1)%len(question.choices)))
	wrongResult, found, err := registry.ExecuteRich(context.Background(), "trivia", []string{wrong})
	if err != nil || !found || wrongResult.Embed == nil || !strings.Contains(wrongResult.Embed.Description, "Not quite") ||
		!strings.Contains(wrongResult.Embed.Description, question.choices[question.answer]) {
		t.Fatalf("incorrect trivia answer=%+v found=%v err=%v", wrongResult, found, err)
	}
	for _, value := range []string{"Z", "AB", "1", ""} {
		invalid, found, err := registry.ExecuteRich(context.Background(), "trivia", []string{value})
		if err != nil || !found || invalid.Embed == nil || !strings.Contains(invalid.Embed.Description, "Choose one answer") {
			t.Errorf("invalid trivia answer %q => %+v found=%v err=%v", value, invalid, found, err)
		}
	}
	name, args, matched := ParsePrefix("nya!trivia B", "123")
	if !matched || name != "trivia" || !reflect.DeepEqual(args, []string{"B"}) {
		t.Fatalf("trivia prefix name=%q args=%v matched=%v", name, args, matched)
	}
}

func TestColorCommandRendersValidatedPreviewForCommandStyles(t *testing.T) {
	registry, err := DefaultRegistry(healthStub{})
	if err != nil {
		t.Fatal(err)
	}
	definition, ok := registry.Definition("color")
	if !ok || definition.EmbedHandler == nil || !definition.Ephemeral || len(definition.Options) != 1 || definition.Options[0].Name != "hex" {
		t.Fatalf("color command definition=%+v exists=%v", definition, ok)
	}
	result, found, err := registry.ExecuteRich(context.Background(), "color", []string{"#b84a76"})
	if err != nil || !found || result.Embed == nil || result.Embed.Color != 0xB84A76 || result.Embed.Description != "Preview: #B84A76" {
		t.Fatalf("color embed=%+v found=%v err=%v", result, found, err)
	}
	name, args, matched := ParsePrefix("nya!color 00aaff", "123")
	if !matched || name != "color" || len(args) != 1 {
		t.Fatalf("color prefix name=%q args=%v matched=%v", name, args, matched)
	}
	result, found, err = registry.ExecuteRich(context.Background(), name, args)
	if err != nil || !found || result.Embed == nil || result.Embed.Color != 0x00AAFF {
		t.Fatalf("prefix color embed=%+v found=%v err=%v", result, found, err)
	}
	name, args, matched = ParsePrefix("<@!123> color #112233", "123")
	if !matched || name != "color" || len(args) != 1 {
		t.Fatalf("mention color name=%q args=%v matched=%v", name, args, matched)
	}
	result, found, err = registry.ExecuteRich(context.Background(), name, args)
	if err != nil || !found || result.Embed == nil || result.Embed.Color != 0x112233 {
		t.Fatalf("mention color embed=%+v found=%v err=%v", result, found, err)
	}
	for _, value := range []string{"fff", "gggggg", "1234567", "#12 456"} {
		result, found, err = registry.ExecuteRich(context.Background(), "color", []string{value})
		if err != nil || !found || result.Embed == nil || result.Embed.Color != 0x7B4B94 ||
			!strings.Contains(result.Embed.Description, "six hexadecimal digits") {
			t.Errorf("invalid color %q response=%+v found=%v err=%v", value, result, found, err)
		}
	}
}

type publicLookupStub struct {
	article community.WikipediaArticle
	repo    community.GitHubRepository
	fandom  community.FandomArticle
	err     error
	query   string
	name    string
	wiki    string
}

func (s *publicLookupStub) WikipediaSearch(_ context.Context, query string) (community.WikipediaArticle, error) {
	s.query = query
	return s.article, s.err
}

func (s *publicLookupStub) GitHubRepository(_ context.Context, name string) (community.GitHubRepository, error) {
	s.name = name
	return s.repo, s.err
}

func (s *publicLookupStub) FandomSearch(_ context.Context, wiki, query string) (community.FandomArticle, error) {
	s.wiki, s.query = wiki, query
	return s.fandom, s.err
}

func TestWikipediaAndGitHubCommandsUseReadOnlyLookupAndRenderEmbeds(t *testing.T) {
	registry, err := DefaultRegistry(healthStub{})
	if err != nil {
		t.Fatal(err)
	}
	lookup := &publicLookupStub{article: community.WikipediaArticle{Title: "Tea party", Summary: "A gathering around tea.", URL: "https://en.wikipedia.org/wiki/Tea_party"},
		fandom: community.FandomArticle{Title: "Moon Kingdom", Summary: "A world of moonlit cats.", URL: "https://zelda.fandom.com/wiki/Moon_Kingdom"},
		repo:   community.GitHubRepository{FullName: "octo/cat", Description: "A curious cat.", URL: "https://github.com/octo/cat", Stars: 12, Forks: 3, OpenIssues: 2, DefaultBranch: "main"}}
	registry.public = lookup
	wiki, found, err := registry.ExecuteRich(context.Background(), "wikipedia", []string{"tea", "party"})
	if err != nil || !found || wiki.Embed == nil || wiki.Embed.Title != "Tea party" || lookup.query != "tea party" {
		t.Fatalf("Wikipedia command response=%+v found=%v query=%q err=%v", wiki, found, lookup.query, err)
	}
	fandomDefinition, exists := registry.Definition("fandoms")
	if !exists || !fandomDefinition.Ephemeral || len(fandomDefinition.Options) != 2 || fandomDefinition.Options[0].Name != "wiki" || fandomDefinition.Options[1].Name != "query" {
		t.Fatalf("Fandom command definition=%+v present=%v", fandomDefinition, exists)
	}
	fandom, found, err := registry.ExecuteRich(context.Background(), "fandoms", []string{"zelda.fandom.com", "moon", "kingdom"})
	if err != nil || !found || fandom.Embed == nil || fandom.Embed.Title != "Moon Kingdom" || lookup.wiki != "zelda.fandom.com" || lookup.query != "moon kingdom" {
		t.Fatalf("Fandom command=%+v found=%v wiki=%q query=%q err=%v", fandom, found, lookup.wiki, lookup.query, err)
	}
	github, found, err := registry.ExecuteRich(context.Background(), "github", []string{"octo/cat"})
	if err != nil || !found || github.Embed == nil || github.Embed.Title != "octo/cat" || len(github.Embed.Fields) != 5 || lookup.name != "octo/cat" {
		t.Fatalf("GitHub command response=%+v found=%v repository=%q err=%v", github, found, lookup.name, err)
	}
	lookup.err = community.ErrRateLimited
	wiki, found, err = registry.ExecuteRich(context.Background(), "wikipedia", []string{"cat"})
	if err != nil || !found || wiki.Embed == nil || !strings.Contains(wiki.Embed.Description, "rate-limited") {
		t.Fatalf("rate-limited Wikipedia command=%+v found=%v err=%v", wiki, found, err)
	}
}

func TestGuildBankCommandsUseGuildScopedStableInvocationAndPrivateResponses(t *testing.T) {
	database := &bankStub{wallet: 100}
	registry, err := DefaultRegistry(database)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"deposit", "withdraw"} {
		definition, ok := registry.Definition(name)
		if !ok || !definition.Ephemeral || len(definition.Options) != 1 || definition.Options[0].Name != "amount" {
			t.Fatalf("bank command %q definition=%+v present=%v", name, definition, ok)
		}
	}
	ctx := WithInvocation(context.Background(), Invocation{GuildID: "guild-7", UserID: "user-9", RequestID: "discord-bank-1"})
	name, args, matched := ParsePrefix("nya!deposit 35", "bot-1")
	if !matched || name != "deposit" || !reflect.DeepEqual(args, []string{"35"}) {
		t.Fatalf("deposit prefix parse name=%q args=%v matched=%v", name, args, matched)
	}
	response, found, err := registry.Execute(ctx, name, args)
	if err != nil || !found || response != "Deposit complete: 35 Neko Coins. Your wallet has 65 and your bank has 35." {
		t.Fatalf("deposit response=%q found=%v err=%v", response, found, err)
	}
	if database.action != "deposit" || database.amount != 35 || database.key != "discord-bank-1" {
		t.Fatalf("bank call action=%q amount=%d key=%q", database.action, database.amount, database.key)
	}
	database.duplicate = true
	response, found, err = registry.Execute(ctx, name, args)
	if err != nil || !found || !strings.Contains(response, "already recorded") {
		t.Fatalf("deposit replay response=%q found=%v err=%v", response, found, err)
	}
	for _, invalid := range []string{"0", "-1", "1.5", "9223372036854775808"} {
		response, found, err = registry.Execute(ctx, "deposit", []string{invalid})
		if err != nil || !found || response != "The amount must be a positive whole number." {
			t.Fatalf("invalid amount %q response=%q found=%v err=%v", invalid, response, found, err)
		}
	}
	database.duplicate = false
	response, found, err = registry.Execute(ctx, "withdraw", []string{"10"})
	if err != nil || !found || response != "Withdraw complete: 10 Neko Coins. Your wallet has 75 and your bank has 25." {
		t.Fatalf("withdraw response=%q found=%v err=%v", response, found, err)
	}
	profile, found, err := registry.Execute(ctx, "profile", nil)
	if err != nil || !found || profile != "Your Neko Coins profile: 75 in your wallet and 25 in the guild bank. Daily streak: 2. XP: 30. Level: 2." {
		t.Fatalf("bank profile=%q found=%v err=%v", profile, found, err)
	}
	noServer := WithInvocation(context.Background(), Invocation{UserID: "user-9", RequestID: "discord-bank-2"})
	response, found, err = registry.Execute(noServer, "deposit", []string{"1"})
	if err != nil || !found || response != "The guild bank is available only in a server." {
		t.Fatalf("DM bank response=%q found=%v err=%v", response, found, err)
	}
	database.err = insufficientStub{}
	response, found, err = registry.Execute(ctx, "deposit", []string{"500"})
	if err != nil || !found || response != "Your wallet does not have enough Neko Coins for that deposit." {
		t.Fatalf("insufficient bank response=%q found=%v err=%v", response, found, err)
	}
	database.err = remoteCodeStub("COMMIT_UNKNOWN")
	response, found, err = registry.Execute(ctx, "withdraw", []string{"10"})
	if err != nil || !found || !strings.Contains(response, "Check your wallet and bank balances") {
		t.Fatalf("unknown bank outcome response=%q found=%v err=%v", response, found, err)
	}
	database.err = errors.New("unexpected transport failure")
	response, found, err = registry.Execute(ctx, "deposit", []string{"10"})
	if err != nil || !found || !strings.Contains(response, "Check your wallet and bank balances") || strings.Contains(response, "retry the same request") {
		t.Fatalf("unclassified bank failure response=%q found=%v err=%v", response, found, err)
	}
}

func TestKreditCommandUsesNekoDBAndDurableInteractionKey(t *testing.T) {
	loan := &loanStub{result: nekodbv1.LoanResult{Fee: 25, DebtBalance: 525, WalletBalance: 500,
		TransactedAt: time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC), DefinitionVersion: 3}}
	registry, err := DefaultRegistry(loan)
	if err != nil {
		t.Fatal(err)
	}
	definition, ok := registry.Definition("kredit")
	if !ok || !definition.Ephemeral || len(definition.Subcommands) != 3 {
		t.Fatalf("kredit command registration=%+v present=%v", definition, ok)
	}
	ctx := WithInvocation(context.Background(), Invocation{GuildID: "223456789012345678", UserID: "323456789012345678", RequestID: "423456789012345678"})
	response, found, err := registry.Execute(ctx, "kredit", []string{"borrow", "500"})
	want := "Loan recorded: 500 Neko Coins added to your wallet, with a one-time fee of 25. You now owe 525 and have 500 in your wallet."
	if err != nil || !found || response != want || loan.action != "borrow" || loan.amount != 500 ||
		loan.request != "loan-423456789012345678" || loan.key != loan.request {
		t.Fatalf("borrow response=%q found=%v call=%+v err=%v", response, found, loan, err)
	}
	loan.duplicate = true
	response, found, err = registry.Execute(ctx, "kredit", []string{"borrow", "500"})
	if err != nil || !found || !strings.Contains(response, "already recorded") {
		t.Fatalf("duplicate response=%q found=%v err=%v", response, found, err)
	}
	loan.duplicate = false
	loan.result.DebtBalance, loan.result.WalletBalance = 525, 500
	response, found, err = registry.Execute(ctx, "kredit", []string{"status"})
	if err != nil || !found || response != "Your loan status: 525 Neko Coins owed, 500 Neko Coins in your wallet." || loan.action != "status" {
		t.Fatalf("status response=%q found=%v action=%q err=%v", response, found, loan.action, err)
	}
	loan.err = loanRemoteError("LOAN_OUTSTANDING")
	response, found, err = registry.Execute(ctx, "kredit", []string{"borrow", "10"})
	if err != nil || !found || response != "You already have an outstanding loan in Neko Coins. Repay it before borrowing again." {
		t.Fatalf("outstanding loan response=%q found=%v err=%v", response, found, err)
	}
	if category := helpCategoryFor("kredit"); category != "economy" {
		t.Fatalf("kredit help category=%q", category)
	}
}

type modmailStub struct {
	guild, channel, requestID                                              string
	replyGuild, replyActor, replyUser, replyBody, replyRequest             string
	configured, available                                                  bool
	setErr, statusErr                                                      error
	sessionAction, sessionGuild, sessionActor, sessionUser, sessionRequest string
	session                                                                nekodbv1.ModmailSession
	transcriptPage                                                         nekodbv1.ModmailTranscriptPage
	transcriptGeneration                                                   uint64
	transcriptMember, transcriptCursor                                     string
	transcriptLimit                                                        int
}

func (s *modmailStub) SetChannel(_ context.Context, guild, channel, requestID string) error {
	s.guild, s.channel, s.requestID = guild, channel, requestID
	return s.setErr
}
func (s *modmailStub) CommandStatus(_ context.Context, _ string) (bool, bool, error) {
	return s.configured, s.available, s.statusErr
}
func (s *modmailStub) Reply(_ context.Context, guild, actor, user, body, request string) error {
	s.replyGuild, s.replyActor, s.replyUser, s.replyBody, s.replyRequest = guild, actor, user, body, request
	return nil
}
func (s *modmailStub) Session(_ context.Context, guild, actor, user string) (nekodbv1.ModmailSession, error) {
	s.sessionGuild, s.sessionActor, s.sessionUser = guild, actor, user
	if s.session.State == "" {
		s.session = nekodbv1.ModmailSession{GuildID: guild, MemberID: user, Generation: 1, State: "open"}
	}
	return s.session, nil
}
func (s *modmailStub) TransitionSession(_ context.Context, guild, actor, user, action, request string) (nekodbv1.ModmailSession, error) {
	s.sessionGuild, s.sessionActor, s.sessionUser, s.sessionAction, s.sessionRequest = guild, actor, user, action, request
	s.session = nekodbv1.ModmailSession{GuildID: guild, MemberID: user, Generation: 1, State: "open", AssignedTo: actor}
	if action == "close" {
		s.session.State = "closed"
	}
	return s.session, nil
}
func (s *modmailStub) ReadTranscript(_ context.Context, guild, actor, member, cursor string, limit int) (nekodbv1.ModmailTranscriptPage, uint64, error) {
	s.sessionGuild, s.sessionActor = guild, actor
	s.transcriptMember, s.transcriptCursor, s.transcriptLimit = member, cursor, limit
	return s.transcriptPage, s.transcriptGeneration, nil
}

func TestModmailAdminCommandsArePrivateAndGuildBound(t *testing.T) {
	service := &modmailStub{configured: true, available: true}
	registry := NewRegistry()
	if err := registry.RegisterModmailCommands(service); err != nil {
		t.Fatal(err)
	}
	definition, ok := registry.Definition("modmail")
	if !ok || !definition.Ephemeral || len(definition.Subcommands) != 9 || definition.Subcommands[0].Name != "set-channel" || definition.Subcommands[2].Name != "reply" {
		t.Fatalf("Modmail slash definition=%+v found=%v", definition, ok)
	}
	unauthorized := WithInvocation(context.Background(), Invocation{GuildID: "guild-1", UserID: "admin-1", RequestID: "interaction-1"})
	response, found, err := registry.Execute(unauthorized, "modmail", []string{"reply", "123456789012345678", "Private response"})
	if err != nil || !found || service.replyUser != "" {
		t.Fatalf("unauthorized Modmail reply response=%q found=%v call=%+v err=%v", response, found, service, err)
	}
	response, found, err = registry.Execute(unauthorized, "modmail", []string{"set-channel", "channel-1"})
	if err != nil || !found || response != "Only server administrators can configure or inspect Modmail." || service.channel != "" {
		t.Fatalf("unauthorized Modmail response=%q found=%v call=%+v err=%v", response, found, service, err)
	}
	admin := WithInvocation(context.Background(), Invocation{GuildID: "guild-1", UserID: "admin-1", RequestID: "interaction-2", Administrator: true})
	response, found, err = registry.Execute(admin, "modmail", []string{"reply", "123456789012345678", "Private response"})
	if err != nil || !found || response != "Your private Modmail reply was delivered." || service.replyGuild != "guild-1" ||
		service.replyActor != "admin-1" || service.replyUser != "123456789012345678" || service.replyBody != "Private response" || service.replyRequest != "interaction-2" {
		t.Fatalf("authorized Modmail reply response=%q found=%v call=%+v err=%v", response, found, service, err)
	}
	response, found, err = registry.Execute(admin, "modmail", []string{"reply", "123456789012345678", "A", "multiword", "prefix", "reply"})
	if err != nil || !found || service.replyBody != "A multiword prefix reply" {
		t.Fatalf("prefix Modmail reply body=%q response=%q found=%v err=%v", service.replyBody, response, found, err)
	}
	response, found, err = registry.Execute(admin, "modmail", []string{"set-channel", "123456789012345678"})
	if err != nil || !found || response != "The private Modmail channel is configured and ready." ||
		service.guild != "guild-1" || service.channel != "123456789012345678" || service.requestID != "interaction-2" {
		t.Fatalf("Modmail set response=%q found=%v call=%+v err=%v", response, found, service, err)
	}
	_, _, _ = registry.Execute(admin, "modmail", []string{"set-channel", "<#223456789012345678>"})
	if service.channel != "223456789012345678" {
		t.Fatalf("prefix channel mention was not normalized: %q", service.channel)
	}
	response, found, err = registry.Execute(admin, "modmail", []string{"status"})
	if err != nil || !found || response != "The Modmail listener is ready and can deliver to its private channel." {
		t.Fatalf("Modmail status response=%q found=%v err=%v", response, found, err)
	}
	service.configured, service.available = true, false
	response, found, err = registry.Execute(admin, "modmail", []string{"status"})
	if err != nil || !found || response != "A Modmail channel is configured, but delivery is currently unavailable." {
		t.Fatalf("unavailable Modmail status response=%q found=%v err=%v", response, found, err)
	}
	response, found, err = registry.Execute(admin, "modmail", []string{"assign", "123456789012345678"})
	if err != nil || !found || service.sessionAction != "assign" || service.sessionActor != "admin-1" || service.sessionRequest != "interaction-2" ||
		!strings.Contains(response, "assigned") {
		t.Fatalf("Modmail assignment response=%q session=%+v found=%v err=%v", response, service.session, found, err)
	}
	response, found, err = registry.Execute(admin, "modmail", []string{"session", "123456789012345678"})
	if err != nil || !found || service.sessionUser != "123456789012345678" || !strings.Contains(response, "generation 1") {
		t.Fatalf("Modmail session response=%q session=%+v found=%v err=%v", response, service.session, found, err)
	}
	service.transcriptGeneration = 3
	service.transcriptPage = nekodbv1.ModmailTranscriptPage{Entries: []nekodbv1.ModmailTranscriptEntry{{
		GuildID: "guild-1", MemberID: "123456789012345678", Generation: 3, MessageID: "message-1", ActorID: "123456789012345678",
		Direction: "member", Content: "Please keep @everyone private.", CreatedAt: time.Date(2026, 11, 30, 1, 0, 0, 0, time.UTC),
		ExpiresAt: time.Date(2026, 12, 30, 1, 0, 0, 0, time.UTC),
	}}, Cursor: "opaque-cursor", More: true}
	public := WithInvocation(context.Background(), Invocation{GuildID: "guild-1", UserID: "admin-1", Administrator: true})
	response, found, err = registry.Execute(public, "modmail", []string{"transcript", "123456789012345678"})
	if err != nil || !found || !strings.Contains(response, "private slash command") || service.transcriptMember != "" {
		t.Fatalf("public transcript request was not blocked: response=%q call=%+v err=%v", response, service, err)
	}
	private := WithInvocation(context.Background(), Invocation{GuildID: "guild-1", UserID: "admin-1", Administrator: true, PrivateResponse: true})
	response, found, err = registry.Execute(private, "modmail", []string{"transcript", "123456789012345678", "opaque-cursor"})
	if err != nil || !found || !strings.Contains(response, "session 3") || strings.Contains(response, "@everyone") ||
		!strings.Contains(response, "@\u200beveryone") ||
		!strings.Contains(response, "Continue privately with cursor") || service.transcriptMember != "123456789012345678" ||
		service.transcriptCursor != "opaque-cursor" || service.transcriptLimit != 5 {
		t.Fatalf("private transcript request failed or leaked mentions: response=%q call=%+v err=%v", response, service, err)
	}
}

type royalShopStub struct {
	itemID, guildID, userID, key string
	items                        map[string]int64
	products                     []catalog.Product
	duplicate                    bool
	conflict                     bool
	err                          error
}

func (s *royalShopStub) Health(context.Context) error { return nil }

func (s *royalShopStub) Purchase(_ context.Context, guildID, userID, itemID, key string) (string, int64, int64, int64, bool, error) {
	s.guildID, s.userID, s.itemID, s.key = guildID, userID, itemID, key
	if s.conflict {
		return "", 0, 0, 0, false, conflictStub{}
	}
	if s.err != nil {
		return "", 0, 0, 0, false, s.err
	}
	return "Royal Tea Cup", 35, 65, 2, s.duplicate, nil
}

func (s *royalShopStub) Inventory(_ context.Context, guildID, userID string) (map[string]int64, error) {
	s.guildID, s.userID = guildID, userID
	return s.items, nil
}

func (s *royalShopStub) Catalog(_ context.Context, guildID, userID, requestID string) ([]catalog.Product, error) {
	s.guildID, s.userID, s.key = guildID, userID, requestID
	if s.err != nil {
		return nil, s.err
	}
	return s.products, nil
}

func TestRoyalShopCommandsArePrivateAndUseStableGuildScopedInvocation(t *testing.T) {
	products := make([]catalog.Product, 9)
	for i := range products {
		products[i] = catalog.Product{ID: fmt.Sprintf("item-%c", rune('a'+i)), Name: "Story Item", Price: int64(i + 1)}
	}
	products[0].PreviewURL = "https://cdn.example.test/items/story-item.png"
	products[2].Name = "Moonlit Nails"
	products[2].Category = "nails"
	products[2].PreviewURL = "https://cdn.example.test/items/moonlit-nails.png"
	products[2].NailDesign = &catalog.NailDesign{Colors: []string{"#AABBCC"}, Shape: "almond", Length: "short",
		Design: "Moonlit shimmer", Finish: "pearl", Rarity: "rare", Season: "winter"}
	shop := &royalShopStub{items: map[string]int64{"tea-cup": 2, "storybook": 1}, products: products}
	registry, err := DefaultRegistry(shop)
	if err != nil {
		t.Fatal(err)
	}
	buy, ok := registry.Definition("buy")
	if !ok || !buy.Ephemeral || len(buy.Options) != 1 || buy.Options[0].Name != "item" || !buy.Options[0].Required {
		t.Fatalf("buy definition=%+v present=%v", buy, ok)
	}
	inventory, ok := registry.Definition("inventory")
	if !ok || !inventory.Ephemeral || len(inventory.Options) != 0 {
		t.Fatalf("inventory definition=%+v present=%v", inventory, ok)
	}
	shopDefinition, ok := registry.Definition("shop")
	if !ok || !shopDefinition.Ephemeral || len(shopDefinition.Options) != 1 || shopDefinition.Options[0].Required {
		t.Fatalf("shop definition=%+v present=%v", shopDefinition, ok)
	}
	nailCatalog, ok := registry.Definition("nail-catalog")
	if !ok || !nailCatalog.Ephemeral || len(nailCatalog.Options) != 1 || nailCatalog.Options[0].Name != "page" {
		t.Fatalf("nail catalog definition=%+v present=%v", nailCatalog, ok)
	}
	ctx := WithInvocation(context.Background(), Invocation{GuildID: "guild-7", UserID: "user-9", RequestID: "interaction-51"})
	response, found, err := registry.Execute(ctx, "shop", nil)
	if err != nil || !found || !strings.Contains(response, "page 1/2") || !strings.Contains(response, "item-a") ||
		!strings.Contains(response, "Preview: <https://cdn.example.test/items/story-item.png>") || strings.Contains(response, "item-i") {
		t.Fatalf("first catalog page=%q found=%v err=%v", response, found, err)
	}
	if shop.guildID != "guild-7" || shop.userID != "user-9" || shop.key != "interaction-51" {
		t.Fatalf("catalog scope guild=%q user=%q request=%q", shop.guildID, shop.userID, shop.key)
	}
	name, args, matched := ParsePrefix("<@bot> nail-catalog", "bot")
	if !matched || name != "nail-catalog" || len(args) != 0 {
		t.Fatalf("mention parse name=%q args=%v matched=%v", name, args, matched)
	}
	nailResponse, found, err := registry.Execute(ctx, name, args)
	if err != nil || !found || !strings.Contains(nailResponse, "Moonlit Nails") ||
		!strings.Contains(nailResponse, "#AABBCC · short length · almond · Moonlit shimmer · pearl · rare") ||
		!strings.Contains(nailResponse, "Season: winter") ||
		!strings.Contains(nailResponse, "Preview: <https://cdn.example.test/items/moonlit-nails.png>") {
		t.Fatalf("nail catalog response=%q found=%v err=%v", nailResponse, found, err)
	}
	shop.err = errors.New("opaque backend failure with sensitive detail")
	nailFailure, found, err := registry.Execute(ctx, "nail-catalog", nil)
	if err != nil || !found || nailFailure != "I couldn't load the Neko Nail Studio right now." || strings.Contains(nailFailure, "sensitive detail") {
		t.Fatalf("nail catalog failure response=%q found=%v err=%v", nailFailure, found, err)
	}
	shop.err = nil
	response, found, err = registry.Execute(ctx, "shop", []string{"2"})
	if err != nil || !found || !strings.Contains(response, "page 2/2") || !strings.Contains(response, "item-i") || strings.Contains(response, "item-a") {
		t.Fatalf("second catalog page=%q found=%v err=%v", response, found, err)
	}
	response, found, err = registry.Execute(ctx, "shop", []string{"3"})
	if err != nil || !found || !strings.Contains(response, "Choose a page from 1 to 2") {
		t.Fatalf("out-of-range catalog page=%q found=%v err=%v", response, found, err)
	}
	response, found, err = registry.Execute(ctx, "buy", []string{"tea-cup"})
	if err != nil || !found || response != "Purchased Royal Tea Cup for 35 Neko Coins. Reference: `interaction-51`. Your balance is 65, and you now own 2." {
		t.Fatalf("purchase response=%q found=%v err=%v", response, found, err)
	}
	if shop.guildID != "guild-7" || shop.userID != "user-9" || shop.itemID != "tea-cup" || shop.key != "interaction-51" {
		t.Fatalf("purchase scope guild=%q user=%q item=%q key=%q", shop.guildID, shop.userID, shop.itemID, shop.key)
	}
	shop.conflict = true
	response, found, err = registry.Execute(ctx, "buy", []string{"tea-cup"})
	if err != nil || !found || response != "A wallet update happened at the same time. Please retry; this purchase was not recorded." {
		t.Fatalf("purchase transaction-conflict response=%q found=%v err=%v", response, found, err)
	}
	shop.conflict = false
	shop.err = remoteCodeStub("COMMIT_UNKNOWN")
	response, found, err = registry.Execute(ctx, "buy", []string{"tea-cup"})
	if err != nil || !found || !strings.Contains(response, "Check your wallet and inventory") {
		t.Fatalf("unknown purchase outcome response=%q found=%v err=%v", response, found, err)
	}
	shop.err = nil
	response, found, err = registry.Execute(ctx, "inventory", nil)
	if err != nil || !found || response != "Your Neko Coins inventory:\n`storybook` × 1\n`tea-cup` × 2" {
		t.Fatalf("inventory response=%q found=%v err=%v", response, found, err)
	}
	if _, found, err := registry.Execute(context.Background(), "buy", []string{"tea-cup"}); err != nil || !found {
		t.Fatalf("missing guild/user handling found=%v err=%v", found, err)
	}
}

func TestShopPreviewLinksKeepResponsesWithinDiscordLimit(t *testing.T) {
	const prefix = "https://cdn.example.test/"
	products := make([]catalog.Product, 8)
	for i := range products {
		products[i] = catalog.Product{
			ID: fmt.Sprintf("preview-%c", rune('a'+i)), Name: "Preview Item", Price: 1,
			PreviewURL: prefix + strings.Repeat("a", 512-len(prefix)),
		}
	}
	registry, err := DefaultRegistry(&royalShopStub{products: products})
	if err != nil {
		t.Fatal(err)
	}
	ctx := WithInvocation(context.Background(), Invocation{GuildID: "guild-7", UserID: "user-9", RequestID: "preview-limit"})
	response, handled, err := registry.Execute(ctx, "shop", nil)
	if err != nil || !handled || response != "The configured catalog is too large to display safely." {
		t.Fatalf("oversized catalog response=%q handled=%v err=%v", response, handled, err)
	}
}

func TestBuyAutocompleteIsGuildScopedFilteredAndBounded(t *testing.T) {
	products := []catalog.Product{
		{ID: "moon-tea", Name: "Moon Tea", Price: 12},
		{ID: "moon-cake", Name: "Moon Cake", Price: 25},
		{ID: "sold-out", Name: "Moon Lantern", Price: 40, StockLimit: 2, RemainingStock: 0},
		{ID: "invalid", Name: "@everyone", Price: 5},
	}
	shop := &royalShopStub{products: products}
	registry, err := DefaultRegistry(shop)
	if err != nil {
		t.Fatal(err)
	}
	invocation := Invocation{GuildID: "guild-21", UserID: "user-5", RequestID: "autocomplete-9"}
	choices, err := registry.Autocomplete(context.Background(), "buy", "item", "moon", invocation)
	if err != nil || !reflect.DeepEqual(choices, []AutocompleteChoice{
		{Name: "Moon Tea — 12 Neko Coins", Value: "moon-tea"},
		{Name: "Moon Cake — 25 Neko Coins", Value: "moon-cake"},
	}) {
		t.Fatalf("choices=%+v err=%v", choices, err)
	}
	if shop.guildID != invocation.GuildID || shop.userID != invocation.UserID || shop.key != invocation.RequestID {
		t.Fatalf("catalog scope guild=%q user=%q request=%q", shop.guildID, shop.userID, shop.key)
	}
	if choices, err := registry.Autocomplete(context.Background(), "buy", "item", "", Invocation{UserID: "user-5"}); err != nil || len(choices) != 0 {
		t.Fatalf("guildless suggestions=%+v err=%v", choices, err)
	}
	if choices, err := registry.Autocomplete(context.Background(), "shop", "page", "", invocation); err != nil || len(choices) != 0 {
		t.Fatalf("undeclared suggestions=%+v err=%v", choices, err)
	}
}

func TestAutocompleteSanitizesAndCapsHandlerChoices(t *testing.T) {
	registry := NewRegistry()
	if err := registry.Register(Definition{Name: "suggest", Description: "Test bounded suggestions.",
		Options: []OptionDefinition{{Name: "query", Description: "Search query.", Type: OptionString, Autocomplete: true}},
		Handler: func(context.Context, []string) (string, error) { return "ok", nil },
		Autocomplete: func(context.Context, Invocation, string, string) ([]AutocompleteChoice, error) {
			choices := make([]AutocompleteChoice, 30)
			for i := range choices {
				choices[i] = AutocompleteChoice{Name: fmt.Sprintf("Suggestion %d", i), Value: fmt.Sprintf("value-%d", i)}
			}
			choices[1].Value = choices[0].Value
			choices[2].Name = strings.Repeat("x", 101)
			return choices, nil
		}}); err != nil {
		t.Fatal(err)
	}
	choices, err := registry.Autocomplete(context.Background(), "suggest", "query", "abc", Invocation{GuildID: "g", UserID: "u"})
	if err != nil || len(choices) != 25 || choices[0].Value != "value-0" || choices[1].Value != "value-3" {
		t.Fatalf("sanitized choices=%+v err=%v", choices, err)
	}
}

func TestHelpCommandListsRegisteredCommandsAndValidatesPages(t *testing.T) {
	registry, err := DefaultRegistry(healthStub{})
	if err != nil {
		t.Fatal(err)
	}
	for index := 0; index < 9; index++ {
		name := fmt.Sprintf("test-command-%02d", index)
		if err := registry.Register(Definition{Name: name, Description: "Synthetic command for pagination coverage.",
			Handler: func(context.Context, []string) (string, error) { return "ok", nil }}); err != nil {
			t.Fatal(err)
		}
	}
	help, ok := registry.Definition("help")
	if !ok || len(help.Options) != 2 || help.Options[0].Name != "category" || help.Options[1].Name != "page" || len(help.Options[0].Choices) != 10 {
		t.Fatalf("help definition=%+v present=%v", help, ok)
	}
	response, found, err := registry.Execute(context.Background(), "help", nil)
	if err != nil || !found || !strings.Contains(response, "Neko-Tori Command Guide — all — page 1/") {
		t.Fatalf("help response=%q found=%v err=%v", response, found, err)
	}
	response, found, err = registry.Execute(context.Background(), "help", []string{"essentials"})
	if err != nil || !found || !strings.Contains(response, "**/ping**") {
		t.Fatalf("essentials help response=%q found=%v err=%v", response, found, err)
	}
	response, found, err = registry.Execute(context.Background(), "help", nil)
	if err != nil || !found {
		t.Fatalf("default help response=%q found=%v err=%v", response, found, err)
	}
	lastPage := strings.SplitN(strings.SplitN(response, "page ", 2)[1], "\n", 2)[0]
	pageCount, err := strconv.Atoi(strings.Split(lastPage, "/")[1])
	if err != nil || pageCount < 2 {
		t.Fatalf("help page count=%q err=%v", lastPage, err)
	}
	response, found, err = registry.Execute(context.Background(), "help", []string{strconv.Itoa(pageCount)})
	if err != nil || !found || !strings.Contains(response, fmt.Sprintf("page %d/%d", pageCount, pageCount)) {
		t.Fatalf("last help page=%q found=%v err=%v", response, found, err)
	}
	response, found, err = registry.Execute(context.Background(), "help", []string{"999"})
	if err != nil || !found || !strings.Contains(response, "Choose a command guide page from 1 to") {
		t.Fatalf("out of range help=%q found=%v err=%v", response, found, err)
	}
	response, found, err = registry.Execute(context.Background(), "help", []string{"music", "1"})
	if err != nil || !found || !strings.Contains(response, "music — page 1/1") || strings.Contains(response, "**/ping**") {
		t.Fatalf("filtered help=%q found=%v err=%v", response, found, err)
	}
	response, found, err = registry.Execute(context.Background(), "help", []string{"unknown-category", "1"})
	if err != nil || !found || !strings.Contains(response, "Choose a help category") {
		t.Fatalf("unknown category response=%q found=%v err=%v", response, found, err)
	}
}

func TestRegistryFixedOptionChoicesAreValidatedAndCopied(t *testing.T) {
	registry := NewRegistry()
	choices := []OptionChoice{{Name: "First", Value: "first"}, {Name: "Second", Value: "second"}}
	definition := Definition{Name: "choose", Description: "Choose a fixed value.", Handler: func(context.Context, []string) (string, error) {
		return "ok", nil
	}, Options: []OptionDefinition{{Name: "value", Description: "A value.", Type: OptionString, Choices: choices}}}
	if err := registry.Register(definition); err != nil {
		t.Fatal(err)
	}
	choices[0].Value = "mutated"
	registered, _ := registry.Definition("choose")
	if registered.Options[0].Choices[0].Value != "first" {
		t.Fatalf("registered choice was changed through caller slice: %+v", registered.Options[0].Choices)
	}
	invalid := Definition{Name: "invalid-choice", Description: "Invalid choice values are rejected.",
		Handler: func(context.Context, []string) (string, error) { return "ok", nil },
		Options: []OptionDefinition{{Name: "value", Description: "A value.", Type: OptionString,
			Choices: []OptionChoice{{Name: "Same", Value: "one"}, {Name: "Same", Value: "two"}}}}}
	if err := registry.Register(invalid); err == nil {
		t.Fatal("duplicate choice labels were accepted")
	}
}

func TestHelpCategoriesMatchRegisteredMusicAndEconomyCommands(t *testing.T) {
	for _, command := range []string{"warn", "timeout", "kick", "ban", "unban", "cases", "case-resolve", "case-reconcile", "automod"} {
		if category := helpCategoryFor(command); category != "moderation" {
			t.Errorf("helpCategoryFor(%q) = %q, want moderation", command, category)
		}
	}
	for _, command := range []string{"play", "skip", "stop", "pause", "resume", "queue", "nowplaying", "volume", "shuffle", "repeat", "seek", "remove", "move", "clear", "leave"} {
		if category := helpCategoryFor(command); category != "music" {
			t.Errorf("helpCategoryFor(%q) = %q, want music", command, category)
		}
	}
	for _, command := range []string{"daily", "weekly", "work", "fishing", "mining", "slots", "balance", "profile", "career", "wallet-history", "wallet-audit", "pay", "bank", "deposit", "withdraw", "timezone"} {
		if category := helpCategoryFor(command); category != "economy" {
			t.Errorf("helpCategoryFor(%q) = %q, want economy", command, category)
		}
	}
	for _, command := range []string{"coinflip", "rockpaperscissors", "8ball"} {
		if category := helpCategoryFor(command); category != "games" {
			t.Errorf("helpCategoryFor(%q) = %q, want games", command, category)
		}
	}
}

type suggestionPublisherStub struct {
	invocation Invocation
	idea       string
	err        error
}

func (s *suggestionPublisherStub) PublishSuggestion(_ context.Context, invocation Invocation, idea string) error {
	s.invocation, s.idea = invocation, idea
	return s.err
}

func TestSuggestionCommandValidatesAndRoutesInvocation(t *testing.T) {
	registry, err := DefaultRegistry(economyStub{})
	if err != nil {
		t.Fatal(err)
	}
	definition, ok := registry.Definition("suggestion")
	if !ok || !definition.Ephemeral || len(definition.Options) != 1 || helpCategoryFor("suggestion") != "social" {
		t.Fatalf("suggestion definition=%+v exists=%v", definition, ok)
	}
	publisher := &suggestionPublisherStub{}
	registry.SetSuggestionPublisher(publisher)
	invocation := Invocation{GuildID: "guild", UserID: "user", RequestID: "interaction"}
	ctx := WithInvocation(context.Background(), invocation)
	response, found, err := registry.Execute(ctx, "suggestion", []string{"A", "helpful", "new", "feature"})
	if err != nil || !found || !strings.Contains(response, "sent") || publisher.invocation != invocation || publisher.idea != "A helpful new feature" {
		t.Fatalf("suggestion response=%q found=%v err=%v publisher=%+v", response, found, err, publisher)
	}
	for _, test := range []struct {
		name       string
		ctx        context.Context
		args       []string
		wantCalled bool
	}{
		{name: "missing invocation", ctx: context.Background(), args: []string{"long", "enough", "idea"}},
		{name: "short input", ctx: ctx, args: []string{"no"}},
		{name: "too long", ctx: ctx, args: []string{strings.Repeat("x", 1501)}},
		{name: "valid", ctx: ctx, args: []string{"Another", "reasonable", "suggestion"}, wantCalled: true},
	} {
		publisher.invocation = Invocation{}
		_, found, err := registry.Execute(test.ctx, "suggestion", test.args)
		if err != nil || !found || (publisher.invocation.RequestID != "") != test.wantCalled {
			t.Errorf("%s: found=%v err=%v publisher=%+v", test.name, found, err, publisher)
		}
	}
	registry.SetSuggestionPublisher(nil)
	response, found, err = registry.Execute(ctx, "suggestion", []string{"A", "helpful", "new", "feature"})
	if err != nil || !found || !strings.Contains(response, "not configured") {
		t.Fatalf("unconfigured suggestion response=%q found=%v err=%v", response, found, err)
	}
}

type personaResponseStub struct {
	response string
	err      error
}

func (s personaResponseStub) MentionResponse(context.Context, string, string, string) (string, error) {
	return s.response, s.err
}

type localizedPersonaResponseStub struct {
	locale string
}

func (s *localizedPersonaResponseStub) MentionResponse(context.Context, string, string, string) (string, error) {
	return "default response", nil
}

func (s *localizedPersonaResponseStub) MentionResponseForLocale(_ context.Context, _, _, _, locale string) (string, error) {
	s.locale = locale
	return "localized response", nil
}

func TestRegistryUsesConfiguredNekoDBMentionResponseAndFailsClosed(t *testing.T) {
	registry := NewRegistry()
	registry.persona = personaResponseStub{response: "A new data-driven line. ♡"}
	response, ok := registry.MentionResponse(context.Background(), "guild-1", "user-1", "message-1")
	if !ok || response != "A new data-driven line. ♡" {
		t.Fatalf("response=%q ok=%v", response, ok)
	}
	registry.persona = personaResponseStub{err: errors.New("synthetic database failure")}
	if response, ok := registry.MentionResponse(context.Background(), "guild-1", "user-1", "message-2"); ok || response != "" {
		t.Fatalf("failed database response=%q ok=%v", response, ok)
	}
	if response, ok := registry.MentionResponse(context.Background(), "", "user-1", "message-3"); ok || response != "" {
		t.Fatalf("invalid scope response=%q ok=%v", response, ok)
	}
}

func TestRegistryPassesLocaleToLocalizedPersonaDatabase(t *testing.T) {
	registry := NewRegistry()
	stub := &localizedPersonaResponseStub{}
	registry.persona = stub
	response, ok := registry.MentionResponseForLocale(context.Background(), "guild-1", "user-1", "message-1", "de-CH")
	if !ok || response != "localized response" || stub.locale != "de-CH" {
		t.Fatalf("localized response=%q ok=%v passed locale=%q", response, ok, stub.locale)
	}
}
