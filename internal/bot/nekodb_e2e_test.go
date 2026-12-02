package bot

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Reina-Kousaka1/Neko-Tori/internal/commands"
	"github.com/Reina-Kousaka1/Neko-Tori/internal/config"
	"github.com/Reina-Kousaka1/Neko-Tori/internal/database"
	"github.com/Reina-Kousaka1/Neko-Tori/internal/persona"
	"github.com/Reina-Kousaka1/Neko-Tori/internal/testutil/privatefile"
	nekodbcommand "github.com/Reina-Kousaka1/NekoDB/command"
	nekodbeconomy "github.com/Reina-Kousaka1/NekoDB/economy"
	nekodbv1 "github.com/Reina-Kousaka1/NekoDB/protocol/v1"
	nekodbserver "github.com/Reina-Kousaka1/NekoDB/server"
	"github.com/Reina-Kousaka1/NekoDB/storage"
	"github.com/bwmarrin/discordgo"
)

// TestSlashEconomyMarketplaceAndStocksPersistThroughNekoDB verifies Tori's DiscordGo
// handlers, TLS client, and NekoDB command engine together, then restores a
// standalone backup without the source store and repeats the durable reads and
// idempotency checks. Discord REST is recorded locally; no Gateway, account, or
// production service is used. It also reuses a daily idempotency key across
// guilds to verify the two economies remain isolated before and after restore.
func TestSlashEconomyMarketplaceAndStocksPersistThroughNekoDB(t *testing.T) {
	root := t.TempDir()
	caCert, caKey, caPEM := issueIntegrationCA(t)
	caPath := filepath.Join(root, "client-ca.pem")
	if err := os.WriteFile(caPath, caPEM, 0o600); err != nil {
		t.Fatal(err)
	}
	serverCert, serverKey := issueIntegrationLeaf(t, root, "server", caCert, caKey, "nekodb.test", nil,
		x509.ExtKeyUsageServerAuth)
	clientURI, err := url.Parse("spiffe://nekodb.local/apps/nekotori")
	if err != nil {
		t.Fatal(err)
	}
	clientCert, clientKey := issueIntegrationLeaf(t, root, "client", caCert, caKey, "", []*url.URL{clientURI},
		x509.ExtKeyUsageClientAuth)

	const keyID = "nekotori-e2e"
	storePath := filepath.Join(root, "store.wal")
	backupPath := filepath.Join(root, "standalone.nekobak")
	restoredStorePath := filepath.Join(root, "restored", "store.wal")
	keyring := mustE2EKeyring(t, keyID)
	store, err := storage.OpenWithKeyring(storePath, keyring)
	if err != nil {
		t.Fatal(err)
	}
	commandEngine, err := nekodbcommand.New(store)
	if err != nil {
		_ = store.Close()
		t.Fatal(err)
	}
	if _, err := commandEngine.PutDefinition("nekotori", "nekotori", nekodbcommand.Definition{
		Name: "daily", Version: 1, Kind: nekodbcommand.KindDaily, Enabled: true,
		DailyReward: 75, CooldownMS: int64(24 * time.Hour / time.Millisecond),
	}); err != nil {
		_ = store.Close()
		t.Fatal(err)
	}
	if _, err := commandEngine.PutDefinition("nekotori", "nekotori", nekodbcommand.Definition{
		Name: "work", Version: 1, Kind: nekodbcommand.KindWork, Enabled: true, RewardAmount: 25,
		CooldownMS: int64(time.Hour / time.Millisecond),
	}); err != nil {
		_ = store.Close()
		t.Fatal(err)
	}
	if _, err := commandEngine.PutDefinition("nekotori", "nekotori", nekodbcommand.Definition{
		Name: "upgrade", Version: 1, Kind: nekodbcommand.KindUpgrade, Enabled: true, UpgradeBaseCost: 25,
		UpgradeCostStep: 25, UpgradeMaxLevel: 3, UpgradeBonusBPS: 1_000,
	}); err != nil {
		_ = store.Close()
		t.Fatal(err)
	}
	if _, err := commandEngine.PutDefinition("nekotori", "nekotori", nekodbcommand.Definition{
		Name: "firma", Version: 1, Kind: nekodbcommand.KindCompany, Enabled: true,
		CompanyFoundingCost: 30, CompanyDailyRevenue: 15, CompanyUpgradeBaseCost: 10,
		CompanyUpgradeCostStep: 5, CompanyRevenuePerLevel: 2, CompanyMaxLevel: 3,
	}); err != nil {
		_ = store.Close()
		t.Fatal(err)
	}
	if _, err := commandEngine.PutDefinition("nekotori", "nekotori", nekodbcommand.Definition{
		Name: "immobilie", Version: 1, Kind: nekodbcommand.KindProperty, Enabled: true,
		PropertyPurchaseCost: 10, PropertyDailyIncome: 5,
	}); err != nil {
		_ = store.Close()
		t.Fatal(err)
	}
	if _, err := commandEngine.PutDefinition("nekotori", "nekotori", nekodbcommand.Definition{
		Name: "rig", Version: 1, Kind: nekodbcommand.KindMiningRig, Enabled: true,
		MiningRigPurchaseCost: 10, MiningRigPowerCost: 5, MiningRigAssetID: "moonstone", MiningRigUnits: 2,
	}); err != nil {
		_ = store.Close()
		t.Fatal(err)
	}
	const dailyResponseTemplate = "Look at you. {reward} Neko Coins added; {balance} Neko Coins total, with a {streak} streak. Don't get smug. 🖤"
	const dailyGermanTemplate = "Na bitte: {reward} Neko Coins dazu, {balance} Neko Coins insgesamt und deine Serie liegt bei {streak}. Werd nicht übermütig. 🖤"
	if _, err := commandEngine.PutDefinition("nekotori", "nekotori", nekodbcommand.Definition{
		Name: "persona-mention", Version: 1, Kind: nekodbcommand.KindPersonaResponse, Enabled: true,
		ResponseVariants: []nekodbcommand.PersonaResponseVariant{
			{ID: "daily-default", Context: "daily", Text: dailyResponseTemplate, Weight: 1},
			{ID: "daily-german", Context: "daily", Locale: "de", Text: dailyGermanTemplate, Weight: 1},
		},
	}); err != nil {
		_ = store.Close()
		t.Fatal(err)
	}
	if _, err := commandEngine.PutDefinition("nekotori", "nekotori", nekodbcommand.Definition{
		Name: "balance", Version: 1, Kind: nekodbcommand.KindBalance, Enabled: true,
	}); err != nil {
		_ = store.Close()
		t.Fatal(err)
	}
	if _, err := commandEngine.PutDefinition("nekotori", "nekotori", nekodbcommand.Definition{
		Name: "profile", Version: 1, Kind: nekodbcommand.KindProfile, Enabled: true,
	}); err != nil {
		_ = store.Close()
		t.Fatal(err)
	}
	if _, err := commandEngine.PutDefinition("nekotori", "nekotori", nekodbcommand.Definition{
		Name: "experience", Version: 1, Kind: nekodbcommand.KindExperience, Enabled: true,
		RewardAmount: 100, CooldownMS: int64(time.Minute / time.Millisecond),
	}); err != nil {
		_ = store.Close()
		t.Fatal(err)
	}
	if _, err := commandEngine.PutDefinition("nekotori", "nekotori", nekodbcommand.Definition{
		Name: "prestige", Version: 1, Kind: nekodbcommand.KindPrestige, Enabled: true, PrestigeRequiredLevel: 2,
	}); err != nil {
		_ = store.Close()
		t.Fatal(err)
	}
	if _, err := commandEngine.PutDefinition("nekotori", "nekotori", nekodbcommand.Definition{
		Name: "buy", Version: 1, Kind: nekodbcommand.KindPurchase, Enabled: true,
		Rotation: &nekodbcommand.CatalogRotation{IntervalMS: int64(7 * 24 * time.Hour / time.Millisecond), Count: 1},
		Products: []nekodbcommand.Product{
			{ID: "moon-bow", Name: "Moon Bow", Price: 25, RotationWeight: 2},
			{ID: "starlight-cape", Name: "Starlight Cape", Price: 25, RotationWeight: 1},
		},
	}); err != nil {
		_ = store.Close()
		t.Fatal(err)
	}
	if _, err := commandEngine.PutDefinition("nekotori", "nekotori", nekodbcommand.Definition{
		Name: "inventory", Version: 1, Kind: nekodbcommand.KindInventory, Enabled: true,
	}); err != nil {
		_ = store.Close()
		t.Fatal(err)
	}
	if _, err := commandEngine.PutDefinition("nekotori", "nekotori", nekodbcommand.Definition{
		Name: "market", Version: 1, Kind: nekodbcommand.KindMarketplace, Enabled: true,
		Products: []nekodbcommand.Product{
			{ID: "moon-bow", Name: "Moon Bow"},
			{ID: "starlight-cape", Name: "Starlight Cape"},
		},
	}); err != nil {
		_ = store.Close()
		t.Fatal(err)
	}
	if _, err := commandEngine.PutDefinition("nekotori", "nekotori", nekodbcommand.Definition{
		Name: "stocks", Version: 1, Kind: nekodbcommand.KindStockMarket, Enabled: true,
		StockAssets: []nekodbeconomy.StockDefinition{{ID: "moonlight", Name: "Moonlight Co.", InitialPrice: 10,
			MinimumPrice: 5, MaximumPrice: 100, MaxDailyMoveBPS: 0, DividendBPS: 1_000}},
	}); err != nil {
		_ = store.Close()
		t.Fatal(err)
	}
	if _, err := commandEngine.PutDefinition("nekotori", "nekotori", nekodbcommand.Definition{
		Name: "loan", Version: 1, Kind: nekodbcommand.KindLoan, Enabled: true, LoanLimit: 500, LoanInterestBPS: 500,
	}); err != nil {
		_ = store.Close()
		t.Fatal(err)
	}
	if _, err := commandEngine.PutDefinition("nekotori", "nekotori", nekodbcommand.Definition{
		Name: "slots", Version: 1, Kind: nekodbcommand.KindSlots, Enabled: true, CooldownMS: 60_000, MaxBet: 20,
		SlotSymbols: []nekodbeconomy.SlotSymbol{{ID: "moon", Name: "Moon", Weight: 1, PayoutMultiplier: 20_000},
			{ID: "star", Name: "Star", Weight: 2, PayoutMultiplier: 10_000}, {ID: "bell", Name: "Bell", Weight: 3}},
	}); err != nil {
		_ = store.Close()
		t.Fatal(err)
	}
	if _, err := commandEngine.PutDefinition("nekotori", "nekotori", nekodbcommand.Definition{
		Name: "coinflip", Version: 1, Kind: nekodbcommand.KindCoinflip, Enabled: true, CooldownMS: 1_000, MaxBet: 100,
	}); err != nil {
		_ = store.Close()
		t.Fatal(err)
	}
	if _, err := commandEngine.PutDefinition("nekotori", "nekotori", nekodbcommand.Definition{
		Name: "rockpaperscissors", Version: 1, Kind: nekodbcommand.KindRockPaperScissors, Enabled: true, CooldownMS: 1_000, MaxBet: 100,
	}); err != nil {
		_ = store.Close()
		t.Fatal(err)
	}
	if _, err := commandEngine.PutDefinition("nekotori", "nekotori", nekodbcommand.Definition{
		Name: "opencrates", Version: 1, Kind: nekodbcommand.KindOpenCrates, Enabled: true, CooldownMS: 60_000,
		CrateID: "mystery-crate", CrateName: "Mystery Crate", CrateOutcomes: []nekodbeconomy.CrateOutcome{
			{ID: "moon-gem", Name: "Moon Gem", Count: 2, Weight: 1}, {ID: "star-charm", Name: "Star Charm", Count: 1, Weight: 1}},
	}); err != nil {
		_ = store.Close()
		t.Fatal(err)
	}
	if _, err := commandEngine.PutDefinition("nekotori", "nekotori", nekodbcommand.Definition{
		Name: "crime", Version: 1, Kind: nekodbcommand.KindCrime, Enabled: true, CooldownMS: 60_000,
		RewardOutcomes: []nekodbcommand.RewardOutcome{{ID: "clean-getaway", Name: "Clean Getaway", Amount: 35, Weight: 1}},
	}); err != nil {
		_ = store.Close()
		t.Fatal(err)
	}
	if _, err := commandEngine.PutDefinition("nekotori", "nekotori", nekodbcommand.Definition{
		Name: "reminder", Version: 1, Kind: nekodbcommand.KindReminder, Enabled: true,
	}); err != nil {
		_ = store.Close()
		t.Fatal(err)
	}
	if _, err := commandEngine.PutDefinition("nekotori", "nekotori", nekodbcommand.Definition{
		Name: "suggestion-outbox", Version: 1, Kind: nekodbcommand.KindSuggestionOutbox, Enabled: true,
		DeliveryRetentionMS: int64(7 * 24 * time.Hour / time.Millisecond),
	}); err != nil {
		_ = store.Close()
		t.Fatal(err)
	}
	checkpointPath := filepath.Join(root, "store-v3.wal")
	checkpointKey, err := keyring.KeyForID(keyID)
	if err != nil {
		_ = store.Close()
		t.Fatal(err)
	}
	_, checkpointErr := store.CreateCheckpoint(checkpointPath, checkpointKey)
	for index := range checkpointKey {
		checkpointKey[index] = 0
	}
	if checkpointErr != nil {
		_ = store.Close()
		t.Fatalf("upgrade synthetic NekoDB store to checkpoint-v3: %v", checkpointErr)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	store, err = storage.OpenWithKeyring(checkpointPath, keyring)
	if err != nil {
		t.Fatal("reopen checkpoint-v3 synthetic store:", err)
	}
	storePath = checkpointPath
	commandEngine, err = nekodbcommand.New(store)
	if err != nil {
		_ = store.Close()
		t.Fatal("reopen synthetic command engine:", err)
	}
	service, err := nekodbserver.New(nekodbserver.Config{
		Address: "127.0.0.1:0", ServerCertFile: serverCert, ServerKeyFile: serverKey,
		ClientCAFile: caPath, MaxConnections: 4, RequestsPerMinute: 1_000,
		ReadTimeout: 2 * time.Second, WriteTimeout: 2 * time.Second,
		Principals: map[string]nekodbserver.Principal{
			"nekotori": {Role: nekodbserver.RoleApplication, Namespaces: []string{"nekotori"},
				Operations: []string{"capabilities", "command-execute", "counter-read", "counter-write", "economy-history"}},
			"nekotori-command-only": {Role: nekodbserver.RoleApplication, Namespaces: []string{"nekotori"},
				Operations: []string{"command-execute"}},
		},
	}, store)
	if err != nil {
		_ = store.Close()
		t.Fatal(err)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		_ = store.Close()
		t.Fatal(err)
	}
	serveDone := make(chan error, 1)
	go func() { serveDone <- service.Serve(listener) }()
	serverRunning, storeOpen := true, true
	t.Cleanup(func() {
		if serverRunning {
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			_ = service.Shutdown(ctx)
			cancel()
			select {
			case <-serveDone:
			case <-time.After(3 * time.Second):
				t.Error("synthetic NekoDB server did not stop")
			}
		}
		if storeOpen {
			if err := store.Close(); err != nil {
				t.Errorf("close synthetic NekoDB store: %v", err)
			}
		}
	})

	endpoint := "tls://" + listener.Addr().String()
	parsed, err := url.Parse(endpoint)
	if err != nil {
		t.Fatal(err)
	}
	db, err := database.New(config.Config{DatabaseURL: endpoint, DatabaseAddress: parsed.Host,
		DatabaseName: "nekodb.test", DatabaseNamespace: "nekotori", DatabaseCA: caPath,
		ClientCert: clientCert, ClientKey: clientKey, DatabaseTimeout: 2 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	suggestionInvocation := commands.Invocation{GuildID: "123456789012345678", UserID: "323456789012345678", RequestID: "423456789012345678"}
	suggestionBot, suggestionTransport := newSuggestionTestBot(t, db, nil)
	const durableSuggestionText = "Persist this idea across a complete NekoDB restore."
	if err := suggestionBot.PublishSuggestion(context.Background(), suggestionInvocation, durableSuggestionText); err != nil {
		t.Fatalf("publish suggestion through authenticated NekoDB: %v", err)
	}
	if suggestionTransport.calls.Load() != 1 {
		t.Fatalf("initial durable suggestion send count=%d, want 1", suggestionTransport.calls.Load())
	}
	capabilities, err := db.ServerCapabilities(context.Background())
	if err != nil || capabilities.ProtocolVersion != 1 || len(capabilities.Operations) != 5 ||
		capabilities.Operations[0] != "capabilities" || capabilities.Operations[1] != "command-execute" ||
		capabilities.Operations[2] != "counter-read" || capabilities.Operations[3] != "counter-write" ||
		capabilities.Operations[4] != "economy-history" {
		t.Fatalf("authenticated NekoDB capabilities=%+v err=%v", capabilities, err)
	}
	missing, err := db.VerifyRequiredOperations(context.Background())
	if err != nil || len(missing) != len(database.RequiredOperations())-5 {
		t.Fatalf("authenticated NekoDB adapter preflight missing=%v err=%v", missing, err)
	}
	unauthorizedURI, err := url.Parse("spiffe://nekodb.local/apps/unregistered")
	if err != nil {
		t.Fatal(err)
	}
	unauthorizedCert, unauthorizedKey := issueIntegrationLeaf(t, root, "unregistered-client", caCert, caKey, "",
		[]*url.URL{unauthorizedURI}, x509.ExtKeyUsageClientAuth)
	commandOnlyURI, err := url.Parse("spiffe://nekodb.local/apps/nekotori-command-only")
	if err != nil {
		t.Fatal(err)
	}
	commandOnlyCert, commandOnlyKey := issueIntegrationLeaf(t, root, "command-only-client", caCert, caKey, "",
		[]*url.URL{commandOnlyURI}, x509.ExtKeyUsageClientAuth)
	for _, tc := range []struct {
		name, namespace, certFile, keyFile string
		history                            bool
	}{
		{name: "unregistered mTLS identity", namespace: "nekotori", certFile: unauthorizedCert, keyFile: unauthorizedKey},
		{name: "ungranted namespace", namespace: "another-app", certFile: clientCert, keyFile: clientKey},
		{name: "ungranted operation", namespace: "nekotori", certFile: commandOnlyCert, keyFile: commandOnlyKey, history: true},
	} {
		deniedDB, err := database.New(config.Config{DatabaseURL: endpoint, DatabaseAddress: parsed.Host,
			DatabaseName: "nekodb.test", DatabaseNamespace: tc.namespace, DatabaseCA: caPath,
			ClientCert: tc.certFile, ClientKey: tc.keyFile, DatabaseTimeout: 2 * time.Second})
		if err != nil {
			t.Fatalf("create %s client: %v", tc.name, err)
		}
		var requestErr error
		if tc.history {
			_, requestErr = deniedDB.HistoryPage(context.Background(), "223456789012345678", "323456789012345678", "", 5)
		} else {
			_, requestErr = deniedDB.Balance(context.Background(), "223456789012345678", "323456789012345678")
		}
		if requestErr == nil {
			t.Errorf("NekoDB accepted %s", tc.name)
		}
		if err := deniedDB.Close(); err != nil {
			t.Errorf("close %s client: %v", tc.name, err)
		}
	}
	registry, err := commands.DefaultRegistry(db)
	if err != nil {
		t.Fatal(err)
	}
	// Assert the requested slash-command roots against the production registry
	// with its real NekoDB adapter. Music and moderation are registered by their
	// own startup integrations and have separate registration tests.
	registered := make(map[string]struct{})
	for _, name := range registry.Names() {
		registered[name] = struct{}{}
	}
	for _, name := range []string{
		"bank", "daily", "weekly", "work", "pay", "crime", "rob", "slots", "invest", "upgrade",
		"bounty", "achievements", "prestige", "börse", "dividende", "firma", "kredit", "rig", "strom",
		"immobilie", "blackjack", "rockpaperscissors", "coinflip", "8ball", "trivia", "questionoftheday",
		"outbreak", "opencrates", "wateratree", "wikipedia", "fandoms", "birthday", "remindme", "giveaway",
		"suggestion", "counting", "afk", "color", "github", "profile", "ping",
	} {
		if _, ok := registered[name]; !ok {
			t.Errorf("requested slash command /%s is not registered", name)
		}
	}
	if _, ok := registered["givemoney"]; ok {
		t.Error("givemoney must remain a prefix alias, not a slash command")
	}
	const countGuildID, otherCountGuildID = "823456789012345678", "923456789012345678"
	if got := registry.ProcessCountingMessage(context.Background(), countGuildID, "1334567890123456789", "1"); got != "1 — nicely counted!" {
		t.Fatalf("counting first message over authenticated NekoDB: %q", got)
	}
	if got := registry.ProcessCountingMessage(context.Background(), countGuildID, "1434567890123456789", "2"); got != "2 — nicely counted!" {
		t.Fatalf("counting second message over authenticated NekoDB: %q", got)
	}
	if got := registry.ProcessCountingMessage(context.Background(), countGuildID, "1334567890123456789", "1"); !strings.Contains(got, "already processed") {
		t.Fatalf("replayed counting message was not rejected: %q", got)
	}
	if value, exists, err := db.CountingGet(context.Background(), countGuildID); err != nil || !exists || value != 2 {
		t.Fatalf("authenticated counting value after replay=%d exists=%v err=%v", value, exists, err)
	}
	if got := registry.ProcessCountingMessage(context.Background(), otherCountGuildID, "1534567890123456789", "1"); got != "1 — nicely counted!" {
		t.Fatalf("counting in isolated guild over authenticated NekoDB: %q", got)
	}
	if value, exists, err := db.CountingGet(context.Background(), countGuildID); err != nil || !exists || value != 2 {
		t.Fatalf("counting crossed guild boundary before restore: %d exists=%v err=%v", value, exists, err)
	}
	otherRegistry, err := commands.DefaultRegistry(db)
	if err != nil {
		t.Fatal(err)
	}
	const concurrentCountGuildID = "1034567890123456789"
	const concurrentMessages = 8
	var countWait sync.WaitGroup
	countResponses := make(chan string, concurrentMessages)
	for index := 0; index < concurrentMessages; index++ {
		countWait.Add(1)
		go func(index int) {
			defer countWait.Done()
			registry := registry
			if index%2 != 0 {
				registry = otherRegistry
			}
			messageID := fmt.Sprintf("%d", 1634567890123456800+index)
			countResponses <- registry.ProcessCountingMessage(context.Background(), concurrentCountGuildID, messageID, "1")
		}(index)
	}
	countWait.Wait()
	close(countResponses)
	for response := range countResponses {
		if strings.Contains(response, "couldn't") || strings.Contains(response, "busy") {
			t.Fatalf("concurrent CAS count did not resolve safely: %q", response)
		}
	}
	if value, exists, err := db.CountingGet(context.Background(), concurrentCountGuildID); err != nil || !exists || value > 1 {
		t.Fatalf("concurrent separate-registry counting state=%d exists=%v err=%v; want 0 or 1", value, exists, err)
	}
	bot, err := New(config.Config{DiscordToken: "synthetic-test-token", ApplicationID: "123456789012345678",
		DatabaseTimeout: 2 * time.Second}, registry)
	if err != nil {
		t.Fatal(err)
	}
	defer bot.session.Close()
	bot.session.State.User = &discordgo.User{ID: "123456789012345678"}

	recorder := &interactionRESTRecorder{}
	bot.session.Client = &http.Client{Transport: recorder}
	const guildID, userID, dailyInteractionID, shopInteractionID, buyInteractionID = "223456789012345678", "323456789012345678",
		"423456789012345678", "533456789012345678", "623456789012345678"
	if err := bot.session.State.GuildAdd(&discordgo.Guild{ID: guildID, PreferredLocale: "de-CH"}); err != nil {
		t.Fatalf("add synthetic guild locale: %v", err)
	}
	invokeInGuildAs := func(interactionID, invokingGuild, invokingUser, commandName string, options []*discordgo.ApplicationCommandInteractionDataOption) {
		event := &discordgo.InteractionCreate{Interaction: &discordgo.Interaction{
			ID: interactionID, AppID: "123456789012345678", Token: "synthetic-interaction-token",
			Type: discordgo.InteractionApplicationCommand, GuildID: invokingGuild,
			Member: &discordgo.Member{User: &discordgo.User{ID: invokingUser}},
			Data:   discordgo.ApplicationCommandInteractionData{Name: commandName, Options: options},
		}}
		bot.onInteraction(bot.session, event)
	}
	invokeAs := func(interactionID, invokingUser, commandName string, options []*discordgo.ApplicationCommandInteractionDataOption) {
		invokeInGuildAs(interactionID, guildID, invokingUser, commandName, options)
	}
	invoke := func(interactionID, commandName string, options []*discordgo.ApplicationCommandInteractionDataOption) {
		invokeAs(interactionID, userID, commandName, options)
	}
	if xp, level, duplicate, xpErr := db.Experience(context.Background(), guildID, userID, "prestige-xp-event"); xpErr != nil || xp != 100 || level != 2 || duplicate {
		t.Fatalf("seed prestige XP through authenticated NekoDB: xp=%d level=%d duplicate=%v err=%v", xp, level, duplicate, xpErr)
	}

	invoke(dailyInteractionID, "daily", nil)
	invoke(dailyInteractionID, "daily", nil) // Simulate a repeated delivery with the same durable interaction ID.
	invoke(shopInteractionID, "shop", nil)
	shopRequests := recorder.snapshot()
	if len(shopRequests) != 6 || shopRequests[4].method != http.MethodPost || shopRequests[5].method != http.MethodPatch {
		t.Fatalf("rotated shop interaction requests=%d; want three private defer/edit pairs", len(shopRequests))
	}
	var shopReply map[string]any
	if json.Unmarshal(shopRequests[5].body, &shopReply) != nil {
		t.Fatalf("decode rotated shop response: %s", shopRequests[5].body)
	}
	const prestigeInteractionID = "1634567890123456799"
	prestigeRequestStart := len(recorder.snapshot())
	invoke(prestigeInteractionID, "prestige", nil)
	invoke(prestigeInteractionID, "prestige", nil)
	prestigeReplies := recorder.snapshot()[prestigeRequestStart:]
	if len(prestigeReplies) != 4 {
		t.Fatalf("prestige interaction/replay requests=%d, want four deferred response requests", len(prestigeReplies))
	}
	var prestigeFirst, prestigeReplay map[string]any
	if json.Unmarshal(prestigeReplies[1].body, &prestigeFirst) != nil ||
		!strings.Contains(prestigeFirst["content"].(string), "Prestige 1") ||
		json.Unmarshal(prestigeReplies[3].body, &prestigeReplay) != nil ||
		!strings.Contains(prestigeReplay["content"].(string), "already recorded") {
		t.Fatalf("prestige responses=%s %s", prestigeReplies[1].body, prestigeReplies[3].body)
	}
	shopContent := fmt.Sprint(shopReply["content"])
	catalogMatch := regexp.MustCompile("(?m)^\\*\\*(Moon Bow|Starlight Cape)\\*\\* \\(`([a-z-]+)`\\) — 25 Neko Coins$").FindStringSubmatch(shopContent)
	if len(catalogMatch) != 3 || strings.Count(shopContent, "\n") != 1 {
		t.Fatalf("shop did not expose exactly one NekoDB-selected rotation candidate: %q", shopContent)
	}
	selectedName, selectedID := catalogMatch[1], catalogMatch[2]
	if selectedID != "moon-bow" && selectedID != "starlight-cape" {
		t.Fatalf("shop returned an unconfigured rotation candidate: name=%q id=%q", selectedName, selectedID)
	}
	buyOptions := []*discordgo.ApplicationCommandInteractionDataOption{{Name: "item", Type: discordgo.ApplicationCommandOptionString, Value: selectedID}}
	invoke(buyInteractionID, "buy", buyOptions)
	invoke(buyInteractionID, "buy", buyOptions) // The same interaction must not purchase twice.
	bot.onMessage(bot.session, &discordgo.MessageCreate{Message: &discordgo.Message{ID: "prefix-balance",
		GuildID: guildID, ChannelID: "channel-1", Content: "nya!balance", Author: &discordgo.User{ID: userID}}})
	bot.onMessage(bot.session, &discordgo.MessageCreate{Message: &discordgo.Message{ID: "mention-balance",
		GuildID: guildID, ChannelID: "channel-1", Content: "<@!123456789012345678> balance",
		Author: &discordgo.User{ID: userID}}})

	requests := recorder.snapshot()
	if len(requests) != 16 {
		t.Fatalf("Discord REST requests=%d, want seven slash defer/edit pairs and two message replies", len(requests))
	}
	if requests[0].method != http.MethodPost || !strings.Contains(requests[0].path, "/interactions/"+dailyInteractionID+"/") {
		t.Fatalf("initial interaction response method=%s path=%q", requests[0].method, requests[0].path)
	}
	var deferred discordgo.InteractionResponse
	if err := json.Unmarshal(requests[0].body, &deferred); err != nil || deferred.Type != discordgo.InteractionResponseDeferredChannelMessageWithSource ||
		deferred.Data == nil || deferred.Data.Flags&discordgo.MessageFlagsEphemeral != 0 {
		t.Fatalf("daily interaction was not publicly deferred: response=%+v err=%v", deferred, err)
	}
	var firstEdit map[string]any
	wantDailyResponse, renderErr := persona.RenderDailyRewardTemplate(dailyGermanTemplate, 75, 75, 1, "de-CH")
	if requests[1].method != http.MethodPatch || json.Unmarshal(requests[1].body, &firstEdit) != nil ||
		renderErr != nil || firstEdit["content"] != wantDailyResponse {
		t.Fatalf("first slash result=%s %s body=%s", requests[1].method, requests[1].path, requests[1].body)
	}
	var replayEdit map[string]any
	if requests[2].method != http.MethodPost || requests[3].method != http.MethodPatch ||
		json.Unmarshal(requests[3].body, &replayEdit) != nil ||
		replayEdit["content"] != "That claim is already on record: 75 Neko Coins were awarded. Your current balance is 75 Neko Coins, with a 1-day streak. Were you hoping I wouldn't notice? 🖤" {
		t.Fatalf("replayed slash result=%s %s body=%s", requests[3].method, requests[3].path, requests[3].body)
	}
	var purchaseReply, replayPurchaseReply map[string]any
	if requests[10].method != http.MethodPost || !strings.Contains(requests[10].path, "/interactions/"+buyInteractionID+"/") ||
		requests[11].method != http.MethodPatch || json.Unmarshal(requests[11].body, &purchaseReply) != nil ||
		!strings.Contains(fmt.Sprint(purchaseReply["content"]), fmt.Sprintf("Purchased %s for 25 Neko Coins", selectedName)) ||
		!strings.Contains(fmt.Sprint(purchaseReply["content"]), "balance is 50") ||
		requests[12].method != http.MethodPost || requests[13].method != http.MethodPatch ||
		json.Unmarshal(requests[13].body, &replayPurchaseReply) != nil ||
		!strings.Contains(fmt.Sprint(replayPurchaseReply["content"]), "purchase was already recorded") {
		t.Fatalf("purchase/replay slash responses=%s %s", requests[11].body, requests[13].body)
	}
	for i, route := range []string{"nya!balance", "<@!123456789012345678> balance"} {
		request := requests[14+i]
		var reply map[string]any
		if request.method != http.MethodPost || !strings.HasSuffix(request.path, "/channels/channel-1/messages") ||
			json.Unmarshal(request.body, &reply) != nil || reply["content"] != "Your balance in this server is 50 Neko Coins." {
			t.Fatalf("message command %q response=%s %s body=%s", route, request.method, request.path, request.body)
		}
	}
	const upgradeGuildID, upgradeUserID = "823456789012345678", "923456789012345678"
	upgradeStart := len(recorder.snapshot())
	invokeInGuildAs("upgrade-fund-daily", upgradeGuildID, upgradeUserID, "daily", nil)
	statusUpgradeOptions := []*discordgo.ApplicationCommandInteractionDataOption{{Name: "status", Type: discordgo.ApplicationCommandOptionSubCommand}}
	buyUpgradeOptions := []*discordgo.ApplicationCommandInteractionDataOption{{Name: "buy", Type: discordgo.ApplicationCommandOptionSubCommand}}
	invokeInGuildAs("upgrade-status-1", upgradeGuildID, upgradeUserID, "upgrade", statusUpgradeOptions)
	invokeInGuildAs("upgrade-buy-1", upgradeGuildID, upgradeUserID, "upgrade", buyUpgradeOptions)
	invokeInGuildAs("upgrade-buy-1", upgradeGuildID, upgradeUserID, "upgrade", buyUpgradeOptions)
	invokeInGuildAs("upgrade-work-1", upgradeGuildID, upgradeUserID, "work", nil)
	upgradeReplies := recorder.snapshot()[upgradeStart:]
	if len(upgradeReplies) != 10 {
		t.Fatalf("upgrade end-to-end command emitted %d Discord requests; want five defer/edit pairs", len(upgradeReplies))
	}
	var upgradeStatusReply, upgradeBuyReply, upgradeReplayReply, upgradedWorkReply map[string]any
	if json.Unmarshal(upgradeReplies[3].body, &upgradeStatusReply) != nil || !strings.Contains(fmt.Sprint(upgradeStatusReply["content"]), "level 0/3") ||
		json.Unmarshal(upgradeReplies[5].body, &upgradeBuyReply) != nil || !strings.Contains(fmt.Sprint(upgradeBuyReply["content"]), "raised to level 1/3") ||
		json.Unmarshal(upgradeReplies[7].body, &upgradeReplayReply) != nil || !strings.Contains(fmt.Sprint(upgradeReplayReply["content"]), "already recorded") ||
		json.Unmarshal(upgradeReplies[9].body, &upgradedWorkReply) != nil || !strings.Contains(fmt.Sprint(upgradedWorkReply["content"]), "received 27 Neko Coins") {
		t.Fatalf("upgrade end-to-end replies status=%s buy=%s replay=%s work=%s", upgradeReplies[3].body,
			upgradeReplies[5].body, upgradeReplies[7].body, upgradeReplies[9].body)
	}
	bot.onMessage(bot.session, &discordgo.MessageCreate{Message: &discordgo.Message{ID: "upgrade-prefix-status",
		GuildID: upgradeGuildID, ChannelID: "channel-1", Content: "nya!upgrade status", Author: &discordgo.User{ID: upgradeUserID}}})
	if got := recorder.snapshot()[len(recorder.snapshot())-1]; got.method != http.MethodPost || !strings.HasSuffix(got.path, "/channels/channel-1/messages") {
		t.Fatalf("prefix upgrade status was not handled through the shared command registry: %s %s", got.method, got.path)
	}
	const companyGuildID, companyUserID = "1134567890123456789", "1234567890123456789"
	companyStart := len(recorder.snapshot())
	invokeInGuildAs("company-fund", companyGuildID, companyUserID, "daily", nil)
	foundOptions := []*discordgo.ApplicationCommandInteractionDataOption{{Name: "gruenden", Type: discordgo.ApplicationCommandOptionSubCommand,
		Options: []*discordgo.ApplicationCommandInteractionDataOption{{Name: "name", Type: discordgo.ApplicationCommandOptionString, Value: "Moonlight Tea"}}}}
	statusCompanyOptions := []*discordgo.ApplicationCommandInteractionDataOption{{Name: "status", Type: discordgo.ApplicationCommandOptionSubCommand}}
	renameCompanyOptions := []*discordgo.ApplicationCommandInteractionDataOption{{Name: "rename", Type: discordgo.ApplicationCommandOptionSubCommand,
		Options: []*discordgo.ApplicationCommandInteractionDataOption{{Name: "name", Type: discordgo.ApplicationCommandOptionString, Value: "Midnight Tea Room"}}}}
	collectCompanyOptions := []*discordgo.ApplicationCommandInteractionDataOption{{Name: "collect", Type: discordgo.ApplicationCommandOptionSubCommand}}
	upgradeCompanyOptions := []*discordgo.ApplicationCommandInteractionDataOption{{Name: "upgrade", Type: discordgo.ApplicationCommandOptionSubCommand}}
	invokeInGuildAs("company-found", companyGuildID, companyUserID, "firma", foundOptions)
	invokeInGuildAs("company-found", companyGuildID, companyUserID, "firma", foundOptions)
	invokeInGuildAs("company-status", companyGuildID, companyUserID, "firma", statusCompanyOptions)
	invokeInGuildAs("company-collect", companyGuildID, companyUserID, "firma", collectCompanyOptions)
	invokeInGuildAs("company-collect", companyGuildID, companyUserID, "firma", collectCompanyOptions)
	invokeInGuildAs("company-upgrade", companyGuildID, companyUserID, "firma", upgradeCompanyOptions)
	invokeInGuildAs("company-upgrade", companyGuildID, companyUserID, "firma", upgradeCompanyOptions)
	invokeInGuildAs("company-rename", companyGuildID, companyUserID, "firma", renameCompanyOptions)
	companyReplies := recorder.snapshot()[companyStart:]
	if len(companyReplies) != 18 {
		t.Fatalf("company end-to-end command emitted %d Discord requests; want nine defer/edit pairs", len(companyReplies))
	}
	var companyStatusReply, companyFoundReply, companyReplayReply, companyCollectReply, companyCollectReplay, companyUpgradeReply, companyUpgradeReplay, companyRenameReply map[string]any
	if json.Unmarshal(companyReplies[3].body, &companyFoundReply) != nil || !strings.Contains(fmt.Sprint(companyFoundReply["content"]), "Moonlight Tea") ||
		json.Unmarshal(companyReplies[5].body, &companyReplayReply) != nil || !strings.Contains(fmt.Sprint(companyReplayReply["content"]), "already recorded") ||
		json.Unmarshal(companyReplies[7].body, &companyStatusReply) != nil || !strings.Contains(fmt.Sprint(companyStatusReply["content"]), "Moonlight Tea") ||
		json.Unmarshal(companyReplies[9].body, &companyCollectReply) != nil || !strings.Contains(fmt.Sprint(companyCollectReply["content"]), "15 Neko Coins") ||
		json.Unmarshal(companyReplies[11].body, &companyCollectReplay) != nil || !strings.Contains(fmt.Sprint(companyCollectReplay["content"]), "already recorded") ||
		json.Unmarshal(companyReplies[13].body, &companyUpgradeReply) != nil || !strings.Contains(fmt.Sprint(companyUpgradeReply["content"]), "upgrade complete: level 1") ||
		json.Unmarshal(companyReplies[15].body, &companyUpgradeReplay) != nil || !strings.Contains(fmt.Sprint(companyUpgradeReplay["content"]), "already recorded") ||
		json.Unmarshal(companyReplies[17].body, &companyRenameReply) != nil || !strings.Contains(fmt.Sprint(companyRenameReply["content"]), "Midnight Tea Room") {
		t.Fatalf("company replies found=%s replay=%s collect=%s collectReplay=%s rename=%s", companyReplies[5].body,
			companyReplies[7].body, companyReplies[9].body, companyReplies[11].body, companyReplies[17].body)
	}
	bot.onMessage(bot.session, &discordgo.MessageCreate{Message: &discordgo.Message{ID: "company-prefix-status",
		GuildID: companyGuildID, ChannelID: "channel-1", Content: "nya!firma status", Author: &discordgo.User{ID: companyUserID}}})
	if got := recorder.snapshot()[len(recorder.snapshot())-1]; got.method != http.MethodPost || !strings.HasSuffix(got.path, "/channels/channel-1/messages") {
		t.Fatalf("prefix company status was not routed through the shared command registry: %s %s", got.method, got.path)
	}
	propertyStart := len(recorder.snapshot())
	propertyBuy := []*discordgo.ApplicationCommandInteractionDataOption{{Name: "kaufen", Type: discordgo.ApplicationCommandOptionSubCommand}}
	propertyStatus := []*discordgo.ApplicationCommandInteractionDataOption{{Name: "status", Type: discordgo.ApplicationCommandOptionSubCommand}}
	propertyCollect := []*discordgo.ApplicationCommandInteractionDataOption{{Name: "collect", Type: discordgo.ApplicationCommandOptionSubCommand}}
	invokeInGuildAs("property-buy", companyGuildID, companyUserID, "immobilie", propertyBuy)
	invokeInGuildAs("property-buy", companyGuildID, companyUserID, "immobilie", propertyBuy)
	invokeInGuildAs("property-status", companyGuildID, companyUserID, "immobilie", propertyStatus)
	invokeInGuildAs("property-collect", companyGuildID, companyUserID, "immobilie", propertyCollect)
	invokeInGuildAs("property-collect", companyGuildID, companyUserID, "immobilie", propertyCollect)
	propertyReplies := recorder.snapshot()[propertyStart:]
	if len(propertyReplies) != 10 {
		t.Fatalf("property end-to-end command emitted %d Discord requests; want five defer/edit pairs", len(propertyReplies))
	}
	var propertyBuyReply, propertyBuyReplay, propertyStatusReply, propertyIncomeReply, propertyIncomeReplay map[string]any
	if json.Unmarshal(propertyReplies[1].body, &propertyBuyReply) != nil || !strings.Contains(fmt.Sprint(propertyBuyReply["content"]), "acquired") ||
		json.Unmarshal(propertyReplies[3].body, &propertyBuyReplay) != nil || !strings.Contains(fmt.Sprint(propertyBuyReplay["content"]), "already recorded") ||
		json.Unmarshal(propertyReplies[5].body, &propertyStatusReply) != nil || !strings.Contains(fmt.Sprint(propertyStatusReply["content"]), "Virtual property") ||
		json.Unmarshal(propertyReplies[7].body, &propertyIncomeReply) != nil || !strings.Contains(fmt.Sprint(propertyIncomeReply["content"]), "earned 5 Neko Coins") ||
		json.Unmarshal(propertyReplies[9].body, &propertyIncomeReplay) != nil || !strings.Contains(fmt.Sprint(propertyIncomeReplay["content"]), "already recorded") {
		t.Fatalf("property replies buy=%s replay=%s status=%s income=%s incomeReplay=%s", propertyReplies[1].body,
			propertyReplies[3].body, propertyReplies[5].body, propertyReplies[7].body, propertyReplies[9].body)
	}
	if _, err := commandEngine.PutDefinition("nekotori", "nekotori", nekodbcommand.Definition{
		Name: "immobilie", Version: 2, Kind: nekodbcommand.KindProperty, Enabled: true,
		PropertyPurchaseCost: 10, PropertyDailyIncome: 5,
		PropertyAssets: []nekodbeconomy.PropertyAssetDefinition{
			{ID: "cottage", Name: "Moon Cottage", PurchaseCost: 10, DailyIncome: 3},
			{ID: "manor", Name: "Rose Manor", PurchaseCost: 20, DailyIncome: 7},
		},
	}); err != nil {
		t.Fatal(err)
	}
	portfolioStart := len(recorder.snapshot())
	propertyCatalog := []*discordgo.ApplicationCommandInteractionDataOption{{Name: "katalog", Type: discordgo.ApplicationCommandOptionSubCommand}}
	propertyPortfolioBuy := []*discordgo.ApplicationCommandInteractionDataOption{{Name: "kaufen", Type: discordgo.ApplicationCommandOptionSubCommand,
		Options: []*discordgo.ApplicationCommandInteractionDataOption{{Name: "property_id", Type: discordgo.ApplicationCommandOptionString, Value: "cottage"}}}}
	propertyPortfolioCollect := []*discordgo.ApplicationCommandInteractionDataOption{{Name: "collect", Type: discordgo.ApplicationCommandOptionSubCommand,
		Options: []*discordgo.ApplicationCommandInteractionDataOption{{Name: "property_id", Type: discordgo.ApplicationCommandOptionString, Value: "cottage"}}}}
	invokeInGuildAs("property-catalog", companyGuildID, companyUserID, "immobilie", propertyCatalog)
	invokeInGuildAs("property-portfolio-buy", companyGuildID, companyUserID, "immobilie", propertyPortfolioBuy)
	invokeInGuildAs("property-portfolio-buy", companyGuildID, companyUserID, "immobilie", propertyPortfolioBuy)
	invokeInGuildAs("property-portfolio-collect", companyGuildID, companyUserID, "immobilie", propertyPortfolioCollect)
	portfolioReplies := recorder.snapshot()[portfolioStart:]
	if len(portfolioReplies) != 8 {
		t.Fatalf("property portfolio interactions emitted %d Discord requests; want four defer/edit pairs", len(portfolioReplies))
	}
	var propertyCatalogReply, portfolioBuyReply, portfolioReplayReply, portfolioCollectReply map[string]any
	if json.Unmarshal(portfolioReplies[1].body, &propertyCatalogReply) != nil ||
		!strings.Contains(fmt.Sprint(propertyCatalogReply["content"]), "Moon Cottage") ||
		json.Unmarshal(portfolioReplies[3].body, &portfolioBuyReply) != nil || !strings.Contains(fmt.Sprint(portfolioBuyReply["content"]), "10 Neko Coins") ||
		json.Unmarshal(portfolioReplies[5].body, &portfolioReplayReply) != nil || !strings.Contains(fmt.Sprint(portfolioReplayReply["content"]), "already recorded") ||
		json.Unmarshal(portfolioReplies[7].body, &portfolioCollectReply) != nil || !strings.Contains(fmt.Sprint(portfolioCollectReply["content"]), "earned 3 Neko Coins") {
		t.Fatalf("portfolio responses catalog=%s buy=%s replay=%s collect=%s", portfolioReplies[1].body,
			portfolioReplies[3].body, portfolioReplies[5].body, portfolioReplies[7].body)
	}
	rigStart := len(recorder.snapshot())
	trigBuild := []*discordgo.ApplicationCommandInteractionDataOption{{Name: "build", Type: discordgo.ApplicationCommandOptionSubCommand}}
	trigStatus := []*discordgo.ApplicationCommandInteractionDataOption{{Name: "status", Type: discordgo.ApplicationCommandOptionSubCommand}}
	trigPower := []*discordgo.ApplicationCommandInteractionDataOption{{Name: "zahlen", Type: discordgo.ApplicationCommandOptionSubCommand}}
	trigCollect := []*discordgo.ApplicationCommandInteractionDataOption{{Name: "collect", Type: discordgo.ApplicationCommandOptionSubCommand}}
	invokeInGuildAs("rig-build", companyGuildID, companyUserID, "rig", trigBuild)
	invokeInGuildAs("rig-build", companyGuildID, companyUserID, "rig", trigBuild)
	invokeInGuildAs("rig-status", companyGuildID, companyUserID, "rig", trigStatus)
	invokeInGuildAs("rig-power", companyGuildID, companyUserID, "strom", trigPower)
	invokeInGuildAs("rig-collect", companyGuildID, companyUserID, "rig", trigCollect)
	rigReplies := recorder.snapshot()[rigStart:]
	if len(rigReplies) != 10 {
		t.Fatalf("mining rig interactions made %d REST requests; want five defer/edit pairs", len(rigReplies))
	}
	var rigBuildReply, rigReplayReply, rigStatusReply, rigPowerReply, rigCollectReply map[string]any
	if json.Unmarshal(rigReplies[1].body, &rigBuildReply) != nil || !strings.Contains(fmt.Sprint(rigBuildReply["content"]), "Rig built") ||
		json.Unmarshal(rigReplies[3].body, &rigReplayReply) != nil || !strings.Contains(fmt.Sprint(rigReplayReply["content"]), "already recorded") ||
		json.Unmarshal(rigReplies[5].body, &rigStatusReply) != nil || !strings.Contains(fmt.Sprint(rigStatusReply["content"]), "Rig idle") ||
		json.Unmarshal(rigReplies[7].body, &rigPowerReply) != nil || !strings.Contains(fmt.Sprint(rigPowerReply["content"]), "Electricity paid") ||
		json.Unmarshal(rigReplies[9].body, &rigCollectReply) != nil || !strings.Contains(fmt.Sprint(rigCollectReply["content"]), "still running") {
		t.Fatalf("rig replies build=%s replay=%s status=%s power=%s collect=%s", rigReplies[1].body, rigReplies[3].body,
			rigReplies[5].body, rigReplies[7].body, rigReplies[9].body)
	}
	const loanGuildID, loanUserID = "723456789012345678", "823456789012345678"
	loanBefore := len(recorder.snapshot())
	invokeInGuildAs("923456789012345678", loanGuildID, loanUserID, "kredit", []*discordgo.ApplicationCommandInteractionDataOption{{
		Name: "borrow", Type: discordgo.ApplicationCommandOptionSubCommand, Options: []*discordgo.ApplicationCommandInteractionDataOption{{
			Name: "amount", Type: discordgo.ApplicationCommandOptionString, Value: "100"}}}})
	invokeInGuildAs("923456789012345678", loanGuildID, loanUserID, "kredit", []*discordgo.ApplicationCommandInteractionDataOption{{
		Name: "borrow", Type: discordgo.ApplicationCommandOptionSubCommand, Options: []*discordgo.ApplicationCommandInteractionDataOption{{
			Name: "amount", Type: discordgo.ApplicationCommandOptionString, Value: "100"}}}})
	invokeInGuildAs("933456789012345678", loanGuildID, loanUserID, "kredit", []*discordgo.ApplicationCommandInteractionDataOption{{
		Name: "repay", Type: discordgo.ApplicationCommandOptionSubCommand, Options: []*discordgo.ApplicationCommandInteractionDataOption{{
			Name: "amount", Type: discordgo.ApplicationCommandOptionString, Value: "30"}}}})
	loanRequests := recorder.snapshot()[loanBefore:]
	if len(loanRequests) != 6 {
		t.Fatalf("loan interaction/replay/repayment REST requests=%d, want six defer/edit requests", len(loanRequests))
	}
	var loanReply, loanReplay, loanRepayment map[string]any
	if json.Unmarshal(loanRequests[1].body, &loanReply) != nil ||
		loanReply["content"] != "Loan recorded: 100 Neko Coins added to your wallet, with a one-time fee of 5. You now owe 105 and have 100 in your wallet." ||
		json.Unmarshal(loanRequests[3].body, &loanReplay) != nil ||
		loanReplay["content"] != "That loan request was already recorded. You owe 105 Neko Coins and have 100 in your wallet." ||
		json.Unmarshal(loanRequests[5].body, &loanRepayment) != nil ||
		loanRepayment["content"] != "Repayment recorded: 30 Neko Coins. You now owe 75 and have 70 in your wallet." {
		t.Fatalf("loan interaction results=%s %s %s", loanRequests[1].body, loanRequests[3].body, loanRequests[5].body)
	}
	loanState, duplicateLoan, err := db.Loan(context.Background(), loanGuildID, loanUserID, "status", 0,
		"loan-status-check", "loan-status-check")
	if err != nil || duplicateLoan || loanState.WalletBalance != 70 || loanState.DebtBalance != 75 {
		t.Fatalf("loan status after idempotent Discord command result=%+v duplicate=%v err=%v", loanState, duplicateLoan, err)
	}
	requests = recorder.snapshot()
	if got, err := db.Balance(context.Background(), guildID, userID); err != nil || got != 50 {
		t.Fatalf("guild wallet after reward and repeated purchase=%d err=%v; want 50", got, err)
	}
	staleReplayContext := commands.WithInvocation(context.Background(), commands.Invocation{
		GuildID: guildID, UserID: userID, RequestID: dailyInteractionID,
	})
	staleReplay, found, err := registry.Execute(staleReplayContext, "daily", nil)
	wantStaleReplay := "That claim is already on record: 75 Neko Coins were awarded. Your current balance is 50 Neko Coins, with a 1-day streak. Were you hoping I wouldn't notice? 🖤"
	if err != nil || !found || staleReplay != wantStaleReplay {
		t.Fatalf("old daily replay did not report current balance without re-credit: response=%q found=%v err=%v", staleReplay, found, err)
	}
	if got, err := db.Balance(context.Background(), guildID, userID); err != nil || got != 50 {
		t.Fatalf("old daily replay changed wallet balance=%d err=%v; want 50", got, err)
	}
	if inventory, err := db.Inventory(context.Background(), guildID, userID); err != nil || inventory[selectedID] != 1 || len(inventory) != 1 {
		t.Fatalf("guild inventory after repeated purchase=%v err=%v; want one %s", inventory, err, selectedName)
	}

	// Reusing the same interaction ID in another guild deliberately reuses the
	// same database idempotency key. Guild scoping must still create a distinct
	// claim in that independent economy, then deduplicate only its own replay.
	const otherGuildID = "523456789012345678"
	invokeInGuildAs(dailyInteractionID, otherGuildID, userID, "daily", nil)
	invokeInGuildAs(dailyInteractionID, otherGuildID, userID, "daily", nil)
	crossGuildRequests := recorder.snapshot()[len(requests):]
	if len(crossGuildRequests) != 4 {
		t.Fatalf("second-guild daily REST requests=%d, want one defer/edit pair per delivery", len(crossGuildRequests))
	}
	var otherGuildClaim, otherGuildReplay map[string]any
	wantDefaultDailyResponse, defaultRenderErr := persona.RenderDailyRewardTemplate(dailyResponseTemplate, 75, 75, 1, "")
	if json.Unmarshal(crossGuildRequests[1].body, &otherGuildClaim) != nil ||
		defaultRenderErr != nil || otherGuildClaim["content"] != wantDefaultDailyResponse ||
		json.Unmarshal(crossGuildRequests[3].body, &otherGuildReplay) != nil ||
		otherGuildReplay["content"] != "That claim is already on record: 75 Neko Coins were awarded. Your current balance is 75 Neko Coins, with a 1-day streak. Were you hoping I wouldn't notice? 🖤" {
		t.Fatalf("second-guild daily claim/replay responses=%s %s", crossGuildRequests[1].body, crossGuildRequests[3].body)
	}
	requests = recorder.snapshot()
	if got, err := db.Balance(context.Background(), otherGuildID, userID); err != nil || got != 75 {
		t.Fatalf("same-key claim in independent guild balance=%d err=%v; want 75", got, err)
	}

	history, err := db.HistoryPage(context.Background(), guildID, userID, "", 10)
	if err != nil || len(history.Entries) != 2 || history.More || history.Entries[0].Kind != "purchase" ||
		history.Entries[0].WalletDelta != -25 || history.Entries[0].WalletBalance != 50 ||
		history.Entries[0].Reference == "" || history.Entries[1].Kind != "daily" ||
		history.Entries[1].WalletDelta != 75 || history.Entries[1].WalletBalance != 75 {
		t.Fatalf("wallet history after reward and purchase=%+v err=%v", history, err)
	}
	if got, err := db.Balance(context.Background(), "623456789012345678", userID); err != nil || got != 0 {
		t.Fatalf("daily balance escaped its guild scope: %d err=%v", got, err)
	}
	if inventory, err := db.Inventory(context.Background(), "623456789012345678", userID); err != nil || len(inventory) != 0 {
		t.Fatalf("purchase inventory escaped its guild scope: %v err=%v", inventory, err)
	}

	// Exercise list, browse, and buy through DiscordGo's actual slash handler and
	// Tori's authenticated adapter. Replaying a Discord interaction must reuse
	// its durable NekoDB result rather than creating a second listing or sale.
	const buyerID = "723456789012345678"
	invokeAs("823456789012345678", buyerID, "daily", nil)
	listingOptions := []*discordgo.ApplicationCommandInteractionDataOption{{Name: "list", Type: discordgo.ApplicationCommandOptionSubCommand,
		Options: []*discordgo.ApplicationCommandInteractionDataOption{
			{Name: "item", Type: discordgo.ApplicationCommandOptionString, Value: selectedID},
			{Name: "quantity", Type: discordgo.ApplicationCommandOptionString, Value: "1"},
			{Name: "price", Type: discordgo.ApplicationCommandOptionString, Value: "10"},
		}}}
	listingInteractionID := "923456789012345678"
	invoke(listingInteractionID, "market", listingOptions)
	invoke(listingInteractionID, "market", listingOptions)
	browseOptions := []*discordgo.ApplicationCommandInteractionDataOption{{Name: "browse", Type: discordgo.ApplicationCommandOptionSubCommand}}
	browseInteractionID := "1034567890123456789"
	invokeAs(browseInteractionID, buyerID, "market", browseOptions)
	marketRequests := recorder.snapshot()[len(requests):]
	if len(marketRequests) != 8 {
		t.Fatalf("marketplace Discord REST requests=%d, want four slash defer/edit pairs", len(marketRequests))
	}
	var listingReply, replayListingReply, browseReply map[string]any
	if json.Unmarshal(marketRequests[3].body, &listingReply) != nil ||
		!strings.Contains(fmt.Sprint(listingReply["content"]), "held safely in marketplace escrow") ||
		json.Unmarshal(marketRequests[5].body, &replayListingReply) != nil ||
		listingReply["content"] != replayListingReply["content"] ||
		json.Unmarshal(marketRequests[7].body, &browseReply) != nil {
		t.Fatalf("market list/replay/browse replies list=%s replay=%s browse=%s", marketRequests[3].body,
			marketRequests[5].body, marketRequests[7].body)
	}
	listingMatch := regexp.MustCompile("`([a-f0-9]{64})`").FindStringSubmatch(fmt.Sprint(browseReply["content"]))
	if len(listingMatch) != 2 {
		t.Fatalf("browse response omitted a valid listing ID: %v", browseReply["content"])
	}
	buyMarketOptions := []*discordgo.ApplicationCommandInteractionDataOption{{Name: "buy", Type: discordgo.ApplicationCommandOptionSubCommand,
		Options: []*discordgo.ApplicationCommandInteractionDataOption{
			{Name: "listing", Type: discordgo.ApplicationCommandOptionString, Value: listingMatch[1]},
			{Name: "quantity", Type: discordgo.ApplicationCommandOptionString, Value: "1"},
		}}}
	marketBuyInteractionID := "1134567890123456789"
	invokeAs(marketBuyInteractionID, buyerID, "market", buyMarketOptions)
	invokeAs(marketBuyInteractionID, buyerID, "market", buyMarketOptions)
	marketRequests = recorder.snapshot()[len(requests):]
	if len(marketRequests) != 12 {
		t.Fatalf("marketplace Discord REST requests after buy=%d, want six slash defer/edit pairs", len(marketRequests))
	}
	var marketBuyReply, marketReplayBuyReply map[string]any
	if json.Unmarshal(marketRequests[9].body, &marketBuyReply) != nil ||
		!strings.Contains(fmt.Sprint(marketBuyReply["content"]), fmt.Sprintf("Purchased 1 × %s for 10 Neko Coins", selectedName)) ||
		json.Unmarshal(marketRequests[11].body, &marketReplayBuyReply) != nil ||
		marketBuyReply["content"] != marketReplayBuyReply["content"] {
		t.Fatalf("market buy/replay replies buy=%s replay=%s", marketRequests[9].body, marketRequests[11].body)
	}
	if got, err := db.Balance(context.Background(), guildID, userID); err != nil || got != 60 {
		t.Fatalf("seller balance after marketplace sale=%d err=%v; want 60", got, err)
	}
	if got, err := db.Balance(context.Background(), guildID, buyerID); err != nil || got != 65 {
		t.Fatalf("buyer balance after marketplace purchase=%d err=%v; want 65", got, err)
	}
	if inventory, err := db.Inventory(context.Background(), guildID, buyerID); err != nil || inventory[selectedID] != 1 {
		t.Fatalf("buyer inventory after marketplace purchase=%v err=%v", inventory, err)
	}
	if inventory, err := db.Inventory(context.Background(), guildID, userID); err != nil || len(inventory) != 0 {
		t.Fatalf("seller retained escrowed item after marketplace purchase=%v err=%v", inventory, err)
	}
	// Run an actual slash spin, retry the same interaction, and exercise both
	// message entry points against the same server-side cooldown.
	const slotsGuildID, slotsUserID, slotsInteractionID = "1334567890123456789", "1434567890123456789", "1534567890123456789"
	if _, _, _, _, err := db.Daily(context.Background(), slotsGuildID, slotsUserID, "1634567890123456789"); err != nil {
		t.Fatalf("fund synthetic slots wallet: %v", err)
	}
	slotsOptions := []*discordgo.ApplicationCommandInteractionDataOption{{Name: "bet", Type: discordgo.ApplicationCommandOptionString, Value: "10"}}
	requests = recorder.snapshot()
	invokeInGuildAs(slotsInteractionID, slotsGuildID, slotsUserID, "slots", slotsOptions)
	invokeInGuildAs(slotsInteractionID, slotsGuildID, slotsUserID, "slots", slotsOptions)
	slotsRequests := recorder.snapshot()[len(requests):]
	if len(slotsRequests) != 4 {
		t.Fatalf("slots slash retry made %d REST requests; want two defer/edit pairs", len(slotsRequests))
	}
	var spinReply, replaySpinReply map[string]any
	if json.Unmarshal(slotsRequests[1].body, &spinReply) != nil ||
		!strings.Contains(fmt.Sprint(spinReply["content"]), "Neko Coins wager") ||
		json.Unmarshal(slotsRequests[3].body, &replaySpinReply) != nil ||
		!strings.Contains(fmt.Sprint(replaySpinReply["content"]), "already on record") {
		t.Fatalf("slots slash responses=%s %s", slotsRequests[1].body, slotsRequests[3].body)
	}
	expectedSpin, duplicateSpin, err := db.Slots(context.Background(), slotsGuildID, slotsUserID, 10, slotsInteractionID)
	if err != nil || !duplicateSpin || expectedSpin.Bet != 10 {
		t.Fatalf("read durable Tori slots result=%+v duplicate=%v err=%v", expectedSpin, duplicateSpin, err)
	}
	for index, content := range []string{"nya!slots 10", "<@!123456789012345678> slots 10"} {
		messageID := fmt.Sprintf("%d", 1734567890123456790+index)
		bot.onMessage(bot.session, &discordgo.MessageCreate{Message: &discordgo.Message{ID: messageID,
			GuildID: slotsGuildID, ChannelID: "channel-1", Content: content, Author: &discordgo.User{ID: slotsUserID}}})
	}
	messageReplies := recorder.snapshot()[len(requests)+len(slotsRequests):]
	if len(messageReplies) != 2 {
		t.Fatalf("slots prefix and mention made %d responses; want 2", len(messageReplies))
	}
	for _, reply := range messageReplies {
		var payload map[string]any
		if reply.method != http.MethodPost || json.Unmarshal(reply.body, &payload) != nil ||
			!strings.Contains(fmt.Sprint(payload["content"]), "cooldown is still active") {
			t.Fatalf("slots message cooldown response=%s %s", reply.method, reply.body)
		}
	}
	// Wagered coinflips use the same command layer and durable NekoDB operation
	// from slash, prefix, and mention invocations. Every test account is seeded
	// in this isolated store, and the same slash interaction is replayed.
	const flipGuildID, flipUserID, flipInteractionID = "2334567890123456790", "2334567890123456791", "2334567890123456792"
	if _, _, _, _, err := db.Daily(context.Background(), flipGuildID, flipUserID, "2334567890123456793"); err != nil {
		t.Fatalf("fund synthetic coinflip user: %v", err)
	}
	flipOptions := []*discordgo.ApplicationCommandInteractionDataOption{
		{Name: "choice", Type: discordgo.ApplicationCommandOptionString, Value: "heads"},
		{Name: "bet", Type: discordgo.ApplicationCommandOptionString, Value: "10"},
	}
	requests = recorder.snapshot()
	invokeInGuildAs(flipInteractionID, flipGuildID, flipUserID, "coinflip", flipOptions)
	invokeInGuildAs(flipInteractionID, flipGuildID, flipUserID, "coinflip", flipOptions)
	flipReplies := recorder.snapshot()[len(requests):]
	if len(flipReplies) != 4 {
		t.Fatalf("coinflip slash retry made %d REST requests; want two defer/edit pairs", len(flipReplies))
	}
	var firstFlipReply, replayFlipReply map[string]any
	if json.Unmarshal(flipReplies[1].body, &firstFlipReply) != nil ||
		!strings.Contains(fmt.Sprint(firstFlipReply["content"]), "Neko Coins") ||
		json.Unmarshal(flipReplies[3].body, &replayFlipReply) != nil ||
		!strings.Contains(fmt.Sprint(replayFlipReply["content"]), "shown again") {
		t.Fatalf("coinflip slash responses=%s %s", flipReplies[1].body, flipReplies[3].body)
	}
	storedFlip, duplicateFlip, err := db.Coinflip(context.Background(), flipGuildID, flipUserID, "heads", 10, flipInteractionID)
	if err != nil || !duplicateFlip || storedFlip.Bet != 10 {
		t.Fatalf("read durable Tori coinflip=%+v duplicate=%v err=%v", storedFlip, duplicateFlip, err)
	}
	for index, invocation := range []struct{ guild, user, message, content string }{
		{"2034567890123456790", "2034567890123456791", "2034567890123456792", "nya!coinflip tails 5"},
		{"2134567890123456790", "2134567890123456791", "2134567890123456792", "<@!123456789012345678> coinflip heads 5"},
	} {
		if _, _, _, _, err := db.Daily(context.Background(), invocation.guild, invocation.user, "223456789012345679"+fmt.Sprint(index)); err != nil {
			t.Fatalf("fund coinflip account %d: %v", index, err)
		}
		before := len(recorder.snapshot())
		bot.onMessage(bot.session, &discordgo.MessageCreate{Message: &discordgo.Message{ID: invocation.message,
			GuildID: invocation.guild, ChannelID: "channel-1", Content: invocation.content,
			Author: &discordgo.User{ID: invocation.user}}})
		replies := recorder.snapshot()[before:]
		if len(replies) != 1 || !strings.Contains(string(replies[0].body), "Neko Coins") {
			t.Fatalf("coinflip message invocation %d response=%v", index, replies)
		}
	}
	// Wagered rock-paper-scissors is persisted through the real mTLS NekoDB
	// command path. The exact slash retry must replay its original outcome and
	// avoid a second wallet mutation.
	const rpsGuildID, rpsUserID, rpsInteractionID = "2234567890123456790", "2234567890123456791", "2234567890123456792"
	if _, _, _, _, err := db.Daily(context.Background(), rpsGuildID, rpsUserID, "2234567890123456793"); err != nil {
		t.Fatalf("fund synthetic RPS user: %v", err)
	}
	rpsOptions := []*discordgo.ApplicationCommandInteractionDataOption{
		{Name: "choice", Type: discordgo.ApplicationCommandOptionString, Value: "rock"},
		{Name: "bet", Type: discordgo.ApplicationCommandOptionString, Value: "10"},
	}
	requests = recorder.snapshot()
	invokeInGuildAs(rpsInteractionID, rpsGuildID, rpsUserID, "rockpaperscissors", rpsOptions)
	invokeInGuildAs(rpsInteractionID, rpsGuildID, rpsUserID, "rockpaperscissors", rpsOptions)
	rpsReplies := recorder.snapshot()[len(requests):]
	if len(rpsReplies) != 4 {
		t.Fatalf("RPS slash retry made %d REST requests; want two defer/edit pairs", len(rpsReplies))
	}
	var firstRPSReply, replayRPSReply map[string]any
	storedRPS, duplicateRPS, rpsErr := db.RockPaperScissors(context.Background(), rpsGuildID, rpsUserID, "rock", 10, rpsInteractionID)
	if json.Unmarshal(rpsReplies[1].body, &firstRPSReply) != nil ||
		!strings.Contains(fmt.Sprint(firstRPSReply["content"]), "Neko Coins") ||
		json.Unmarshal(rpsReplies[3].body, &replayRPSReply) != nil ||
		!strings.Contains(fmt.Sprint(replayRPSReply["content"]), "saved round") {
		t.Fatalf("RPS slash responses=%s %s; database replay=%+v duplicate=%v err=%v", rpsReplies[1].body, rpsReplies[3].body, storedRPS, duplicateRPS, rpsErr)
	}
	if rpsErr != nil || !duplicateRPS || storedRPS.Bet != 10 {
		t.Fatalf("read durable Tori RPS=%+v duplicate=%v err=%v", storedRPS, duplicateRPS, rpsErr)
	}
	for index, invocation := range []struct{ guild, user, message, content string }{
		{"3134567890123456790", "3134567890123456791", "3234567890123456794", "nya!rockpaperscissors paper 5"},
		{"3334567890123456790", "3334567890123456791", "3434567890123456795", "<@!123456789012345678> rockpaperscissors scissors 5"},
	} {
		if _, _, _, _, err := db.Daily(context.Background(), invocation.guild, invocation.user, "223456789012345679"+fmt.Sprint(index+6)); err != nil {
			t.Fatalf("fund synthetic RPS account %d: %v", index, err)
		}
		before := len(recorder.snapshot())
		bot.onMessage(bot.session, &discordgo.MessageCreate{Message: &discordgo.Message{ID: invocation.message,
			GuildID: invocation.guild, ChannelID: "channel-1", Content: invocation.content, Author: &discordgo.User{ID: invocation.user}}})
		replies := recorder.snapshot()[before:]
		if len(replies) != 1 || !strings.Contains(string(replies[0].body), "Neko Coins") {
			t.Fatalf("RPS message invocation %d response=%v", index, replies)
		}
	}
	// Exercise crate opening through the real mTLS NekoDB server and the shared
	// Discord slash/prefix/mention handlers. The synthetic crate is seeded in
	// the isolated store only; it is never read from production data.
	const crateGuildID, crateUserID, crateInteractionID = "1834567890123456790", "1834567890123456791", "1834567890123456792"
	if _, _, _, _, err := db.Daily(context.Background(), crateGuildID, crateUserID, "1834567890123456793"); err != nil {
		t.Fatalf("fund synthetic crate user: %v", err)
	}
	crateEconomy, err := nekodbeconomy.NewScoped(store, nekodbeconomy.DailyConfig{Reward: 1, Cooldown: time.Second,
		DefinitionVersion: 1}, "nekotori\x00nekotori")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := crateEconomy.Purchase(crateGuildID, crateUserID, "synthetic-crate-seed", nekodbeconomy.PurchaseConfig{
		ItemID: "mystery-crate", Name: "Mystery Crate", Price: 1, DefinitionVersion: 1}); err != nil {
		t.Fatalf("seed synthetic crate: %v", err)
	}
	crateOptions := []*discordgo.ApplicationCommandInteractionDataOption{{Name: "amount", Type: discordgo.ApplicationCommandOptionString, Value: "1"}}
	requests = recorder.snapshot()
	invokeInGuildAs(crateInteractionID, crateGuildID, crateUserID, "opencrates", crateOptions)
	invokeInGuildAs(crateInteractionID, crateGuildID, crateUserID, "opencrates", crateOptions)
	crateReplies := recorder.snapshot()[len(requests):]
	if len(crateReplies) != 4 {
		t.Fatalf("opencrates slash retry made %d REST requests; want two defer/edit pairs", len(crateReplies))
	}
	var firstCrateReply, replayCrateReply map[string]any
	if json.Unmarshal(crateReplies[1].body, &firstCrateReply) != nil ||
		!strings.Contains(fmt.Sprint(firstCrateReply["content"]), "You opened 1 Mystery Crate and found") ||
		json.Unmarshal(crateReplies[3].body, &replayCrateReply) != nil ||
		!strings.Contains(fmt.Sprint(replayCrateReply["content"]), "already recorded") {
		t.Fatalf("crate slash responses=%s %s", crateReplies[1].body, crateReplies[3].body)
	}
	expectedCrate, duplicateCrate, err := db.OpenCrates(context.Background(), crateGuildID, crateUserID, 1, crateInteractionID)
	if err != nil || !duplicateCrate || expectedCrate.Opened != 1 || len(expectedCrate.Rewards) != 1 {
		t.Fatalf("durable crate result=%+v duplicate=%v err=%v", expectedCrate, duplicateCrate, err)
	}
	for index, content := range []string{"nya!opencrates", "<@!123456789012345678> opencrates"} {
		messageID := fmt.Sprintf("%d", 1934567890123456790+index)
		bot.onMessage(bot.session, &discordgo.MessageCreate{Message: &discordgo.Message{ID: messageID,
			GuildID: crateGuildID, ChannelID: "channel-1", Content: content, Author: &discordgo.User{ID: crateUserID}}})
	}
	crateMessageReplies := recorder.snapshot()[len(requests)+len(crateReplies):]
	if len(crateMessageReplies) != 2 {
		t.Fatalf("opencrates prefix and mention made %d responses; want 2", len(crateMessageReplies))
	}
	for _, reply := range crateMessageReplies {
		var payload map[string]any
		if reply.method != http.MethodPost || json.Unmarshal(reply.body, &payload) != nil ||
			!strings.Contains(fmt.Sprint(payload["content"]), "crates need a moment") {
			t.Fatalf("crate cooldown response=%s %s", reply.method, reply.body)
		}
	}
	const crimeGuildID, crimeUserID, crimeInteractionID = "1834567890123456794", "1834567890123456795", "1834567890123456796"
	requests = recorder.snapshot()
	invokeInGuildAs(crimeInteractionID, crimeGuildID, crimeUserID, "crime", nil)
	invokeInGuildAs(crimeInteractionID, crimeGuildID, crimeUserID, "crime", nil)
	crimeReplies := recorder.snapshot()[len(requests):]
	if len(crimeReplies) != 4 {
		t.Fatalf("crime slash retry made %d REST requests; want two defer/edit pairs", len(crimeReplies))
	}
	var firstCrimeReply, replayCrimeReply map[string]any
	if json.Unmarshal(crimeReplies[1].body, &firstCrimeReply) != nil ||
		!strings.Contains(fmt.Sprint(firstCrimeReply["content"]), "Clean Getaway") ||
		json.Unmarshal(crimeReplies[3].body, &replayCrimeReply) != nil ||
		!strings.Contains(fmt.Sprint(replayCrimeReply["content"]), "already recorded") {
		t.Fatalf("crime slash responses=%s %s", crimeReplies[1].body, crimeReplies[3].body)
	}
	crimeOutcome, crimeAmount, crimeBalance, duplicateCrime, err := db.GatheringReward(context.Background(), "crime",
		crimeGuildID, crimeUserID, crimeInteractionID)
	if err != nil || !duplicateCrime || crimeOutcome != "Clean Getaway" || crimeAmount != 35 || crimeBalance != 35 {
		t.Fatalf("durable crime reward outcome=%q amount=%d balance=%d duplicate=%v err=%v",
			crimeOutcome, crimeAmount, crimeBalance, duplicateCrime, err)
	}
	const stockGuildID, stockUserID = "1934567890123456790", "1934567890123456791"
	if _, _, _, _, err := db.Daily(context.Background(), stockGuildID, stockUserID, "1934567890123456792"); err != nil {
		t.Fatalf("fund isolated synthetic stock wallet: %v", err)
	}
	quoteInteractionID, buyStockInteractionID, portfolioInteractionID, sellStockInteractionID :=
		"1934567890123456793", "1934567890123456794", "1934567890123456795", "1934567890123456796"
	requests = recorder.snapshot()
	invokeInGuildAs(quoteInteractionID, stockGuildID, stockUserID, "börse", nil)
	stockBuyOptions := []*discordgo.ApplicationCommandInteractionDataOption{{Name: "buy", Type: discordgo.ApplicationCommandOptionSubCommand,
		Options: []*discordgo.ApplicationCommandInteractionDataOption{
			{Name: "asset", Type: discordgo.ApplicationCommandOptionString, Value: "moonlight"},
			{Name: "shares", Type: discordgo.ApplicationCommandOptionString, Value: "2"},
		}}}
	invokeInGuildAs(buyStockInteractionID, stockGuildID, stockUserID, "invest", stockBuyOptions)
	invokeInGuildAs(buyStockInteractionID, stockGuildID, stockUserID, "invest", stockBuyOptions)
	stockPortfolioOptions := []*discordgo.ApplicationCommandInteractionDataOption{{Name: "portfolio", Type: discordgo.ApplicationCommandOptionSubCommand}}
	invokeInGuildAs(portfolioInteractionID, stockGuildID, stockUserID, "invest", stockPortfolioOptions)
	stockSellOptions := []*discordgo.ApplicationCommandInteractionDataOption{{Name: "sell", Type: discordgo.ApplicationCommandOptionSubCommand,
		Options: []*discordgo.ApplicationCommandInteractionDataOption{
			{Name: "asset", Type: discordgo.ApplicationCommandOptionString, Value: "moonlight"},
			{Name: "shares", Type: discordgo.ApplicationCommandOptionString, Value: "1"},
		}}}
	invokeInGuildAs(sellStockInteractionID, stockGuildID, stockUserID, "invest", stockSellOptions)
	dividendInteractionID := "1934567890123456797"
	invokeInGuildAs(dividendInteractionID, stockGuildID, stockUserID, "dividende", nil)
	invokeInGuildAs(dividendInteractionID, stockGuildID, stockUserID, "dividende", nil)
	stockReplies := recorder.snapshot()[len(requests):]
	if len(stockReplies) != 14 {
		t.Fatalf("stock market slash interactions made %d REST requests; want seven defer/edit pairs", len(stockReplies))
	}
	var quoteReply, buyReply, replayBuyReply, portfolioReply, sellReply, dividendReply, replayDividendReply map[string]any
	if json.Unmarshal(stockReplies[1].body, &quoteReply) != nil || !strings.Contains(fmt.Sprint(quoteReply["content"]), "Moonlight Co.") ||
		json.Unmarshal(stockReplies[3].body, &buyReply) != nil || !strings.Contains(fmt.Sprint(buyReply["content"]), "Bought 2 shares") ||
		json.Unmarshal(stockReplies[5].body, &replayBuyReply) != nil || !strings.Contains(fmt.Sprint(replayBuyReply["content"]), "already on record") ||
		json.Unmarshal(stockReplies[7].body, &portfolioReply) != nil || !strings.Contains(fmt.Sprint(portfolioReply["content"]), "2 shares") ||
		json.Unmarshal(stockReplies[9].body, &sellReply) != nil || !strings.Contains(fmt.Sprint(sellReply["content"]), "Sold 1 shares") ||
		json.Unmarshal(stockReplies[11].body, &dividendReply) != nil || !strings.Contains(fmt.Sprint(dividendReply["content"]), "earned 1 Neko Coins") ||
		json.Unmarshal(stockReplies[13].body, &replayDividendReply) != nil || !strings.Contains(fmt.Sprint(replayDividendReply["content"]), "already recorded") {
		t.Fatalf("stock slash responses quote=%s buy=%s replay=%s portfolio=%s sell=%s dividend=%s replay dividend=%s", stockReplies[1].body,
			stockReplies[3].body, stockReplies[5].body, stockReplies[7].body, stockReplies[9].body, stockReplies[11].body, stockReplies[13].body)
	}
	reminderID := syntheticReminderSnowflake(1)
	reminderCreatedAt, err := discordgo.SnowflakeTimestamp(reminderID)
	if err != nil {
		t.Fatal("decode synthetic reminder interaction time:", err)
	}
	reminderDueAt := reminderCreatedAt.Add(10 * time.Minute)
	reminderCreateOptions := []*discordgo.ApplicationCommandInteractionDataOption{{Name: "create", Type: discordgo.ApplicationCommandOptionSubCommand,
		Options: []*discordgo.ApplicationCommandInteractionDataOption{
			{Name: "in", Type: discordgo.ApplicationCommandOptionString, Value: "10m"},
			{Name: "text", Type: discordgo.ApplicationCommandOptionString, Value: "drink water"},
		}}}
	reminderRequestStart := len(recorder.snapshot())
	invokeInGuildAs(reminderID, guildID, userID, "remindme", reminderCreateOptions)
	invokeInGuildAs(reminderID, guildID, userID, "remindme", reminderCreateOptions)
	prefixReminderID := syntheticReminderSnowflake(2)
	prefixReminderAt, _ := discordgo.SnowflakeTimestamp(prefixReminderID)
	bot.onMessage(bot.session, &discordgo.MessageCreate{Message: &discordgo.Message{ID: prefixReminderID, GuildID: guildID,
		ChannelID: "channel-1", Content: "nya!remindme create 10m stretch", Timestamp: prefixReminderAt,
		Author: &discordgo.User{ID: userID}}})
	mentionReminderID := syntheticReminderSnowflake(3)
	mentionReminderAt, _ := discordgo.SnowflakeTimestamp(mentionReminderID)
	bot.onMessage(bot.session, &discordgo.MessageCreate{Message: &discordgo.Message{ID: mentionReminderID, GuildID: guildID,
		ChannelID: "channel-1", Content: "<@!123456789012345678> remindme create 10m check the oven", Timestamp: mentionReminderAt,
		Author: &discordgo.User{ID: userID}}})
	reminderItems, err := db.ListReminders(context.Background(), guildID, userID, 10)
	reminderByID := make(map[string]nekodbv1.ReminderItem, len(reminderItems))
	for _, item := range reminderItems {
		reminderByID[item.ID] = item
	}
	if err != nil || len(reminderByID) != 3 || reminderByID[reminderID].ID == "" || !reminderByID[reminderID].DueAt.Equal(reminderDueAt) {
		t.Fatalf("reminder slash/prefix/mention records=%+v err=%v", reminderItems, err)
	}
	reminderReplies := recorder.snapshot()[reminderRequestStart:]
	if len(reminderReplies) != 6 || !strings.Contains(string(reminderReplies[1].body), "I'll remind you") ||
		!strings.Contains(string(reminderReplies[3].body), "already safely saved") {
		t.Fatalf("reminder slash responses=%d first=%s replay=%s", len(reminderReplies), reminderReplies[1].body, reminderReplies[3].body)
	}
	requests = recorder.snapshot()
	requestsBeforeUnavailable := len(requests)
	backupKey, err := keyring.KeyForID(keyID)
	if err != nil {
		t.Fatal("select synthetic backup key:", err)
	}
	backupInfo, err := store.CreateCompactBackup(backupPath, backupKey)
	for i := range backupKey {
		backupKey[i] = 0
	}
	if err != nil {
		t.Fatalf("create standalone economy backup: %v", err)
	}
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	if err := service.Shutdown(shutdownCtx); err != nil {
		cancel()
		t.Fatalf("stop synthetic NekoDB before reopen: %v", err)
	}
	cancel()
	select {
	case <-serveDone:
		serverRunning = false
	case <-time.After(3 * time.Second):
		t.Fatal("synthetic NekoDB server did not stop before persistence check")
	}
	invoke("723456789012345678", "balance", nil)
	requests = recorder.snapshot()
	if len(requests) != requestsBeforeUnavailable+2 || requests[requestsBeforeUnavailable].method != http.MethodPost ||
		requests[requestsBeforeUnavailable+1].method != http.MethodPatch {
		t.Fatalf("failed-database slash response requests=%d", len(requests))
	}
	var unavailableResponse map[string]any
	if json.Unmarshal(requests[requestsBeforeUnavailable+1].body, &unavailableResponse) != nil ||
		unavailableResponse["content"] != "I couldn't read your balance right now." ||
		strings.Contains(string(requests[requestsBeforeUnavailable+1].body), "tls://") ||
		strings.Contains(string(requests[requestsBeforeUnavailable+1].body), "synthetic-test-token") {
		t.Fatalf("NekoDB failure response exposed details or was not generic: %s", requests[requestsBeforeUnavailable+1].body)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	storeOpen = false
	if err := os.Remove(storePath); err != nil {
		t.Fatalf("make original store unavailable for standalone restore: %v", err)
	}
	if err := os.Mkdir(filepath.Dir(restoredStorePath), 0o700); err != nil {
		t.Fatalf("create isolated restore destination: %v", err)
	}
	backupKey, err = keyring.KeyForID(keyID)
	if err != nil {
		t.Fatal("reselect synthetic backup key:", err)
	}
	restoredInfo, err := storage.RestoreBackup(backupPath, restoredStorePath, backupKey)
	for i := range backupKey {
		backupKey[i] = 0
	}
	if err != nil || restoredInfo.BackupID != backupInfo.BackupID || restoredInfo.Sequence != backupInfo.Sequence {
		t.Fatalf("restore standalone economy backup with original unavailable: created=%+v restored=%+v err=%v",
			backupInfo, restoredInfo, err)
	}
	reopenedStore, err := storage.OpenWithKeyring(restoredStorePath, keyring)
	if err != nil {
		t.Fatalf("open standalone-restored NekoDB store: %v", err)
	}
	reopenedService, err := nekodbserver.New(nekodbserver.Config{
		Address: "127.0.0.1:0", ServerCertFile: serverCert, ServerKeyFile: serverKey,
		ClientCAFile: caPath, MaxConnections: 4, RequestsPerMinute: 120,
		ReadTimeout: 2 * time.Second, WriteTimeout: 2 * time.Second,
		Principals: map[string]nekodbserver.Principal{
			"nekotori": {Role: nekodbserver.RoleApplication, Namespaces: []string{"nekotori"},
				Operations: []string{"command-execute", "counter-read", "counter-write", "economy-history"}},
		},
	}, reopenedStore)
	if err != nil {
		_ = reopenedStore.Close()
		t.Fatal(err)
	}
	reopenedListener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		_ = reopenedStore.Close()
		t.Fatal(err)
	}
	reopenedServeDone := make(chan error, 1)
	go func() { reopenedServeDone <- reopenedService.Serve(reopenedListener) }()
	reopenedServerRunning, reopenedStoreOpen := true, true
	t.Cleanup(func() {
		if reopenedServerRunning {
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			_ = reopenedService.Shutdown(ctx)
			cancel()
			select {
			case <-reopenedServeDone:
			case <-time.After(3 * time.Second):
				t.Error("reopened synthetic NekoDB server did not stop")
			}
		}
		if reopenedStoreOpen {
			if err := reopenedStore.Close(); err != nil {
				t.Errorf("close reopened synthetic NekoDB store: %v", err)
			}
		}
	})
	reopenedEndpoint := "tls://" + reopenedListener.Addr().String()
	reopenedParsed, err := url.Parse(reopenedEndpoint)
	if err != nil {
		t.Fatal(err)
	}
	reopenedDB, err := database.New(config.Config{DatabaseURL: reopenedEndpoint, DatabaseAddress: reopenedParsed.Host,
		DatabaseName: "nekodb.test", DatabaseNamespace: "nekotori", DatabaseCA: caPath,
		ClientCert: clientCert, ClientKey: clientKey, DatabaseTimeout: 2 * time.Second})
	if err != nil {
		t.Fatalf("create Tori client for reopened NekoDB: %v", err)
	}
	reopenedRegistry, err := commands.DefaultRegistry(reopenedDB)
	if err != nil {
		t.Fatalf("create command registry for reopened NekoDB: %v", err)
	}
	restartedSuggestionBot, restartedSuggestionTransport := newSuggestionTestBot(t, reopenedDB, nil)
	if err := restartedSuggestionBot.PublishSuggestion(context.Background(), suggestionInvocation, durableSuggestionText); err != nil {
		t.Fatalf("replay suggestion after standalone NekoDB restore: %v", err)
	}
	if restartedSuggestionTransport.calls.Load() != 0 {
		t.Fatalf("restored suggestion receipt caused %d duplicate Discord sends", restartedSuggestionTransport.calls.Load())
	}
	reminderDuplicate, err := reopenedDB.CreateReminder(context.Background(), guildID, userID, reminderID, "drink water", reminderDueAt)
	if err != nil || !reminderDuplicate {
		t.Fatalf("restored reminder idempotency duplicate=%v err=%v", reminderDuplicate, err)
	}
	restoredReminders, err := reopenedDB.ListReminders(context.Background(), guildID, userID, 10)
	restoredReminderFound := false
	for _, item := range restoredReminders {
		if item.ID == reminderID && item.Text == "drink water" {
			restoredReminderFound = true
		}
	}
	if err != nil || len(restoredReminders) != 3 || !restoredReminderFound {
		t.Fatalf("standalone restore lost reminders: %+v err=%v", restoredReminders, err)
	}
	if got := reopenedRegistry.ProcessCountingMessage(context.Background(), countGuildID, "1334567890123456789", "1"); !strings.Contains(got, "already processed") {
		t.Fatalf("restored counting message replay was not deduplicated: %q", got)
	}
	if value, exists, err := reopenedDB.CountingGet(context.Background(), countGuildID); err != nil || !exists || value != 2 {
		t.Fatalf("standalone restore lost or duplicated counting state: value=%d exists=%v err=%v", value, exists, err)
	}
	if value, exists, err := reopenedDB.CountingGet(context.Background(), otherCountGuildID); err != nil || !exists || value != 1 {
		t.Fatalf("standalone restore lost isolated guild count: value=%d exists=%v err=%v", value, exists, err)
	}
	reopenedDBOpen := true
	t.Cleanup(func() {
		if reopenedDBOpen {
			if err := reopenedDB.Close(); err != nil {
				t.Errorf("close Tori client for reopened NekoDB: %v", err)
			}
		}
	})
	restoredPortfolio, err := reopenedDB.StockMarket(context.Background(), stockGuildID, stockUserID, "portfolio", "", 0,
		"stock-portfolio-after-restore", "stocks-stock-portfolio-after-restore")
	if err != nil || restoredPortfolio.StockMarket == nil || len(restoredPortfolio.StockMarket.Portfolio) != 1 ||
		restoredPortfolio.StockMarket.Portfolio[0].AssetID != "moonlight" || restoredPortfolio.StockMarket.Portfolio[0].Shares != 1 {
		t.Fatalf("standalone restore lost stock position: result=%+v err=%v", restoredPortfolio.StockMarket, err)
	}
	replayedStockBuy, err := reopenedDB.StockMarket(context.Background(), stockGuildID, stockUserID, "buy", "moonlight", 2,
		buyStockInteractionID, "stocks-"+buyStockInteractionID)
	if err != nil || !replayedStockBuy.Duplicate || replayedStockBuy.StockMarket == nil ||
		replayedStockBuy.StockMarket.Balance != 55 || replayedStockBuy.StockMarket.Position != 2 {
		t.Fatalf("standalone restore lost stock idempotency receipt: result=%+v err=%v", replayedStockBuy.StockMarket, err)
	}
	claimBalance, _, _, duplicateClaim, err := reopenedDB.Daily(context.Background(), guildID, userID, dailyInteractionID)
	if err != nil || !duplicateClaim || claimBalance != 75 {
		t.Fatalf("Tori replayed durable daily claim after restart: balance=%d duplicate=%v err=%v", claimBalance, duplicateClaim, err)
	}
	restoredPrestige, duplicatePrestige, err := reopenedDB.Prestige(context.Background(), guildID, userID,
		prestigeInteractionID, "prestige-"+prestigeInteractionID)
	if err != nil || !duplicatePrestige || restoredPrestige.Prestige != 1 || restoredPrestige.PreviousExperience != 100 {
		t.Fatalf("restored prestige idempotency result=%+v duplicate=%v err=%v", restoredPrestige, duplicatePrestige, err)
	}
	_, _, restoredXP, restoredLevel, err := reopenedDB.Progress(context.Background(), guildID, userID)
	if err != nil || restoredXP != 0 || restoredLevel != 1 {
		t.Fatalf("restored prestige profile xp=%d level=%d err=%v; want XP 0 and level 1", restoredXP, restoredLevel, err)
	}
	if got, err := reopenedDB.Balance(context.Background(), guildID, userID); err != nil || got != 60 {
		t.Fatalf("Tori read persisted seller wallet after restart: balance=%d err=%v", got, err)
	}
	if name, price, balance, quantity, duplicatePurchase, err := reopenedDB.Purchase(context.Background(), guildID, userID,
		selectedID, buyInteractionID); err != nil || !duplicatePurchase || name != selectedName || price != 25 || quantity != 1 || balance != 50 {
		t.Fatalf("Tori replayed durable purchase after restart: item=%q quantity=%d balance=%d duplicate=%v err=%v",
			name, quantity, balance, duplicatePurchase, err)
	}
	if inventory, err := reopenedDB.Inventory(context.Background(), guildID, userID); err != nil || len(inventory) != 0 {
		t.Fatalf("Tori read persisted seller inventory after restart: inventory=%v err=%v", inventory, err)
	}
	if got, err := reopenedDB.Balance(context.Background(), guildID, buyerID); err != nil || got != 65 {
		t.Fatalf("Tori read persisted buyer wallet after restart: balance=%d err=%v", got, err)
	}
	if inventory, err := reopenedDB.Inventory(context.Background(), guildID, buyerID); err != nil || inventory[selectedID] != 1 || len(inventory) != 1 {
		t.Fatalf("Tori read persisted buyer inventory after restart: inventory=%v err=%v", inventory, err)
	}
	reopenedHistory, err := reopenedDB.HistoryPage(context.Background(), guildID, userID, "", 10)
	if err != nil || len(reopenedHistory.Entries) != 4 || reopenedHistory.Entries[0].Kind != "market-sale" ||
		reopenedHistory.Entries[0].WalletDelta != 10 || reopenedHistory.Entries[0].WalletBalance != 60 ||
		reopenedHistory.Entries[0].Reference == "" || reopenedHistory.Entries[1].Kind != "market-list" ||
		reopenedHistory.Entries[1].WalletDelta != 0 || reopenedHistory.Entries[1].Reference == "" ||
		reopenedHistory.Entries[2].Kind != "purchase" || reopenedHistory.Entries[2].WalletDelta != -25 ||
		reopenedHistory.Entries[2].WalletBalance != 50 || reopenedHistory.Entries[2].Reference == "" ||
		reopenedHistory.Entries[3].Kind != "daily" || reopenedHistory.Entries[3].WalletDelta != 75 ||
		reopenedHistory.Entries[3].WalletBalance != 75 || reopenedHistory.Entries[3].Reference == "" {
		t.Fatalf("Tori read persisted ledger history after restart: entries=%+v err=%v", reopenedHistory, err)
	}
	replayedMarket, err := reopenedDB.Marketplace(context.Background(), guildID, buyerID, "buy", "", "", listingMatch[1],
		1, 0, marketBuyInteractionID, "market-"+marketBuyInteractionID)
	if err != nil || !replayedMarket.Duplicate || replayedMarket.MarketPurchase == nil ||
		replayedMarket.MarketPurchase.BuyerBalance != 65 || replayedMarket.MarketPurchase.Total != 10 {
		t.Fatalf("restored marketplace idempotency receipt=%+v err=%v", replayedMarket, err)
	}
	if got, err := reopenedDB.Balance(context.Background(), "523456789012345678", userID); err != nil || got != 75 {
		t.Fatalf("restarted NekoDB lost the independent guild wallet: balance=%d err=%v", got, err)
	}
	if inventory, err := reopenedDB.Inventory(context.Background(), "523456789012345678", userID); err != nil || len(inventory) != 0 {
		t.Fatalf("restarted NekoDB changed unrelated guild inventory: inventory=%v err=%v", inventory, err)
	}
	if _, balance, _, duplicate, err := reopenedDB.Daily(context.Background(), "523456789012345678", userID, dailyInteractionID); err != nil || !duplicate || balance != 75 {
		t.Fatalf("restored same-key guild claim=%d duplicate=%t err=%v; want balance 75 and duplicate", balance, duplicate, err)
	}
	restoredSpin, duplicateSpin, err := reopenedDB.Slots(context.Background(), slotsGuildID, slotsUserID, 10, slotsInteractionID)
	if err != nil || !duplicateSpin || restoredSpin != expectedSpin {
		t.Fatalf("Tori did not replay the same slots result after standalone restore: got=%+v want=%+v duplicate=%v err=%v",
			restoredSpin, expectedSpin, duplicateSpin, err)
	}
	restoredCrate, duplicateCrate, err := reopenedDB.OpenCrates(context.Background(), crateGuildID, crateUserID, 1, crateInteractionID)
	if err != nil || !duplicateCrate || restoredCrate.CrateID != expectedCrate.CrateID ||
		len(restoredCrate.Rewards) != 1 || restoredCrate.Rewards[0] != expectedCrate.Rewards[0] {
		t.Fatalf("Tori did not replay crate opening after standalone restore: got=%+v want=%+v duplicate=%v err=%v",
			restoredCrate, expectedCrate, duplicateCrate, err)
	}
	if restoredInventory, err := reopenedDB.Inventory(context.Background(), crateGuildID, crateUserID); err != nil ||
		len(restoredInventory) != 1 || restoredInventory[expectedCrate.Rewards[0].ID] != expectedCrate.Rewards[0].Count {
		t.Fatalf("restored crate inventory=%v err=%v", restoredInventory, err)
	}
	restoredCrimeOutcome, restoredCrimeAmount, restoredCrimeBalance, duplicateCrime, err := reopenedDB.GatheringReward(
		context.Background(), "crime", crimeGuildID, crimeUserID, crimeInteractionID)
	if err != nil || !duplicateCrime || restoredCrimeOutcome != crimeOutcome || restoredCrimeAmount != crimeAmount || restoredCrimeBalance != crimeBalance {
		t.Fatalf("crime receipt after standalone restore outcome=%q amount=%d balance=%d duplicate=%v err=%v",
			restoredCrimeOutcome, restoredCrimeAmount, restoredCrimeBalance, duplicateCrime, err)
	}
	if err := reopenedDB.Close(); err != nil {
		t.Fatal(err)
	}
	reopenedDBOpen = false
	shutdownCtx, cancel = context.WithTimeout(context.Background(), 3*time.Second)
	if err := reopenedService.Shutdown(shutdownCtx); err != nil {
		cancel()
		t.Fatalf("stop reopened synthetic NekoDB: %v", err)
	}
	cancel()
	select {
	case <-reopenedServeDone:
		reopenedServerRunning = false
	case <-time.After(3 * time.Second):
		t.Fatal("reopened synthetic NekoDB server did not stop")
	}
	if err := reopenedStore.Close(); err != nil {
		t.Fatal(err)
	}
	reopenedStoreOpen = false
}

func TestSlashModerationAuditReconciliationPersistsThroughNekoDB(t *testing.T) {
	root := t.TempDir()
	caCert, caKey, caPEM := issueIntegrationCA(t)
	caPath := filepath.Join(root, "client-ca.pem")
	if err := os.WriteFile(caPath, caPEM, 0o600); err != nil {
		t.Fatal(err)
	}
	serverCert, serverKey := issueIntegrationLeaf(t, root, "server", caCert, caKey, "nekodb.test", nil,
		x509.ExtKeyUsageServerAuth)
	clientURI, err := url.Parse("spiffe://nekodb.local/apps/nekotori")
	if err != nil {
		t.Fatal(err)
	}
	clientCert, clientKey := issueIntegrationLeaf(t, root, "client", caCert, caKey, "", []*url.URL{clientURI},
		x509.ExtKeyUsageClientAuth)
	store, err := storage.OpenWithKeyring(filepath.Join(root, "store.wal"), mustE2EKeyring(t, "nekotori-e2e"))
	if err != nil {
		t.Fatal(err)
	}
	commandEngine, err := nekodbcommand.New(store)
	if err != nil {
		_ = store.Close()
		t.Fatal(err)
	}
	if _, err := commandEngine.PutDefinition("nekotori", "nekotori", nekodbcommand.Definition{
		Name: "moderation-case", Version: 1, Kind: nekodbcommand.KindModerationCase, Enabled: true,
	}); err != nil {
		_ = store.Close()
		t.Fatal(err)
	}
	server, err := nekodbserver.New(nekodbserver.Config{
		Address: "127.0.0.1:0", ServerCertFile: serverCert, ServerKeyFile: serverKey,
		ClientCAFile: caPath, MaxConnections: 4, RequestsPerMinute: 120,
		ReadTimeout: 2 * time.Second, WriteTimeout: 2 * time.Second,
		Principals: map[string]nekodbserver.Principal{"nekotori": {
			Role: nekodbserver.RoleApplication, Namespaces: []string{"nekotori"},
			Operations: []string{"command-execute", "moderation-history"},
		}},
	}, store)
	if err != nil {
		_ = store.Close()
		t.Fatal(err)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		_ = store.Close()
		t.Fatal(err)
	}
	serveDone := make(chan error, 1)
	go func() { serveDone <- server.Serve(listener) }()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = server.Shutdown(ctx)
		select {
		case <-serveDone:
		case <-time.After(3 * time.Second):
			t.Error("synthetic NekoDB moderation server did not stop")
		}
		if err := store.Close(); err != nil {
			t.Errorf("close synthetic moderation store: %v", err)
		}
	})
	endpoint := "tls://" + listener.Addr().String()
	parsed, err := url.Parse(endpoint)
	if err != nil {
		t.Fatal(err)
	}
	db, err := database.New(config.Config{DatabaseURL: endpoint, DatabaseAddress: parsed.Host,
		DatabaseName: "nekodb.test", DatabaseNamespace: "nekotori", DatabaseCA: caPath,
		ClientCert: clientCert, ClientKey: clientKey, DatabaseTimeout: 2 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	const guildID, moderatorID, botID, targetID = "223456789012345678", "323456789012345678", "123456789012345678", "423456789012345678"
	caseRecord, duplicate, err := db.BeginModerationCase(context.Background(), guildID, moderatorID, targetID,
		"kick", "synthetic test", 0, "synthetic-interaction-case")
	if err != nil || duplicate || caseRecord.Number == 0 {
		t.Fatalf("reserve synthetic case=%+v duplicate=%v err=%v", caseRecord, duplicate, err)
	}
	caseRecord, duplicate, err = db.CompleteModerationCase(context.Background(), guildID, moderatorID,
		"synthetic-interaction-case", string(nekodbv1.ModerationCaseStatusUnknown))
	if err != nil || duplicate || caseRecord.Status != nekodbv1.ModerationCaseStatusUnknown {
		t.Fatalf("mark synthetic case unknown=%+v duplicate=%v err=%v", caseRecord, duplicate, err)
	}
	registry, err := commands.DefaultRegistry(db)
	if err != nil {
		t.Fatal(err)
	}
	bot, err := New(config.Config{DiscordToken: "synthetic-test-token", ApplicationID: botID, DatabaseTimeout: 2 * time.Second}, registry)
	if err != nil {
		t.Fatal(err)
	}
	defer bot.session.Close()
	if err := bot.RegisterModerationCommands(db); err != nil {
		t.Fatal(err)
	}
	bot.session.State.User = &discordgo.User{ID: botID}
	recorder := &interactionRESTRecorder{handler: func(request *http.Request) (*http.Response, error) {
		body := "{}"
		status := http.StatusOK
		switch {
		case request.Method == http.MethodPost && strings.Contains(request.URL.Path, "/interactions/") && strings.HasSuffix(request.URL.Path, "/callback"):
			status = http.StatusNoContent
		case request.Method == http.MethodPatch && strings.Contains(request.URL.Path, "/webhooks/"):
			body = `{"id":"synthetic-response"}`
		case request.Method == http.MethodGet && strings.HasSuffix(request.URL.Path, "/guilds/"+guildID):
			body = `{"id":"` + guildID + `","owner_id":"923456789012345678"}`
		case request.Method == http.MethodGet && strings.HasSuffix(request.URL.Path, "/users/@me"):
			body = `{"id":"` + botID + `"}`
		case request.Method == http.MethodGet && strings.HasSuffix(request.URL.Path, "/guilds/"+guildID+"/members/"+moderatorID):
			body = `{"user":{"id":"` + moderatorID + `"},"roles":["523456789012345678"]}`
		case request.Method == http.MethodGet && strings.HasSuffix(request.URL.Path, "/guilds/"+guildID+"/members/"+botID):
			body = `{"user":{"id":"` + botID + `"},"roles":["623456789012345678"]}`
		case request.Method == http.MethodGet && strings.HasSuffix(request.URL.Path, "/guilds/"+guildID+"/roles"):
			body = `[{"id":"` + guildID + `","permissions":"0"},{"id":"523456789012345678","permissions":"8192"},{"id":"623456789012345678","permissions":"128"}]`
		case request.Method == http.MethodGet && strings.HasSuffix(request.URL.Path, "/guilds/"+guildID+"/audit-logs"):
			if request.URL.Query().Get("user_id") != targetID || request.URL.Query().Get("action_type") != "20" || request.URL.Query().Get("limit") != "100" {
				return nil, fmt.Errorf("unexpected audit query: %s", request.URL.RawQuery)
			}
			body = fmt.Sprintf(`{"audit_log_entries":[{"id":"723456789012345678","target_id":"%s","user_id":"%s","action_type":20,"reason":"Neko-Tori moderation case #%d"}],"integrations":[]}`,
				targetID, botID, caseRecord.Number)
		default:
			return nil, fmt.Errorf("unexpected synthetic Discord REST route: %s", request.URL.Path)
		}
		return &http.Response{StatusCode: status, Status: http.StatusText(status), Header: make(http.Header),
			Body: io.NopCloser(strings.NewReader(body)), Request: request}, nil
	}}
	bot.session.Client = &http.Client{Transport: recorder}
	caseNumber := fmt.Sprint(caseRecord.Number)
	event := &discordgo.InteractionCreate{Interaction: &discordgo.Interaction{
		ID: "823456789012345678", AppID: botID, Token: "synthetic-interaction-token",
		Type: discordgo.InteractionApplicationCommand, GuildID: guildID,
		Member: &discordgo.Member{User: &discordgo.User{ID: moderatorID}},
		Data: discordgo.ApplicationCommandInteractionData{Name: "case-reconcile", Options: []*discordgo.ApplicationCommandInteractionDataOption{{
			Name: "case-number", Type: discordgo.ApplicationCommandOptionString, Value: caseNumber,
		}}},
	}}
	bot.onInteraction(bot.session, event)
	stored, err := db.ModerationCase(context.Background(), guildID, caseRecord.Number)
	if err != nil || stored.Status != nekodbv1.ModerationCaseStatusUnknown || stored.ResolutionOutcome != "succeeded" ||
		stored.ResolvedBy != moderatorID || !strings.Contains(stored.ResolutionNote, "723456789012345678") {
		t.Fatalf("NekoDB did not persist verified audit reconciliation: case=%+v err=%v", stored, err)
	}
	requests := recorder.snapshot()
	paths := make([]string, len(requests))
	for i, request := range requests {
		paths[i] = request.method + " " + request.path
	}
	joined := strings.Join(paths, "\n")
	if strings.Count(joined, "/audit-logs") != 1 || strings.Contains(joined, "/bans/") ||
		strings.Contains(joined, "DELETE ") {
		t.Fatalf("reconciliation repeated an action or made unexpected audit calls: %s", joined)
	}
}

type recordedDiscordRequest struct {
	method string
	path   string
	body   []byte
}

type interactionRESTRecorder struct {
	mu       sync.Mutex
	requests []recordedDiscordRequest
	handler  func(*http.Request) (*http.Response, error)
}

func (r *interactionRESTRecorder) RoundTrip(request *http.Request) (*http.Response, error) {
	body, err := io.ReadAll(request.Body)
	if err != nil {
		return nil, err
	}
	r.mu.Lock()
	r.requests = append(r.requests, recordedDiscordRequest{method: request.Method, path: request.URL.Path, body: append([]byte(nil), body...)})
	r.mu.Unlock()
	if r.handler != nil {
		return r.handler(request)
	}
	status, response := http.StatusNoContent, ""
	if request.Method == http.MethodPatch {
		status, response = http.StatusOK, `{}`
	} else if request.Method == http.MethodPost && strings.Contains(request.URL.Path, "/channels/") {
		status, response = http.StatusOK, `{"id":"synthetic-message","channel_id":"channel-1"}`
	}
	return &http.Response{StatusCode: status, Status: http.StatusText(status), Header: make(http.Header),
		Body: io.NopCloser(strings.NewReader(response)), Request: request}, nil
}

func (r *interactionRESTRecorder) snapshot() []recordedDiscordRequest {
	r.mu.Lock()
	defer r.mu.Unlock()
	result := make([]recordedDiscordRequest, len(r.requests))
	copy(result, r.requests)
	return result
}

func mustE2EKeyring(t *testing.T, id string) *storage.Keyring {
	t.Helper()
	key, err := storage.NewKeyring(id, map[string][]byte{id: []byte("0123456789abcdef0123456789abcdef")}, "")
	if err != nil {
		t.Fatal(err)
	}
	return key
}

func syntheticReminderSnowflake(sequence uint64) string {
	const discordEpoch = int64(1420070400000)
	return fmt.Sprintf("%d", (uint64(time.Now().UnixMilli()-discordEpoch)<<22)|sequence)
}

func issueIntegrationCA(t *testing.T) (*x509.Certificate, *rsa.PrivateKey, []byte) {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	template := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "Neko-Tori synthetic test CA"},
		NotBefore: now.Add(-time.Minute), NotAfter: now.Add(time.Hour), IsCA: true, BasicConstraintsValid: true,
		KeyUsage: x509.KeyUsageCertSign | x509.KeyUsageCRLSign | x509.KeyUsageDigitalSignature}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return cert, key, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
}

func issueIntegrationLeaf(t *testing.T, directory, name string, ca *x509.Certificate, caKey *rsa.PrivateKey,
	dnsName string, uris []*url.URL, usage x509.ExtKeyUsage) (string, string) {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 120))
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{SerialNumber: serial, Subject: pkix.Name{CommonName: name},
		DNSNames: []string{}, NotBefore: now.Add(-time.Minute), NotAfter: now.Add(time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment, ExtKeyUsage: []x509.ExtKeyUsage{usage},
		URIs: uris, BasicConstraintsValid: true}
	if dnsName != "" {
		template.DNSNames = []string{dnsName}
	}
	der, err := x509.CreateCertificate(rand.Reader, template, ca, &key.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	certPath, keyPath := filepath.Join(directory, name+".pem"), filepath.Join(directory, name+"-key.pem")
	if err := os.WriteFile(certPath, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := privatefile.WriteNew(keyPath, pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})); err != nil {
		t.Fatal(err)
	}
	return certPath, keyPath
}
