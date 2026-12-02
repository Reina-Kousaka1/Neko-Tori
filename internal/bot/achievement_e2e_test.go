package bot

import (
	"context"
	"crypto/x509"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Reina-Kousaka1/Neko-Tori/internal/commands"
	"github.com/Reina-Kousaka1/Neko-Tori/internal/config"
	"github.com/Reina-Kousaka1/Neko-Tori/internal/database"
	nekodbcommand "github.com/Reina-Kousaka1/NekoDB/command"
	nekodbeconomy "github.com/Reina-Kousaka1/NekoDB/economy"
	nekodbserver "github.com/Reina-Kousaka1/NekoDB/server"
	"github.com/Reina-Kousaka1/NekoDB/storage"
	"github.com/bwmarrin/discordgo"
)

func TestSlashAchievementRewardRunsThroughBotMTLSAndNekoDB(t *testing.T) {
	root := t.TempDir()
	const guildID, otherGuildID = "223456789012345678", "323456789012345678"
	const userID = "423456789012345678"
	ca, caKey, caPEM := issueIntegrationCA(t)
	caPath := filepath.Join(root, "client-ca.pem")
	if err := os.WriteFile(caPath, caPEM, 0o600); err != nil {
		t.Fatal(err)
	}
	serverCert, serverKey := issueIntegrationLeaf(t, root, "server", ca, caKey, "nekodb.test", nil,
		x509.ExtKeyUsageServerAuth)
	clientURI, err := url.Parse("spiffe://nekodb.local/apps/nekotori")
	if err != nil {
		t.Fatal(err)
	}
	clientCert, clientKey := issueIntegrationLeaf(t, root, "client", ca, caKey, "", []*url.URL{clientURI},
		x509.ExtKeyUsageClientAuth)

	const keyID = "achievement-e2e"
	store, err := storage.OpenWithKeyring(filepath.Join(root, "store.wal"), mustE2EKeyring(t, keyID))
	if err != nil {
		t.Fatal(err)
	}
	storeOpen := true
	service, err := nekodbserver.New(nekodbserver.Config{
		Address: "127.0.0.1:0", ServerCertFile: serverCert, ServerKeyFile: serverKey,
		ClientCAFile: caPath, MaxConnections: 4, RequestsPerMinute: 120,
		ReadTimeout: 2 * time.Second, WriteTimeout: 2 * time.Second,
		Principals: map[string]nekodbserver.Principal{"nekotori": {
			Role: nekodbserver.RoleApplication, Namespaces: []string{"nekotori"}, Operations: []string{"command-execute", "economy-history"},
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
	go func() { serveDone <- service.Serve(listener) }()
	serverRunning := true
	t.Cleanup(func() {
		if serverRunning {
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			_ = service.Shutdown(ctx)
			cancel()
			select {
			case <-serveDone:
			case <-time.After(3 * time.Second):
				t.Error("synthetic achievement NekoDB server did not stop")
			}
		}
		if storeOpen {
			if err := store.Close(); err != nil {
				t.Errorf("close synthetic achievement store: %v", err)
			}
		}
	})

	commandEngine, err := nekodbcommand.New(store)
	if err != nil {
		t.Fatal(err)
	}
	economyEngine, err := nekodbeconomy.NewScoped(store, nekodbeconomy.DailyConfig{Reward: 100, Cooldown: 24 * time.Hour}, "nekotori\x00nekotori")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := commandEngine.PutDefinition("nekotori", "nekotori", nekodbcommand.Definition{
		Name: "achievements", Version: 1, Kind: nekodbcommand.KindAchievements, Enabled: true,
		Achievements: []nekodbeconomy.AchievementDefinition{{ID: "first-steps", Name: "First Steps",
			RequiredWalletBalance: 100, RewardNekoCoins: 25}},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := commandEngine.PutDefinition("nekotori", "nekotori", nekodbcommand.Definition{
		Name: "balance", Version: 1, Kind: nekodbcommand.KindBalance, Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := economyEngine.ClaimDaily(guildID, userID, "achievement-fixture-daily"); err != nil {
		t.Fatal(err)
	}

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
	if result, duplicate, err := db.Achievement(context.Background(), guildID, userID, "list", "", "achievement-list-preflight", ""); err != nil || duplicate || len(result.Items) != 1 {
		t.Fatalf("read configured achievements through the authenticated adapter: result=%+v duplicate=%v err=%v", result, duplicate, err)
	}
	dbOpen := true
	t.Cleanup(func() {
		if dbOpen {
			if err := db.Close(); err != nil {
				t.Errorf("close synthetic achievement client: %v", err)
			}
		}
	})
	registry, err := commands.DefaultRegistry(db)
	if err != nil {
		t.Fatal(err)
	}
	const botID = "123456789012345678"
	runtime, err := New(config.Config{DiscordToken: "synthetic-test-token", ApplicationID: botID,
		DatabaseTimeout: 2 * time.Second}, registry)
	if err != nil {
		t.Fatal(err)
	}
	defer runtime.session.Close()
	runtime.session.State.User = &discordgo.User{ID: botID}
	recorder := &interactionRESTRecorder{}
	runtime.session.Client = &http.Client{Transport: recorder}

	invoke := func(interactionID string, claim bool) {
		options := []*discordgo.ApplicationCommandInteractionDataOption(nil)
		if claim {
			options = []*discordgo.ApplicationCommandInteractionDataOption{{Name: "claim", Type: discordgo.ApplicationCommandOptionString,
				Value: "first-steps"}}
		}
		runtime.onInteraction(runtime.session, &discordgo.InteractionCreate{Interaction: &discordgo.Interaction{
			ID: interactionID, AppID: botID, Token: "synthetic-interaction-token",
			Type: discordgo.InteractionApplicationCommand, GuildID: guildID,
			Member: &discordgo.Member{User: &discordgo.User{ID: userID}},
			Data:   discordgo.ApplicationCommandInteractionData{Name: "achievements", Options: options},
		}})
	}

	invoke("achievement-list", false)
	invoke("achievement-claim", true)
	invoke("achievement-claim", true)
	invoke("achievement-second-request", true)
	requests := recorder.snapshot()
	if len(requests) != 8 {
		t.Fatalf("Discord interactions produced %d REST requests; want four deferred response pairs", len(requests))
	}
	for index := 0; index < len(requests); index += 2 {
		if requests[index].method != http.MethodPost || requests[index+1].method != http.MethodPatch {
			t.Fatalf("interaction REST pair %d was %s/%s; want POST/PATCH", index/2, requests[index].method, requests[index+1].method)
		}
	}
	if !strings.Contains(string(requests[1].body), "First Steps") || !strings.Contains(string(requests[1].body), "Unlocked") {
		t.Fatalf("achievement list did not show the NekoDB-derived unlocked milestone: %s", requests[1].body)
	}
	if !strings.Contains(string(requests[3].body), "claimed") || !strings.Contains(string(requests[5].body), "already recorded") ||
		!strings.Contains(string(requests[7].body), "already been claimed") {
		t.Fatalf("claim, exact replay, and second claim responses were unexpected: %s %s %s", requests[3].body, requests[5].body, requests[7].body)
	}
	if balance, err := db.Balance(context.Background(), guildID, userID); err != nil || balance != 125 {
		t.Fatalf("NekoDB credited achievement more than once: balance=%d err=%v", balance, err)
	}
	if balance, err := db.Balance(context.Background(), otherGuildID, userID); err != nil || balance != 0 {
		t.Fatalf("achievement reward crossed guild boundary: balance=%d err=%v", balance, err)
	}
	history, err := db.HistoryPage(context.Background(), guildID, userID, "", 10)
	if err != nil || len(history.Entries) != 2 || history.Entries[0].Kind != "achievement-reward" ||
		history.Entries[0].WalletDelta != 25 || history.Entries[0].WalletBalance != 125 {
		t.Fatalf("NekoDB achievement ledger=%+v err=%v", history.Entries, err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	dbOpen = false
	if err := service.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	serverRunning = false
	if err := <-serveDone; err != nil {
		t.Fatalf("synthetic achievement server shutdown: %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	storeOpen = false
}
