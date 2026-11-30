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
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Reina-Kousaka1/Neko-Tori/internal/commands"
	"github.com/Reina-Kousaka1/Neko-Tori/internal/config"
	"github.com/Reina-Kousaka1/Neko-Tori/internal/database"
	nekodbcommand "github.com/Reina-Kousaka1/NekoDB/command"
	nekodbserver "github.com/Reina-Kousaka1/NekoDB/server"
	"github.com/Reina-Kousaka1/NekoDB/storage"
	"github.com/bwmarrin/discordgo"
)

// TestSlashDailyInteractionPersistsThroughNekoDB verifies the DiscordGo slash
// handler, shared command registry, Tori's TLS client, and NekoDB's durable
// command engine together. Discord's REST boundary is replaced with a local
// response recorder; no Gateway, Discord account, or production service is used.
func TestSlashDailyInteractionPersistsThroughNekoDB(t *testing.T) {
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
		Name: "balance", Version: 1, Kind: nekodbcommand.KindBalance, Enabled: true,
	}); err != nil {
		_ = store.Close()
		t.Fatal(err)
	}
	if _, err := commandEngine.PutDefinition("nekotori", "nekotori", nekodbcommand.Definition{
		Name: "buy", Version: 1, Kind: nekodbcommand.KindPurchase, Enabled: true,
		Products: []nekodbcommand.Product{{ID: "moon-bow", Name: "Moon Bow", Price: 25}},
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
	service, err := nekodbserver.New(nekodbserver.Config{
		Address: "127.0.0.1:0", ServerCertFile: serverCert, ServerKeyFile: serverKey,
		ClientCAFile: caPath, MaxConnections: 4, RequestsPerMinute: 120,
		ReadTimeout: 2 * time.Second, WriteTimeout: 2 * time.Second,
		Principals: map[string]nekodbserver.Principal{
			"nekotori": {Role: nekodbserver.RoleApplication, Namespaces: []string{"nekotori"},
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
	registry, err := commands.DefaultRegistry(db)
	if err != nil {
		t.Fatal(err)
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
	const guildID, userID, dailyInteractionID = "223456789012345678", "323456789012345678", "423456789012345678"
	invoke := func(interactionID, commandName string, options []*discordgo.ApplicationCommandInteractionDataOption) {
		event := &discordgo.InteractionCreate{Interaction: &discordgo.Interaction{
			ID: interactionID, AppID: "123456789012345678", Token: "synthetic-interaction-token",
			Type: discordgo.InteractionApplicationCommand, GuildID: guildID,
			Member: &discordgo.Member{User: &discordgo.User{ID: userID}},
			Data:   discordgo.ApplicationCommandInteractionData{Name: commandName, Options: options},
		}}
		bot.onInteraction(bot.session, event)
	}

	invoke(dailyInteractionID, "daily", nil)
	invoke(dailyInteractionID, "daily", nil) // Simulate a repeated delivery with the same durable interaction ID.
	buyOptions := []*discordgo.ApplicationCommandInteractionDataOption{{Name: "item", Type: discordgo.ApplicationCommandOptionString, Value: "moon-bow"}}
	invoke("623456789012345678", "buy", buyOptions)
	invoke("623456789012345678", "buy", buyOptions) // The same interaction must not purchase twice.
	bot.onMessage(bot.session, &discordgo.MessageCreate{Message: &discordgo.Message{ID: "prefix-balance",
		GuildID: guildID, ChannelID: "channel-1", Content: "nya!balance", Author: &discordgo.User{ID: userID}}})
	bot.onMessage(bot.session, &discordgo.MessageCreate{Message: &discordgo.Message{ID: "mention-balance",
		GuildID: guildID, ChannelID: "channel-1", Content: "<@!123456789012345678> balance",
		Author: &discordgo.User{ID: userID}}})

	requests := recorder.snapshot()
	if len(requests) != 10 {
		t.Fatalf("Discord REST requests=%d, want four slash defer/edit pairs and two message replies", len(requests))
	}
	if requests[0].method != http.MethodPost || !strings.Contains(requests[0].path, "/interactions/"+dailyInteractionID+"/") {
		t.Fatalf("initial interaction response method=%s path=%q", requests[0].method, requests[0].path)
	}
	var deferred discordgo.InteractionResponse
	if err := json.Unmarshal(requests[0].body, &deferred); err != nil || deferred.Type != discordgo.InteractionResponseDeferredChannelMessageWithSource ||
		deferred.Data == nil || deferred.Data.Flags&discordgo.MessageFlagsEphemeral == 0 {
		t.Fatalf("daily interaction was not privately deferred: response=%+v err=%v", deferred, err)
	}
	var firstEdit map[string]any
	if requests[1].method != http.MethodPatch || json.Unmarshal(requests[1].body, &firstEdit) != nil ||
		firstEdit["content"] != "You received 75 Royal Ribbons! Your balance is 75, with a streak of 1." {
		t.Fatalf("first slash result=%s %s body=%s", requests[1].method, requests[1].path, requests[1].body)
	}
	var replayEdit map[string]any
	if requests[2].method != http.MethodPost || requests[3].method != http.MethodPatch ||
		json.Unmarshal(requests[3].body, &replayEdit) != nil ||
		replayEdit["content"] != "That daily claim was already recorded. Your balance is 75 Royal Ribbons." {
		t.Fatalf("replayed slash result=%s %s body=%s", requests[3].method, requests[3].path, requests[3].body)
	}
	var purchaseReply, replayPurchaseReply map[string]any
	if requests[4].method != http.MethodPost || !strings.Contains(requests[4].path, "/interactions/623456789012345678/") ||
		requests[5].method != http.MethodPatch || json.Unmarshal(requests[5].body, &purchaseReply) != nil ||
		!strings.Contains(fmt.Sprint(purchaseReply["content"]), "Purchased Moon Bow for 25 Royal Ribbons") ||
		!strings.Contains(fmt.Sprint(purchaseReply["content"]), "balance is 50") ||
		requests[6].method != http.MethodPost || requests[7].method != http.MethodPatch ||
		json.Unmarshal(requests[7].body, &replayPurchaseReply) != nil ||
		!strings.Contains(fmt.Sprint(replayPurchaseReply["content"]), "purchase was already recorded") {
		t.Fatalf("purchase/replay slash responses=%s %s", requests[5].body, requests[7].body)
	}
	for i, route := range []string{"nya!balance", "<@!123456789012345678> balance"} {
		request := requests[8+i]
		var reply map[string]any
		if request.method != http.MethodPost || !strings.HasSuffix(request.path, "/channels/channel-1/messages") ||
			json.Unmarshal(request.body, &reply) != nil || reply["content"] != "Your balance in this server is 50 Royal Ribbons." {
			t.Fatalf("message command %q response=%s %s body=%s", route, request.method, request.path, request.body)
		}
	}
	if got, err := db.Balance(context.Background(), guildID, userID); err != nil || got != 50 {
		t.Fatalf("guild wallet after reward and repeated purchase=%d err=%v; want 50", got, err)
	}
	if inventory, err := db.Inventory(context.Background(), guildID, userID); err != nil || inventory["moon-bow"] != 1 || len(inventory) != 1 {
		t.Fatalf("guild inventory after repeated purchase=%v err=%v; want one Moon Bow", inventory, err)
	}
	if got, err := db.Balance(context.Background(), "523456789012345678", userID); err != nil || got != 0 {
		t.Fatalf("daily balance escaped its guild scope: %d err=%v", got, err)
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
	if len(requests) != 12 || requests[10].method != http.MethodPost || requests[11].method != http.MethodPatch {
		t.Fatalf("failed-database slash response requests=%d", len(requests))
	}
	var unavailableResponse map[string]any
	if json.Unmarshal(requests[11].body, &unavailableResponse) != nil ||
		unavailableResponse["content"] != "I couldn't read your balance right now." ||
		strings.Contains(string(requests[11].body), "tls://") || strings.Contains(string(requests[11].body), "synthetic-test-token") {
		t.Fatalf("NekoDB failure response exposed details or was not generic: %s", requests[11].body)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	storeOpen = false
	reopenedStore, err := storage.OpenWithKeyring(storePath, keyring)
	if err != nil {
		t.Fatalf("reopen acknowledged NekoDB store: %v", err)
	}
	reopenedCommands, err := nekodbcommand.New(reopenedStore)
	if err != nil {
		_ = reopenedStore.Close()
		t.Fatal(err)
	}
	replayed, err := reopenedCommands.Execute(nekodbcommand.Invocation{ApplicationID: "nekotori", Namespace: "nekotori",
		Name: "daily", GuildID: guildID, UserID: userID, IdempotencyKey: dailyInteractionID})
	if err != nil || !replayed.Duplicate || replayed.Daily == nil || replayed.Daily.Balance != 75 {
		_ = reopenedStore.Close()
		t.Fatalf("replayed durable claim after store reopen=%+v err=%v", replayed, err)
	}
	reopenedBalance, err := reopenedCommands.Execute(nekodbcommand.Invocation{ApplicationID: "nekotori", Namespace: "nekotori",
		Name: "balance", GuildID: guildID, UserID: userID})
	if err != nil || reopenedBalance.Balance == nil || *reopenedBalance.Balance != 50 {
		_ = reopenedStore.Close()
		t.Fatalf("persisted wallet after store reopen=%+v err=%v", reopenedBalance, err)
	}
	reopenedInventory, err := reopenedCommands.Execute(nekodbcommand.Invocation{ApplicationID: "nekotori", Namespace: "nekotori",
		Name: "inventory", GuildID: guildID, UserID: userID})
	if err != nil || len(reopenedInventory.Inventory) != 1 || reopenedInventory.Inventory[0].ItemID != "moon-bow" ||
		reopenedInventory.Inventory[0].Quantity != 1 {
		_ = reopenedStore.Close()
		t.Fatalf("persisted inventory after store reopen=%+v err=%v", reopenedInventory, err)
	}
	replayedPurchase, err := reopenedCommands.Execute(nekodbcommand.Invocation{ApplicationID: "nekotori", Namespace: "nekotori",
		Name: "buy", GuildID: guildID, UserID: userID, ItemID: "moon-bow", IdempotencyKey: "623456789012345678"})
	if err != nil || !replayedPurchase.Duplicate || replayedPurchase.Purchase == nil || replayedPurchase.Purchase.Balance != 50 {
		_ = reopenedStore.Close()
		t.Fatalf("replayed purchase after store reopen=%+v err=%v", replayedPurchase, err)
	}
	if err := reopenedStore.Close(); err != nil {
		t.Fatal(err)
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
}

func (r *interactionRESTRecorder) RoundTrip(request *http.Request) (*http.Response, error) {
	body, err := io.ReadAll(request.Body)
	if err != nil {
		return nil, err
	}
	r.mu.Lock()
	r.requests = append(r.requests, recordedDiscordRequest{method: request.Method, path: request.URL.Path, body: append([]byte(nil), body...)})
	r.mu.Unlock()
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
	if err := os.WriteFile(keyPath, pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)}), 0o600); err != nil {
		t.Fatal(err)
	}
	return certPath, keyPath
}
