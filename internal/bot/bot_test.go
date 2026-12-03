package bot

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Reina-Kousaka1/Neko-Tori/internal/catalog"
	"github.com/Reina-Kousaka1/Neko-Tori/internal/commands"
	"github.com/Reina-Kousaka1/Neko-Tori/internal/config"
	"github.com/Reina-Kousaka1/Neko-Tori/internal/database"
	"github.com/Reina-Kousaka1/Neko-Tori/internal/gaming"
	"github.com/Reina-Kousaka1/Neko-Tori/internal/music"
	nekodbv1 "github.com/Reina-Kousaka1/NekoDB/protocol/v1"
	"github.com/bwmarrin/discordgo"
	"github.com/gorilla/websocket"
)

type slashCommandRegistrarFake struct {
	listedGuild  string
	createdGuild string
	editedGuild  string
	current      []*discordgo.ApplicationCommand
	created      []*discordgo.ApplicationCommand
	deleted      []string
	editCount    int
}

func TestAFKMentionNoticesAreBoundedAndGuildScoped(t *testing.T) {
	registry, err := commands.DefaultRegistry(nil)
	if err != nil {
		t.Fatal(err)
	}
	for index, userID := range []string{"200", "201", "202", "203"} {
		ctx := commands.WithInvocation(context.Background(), commands.Invocation{GuildID: "100", UserID: userID, RequestID: fmt.Sprint(300 + index)})
		if _, found, err := registry.Execute(ctx, "afk", []string{"@here"}); err != nil || !found {
			t.Fatalf("set AFK for %s: found=%v err=%v", userID, found, err)
		}
	}
	bot := &Bot{registry: registry}
	mentions := []*discordgo.User{{ID: "200"}, {ID: "201"}, {ID: "200"}, {ID: "202"}, {ID: "203"}, {ID: "299"}}
	notices := bot.afkMentionNotices("100", "201", mentions)
	if len(notices) != 3 || !strings.Contains(notices[0], "<@200>") || !strings.Contains(notices[0], "@\u200bhere") {
		t.Fatalf("notices were not bounded, sanitized, or author-filtered: %#v", notices)
	}
	if strings.Contains(notices[0]+notices[1]+notices[2], "<@201>") || !strings.Contains(notices[2], "<@203>") {
		t.Fatalf("author exclusion or recipient cap failed: %#v", notices)
	}
	if crossGuild := bot.afkMentionNotices("101", "299", mentions); len(crossGuild) != 0 {
		t.Fatalf("AFK notice leaked across guilds: %#v", crossGuild)
	}
}

type slashProfileBankStub struct{}

func (slashProfileBankStub) Health(context.Context) error { return nil }
func (slashProfileBankStub) Profile(context.Context, string, string) (int64, uint64, error) {
	return 0, 0, nil
}
func (slashProfileBankStub) BankProgress(context.Context, string, string) (int64, int64, uint64, int64, uint64, error) {
	return 0, 0, 0, 0, 1, nil
}
func (slashProfileBankStub) Bank(context.Context, string, string, string, int64, string) (int64, int64, bool, error) {
	return 0, 0, false, nil
}
func (slashProfileBankStub) Loan(_ context.Context, guild, user, action string, amount int64, _, _ string) (nekodbv1.LoanResult, bool, error) {
	return nekodbv1.LoanResult{GuildID: guild, UserID: user, Action: action, Amount: amount}, false, nil
}

func (f *slashCommandRegistrarFake) ApplicationCommands(_, guildID string, _ ...discordgo.RequestOption) ([]*discordgo.ApplicationCommand, error) {
	f.listedGuild = guildID
	return f.current, nil
}

func (f *slashCommandRegistrarFake) ApplicationCommandEdit(_, guildID, _ string, command *discordgo.ApplicationCommand, _ ...discordgo.RequestOption) (*discordgo.ApplicationCommand, error) {
	f.editedGuild = guildID
	f.editCount++
	return command, nil
}

func (f *slashCommandRegistrarFake) ApplicationCommandCreate(_, guildID string, command *discordgo.ApplicationCommand, _ ...discordgo.RequestOption) (*discordgo.ApplicationCommand, error) {
	f.createdGuild = guildID
	f.created = append(f.created, command)
	return command, nil
}

func (f *slashCommandRegistrarFake) ApplicationCommandDelete(_, _, commandID string, _ ...discordgo.RequestOption) error {
	f.deleted = append(f.deleted, commandID)
	return nil
}

func TestSlashCommandSyncUsesConfiguredGuildScope(t *testing.T) {
	registry := commands.NewRegistry()
	if err := registry.Register(commands.Definition{Name: "ping", Description: "Check bot health.", Handler: func(context.Context, []string) (string, error) { return "pong", nil }}); err != nil {
		t.Fatal(err)
	}
	const guildID = "123456789012345678"
	registrar := &slashCommandRegistrarFake{}
	if err := syncSlashCommands(registrar, "223456789012345678", guildID, registry); err != nil {
		t.Fatal(err)
	}
	if registrar.listedGuild != guildID || registrar.createdGuild != guildID || registrar.editedGuild != "" {
		t.Fatalf("guild-scoped registration list=%q create=%q edit=%q", registrar.listedGuild, registrar.createdGuild, registrar.editedGuild)
	}

	registrar = &slashCommandRegistrarFake{current: []*discordgo.ApplicationCommand{
		{ID: "323456789012345678", Name: "ping", Type: discordgo.ChatApplicationCommand},
		{ID: "423456789012345678", Name: "avatar", Type: discordgo.ChatApplicationCommand},
		{ID: "523456789012345678", Name: "Old context menu", Type: discordgo.UserApplicationCommand},
	}}
	if err := syncSlashCommands(registrar, "223456789012345678", guildID, registry); err != nil {
		t.Fatal(err)
	}
	if registrar.listedGuild != guildID || registrar.editedGuild != guildID || registrar.createdGuild != "" {
		t.Fatalf("guild-scoped edit list=%q create=%q edit=%q", registrar.listedGuild, registrar.createdGuild, registrar.editedGuild)
	}
	if len(registrar.deleted) != 1 || registrar.deleted[0] != "423456789012345678" {
		t.Fatalf("stale slash commands deleted=%v, want only avatar", registrar.deleted)
	}
}

func TestSlashCommandSyncSkipsUnchangedCommandsAndEditsChangedOnes(t *testing.T) {
	registry := commands.NewRegistry()
	if err := registry.Register(commands.Definition{Name: "ping", Description: "Check bot health.",
		Handler: func(context.Context, []string) (string, error) { return "pong", nil }}); err != nil {
		t.Fatal(err)
	}
	const appID, guildID = "223456789012345678", "123456789012345678"
	created := &slashCommandRegistrarFake{}
	if err := syncSlashCommands(created, appID, guildID, registry); err != nil || len(created.created) != 1 {
		t.Fatalf("initial command create=%d err=%v", len(created.created), err)
	}
	existing := *created.created[0]
	existing.ID = "323456789012345678"
	unchanged := &slashCommandRegistrarFake{current: []*discordgo.ApplicationCommand{&existing}}
	if err := syncSlashCommands(unchanged, appID, guildID, registry); err != nil {
		t.Fatal(err)
	}
	if unchanged.editCount != 0 || len(unchanged.created) != 0 || len(unchanged.deleted) != 0 {
		t.Fatalf("unchanged command caused REST writes: edits=%d creates=%d deletes=%d", unchanged.editCount, len(unchanged.created), len(unchanged.deleted))
	}

	changedRegistry := commands.NewRegistry()
	if err := changedRegistry.Register(commands.Definition{Name: "ping", Description: "Check Neko-Tori health.",
		Handler: func(context.Context, []string) (string, error) { return "pong", nil }}); err != nil {
		t.Fatal(err)
	}
	changed := &slashCommandRegistrarFake{current: []*discordgo.ApplicationCommand{&existing}}
	if err := syncSlashCommands(changed, appID, guildID, changedRegistry); err != nil {
		t.Fatal(err)
	}
	if changed.editCount != 1 || changed.editedGuild != guildID {
		t.Fatalf("changed command not edited exactly once: edits=%d guild=%q", changed.editCount, changed.editedGuild)
	}
}

func TestSlashCommandSyncFailureRetriesWithoutTerminatingRuntime(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ready := make(chan struct{}, 1)
	ready <- struct{}{}
	done := make(chan struct{})
	synced := make(chan struct{})
	var attempts atomic.Int32
	go runSlashCommandSyncWithBackoff(ctx, done, ready, func() bool { return true }, func() error {
		if attempts.Add(1) == 1 {
			return &slashCommandSyncError{stage: "edit", command: "ping", cause: errors.New("synthetic REST failure")}
		}
		close(synced)
		return nil
	}, time.Millisecond, 2*time.Millisecond)
	select {
	case <-synced:
	case <-time.After(time.Second):
		t.Fatal("slash sync worker did not retry after transient failure")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("slash sync worker did not stop after cancellation")
	}
	if attempts.Load() != 2 {
		t.Fatalf("slash sync attempts=%d, want one retry then success", attempts.Load())
	}
}

func TestUnknownSlashCommandGetsEphemeralAcknowledgement(t *testing.T) {
	registry := commands.NewRegistry()
	bot, err := New(config.Config{DiscordToken: "synthetic-test-token", ApplicationID: "123456789012345678"}, registry)
	if err != nil {
		t.Fatal(err)
	}
	defer bot.session.Close()
	recorder := &interactionRESTRecorder{handler: func(request *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusNoContent, Status: http.StatusText(http.StatusNoContent),
			Header: make(http.Header), Body: io.NopCloser(strings.NewReader("")), Request: request}, nil
	}}
	bot.session.Client = &http.Client{Transport: recorder}
	event := &discordgo.InteractionCreate{Interaction: &discordgo.Interaction{
		ID: "123456789012345678", AppID: "223456789012345678", Token: "synthetic-interaction-token",
		Type: discordgo.InteractionApplicationCommand, GuildID: "323456789012345678",
		Data: discordgo.ApplicationCommandInteractionData{Name: "avatar"},
	}}
	bot.onInteraction(bot.session, event)
	requests := recorder.snapshot()
	if len(requests) != 1 || requests[0].method != http.MethodPost || !strings.Contains(requests[0].path, "/interactions/") {
		t.Fatalf("unknown command requests=%v, want one immediate interaction acknowledgement", requests)
	}
	var response discordgo.InteractionResponse
	if err := json.Unmarshal(requests[0].body, &response); err != nil {
		t.Fatal(err)
	}
	if response.Type != discordgo.InteractionResponseChannelMessageWithSource || response.Data == nil ||
		response.Data.Flags&discordgo.MessageFlagsEphemeral == 0 || !strings.Contains(response.Data.Content, "no longer available") {
		t.Fatalf("unknown command response=%s, want ephemeral unavailable message", requests[0].body)
	}
}

func TestSlashSyncIncludesNumericEightBallAndGroupedEconomyCommands(t *testing.T) {
	registry, err := commands.DefaultRegistry(&slashProfileBankStub{})
	if err != nil {
		t.Fatal(err)
	}
	registrar := &slashCommandRegistrarFake{}
	if err := syncSlashCommands(registrar, "123456789012345678", "223456789012345678", registry); err != nil {
		t.Fatal(err)
	}
	var eightBall, bank, kredit *discordgo.ApplicationCommand
	for _, command := range registrar.created {
		switch command.Name {
		case "8ball":
			eightBall = command
		case "bank":
			bank = command
		case "kredit":
			kredit = command
		}
	}
	if eightBall == nil || len(eightBall.Options) != 1 || eightBall.Options[0].Name != "question" {
		t.Fatalf("8ball slash registration=%+v", eightBall)
	}
	if bank == nil || len(bank.Options) != 3 || bank.Options[0].Name != "balance" ||
		bank.Options[0].Type != discordgo.ApplicationCommandOptionSubCommand {
		t.Fatalf("bank slash registration=%+v", bank)
	}
	if kredit == nil || len(kredit.Options) != 3 || kredit.Options[0].Name != "status" ||
		kredit.Options[1].Name != "borrow" || kredit.Options[1].Options[0].Name != "amount" ||
		kredit.Options[2].Name != "repay" {
		t.Fatalf("kredit slash registration=%+v", kredit)
	}
}

func TestSlashCommandCompactionStaysWithinDiscordLimitAndRoutesSubcommands(t *testing.T) {
	registry := commands.NewRegistry()
	for name := range economySlashSubcommands {
		name := name
		if err := registry.Register(commands.Definition{Name: name, Description: "Economy command.",
			Handler: func(context.Context, []string) (string, error) { return name, nil }}); err != nil {
			t.Fatal(err)
		}
	}
	for index := 0; index < 96; index++ {
		name := fmt.Sprintf("audit-%03d", index)
		if err := registry.Register(commands.Definition{Name: name, Description: "Audit command.",
			Handler: func(context.Context, []string) (string, error) { return "ok", nil }}); err != nil {
			t.Fatal(err)
		}
	}
	if got := len(registry.Names()); got != 110 {
		t.Fatalf("synthetic registry count=%d, want 110", got)
	}
	definitions := makeSlashCommandDefinitions(registry)
	if len(definitions) >= 100 {
		t.Fatalf("compacted slash command count=%d, want below Discord's 100-command limit", len(definitions))
	}
	var economy *discordgo.ApplicationCommand
	for _, definition := range definitions {
		if definition.Name == "economy" {
			economy = definition
			break
		}
	}
	if economy == nil || len(economy.Options) != len(economySlashSubcommands) {
		t.Fatalf("economy grouped command=%+v", economy)
	}
	leafOption := &discordgo.ApplicationCommandInteractionDataOption{Name: "amount", Type: discordgo.ApplicationCommandOptionString}
	name, options, ok := slashCommandTarget(discordgo.ApplicationCommandInteractionData{Name: "economy", Options: []*discordgo.ApplicationCommandInteractionDataOption{{
		Name: "daily", Type: discordgo.ApplicationCommandOptionSubCommand, Options: []*discordgo.ApplicationCommandInteractionDataOption{leafOption},
	}}})
	if !ok || name != "daily" || len(options) != 1 || options[0] != leafOption {
		t.Fatalf("economy slash target name=%q options=%v valid=%v", name, options, ok)
	}
	if _, _, ok := slashCommandTarget(discordgo.ApplicationCommandInteractionData{Name: "economy"}); ok {
		t.Fatal("economy command without a registered subcommand was accepted")
	}
}

type slashCountMusic struct{}

func (slashCountMusic) ExecuteMusic(context.Context, commands.Invocation, string, []string) (string, error) {
	return "", nil
}

func TestCompleteNekoToriSlashRegistryFitsDiscordLimit(t *testing.T) {
	db := &database.Database{}
	registry, err := commands.DefaultRegistry(db)
	if err != nil {
		t.Fatal(err)
	}
	if err := gaming.RegisterCommands(registry, &messageGamingLookup{calls: make(chan string, 1)}); err != nil {
		t.Fatal(err)
	}
	runtime, err := New(config.Config{DiscordToken: "synthetic-token", ApplicationID: "123456789012345678"}, registry)
	if err != nil {
		t.Fatal(err)
	}
	defer runtime.session.Close()
	if err := runtime.RegisterAutoMod(db); err != nil {
		t.Fatal(err)
	}
	if err := runtime.RegisterModerationCommands(db); err != nil {
		t.Fatal(err)
	}
	if err := runtime.RegisterModmail(db); err != nil {
		t.Fatal(err)
	}
	if err := runtime.RegisterReminders(db); err != nil {
		t.Fatal(err)
	}
	if err := registry.RegisterMusicCommands(slashCountMusic{}); err != nil {
		t.Fatal(err)
	}
	definitions := makeSlashCommandDefinitions(registry)
	if len(definitions) > 100 {
		t.Fatalf("complete Neko-Tori registry creates %d global slash commands; Discord allows 100", len(definitions))
	}
	for _, definition := range definitions {
		if definition.Name == "economy" && len(definition.Options) > 25 {
			t.Fatalf("economy command has %d subcommands; Discord allows 25", len(definition.Options))
		}
	}
}

func TestNewRegistersSoundboardSlashSubcommands(t *testing.T) {
	registry := commands.NewRegistry()
	if err := registry.Register(commands.Definition{Name: "ping", Description: "Check bot health.",
		Handler: func(context.Context, []string) (string, error) { return "pong", nil }}); err != nil {
		t.Fatal(err)
	}
	const applicationID = "223456789012345678"
	runtime, err := New(config.Config{DiscordToken: "synthetic-token", ApplicationID: applicationID}, registry)
	if err != nil {
		t.Fatal("construct bot and register commands:", err)
	}
	registrar := &slashCommandRegistrarFake{}
	if err := syncSlashCommands(registrar, applicationID, "323456789012345678", registry); err != nil {
		t.Fatal("sync registered slash commands:", err)
	}
	var soundboard *discordgo.ApplicationCommand
	for _, command := range registrar.created {
		if command.Name == "soundboard" {
			soundboard = command
			break
		}
	}
	if runtime == nil || soundboard == nil || len(soundboard.Options) != 2 ||
		soundboard.Options[0].Name != "list" || soundboard.Options[0].Type != discordgo.ApplicationCommandOptionSubCommand ||
		soundboard.Options[1].Name != "play" || soundboard.Options[1].Type != discordgo.ApplicationCommandOptionSubCommand ||
		len(soundboard.Options[1].Options) != 1 || soundboard.Options[1].Options[0].Name != "sound_id" ||
		soundboard.Options[1].Options[0].Type != discordgo.ApplicationCommandOptionString || !soundboard.Options[1].Options[0].Required {
		t.Fatalf("soundboard command registration=%+v", soundboard)
	}
}

func TestGuildPreferredLocaleUsesCachedServerLocaleAndSafeFallback(t *testing.T) {
	state := discordgo.NewState()
	if err := state.GuildAdd(&discordgo.Guild{ID: "guild-1", PreferredLocale: "de-CH"}); err != nil {
		t.Fatal(err)
	}
	session := &discordgo.Session{State: state}
	if got := guildPreferredLocale(session, "guild-1"); got != "de-CH" {
		t.Fatalf("cached guild locale=%q, want de-CH", got)
	}
	for _, test := range []struct {
		name    string
		session *discordgo.Session
		guildID string
	}{{"missing session", nil, "guild-1"}, {"missing guild ID", session, ""}, {"uncached guild", session, "guild-2"}} {
		t.Run(test.name, func(t *testing.T) {
			if got := guildPreferredLocale(test.session, test.guildID); got != "" {
				t.Fatalf("locale without cached guild=%q, want empty fallback", got)
			}
		})
	}
}

func TestMeasuredGatewayLatencyRequiresHeartbeatAck(t *testing.T) {
	if got := measuredGatewayLatency(nil); got != 0 {
		t.Fatalf("nil session latency=%s, want unavailable", got)
	}
	sent := time.Now()
	session := &discordgo.Session{}
	session.LastHeartbeatSent = sent
	session.LastHeartbeatAck = sent.Add(37 * time.Millisecond)
	if got := measuredGatewayLatency(session); got != 37*time.Millisecond {
		t.Fatalf("measured gateway latency=%s, want 37ms", got)
	}
	session.LastHeartbeatAck = time.Time{}
	if got := measuredGatewayLatency(session); got != 0 {
		t.Fatalf("unacknowledged heartbeat latency=%s, want unavailable", got)
	}
}

func TestCommandLimiterBoundsTotalAndIsolatesGuilds(t *testing.T) {
	limiter := newCommandLimiter()
	for i := 0; i < maxConcurrentCommandsGuild; i++ {
		if !limiter.acquire("guild-a") {
			t.Fatalf("guild A slot %d was unexpectedly rejected", i+1)
		}
	}
	if limiter.acquire("guild-a") {
		t.Fatal("guild A exceeded its concurrency limit")
	}
	if !limiter.acquire("guild-b") {
		t.Fatal("saturated guild A prevented independent guild B work")
	}
	for i := 0; i < maxConcurrentCommands-maxConcurrentCommandsGuild-1; i++ {
		if !limiter.acquire(fmt.Sprintf("other-%d", i)) {
			t.Fatalf("global slot %d was unexpectedly rejected", i+1)
		}
	}
	if limiter.acquire("last-guild") {
		t.Fatal("global concurrency limit was exceeded")
	}
	for i := 0; i < maxConcurrentCommandsGuild; i++ {
		limiter.release("guild-a")
	}
	limiter.release("guild-b")
	for i := 0; i < maxConcurrentCommands-maxConcurrentCommandsGuild-1; i++ {
		limiter.release(fmt.Sprintf("other-%d", i))
	}
	if limiter.active != 0 || len(limiter.byGuild) != 0 {
		t.Fatalf("limiter leaked state after release: active=%d guilds=%d", limiter.active, len(limiter.byGuild))
	}
}

func TestCommandLimiterStopsAdmissionAndSignalsIdle(t *testing.T) {
	limiter := newCommandLimiter()
	if !limiter.acquire("guild-a") {
		t.Fatal("initial command was rejected")
	}
	idle := limiter.stop()
	if limiter.acquire("guild-b") {
		t.Fatal("command was admitted after shutdown began")
	}
	select {
	case <-idle:
		t.Fatal("idle signal closed while a command was still active")
	default:
	}
	limiter.release("guild-a")
	select {
	case <-idle:
	case <-time.After(time.Second):
		t.Fatal("limiter did not signal idle after the last command finished")
	}
}

func TestCommandContextFollowsBotShutdown(t *testing.T) {
	parent, cancelParent := context.WithCancel(context.Background())
	bot := &Bot{config: config.Config{CommandTimeout: time.Minute}, runContext: parent}
	ctx, cancelCommand := bot.newCommandContext()
	defer cancelCommand()
	cancelParent()
	select {
	case <-ctx.Done():
	case <-time.After(time.Second):
		t.Fatal("command context did not follow bot lifecycle cancellation")
	}
}

func TestBotRunLifecycleCanOnlyStartOnce(t *testing.T) {
	bot := &Bot{}
	var starts atomic.Int32
	var workers sync.WaitGroup
	for i := 0; i < 32; i++ {
		workers.Add(1)
		go func() {
			defer workers.Done()
			if bot.startRun() {
				starts.Add(1)
			}
		}()
	}
	workers.Wait()
	if got := starts.Load(); got != 1 {
		t.Fatalf("concurrent runtime starts admitted=%d, want=1", got)
	}
}

func TestCommandLimiterBoundsConcurrentWork(t *testing.T) {
	limiter := newCommandLimiter()
	var running, peak atomic.Int32
	var workers sync.WaitGroup
	start := make(chan struct{})
	for i := 0; i < maxConcurrentCommandsGuild*4; i++ {
		workers.Add(1)
		go func() {
			defer workers.Done()
			<-start
			if !limiter.acquire("guild-a") {
				return
			}
			defer limiter.release("guild-a")
			active := running.Add(1)
			for current := peak.Load(); active > current && !peak.CompareAndSwap(current, active); current = peak.Load() {
			}
			time.Sleep(time.Millisecond)
			running.Add(-1)
		}()
	}
	close(start)
	workers.Wait()
	if got := peak.Load(); got > maxConcurrentCommandsGuild || got == 0 {
		t.Fatalf("peak concurrent guild command work=%d, want 1..%d", got, maxConcurrentCommandsGuild)
	}
	if limiter.active != 0 || len(limiter.byGuild) != 0 {
		t.Fatalf("command limiter leaked state: active=%d guilds=%d", limiter.active, len(limiter.byGuild))
	}
}

func TestAutoModDropWarningIsRateLimited(t *testing.T) {
	bot := &Bot{}
	start := time.Date(2026, 11, 30, 10, 0, 0, 0, time.UTC)
	if !bot.shouldLogAutoModDrop(start) {
		t.Fatal("first AutoMod queue drop was not reported")
	}
	if bot.shouldLogAutoModDrop(start.Add(autoModDropLogInterval - time.Nanosecond)) {
		t.Fatal("repeated AutoMod queue drop bypassed the log rate limit")
	}
	if !bot.shouldLogAutoModDrop(start.Add(autoModDropLogInterval)) {
		t.Fatal("AutoMod queue drop was not reported after the rate limit")
	}
	if !bot.shouldLogAutoModDrop(start.Add(-time.Minute)) {
		t.Fatal("clock adjustment left AutoMod drop warnings suppressed")
	}
}

type syntheticReloadSignal struct{}

func (syntheticReloadSignal) Signal()        {}
func (syntheticReloadSignal) String() string { return "synthetic-reload" }

func TestRunWithSignalContextKeepsRuntimeAvailableAcrossReloadFailure(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	signals := make(chan os.Signal, 2)
	started := make(chan struct{})
	reloadCalls := make(chan int, 2)
	var calls atomic.Int32
	runDone := make(chan error, 1)
	go func() {
		runDone <- runWithSignalContext(ctx, signals, func(ctx context.Context) error {
			close(started)
			<-ctx.Done()
			return nil
		}, func() error {
			count := int(calls.Add(1))
			reloadCalls <- count
			if count == 1 {
				return errors.New("synthetic invalid replacement")
			}
			return nil
		})
	}()
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("runtime did not start")
	}
	signals <- syntheticReloadSignal{}
	select {
	case count := <-reloadCalls:
		if count != 1 {
			t.Fatalf("first reload count=%d", count)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("first TLS reload signal was not processed")
	}
	signals <- syntheticReloadSignal{}
	select {
	case count := <-reloadCalls:
		if count != 2 {
			t.Fatalf("second reload count=%d", count)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("runtime did not process TLS reload after a failed attempt")
	}
	cancel()
	select {
	case err := <-runDone:
		if err != nil {
			t.Fatalf("runtime result after TLS reload attempts: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("runtime did not stop after context cancellation")
	}
}

type messageXPStub struct{ events chan string }

func TestFocusedSlashOptionFindsOneNestedStringAndRejectsAmbiguity(t *testing.T) {
	query := &discordgo.ApplicationCommandInteractionDataOption{Name: "item", Type: discordgo.ApplicationCommandOptionString,
		Value: "moon", Focused: true}
	subcommand := &discordgo.ApplicationCommandInteractionDataOption{Name: "browse",
		Type: discordgo.ApplicationCommandOptionSubCommand, Options: []*discordgo.ApplicationCommandInteractionDataOption{query}}
	focused, ok := focusedSlashOption([]*discordgo.ApplicationCommandInteractionDataOption{subcommand})
	if !ok || focused != query {
		t.Fatalf("focused option=%+v ok=%v", focused, ok)
	}
	second := *query
	if focused, ok := focusedSlashOption([]*discordgo.ApplicationCommandInteractionDataOption{query, &second}); ok || focused != nil {
		t.Fatalf("ambiguous focused options returned %+v, ok=%v", focused, ok)
	}
}

func TestSlashArgumentsValidateFixedOptionChoices(t *testing.T) {
	definitions := []commands.OptionDefinition{{Name: "category", Description: "Command category.", Type: commands.OptionString,
		Choices: []commands.OptionChoice{{Name: "Music", Value: "music"}, {Name: "Economy", Value: "economy"}}}}
	valid := []*discordgo.ApplicationCommandInteractionDataOption{{Name: "category", Type: discordgo.ApplicationCommandOptionString, Value: "music"}}
	arguments, err := slashArguments(definitions, valid)
	if err != nil || len(arguments) != 1 || arguments[0] != "music" {
		t.Fatalf("valid choice arguments=%v err=%v", arguments, err)
	}
	invalid := []*discordgo.ApplicationCommandInteractionDataOption{{Name: "category", Type: discordgo.ApplicationCommandOptionString, Value: "arbitrary"}}
	if _, err := slashArguments(definitions, invalid); err == nil {
		t.Fatal("slash parser accepted a value outside the fixed choices")
	}
}

func TestOutfitSaveModalIsScopedAndValidatesItsInput(t *testing.T) {
	response := outfitSaveModalResponse("guild-1", "user-1")
	if response.Type != discordgo.InteractionResponseModal || response.Data == nil ||
		response.Data.CustomID != "nekotori:modal:outfit-save:guild-1:user-1" || len(response.Data.Components) != 1 {
		t.Fatalf("outfit modal response=%+v", response)
	}
	if !parseOutfitSaveModalID(response.Data.CustomID, "guild-1", "user-1") ||
		parseOutfitSaveModalID(response.Data.CustomID, "guild-2", "user-1") ||
		parseOutfitSaveModalID(response.Data.CustomID, "guild-1", "user-2") {
		t.Fatal("outfit modal was not bound to its member and guild")
	}
	valid := []discordgo.MessageComponent{discordgo.ActionsRow{Components: []discordgo.MessageComponent{discordgo.TextInput{
		CustomID: "preset", Value: "moonlit-evening",
	}}}}
	if value, ok := outfitSaveModalValue(valid); !ok || value != "moonlit-evening" {
		t.Fatalf("modal value=%q valid=%v", value, ok)
	}
	for _, value := range []string{"", "not a valid preset", strings.Repeat("a", 25)} {
		invalid := []discordgo.MessageComponent{discordgo.ActionsRow{Components: []discordgo.MessageComponent{discordgo.TextInput{
			CustomID: "preset", Value: value,
		}}}}
		if _, ok := outfitSaveModalValue(invalid); ok {
			t.Errorf("accepted invalid modal value %q", value)
		}
	}
}

func TestShopPaginationControlsAreBoundToTheirOwner(t *testing.T) {
	page, total, category, ok := parsePaginationPage("shop", "Neko Coins Shop — page 2/4\nCatalog content")
	if !ok || page != 2 || total != 4 || category != "" {
		t.Fatalf("parsed shop page=(%d,%d,%q,%v)", page, total, category, ok)
	}
	for _, malformed := range []string{"shop page 2/4", "Neko Coins Shop — page 2/4x", "Neko Coins Shop — page 9/9"} {
		if _, _, _, ok := parsePaginationPage("shop", malformed); ok {
			t.Fatalf("accepted malformed page header %q", malformed)
		}
	}
	if command, page, category, ok := parsePaginationComponent("nekotori:shop:user-8:3", "user-8"); !ok || page != 3 || command != "shop" || category != "" {
		t.Fatalf("authorized component command=%q page=%d category=%q ok=%v", command, page, category, ok)
	}
	for _, test := range []struct{ customID, actor string }{
		{"nekotori:shop:user-8:3", "user-9"},
		{"nekotori:shop:user-8:0", "user-8"},
		{"nekotori:shop:user-8:9", "user-8"},
		{"nekotori:shop:user-8:3:extra", "user-8"},
	} {
		if _, _, _, ok := parsePaginationComponent(test.customID, test.actor); ok {
			t.Fatalf("accepted unauthorized component %q for %q", test.customID, test.actor)
		}
	}
	components := paginationComponents("shop", "user-8", 2, 4, "")
	if len(components) != 1 || len(components[0].(discordgo.ActionsRow).Components) != 3 {
		t.Fatalf("pagination controls=%+v", components)
	}
	if page, total, category, ok := parsePaginationPage("help", "Neko-Tori Command Guide — music — page 2/5\nCommands"); !ok || page != 2 || total != 5 || category != "music" {
		t.Fatalf("help page=(%d,%d,%q,%v)", page, total, category, ok)
	}
	if command, page, category, ok := parsePaginationComponent("nekotori:help:user-8:4:music", "user-8"); !ok || command != "help" || page != 4 || category != "music" {
		t.Fatalf("help component=(%q,%d,%q,%v)", command, page, category, ok)
	}
	if !parseHelpCategoryComponent("nekotori:help-category:user-8", "user-8") || parseHelpCategoryComponent("nekotori:help-category:user-8", "user-9") {
		t.Fatal("help category selector did not enforce its owner")
	}
	components = paginationComponents("help", "user-8", 2, 5, "music")
	if len(components) != 2 || len(components[0].(discordgo.ActionsRow).Components) != 1 || len(components[1].(discordgo.ActionsRow).Components) != 3 {
		t.Fatalf("help select and page controls=%+v", components)
	}
	menu := components[0].(discordgo.ActionsRow).Components[0].(discordgo.SelectMenu)
	selected := 0
	for _, option := range menu.Options {
		if option.Default {
			selected++
			if option.Value != "music" {
				t.Fatalf("unexpected default help category %q", option.Value)
			}
		}
	}
	if selected != 1 || menu.MaxValues != 1 || len(menu.Options) != 10 {
		t.Fatalf("help category menu=%+v selected=%d", menu, selected)
	}
}

func (s *messageXPStub) Health(context.Context) error { return nil }

func (s *messageXPStub) Experience(_ context.Context, _, _, eventID string) (int64, uint64, bool, error) {
	s.events <- eventID
	return 10, 1, false, nil
}

type presenceCalendarStub struct {
	guildID string
	userID  string
	active  catalog.ActiveCollection
	err     error
}

func (s *presenceCalendarStub) CurrentCollection(_ context.Context, guildID, userID string) (catalog.ActiveCollection, error) {
	s.guildID, s.userID = guildID, userID
	return s.active, s.err
}

type presenceNailStudioStub struct {
	guildID      string
	userID       string
	collectionID string
	hasNails     bool
	err          error
}

func (s *presenceNailStudioStub) HasActiveNailCollection(_ context.Context, guildID, userID, collectionID string) (bool, error) {
	s.guildID, s.userID, s.collectionID = guildID, userID, collectionID
	return s.hasNails, s.err
}

func TestGatewayRequestsOnlyRequiredIntents(t *testing.T) {
	registry, err := commands.DefaultRegistry(nil)
	if err != nil {
		t.Fatal(err)
	}
	runtime, err := New(config.Config{DiscordToken: "synthetic-token", ApplicationID: "123456789012345678"}, registry)
	if err != nil {
		t.Fatal(err)
	}
	want := discordgo.IntentsGuilds | discordgo.IntentsGuildMessages | discordgo.IntentsDirectMessages |
		discordgo.IntentsMessageContent | discordgo.IntentsGuildVoiceStates
	if runtime.session.Identify.Intents != want {
		t.Fatalf("gateway intents=%v want=%v", runtime.session.Identify.Intents, want)
	}
}

func TestPrefixAdministratorCheckUsesMessageMemberRolesWithoutREST(t *testing.T) {
	state := discordgo.NewState()
	if err := state.GuildAdd(&discordgo.Guild{ID: "100", OwnerID: "999",
		Roles:    []*discordgo.Role{{ID: "100"}, {ID: "admin-role", Permissions: discordgo.PermissionAdministrator}},
		Channels: []*discordgo.Channel{{ID: "200", GuildID: "100"}},
	}); err != nil {
		t.Fatal(err)
	}
	session := &discordgo.Session{State: state}
	adminMessage := &discordgo.Message{ID: "300", GuildID: "100", ChannelID: "200", Author: &discordgo.User{ID: "400"},
		Member: &discordgo.Member{Roles: []string{"admin-role"}}}
	if !messageIsAdministrator(session, adminMessage) {
		t.Fatal("message author with the administrator role was not authorized")
	}
	memberMessage := &discordgo.Message{ID: "301", GuildID: "100", ChannelID: "200", Author: &discordgo.User{ID: "401"},
		Member: &discordgo.Member{Roles: []string{}}}
	if messageIsAdministrator(session, memberMessage) {
		t.Fatal("ordinary member was authorized as an administrator")
	}
	if messageIsAdministrator(session, &discordgo.Message{GuildID: "100", Author: &discordgo.User{ID: "401"}}) {
		t.Fatal("incomplete message was authorized")
	}
}

func TestSlashArgumentsParsePrivateModmailSubcommands(t *testing.T) {
	definition := commands.Definition{Name: "modmail", Subcommands: []commands.SubcommandDefinition{
		{Name: "set-channel", Options: []commands.OptionDefinition{{Name: "channel", Type: commands.OptionChannel, Required: true}}},
		{Name: "status"},
		{Name: "transcript", Options: []commands.OptionDefinition{
			{Name: "user", Type: commands.OptionUser, Required: true},
			{Name: "cursor", Type: commands.OptionString},
		}},
	}}
	arguments, err := slashCommandArguments(definition, []*discordgo.ApplicationCommandInteractionDataOption{{
		Name: "set-channel", Type: discordgo.ApplicationCommandOptionSubCommand,
		Options: []*discordgo.ApplicationCommandInteractionDataOption{{Name: "channel", Type: discordgo.ApplicationCommandOptionChannel, Value: "123456789012345678"}},
	}})
	if err != nil || len(arguments) != 2 || arguments[0] != "set-channel" || arguments[1] != "123456789012345678" {
		t.Fatalf("Modmail channel arguments=%v err=%v", arguments, err)
	}
	if _, err := slashCommandArguments(definition, []*discordgo.ApplicationCommandInteractionDataOption{{
		Name: "unknown", Type: discordgo.ApplicationCommandOptionSubCommand,
	}}); err == nil {
		t.Fatal("unknown Modmail subcommand was accepted")
	}
	arguments, err = slashCommandArguments(definition, []*discordgo.ApplicationCommandInteractionDataOption{{
		Name: "transcript", Type: discordgo.ApplicationCommandOptionSubCommand,
		Options: []*discordgo.ApplicationCommandInteractionDataOption{{Name: "user", Type: discordgo.ApplicationCommandOptionUser, Value: "123456789012345678"}},
	}})
	if err != nil || len(arguments) != 3 || arguments[0] != "transcript" || arguments[1] != "123456789012345678" || arguments[2] != "" {
		t.Fatalf("Modmail transcript arguments without cursor=%v err=%v", arguments, err)
	}
	arguments, err = slashCommandArguments(definition, []*discordgo.ApplicationCommandInteractionDataOption{{
		Name: "transcript", Type: discordgo.ApplicationCommandOptionSubCommand,
		Options: []*discordgo.ApplicationCommandInteractionDataOption{
			{Name: "user", Type: discordgo.ApplicationCommandOptionUser, Value: "123456789012345678"},
			{Name: "cursor", Type: discordgo.ApplicationCommandOptionString, Value: "opaque-cursor"},
		},
	}})
	if err != nil || len(arguments) != 3 || arguments[2] != "opaque-cursor" {
		t.Fatalf("Modmail transcript arguments with cursor=%v err=%v", arguments, err)
	}
}

func TestBlackjackSlashActionsReachNoStakesGameHandler(t *testing.T) {
	registry, err := commands.DefaultRegistry(nil)
	if err != nil {
		t.Fatal(err)
	}
	definition, ok := registry.Definition("blackjack")
	if !ok {
		t.Fatal("blackjack command is not registered")
	}
	for _, action := range []string{"deal", "hit", "stand"} {
		ctx := commands.WithInvocation(context.Background(), commands.Invocation{
			GuildID: "223456789012345678", UserID: "323456789012345678", RequestID: "blackjack-slash-" + action,
		})
		arguments, err := slashCommandArguments(definition, []*discordgo.ApplicationCommandInteractionDataOption{{
			Name: "action", Type: discordgo.ApplicationCommandOptionString, Value: action,
		}})
		if err != nil || len(arguments) != 1 || arguments[0] != action {
			t.Fatalf("slash action %q arguments=%v err=%v", action, arguments, err)
		}
		response, found, err := registry.Execute(ctx, "blackjack", arguments)
		if err != nil || !found || response == "" {
			t.Fatalf("slash action %q response=%q found=%v err=%v", action, response, found, err)
		}
	}
}

func TestSlashArgumentsParseSocialConsentAndMemberActions(t *testing.T) {
	definition := commands.Definition{Name: "social", Subcommands: []commands.SubcommandDefinition{
		{Name: "consent", Options: []commands.OptionDefinition{{Name: "setting", Type: commands.OptionString, Required: true,
			Choices: []commands.OptionChoice{{Name: "Opt in", Value: "on"}, {Name: "Opt out", Value: "off"}}}}},
		{Name: "hug", Options: []commands.OptionDefinition{{Name: "user", Type: commands.OptionUser, Required: true}}},
	}}
	for _, test := range []struct {
		name, option string
		typ          discordgo.ApplicationCommandOptionType
		want         string
	}{{"consent", "setting", discordgo.ApplicationCommandOptionString, "on"},
		{"hug", "user", discordgo.ApplicationCommandOptionUser, "123456789012345678"}} {
		arguments, err := slashCommandArguments(definition, []*discordgo.ApplicationCommandInteractionDataOption{{
			Name: test.name, Type: discordgo.ApplicationCommandOptionSubCommand,
			Options: []*discordgo.ApplicationCommandInteractionDataOption{{Name: test.option, Type: test.typ, Value: test.want}},
		}})
		if err != nil || len(arguments) != 2 || arguments[0] != test.name || arguments[1] != test.want {
			t.Fatalf("social /%s arguments=%v err=%v", test.name, arguments, err)
		}
	}
}

func TestMusicCommandsRegisterOnlyWhenLavalinkIsConfigured(t *testing.T) {
	registry, err := commands.DefaultRegistry(nil)
	if err != nil {
		t.Fatal(err)
	}
	_, err = New(config.Config{DiscordToken: "synthetic-token", ApplicationID: "123456789012345678"}, registry)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := registry.Definition("play"); ok {
		t.Fatal("music command was registered without a configured node")
	}
	registry, err = commands.DefaultRegistry(nil)
	if err != nil {
		t.Fatal(err)
	}
	_, err = New(config.Config{DiscordToken: "synthetic-token", ApplicationID: "123456789012345678",
		LavalinkEnabled: true, LavalinkAddress: "127.0.0.1:2333", LavalinkPassword: "synthetic-password"}, registry)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"play", "skip", "stop", "pause", "resume", "queue", "nowplaying", "leave", "volume",
		"shuffle", "repeat", "seek", "remove", "move", "clear"} {
		if _, ok := registry.Definition(name); !ok {
			t.Errorf("configured music command %q was not registered", name)
		}
	}
}

func TestMusicStartupDoesNotRetryLavalinkWithoutDAVE(t *testing.T) {
	const (
		botID    = "123456789012345678"
		password = "synthetic-password"
	)
	var websocketAttempts atomic.Int32
	websocketAttempted := make(chan struct{}, 1)
	upgrader := websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v4/info":
			if r.Header.Get("Authorization") != password {
				http.Error(w, "unexpected synthetic Lavalink credentials", http.StatusUnauthorized)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprint(w, `{"version":{"semver":"4.1.2","major":4,"minor":1,"patch":2,"preRelease":""}}`)
		case "/v4/websocket":
			websocketAttempts.Add(1)
			select {
			case websocketAttempted <- struct{}{}:
			default:
			}
			conn, err := upgrader.Upgrade(w, r, nil)
			if err != nil {
				return
			}
			defer conn.Close()
			if err := conn.WriteJSON(map[string]any{"op": "ready", "sessionId": "synthetic-session"}); err != nil {
				return
			}
			for {
				if _, _, err := conn.ReadMessage(); err != nil {
					return
				}
			}
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	session, err := discordgo.New("Bot synthetic-token")
	if err != nil {
		t.Fatal("DiscordGo test session initialization failed")
	}
	backend, err := music.NewDisGoLinkBackend(strings.TrimPrefix(server.URL, "http://"), password, false, session)
	if err != nil {
		t.Fatal(err)
	}
	defer backend.Close()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	runtime := &Bot{musicBackend: backend, runContext: ctx}
	runtime.startMusicConnection(botID)
	select {
	case <-websocketAttempted:
	case <-time.After(5 * time.Second):
		t.Fatal("Lavalink startup did not attempt its initial WebSocket connection")
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		runtime.musicConnectMu.Lock()
		connecting := runtime.musicConnecting
		runtime.musicConnectMu.Unlock()
		if !connecting {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("Lavalink startup did not finish after the incompatible node response")
		}
		time.Sleep(5 * time.Millisecond)
	}
	if got := websocketAttempts.Load(); got != 1 {
		t.Fatalf("Lavalink connection attempts=%d, want one attempt for permanent DAVE incompatibility", got)
	}
	if runtime.musicConnected.Load() || backend.Available() {
		t.Fatal("DAVE-incompatible Lavalink node was reported available")
	}
}

func TestUserVoiceChannelUsesGuildStateAndFailsClosed(t *testing.T) {
	registry, _ := commands.DefaultRegistry(nil)
	runtime, err := New(config.Config{DiscordToken: "synthetic-token", ApplicationID: "123456789012345678"}, registry)
	if err != nil {
		t.Fatal(err)
	}
	if err := runtime.session.State.GuildAdd(&discordgo.Guild{ID: "guild-1", VoiceStates: []*discordgo.VoiceState{{
		GuildID: "guild-1", UserID: "user-1", ChannelID: "voice-1",
	}}}); err != nil {
		t.Fatal(err)
	}
	if got := runtime.userVoiceChannel("guild-1", "user-1"); got != "voice-1" {
		t.Fatalf("voice channel = %q, want voice-1", got)
	}
	if got := runtime.userVoiceChannel("guild-2", "user-1"); got != "" {
		t.Fatalf("unknown guild voice channel = %q, want empty", got)
	}
}

func TestSlashArgumentsMatchRegisteredOptionOrderAndTypes(t *testing.T) {
	definitions := []commands.OptionDefinition{
		{Name: "recipient", Type: commands.OptionUser, Required: true},
		{Name: "amount", Type: commands.OptionString, Required: true},
	}
	arguments, err := slashArguments(definitions, []*discordgo.ApplicationCommandInteractionDataOption{
		{Name: "amount", Type: discordgo.ApplicationCommandOptionString, Value: "25"},
		{Name: "recipient", Type: discordgo.ApplicationCommandOptionUser, Value: "123456789012345678"},
	})
	if err != nil || len(arguments) != 2 || arguments[0] != "123456789012345678" || arguments[1] != "25" {
		t.Fatalf("slash arguments=%v err=%v", arguments, err)
	}
	for _, supplied := range [][]*discordgo.ApplicationCommandInteractionDataOption{
		{},
		{{Name: "recipient", Type: discordgo.ApplicationCommandOptionUser, Value: "123456789012345678"},
			{Name: "amount", Type: discordgo.ApplicationCommandOptionInteger, Value: float64(25)}},
		{{Name: "recipient", Type: discordgo.ApplicationCommandOptionUser, Value: "123456789012345678"},
			{Name: "recipient", Type: discordgo.ApplicationCommandOptionUser, Value: "223456789012345678"}},
	} {
		if _, err := slashArguments(definitions, supplied); err == nil {
			t.Errorf("accepted malformed slash options: %+v", supplied)
		}
	}
}

func TestSlashArgumentsAcceptCatalogItemOption(t *testing.T) {
	definitions := []commands.OptionDefinition{{Name: "item", Type: commands.OptionString, Required: true}}
	arguments, err := slashArguments(definitions, []*discordgo.ApplicationCommandInteractionDataOption{
		{Name: "item", Type: discordgo.ApplicationCommandOptionString, Value: "tea-cup"},
	})
	if err != nil || len(arguments) != 1 || arguments[0] != "tea-cup" {
		t.Fatalf("shop slash arguments=%v err=%v", arguments, err)
	}
}

func TestSlashArgumentsAllowOmittedOptionalCatalogPage(t *testing.T) {
	definitions := []commands.OptionDefinition{{Name: "page", Type: commands.OptionString}}
	arguments, err := slashArguments(definitions, nil)
	if err != nil || len(arguments) != 1 || arguments[0] != "" {
		t.Fatalf("omitted optional page arguments=%v err=%v", arguments, err)
	}
}

func TestMentionResponseQueueSaturationDoesNotBlockGateway(t *testing.T) {
	registry, err := commands.DefaultRegistry(nil)
	if err != nil {
		t.Fatal(err)
	}
	runtime, err := New(config.Config{DiscordToken: "synthetic-token", ApplicationID: "123456789012345678", DatabaseTimeout: time.Second}, registry)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < cap(runtime.mentionSlots); i++ {
		runtime.mentionSlots <- struct{}{}
	}
	event := &discordgo.MessageCreate{Message: &discordgo.Message{ID: "message-1", ChannelID: "channel-1",
		GuildID: "guild-1", Author: &discordgo.User{ID: "user-1"}}}
	started := time.Now()
	runtime.respondToMention(event)
	if elapsed := time.Since(started); elapsed > 100*time.Millisecond {
		t.Fatalf("saturated mention dispatch blocked for %v", elapsed)
	}
	if got := len(runtime.mentionSlots); got != cap(runtime.mentionSlots) {
		t.Fatalf("saturated mention dispatch changed active worker count to %d", got)
	}
}

func TestGatewayQueuesOnlyEligibleGuildChatForBoundedXPWorker(t *testing.T) {
	database := &messageXPStub{events: make(chan string, 1)}
	registry, err := commands.DefaultRegistry(database)
	if err != nil {
		t.Fatal(err)
	}
	runtime, err := New(config.Config{DiscordToken: "synthetic-token", ApplicationID: "123456789012345678", DatabaseTimeout: time.Second}, registry)
	if err != nil {
		t.Fatal(err)
	}
	ordinary := &discordgo.MessageCreate{Message: &discordgo.Message{ID: "message-1", GuildID: "guild-1", Content: "A lovely message",
		Author: &discordgo.User{ID: "user-1"}}}
	runtime.session.State.User = &discordgo.User{ID: "bot-1"}
	runtime.onMessage(runtime.session, ordinary)
	if len(runtime.experienceQueue) != 1 {
		t.Fatalf("eligible guild message queue size=%d", len(runtime.experienceQueue))
	}
	commandMessage := &discordgo.MessageCreate{Message: &discordgo.Message{ID: "message-2", GuildID: "guild-1", Content: "nya!unregistered",
		Author: &discordgo.User{ID: "user-1"}}}
	runtime.onMessage(runtime.session, commandMessage)
	if len(runtime.experienceQueue) != 1 {
		t.Fatalf("command message was awarded XP; queue size=%d", len(runtime.experienceQueue))
	}
	dm := &discordgo.MessageCreate{Message: &discordgo.Message{ID: "message-3", Content: "A direct message",
		Author: &discordgo.User{ID: "user-1"}}}
	runtime.onMessage(runtime.session, dm)
	if len(runtime.experienceQueue) != 1 {
		t.Fatalf("DM was awarded XP; queue size=%d", len(runtime.experienceQueue))
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go runtime.runExperienceWorker(ctx, done)
	select {
	case eventID := <-database.events:
		if eventID != "message-1" {
			t.Fatalf("worker event id=%q", eventID)
		}
	case <-time.After(time.Second):
		t.Fatal("XP worker did not process the queued event")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("XP worker did not stop after cancellation")
	}
}

func TestEphemeralCommandsSetPrivateInteractionResponseFlag(t *testing.T) {
	if got := responseFlags(commands.Definition{Ephemeral: true}); got != discordgo.MessageFlagsEphemeral {
		t.Fatalf("ephemeral response flags=%v", got)
	}
	if got := responseFlags(commands.Definition{}); got != 0 {
		t.Fatalf("public response flags=%v", got)
	}
}

func TestRichSlashResponseEditsDeferredMessageWithEmbed(t *testing.T) {
	registry := commands.NewRegistry()
	if err := registry.Register(commands.Definition{Name: "osu", Description: "Look up public osu! stats.", Ephemeral: true,
		Options: []commands.OptionDefinition{{Name: "username", Description: "Player name.", Type: commands.OptionString, Required: true}},
		EmbedHandler: func(context.Context, []string) (commands.EmbedResponse, error) {
			return commands.EmbedResponse{Title: "osu! · Player Stats", Color: 0x7B4B94,
				Fields: []commands.EmbedField{{Name: "Accuracy", Value: "98.76%", Inline: true}}}, nil
		}}); err != nil {
		t.Fatal(err)
	}
	runtime, err := New(config.Config{DiscordToken: "synthetic-test-token", ApplicationID: "123456789012345678"}, registry)
	if err != nil {
		t.Fatal(err)
	}
	defer runtime.session.Close()
	recorder := &interactionRESTRecorder{handler: func(request *http.Request) (*http.Response, error) {
		if request.Method == http.MethodPatch {
			return &http.Response{StatusCode: http.StatusOK, Status: "200 OK", Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{"id":"synthetic-message","channel_id":"synthetic-channel"}`)), Request: request}, nil
		}
		return &http.Response{StatusCode: http.StatusNoContent, Status: "204 No Content", Header: make(http.Header), Body: io.NopCloser(strings.NewReader("")), Request: request}, nil
	}}
	runtime.session.Client = &http.Client{Transport: recorder}
	runtime.onInteraction(runtime.session, &discordgo.InteractionCreate{Interaction: &discordgo.Interaction{
		ID: "123456789012345678", AppID: "223456789012345678", Token: "synthetic-interaction-token",
		Type: discordgo.InteractionApplicationCommand, GuildID: "323456789012345678",
		Member: &discordgo.Member{User: &discordgo.User{ID: "423456789012345678"}},
		Data:   discordgo.ApplicationCommandInteractionData{Name: "osu", Options: []*discordgo.ApplicationCommandInteractionDataOption{{Name: "username", Type: discordgo.ApplicationCommandOptionString, Value: "Neko"}}},
	}})
	requests := recorder.snapshot()
	if len(requests) != 2 {
		t.Fatalf("Discord REST requests=%d, want defer and edit", len(requests))
	}
	var edit discordgo.WebhookEdit
	if err := json.Unmarshal(requests[1].body, &edit); err != nil {
		t.Fatal(err)
	}
	if edit.Embeds == nil || len(*edit.Embeds) != 1 || (*edit.Embeds)[0].Title != "osu! · Player Stats" || (*edit.Embeds)[0].Fields[0].Value != "98.76%" {
		t.Fatalf("rich response was not sent as expected embed: %+v", edit.Embeds)
	}
}

type messageGamingLookup struct{ calls chan string }

func (s *messageGamingLookup) Lookup(_ context.Context, game, player string) (gaming.Profile, error) {
	s.calls <- game + ":" + player
	return gaming.Profile{Game: game, Player: player, Source: "synthetic provider", Metrics: []gaming.Metric{{Name: "Wins", Value: "4"}}}, nil
}

func (s *messageGamingLookup) LookupRainbow(_ context.Context, player, platform string) (gaming.Profile, error) {
	s.calls <- "rainbow:" + player + ":" + platform
	return gaming.Profile{Game: "Rainbow Six Siege", Player: player + " · " + platform, Source: "synthetic provider",
		Metrics: []gaming.Metric{{Name: "Wins", Value: "4"}}}, nil
}

func TestGamingCommandsShareRichRegistryForPrefixAndMention(t *testing.T) {
	registry := commands.NewRegistry()
	lookup := &messageGamingLookup{calls: make(chan string, 2)}
	if err := gaming.RegisterCommands(registry, lookup); err != nil {
		t.Fatal(err)
	}
	runtime, err := New(config.Config{DiscordToken: "synthetic-test-token", ApplicationID: "123456789012345678"}, registry)
	if err != nil {
		t.Fatal(err)
	}
	defer runtime.session.Close()
	runtime.session.State.User = &discordgo.User{ID: "bot-1"}
	recorder := &interactionRESTRecorder{}
	runtime.session.Client = &http.Client{Transport: recorder}

	runtime.onMessage(runtime.session, &discordgo.MessageCreate{Message: &discordgo.Message{ID: "prefix-1", ChannelID: "channel-1", GuildID: "guild-1",
		Content: "nya!rainbow Player Name psn", Author: &discordgo.User{ID: "user-1"}}})
	runtime.onMessage(runtime.session, &discordgo.MessageCreate{Message: &discordgo.Message{ID: "mention-1", ChannelID: "channel-1", GuildID: "guild-1",
		Content: "<@bot-1> fortnite Player One", Author: &discordgo.User{ID: "user-2"}}})

	wantCalls := map[string]bool{"rainbow:Player Name:psn": false, "fortnite:Player One": false}
	for range len(wantCalls) {
		select {
		case call := <-lookup.calls:
			if _, ok := wantCalls[call]; !ok {
				t.Fatalf("unexpected provider call %q", call)
			}
			wantCalls[call] = true
		case <-time.After(2 * time.Second):
			t.Fatal("prefix/mention lookup did not finish")
		}
	}
	for call, found := range wantCalls {
		if !found {
			t.Errorf("missing provider call %q", call)
		}
	}

	deadline := time.After(2 * time.Second)
	for len(recorder.snapshot()) < 2 {
		select {
		case <-time.After(10 * time.Millisecond):
		case <-deadline:
			t.Fatal("prefix/mention replies were not sent")
		}
	}
	for _, request := range recorder.snapshot() {
		var payload struct {
			Embeds []discordgo.MessageEmbed `json:"embeds"`
		}
		if err := json.Unmarshal(request.body, &payload); err != nil {
			t.Fatal(err)
		}
		if len(payload.Embeds) != 1 || payload.Embeds[0].Fields[0].Value != "4" {
			t.Fatalf("message command did not send the shared stats embed: %+v", payload.Embeds)
		}
	}
}

type blockingGamingLookup struct {
	started chan struct{}
	release <-chan struct{}
}

func (s *blockingGamingLookup) Lookup(ctx context.Context, game, player string) (gaming.Profile, error) {
	select {
	case s.started <- struct{}{}:
	default:
	}
	select {
	case <-s.release:
		return gaming.Profile{Game: game, Player: player, Source: "synthetic provider", Metrics: []gaming.Metric{{Name: "Wins", Value: "1"}}}, nil
	case <-ctx.Done():
		return gaming.Profile{}, ctx.Err()
	}
}

func (s *blockingGamingLookup) LookupRainbow(ctx context.Context, player, platform string) (gaming.Profile, error) {
	return s.Lookup(ctx, "rainbow", player+":"+platform)
}

func TestGamingMessageLookupDoesNotBlockGateway(t *testing.T) {
	registry := commands.NewRegistry()
	release := make(chan struct{})
	lookup := &blockingGamingLookup{started: make(chan struct{}, 1), release: release}
	if err := gaming.RegisterCommands(registry, lookup); err != nil {
		t.Fatal(err)
	}
	runtime, err := New(config.Config{DiscordToken: "synthetic-test-token", ApplicationID: "123456789012345678", CommandTimeout: 2 * time.Second}, registry)
	if err != nil {
		t.Fatal(err)
	}
	defer runtime.session.Close()
	runtime.session.State.User = &discordgo.User{ID: "bot-1"}
	recorder := &interactionRESTRecorder{}
	runtime.session.Client = &http.Client{Transport: recorder}

	startedAt := time.Now()
	runtime.onMessage(runtime.session, &discordgo.MessageCreate{Message: &discordgo.Message{ID: "prefix-slow", ChannelID: "channel-1", GuildID: "guild-1",
		Content: "nya!fortnite Player One", Author: &discordgo.User{ID: "user-1"}}})
	if elapsed := time.Since(startedAt); elapsed > 100*time.Millisecond {
		t.Fatalf("slow game lookup blocked the gateway handler for %v", elapsed)
	}
	select {
	case <-lookup.started:
	case <-time.After(time.Second):
		t.Fatal("background lookup did not start")
	}
	close(release)
	deadline := time.After(2 * time.Second)
	for len(recorder.snapshot()) == 0 {
		select {
		case <-time.After(10 * time.Millisecond):
		case <-deadline:
			t.Fatal("background lookup did not send its reply")
		}
	}
}

func TestGamingMessageLookupShutdownCancellationDoesNotSendFailureReply(t *testing.T) {
	registry := commands.NewRegistry()
	lookup := &blockingGamingLookup{started: make(chan struct{}, 1), release: make(chan struct{})}
	if err := gaming.RegisterCommands(registry, lookup); err != nil {
		t.Fatal(err)
	}
	runtime, err := New(config.Config{DiscordToken: "synthetic-test-token", ApplicationID: "123456789012345678", CommandTimeout: time.Minute}, registry)
	if err != nil {
		t.Fatal(err)
	}
	defer runtime.session.Close()
	recorder := &interactionRESTRecorder{}
	runtime.session.Client = &http.Client{Transport: recorder}

	runContext, cancel := context.WithCancel(context.Background())
	runtime.runContext = runContext
	if !runtime.acquireCommandSlot("guild-1") {
		t.Fatal("could not reserve command slot")
	}
	go runtime.executeRichMessageCommand(runtime.session, "guild-1", "channel-1", "user-1", "request-1", "en-US", "fortnite", []string{"Player One"})
	select {
	case <-lookup.started:
	case <-time.After(time.Second):
		cancel()
		t.Fatal("background lookup did not start")
	}
	idle := runtime.commandLimiter.stop()
	cancel()
	select {
	case <-idle:
	case <-time.After(time.Second):
		t.Fatal("cancelled gaming command did not release its shutdown slot")
	}
	if requests := recorder.snapshot(); len(requests) != 0 {
		t.Fatalf("shutdown cancellation sent a Discord reply: %+v", requests)
	}
}

func TestDailyFailureIsReturnedPrivatelyWithoutExposingInternalDetails(t *testing.T) {
	registry := commands.NewRegistry()
	if err := registry.Register(commands.Definition{Name: "daily", Description: "Claim your daily reward.", Handler: func(context.Context, []string) (string, error) {
		return "", &commands.PrivateResponseError{Message: "Your daily claim couldn't be confirmed. Please try again shortly."}
	}}); err != nil {
		t.Fatal(err)
	}
	bot, err := New(config.Config{DiscordToken: "synthetic-test-token", ApplicationID: "123456789012345678"}, registry)
	if err != nil {
		t.Fatal(err)
	}
	defer bot.session.Close()
	recorder := &interactionRESTRecorder{handler: func(request *http.Request) (*http.Response, error) {
		status, body := http.StatusNoContent, ""
		if request.Method == http.MethodPost && strings.Contains(request.URL.Path, "/webhooks/") {
			status, body = http.StatusOK, `{"id":"synthetic-private-followup","channel_id":"channel-1"}`
		}
		return &http.Response{StatusCode: status, Status: http.StatusText(status), Header: make(http.Header),
			Body: io.NopCloser(strings.NewReader(body)), Request: request}, nil
	}}
	bot.session.Client = &http.Client{Transport: recorder}
	event := &discordgo.InteractionCreate{Interaction: &discordgo.Interaction{
		ID: "123456789012345678", AppID: "223456789012345678", Token: "synthetic-interaction-token",
		Type: discordgo.InteractionApplicationCommand, GuildID: "323456789012345678",
		Member: &discordgo.Member{User: &discordgo.User{ID: "423456789012345678"}},
		Data:   discordgo.ApplicationCommandInteractionData{Name: "daily"},
	}}
	bot.onInteraction(bot.session, event)
	requests := recorder.snapshot()
	if len(requests) != 3 {
		t.Fatalf("Discord REST requests=%d, want public defer, private followup, and defer cleanup", len(requests))
	}
	var deferred discordgo.InteractionResponse
	if json.Unmarshal(requests[0].body, &deferred) != nil || deferred.Data == nil || deferred.Data.Flags&discordgo.MessageFlagsEphemeral != 0 {
		t.Fatalf("daily response was not deferred publicly: %s", requests[0].body)
	}
	var followup discordgo.WebhookParams
	if json.Unmarshal(requests[1].body, &followup) != nil || followup.Flags&discordgo.MessageFlagsEphemeral == 0 ||
		followup.Content != "Your daily claim couldn't be confirmed. Please try again shortly." ||
		strings.Contains(followup.Content, "internal") || !strings.Contains(requests[1].path, "/webhooks/") {
		t.Fatalf("daily failure was not sanitized and private: path=%q body=%s", requests[1].path, requests[1].body)
	}
	if requests[2].method != http.MethodDelete {
		t.Fatalf("public deferred response cleanup method=%s path=%q", requests[2].method, requests[2].path)
	}
}

func TestPresenceRotationWaitsForGatewayAndStopsCleanly(t *testing.T) {
	activities := []config.PresenceActivity{
		{Type: "playing", Text: "First"},
		{Type: "watching", Text: "Second"},
	}
	ready := make(chan struct{}, 1)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	var connected atomic.Bool
	var mu sync.Mutex
	var got []config.PresenceActivity
	go runPresenceLoop(ctx, done, ready, 20*time.Millisecond, activities, connected.Load, nil, func(activity config.PresenceActivity) error {
		mu.Lock()
		got = append(got, activity)
		mu.Unlock()
		return nil
	})
	time.Sleep(30 * time.Millisecond)
	mu.Lock()
	if len(got) != 0 {
		mu.Unlock()
		t.Fatalf("presence updated before gateway ready: %+v", got)
	}
	mu.Unlock()
	connected.Store(true)
	ready <- struct{}{}
	deadline := time.After(time.Second)
	for {
		mu.Lock()
		count := len(got)
		mu.Unlock()
		if count >= 2 {
			break
		}
		select {
		case <-deadline:
			t.Fatal("presence did not rotate after gateway became ready")
		case <-time.After(5 * time.Millisecond):
		}
	}
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("presence worker did not stop after cancellation")
	}
	mu.Lock()
	defer mu.Unlock()
	if got[0] != activities[0] || got[1] != activities[1] {
		t.Fatalf("presence order=%+v", got[:2])
	}
}

func TestPresenceIntervalStartsAfterGatewayReady(t *testing.T) {
	activities := []config.PresenceActivity{{Type: "playing", Text: "First"}, {Type: "watching", Text: "Second"}}
	ready := make(chan struct{}, 1)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	var connected atomic.Bool
	got := make(chan config.PresenceActivity, 4)
	const interval = 300 * time.Millisecond
	go runPresenceLoop(ctx, done, ready, interval, activities, connected.Load, nil, func(activity config.PresenceActivity) error {
		got <- activity
		return nil
	})

	time.Sleep(580 * time.Millisecond)
	select {
	case activity := <-got:
		t.Fatalf("presence updated before Gateway readiness: %+v", activity)
	default:
	}
	connected.Store(true)
	ready <- struct{}{}
	select {
	case activity := <-got:
		if activity != activities[0] {
			t.Fatalf("first presence=%+v, want %+v", activity, activities[0])
		}
	case <-time.After(time.Second):
		t.Fatal("initial presence was not applied after Gateway readiness")
	}
	select {
	case activity := <-got:
		t.Fatalf("rotation interval began before Gateway readiness: %+v", activity)
	case <-time.After(150 * time.Millisecond):
	}
	select {
	case activity := <-got:
		if activity != activities[1] {
			t.Fatalf("second presence=%+v, want %+v", activity, activities[1])
		}
	case <-time.After(interval):
		t.Fatal("presence did not rotate after the configured interval")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("presence worker did not stop after cancellation")
	}
}

func TestPresenceSkipsDuplicateActivitiesAndReappliesAfterGatewayReady(t *testing.T) {
	activity := config.PresenceActivity{Type: "playing", Text: "Same activity"}
	activities := []config.PresenceActivity{activity, activity}
	ready := make(chan struct{}, 1)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	var connected atomic.Bool
	connected.Store(true)
	got := make(chan config.PresenceActivity, 4)
	go runPresenceLoop(ctx, done, ready, 50*time.Millisecond, activities, connected.Load, nil, func(next config.PresenceActivity) error {
		got <- next
		return nil
	})
	ready <- struct{}{}
	select {
	case next := <-got:
		if next != activity {
			t.Fatalf("initial presence=%+v, want %+v", next, activity)
		}
	case <-time.After(time.Second):
		t.Fatal("initial presence was not applied")
	}
	time.Sleep(130 * time.Millisecond)
	select {
	case next := <-got:
		t.Fatalf("duplicate activity was sent again: %+v", next)
	default:
	}
	ready <- struct{}{}
	select {
	case next := <-got:
		if next != activity {
			t.Fatalf("reconnected presence=%+v, want %+v", next, activity)
		}
	case <-time.After(time.Second):
		t.Fatal("presence was not reapplied after Gateway readiness")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("presence worker did not stop after cancellation")
	}
}

func TestPresenceRotationIncludesContextualNekoDBActivity(t *testing.T) {
	activities := []config.PresenceActivity{{Type: "playing", Text: "First"}, {Type: "watching", Text: "Second"}}
	contextual := config.PresenceActivity{Type: "playing", Text: "From NekoDB"}
	ready := make(chan struct{}, 1)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	var connected atomic.Bool
	connected.Store(true)
	got := make(chan config.PresenceActivity, 4)
	resolve := func(context.Context) (config.PresenceActivity, bool, error) { return contextual, true, nil }
	go runPresenceLoop(ctx, done, ready, 15*time.Millisecond, activities, connected.Load, resolve, func(activity config.PresenceActivity) error {
		got <- activity
		return nil
	})
	ready <- struct{}{}
	want := []config.PresenceActivity{activities[0], activities[1], contextual}
	for i, expected := range want {
		select {
		case actual := <-got:
			if actual != expected {
				t.Fatalf("presence[%d]=%+v want=%+v", i, actual, expected)
			}
		case <-time.After(time.Second):
			t.Fatalf("presence[%d] was not emitted", i)
		}
	}
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("presence worker did not stop after cancellation")
	}
}

func TestGatewayResumeRestoresReadiness(t *testing.T) {
	registry, err := commands.DefaultRegistry(nil)
	if err != nil {
		t.Fatal(err)
	}
	runtime, err := New(config.Config{DiscordToken: "synthetic-token", ApplicationID: "123456789012345678"}, registry)
	if err != nil {
		t.Fatal(err)
	}
	defer runtime.session.Close()
	runtime.onReady(runtime.session, &discordgo.Ready{User: &discordgo.User{ID: "323456789012345678"}})
	runtime.onDisconnect(runtime.session, &discordgo.Disconnect{})
	if runtime.ready.Load() {
		t.Fatal("disconnect left gateway ready")
	}
	runtime.onResumed(runtime.session, &discordgo.Resumed{})
	if !runtime.ready.Load() {
		t.Fatal("gateway resume did not restore readiness")
	}
}

func TestCalendarPresenceUsesOnlyConfiguredGuildAndBotIdentity(t *testing.T) {
	registry, err := commands.DefaultRegistry(nil)
	if err != nil {
		t.Fatal(err)
	}
	runtime, err := New(config.Config{DiscordToken: "synthetic-token", ApplicationID: "123456789012345678",
		PresenceGuildID: "223456789012345678", DatabaseTimeout: time.Second}, registry)
	if err != nil {
		t.Fatal(err)
	}
	calendar := &presenceCalendarStub{active: catalog.ActiveCollection{Name: "Sakura Neko"}}
	runtime.SetPresenceCalendar(calendar)
	runtime.onReady(runtime.session, &discordgo.Ready{User: &discordgo.User{ID: "323456789012345678"}})
	activity, available, err := runtime.resolveCalendarPresence(context.Background())
	if err != nil || !available || activity != (config.PresenceActivity{Type: "playing", Text: "Exploring Sakura Neko at the Neko Boutique"}) {
		t.Fatalf("contextual activity=%+v available=%v err=%v", activity, available, err)
	}
	if calendar.guildID != "223456789012345678" || calendar.userID != "323456789012345678" {
		t.Fatalf("calendar request scope guild=%q user=%q", calendar.guildID, calendar.userID)
	}
}

func TestCalendarPresenceReflectsConfiguredSeasonAndTimeSegment(t *testing.T) {
	registry, err := commands.DefaultRegistry(nil)
	if err != nil {
		t.Fatal(err)
	}
	runtime, err := New(config.Config{DiscordToken: "synthetic-token", ApplicationID: "123456789012345678",
		PresenceGuildID: "223456789012345678", DatabaseTimeout: time.Second}, registry)
	if err != nil {
		t.Fatal(err)
	}
	calendar := &presenceCalendarStub{active: catalog.ActiveCollection{Name: "Sakura Neko", Season: "spring", Segment: "evening"}}
	runtime.SetPresenceCalendar(calendar)
	runtime.onReady(runtime.session, &discordgo.Ready{User: &discordgo.User{ID: "323456789012345678"}})
	activity, available, err := runtime.resolveCalendarPresence(context.Background())
	if err != nil || !available || activity != (config.PresenceActivity{Type: "playing", Text: "Exploring Sakura Neko · spring evening"}) {
		t.Fatalf("seasonal activity=%+v available=%v err=%v", activity, available, err)
	}
	calendar.active.Season = "monsoon"
	if _, available, err := runtime.resolveCalendarPresence(context.Background()); err == nil || available {
		t.Fatalf("invalid season activity was accepted: available=%v err=%v", available, err)
	}
}

func TestCalendarPresenceReflectsActiveNailStudioCollection(t *testing.T) {
	registry, err := commands.DefaultRegistry(nil)
	if err != nil {
		t.Fatal(err)
	}
	runtime, err := New(config.Config{DiscordToken: "synthetic-token", ApplicationID: "123456789012345678",
		PresenceGuildID: "223456789012345678", DatabaseTimeout: time.Second}, registry)
	if err != nil {
		t.Fatal(err)
	}
	calendar := &presenceCalendarStub{active: catalog.ActiveCollection{GuildID: "223456789012345678",
		CollectionID: "sakura", Name: "Sakura Neko", Season: "spring", Segment: "evening"}}
	nails := &presenceNailStudioStub{hasNails: true}
	runtime.SetPresenceCalendar(calendar)
	runtime.SetPresenceNailStudio(nails)
	runtime.onReady(runtime.session, &discordgo.Ready{User: &discordgo.User{ID: "323456789012345678"}})
	activity, available, err := runtime.resolveCalendarPresence(context.Background())
	want := config.PresenceActivity{Type: "playing", Text: "Visiting the Neko Nail Studio · Sakura Neko · spring evening"}
	if err != nil || !available || activity != want {
		t.Fatalf("nail contextual activity=%+v available=%v err=%v, want %+v", activity, available, err, want)
	}
	if nails.guildID != "223456789012345678" || nails.userID != "323456789012345678" || nails.collectionID != "sakura" {
		t.Fatalf("nail presence request scope guild=%q user=%q collection=%q", nails.guildID, nails.userID, nails.collectionID)
	}
}

func TestCalendarPresenceFallsBackToBoutiqueActivityWhenNailLookupFails(t *testing.T) {
	registry, err := commands.DefaultRegistry(nil)
	if err != nil {
		t.Fatal(err)
	}
	runtime, err := New(config.Config{DiscordToken: "synthetic-token", ApplicationID: "123456789012345678",
		PresenceGuildID: "223456789012345678", DatabaseTimeout: time.Second}, registry)
	if err != nil {
		t.Fatal(err)
	}
	runtime.SetPresenceCalendar(&presenceCalendarStub{active: catalog.ActiveCollection{CollectionID: "sakura", Name: "Sakura Neko"}})
	runtime.SetPresenceNailStudio(&presenceNailStudioStub{err: context.DeadlineExceeded})
	runtime.onReady(runtime.session, &discordgo.Ready{User: &discordgo.User{ID: "323456789012345678"}})
	activity, available, err := runtime.resolveCalendarPresence(context.Background())
	want := config.PresenceActivity{Type: "playing", Text: "Exploring Sakura Neko at the Neko Boutique"}
	if err != nil || !available || activity != want {
		t.Fatalf("fallback activity=%+v available=%v err=%v, want %+v", activity, available, err, want)
	}
}

func TestCalendarPresenceFallsBackWhenCalendarReadFails(t *testing.T) {
	registry, _ := commands.DefaultRegistry(nil)
	runtime, err := New(config.Config{DiscordToken: "synthetic-token", ApplicationID: "123456789012345678",
		PresenceGuildID: "223456789012345678", DatabaseTimeout: time.Second}, registry)
	if err != nil {
		t.Fatal(err)
	}
	runtime.SetPresenceCalendar(&presenceCalendarStub{err: context.DeadlineExceeded})
	runtime.onReady(runtime.session, &discordgo.Ready{User: &discordgo.User{ID: "323456789012345678"}})
	if _, available, err := runtime.resolveCalendarPresence(context.Background()); err == nil || available {
		t.Fatalf("failed calendar lookup available=%v err=%v", available, err)
	}
}
