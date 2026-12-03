package database

import (
	"context"
	"io"
	"net"
	"net/url"
	"path/filepath"
	"testing"
	"time"

	"github.com/Reina-Kousaka1/Neko-Tori/internal/config"
	nekodbcommand "github.com/Reina-Kousaka1/NekoDB/command"
	nekodbv1 "github.com/Reina-Kousaka1/NekoDB/protocol/v1"
	nekodbserver "github.com/Reina-Kousaka1/NekoDB/server"
	"github.com/Reina-Kousaka1/NekoDB/storage"
)

type claimRetryRequester struct {
	requests  []nekodbv1.Request
	responses []nekodbv1.Response
	errs      []error
}

func (r *claimRetryRequester) Do(_ context.Context, request nekodbv1.Request) (nekodbv1.Response, error) {
	r.requests = append(r.requests, request)
	index := len(r.requests) - 1
	if index < len(r.errs) && r.errs[index] != nil {
		return nekodbv1.Response{}, r.errs[index]
	}
	return r.responses[index], nil
}

func TestClaimDueReminderRetriesStaleConnectionOnceWithSameClaimID(t *testing.T) {
	const claimID = "0123456789abcdef0123456789abcdef"
	requester := &claimRetryRequester{
		errs: []error{io.EOF, nil},
		responses: []nekodbv1.Response{{}, {Version: nekodbv1.Version, OK: true,
			CommandResult: &nekodbv1.CommandResult{Name: reminderCommand, Kind: "utility.reminder.v1"}}},
	}
	db, err := newWithRequester("nekotori", requester)
	if err != nil {
		t.Fatal(err)
	}
	_, found, err := db.ClaimDueReminder(context.Background(), claimID)
	if err != nil || found {
		t.Fatalf("empty claim found=%v err=%v", found, err)
	}
	if len(requester.requests) != 2 {
		t.Fatalf("stale connection attempts=%d, want one bounded retry", len(requester.requests))
	}
	for _, request := range requester.requests {
		if request.ReminderAction != "claim" || request.ReminderClaimID != claimID || request.Namespace != "nekotori" {
			t.Fatalf("retry changed claim identity or namespace: %+v", request)
		}
	}
}

func TestClaimDueReminderDoesNotRetryRemoteRejectionOrLoop(t *testing.T) {
	const claimID = "0123456789abcdef0123456789abcdef"
	for _, test := range []struct {
		name string
		errs []error
		want int
	}{
		{name: "remote rejection", errs: []error{&RemoteError{Code: "FORBIDDEN"}}, want: 1},
		{name: "bounded transport retries", errs: []error{io.EOF, io.EOF}, want: 2},
	} {
		t.Run(test.name, func(t *testing.T) {
			requester := &claimRetryRequester{errs: test.errs}
			db, err := newWithRequester("nekotori", requester)
			if err != nil {
				t.Fatal(err)
			}
			_, _, err = db.ClaimDueReminder(context.Background(), claimID)
			if err == nil || len(requester.requests) != test.want {
				t.Fatalf("claim err=%v attempts=%d, want error after %d attempts", err, len(requester.requests), test.want)
			}
			for _, request := range requester.requests {
				if request.ReminderClaimID != claimID {
					t.Fatalf("retry changed durable claim id: %+v", request)
				}
			}
		})
	}
}

func TestClaimDueReminderRecoversAfterNekoDBClosesIdlePooledConnection(t *testing.T) {
	root := t.TempDir()
	caCert, caKey, caPEM := makeTestCA(t)
	caPath := filepath.Join(root, "ca.pem")
	writeTestFile(t, caPath, caPEM)
	serverCertPath, serverKeyPath := issueTestCertificate(t, root, caCert, caKey, "server", "nekodb.test", "")
	clientCertPath, clientKeyPath := issueTestCertificate(t, root, caCert, caKey, "client", "", "nekotori")

	const keyID = "reminder-stale-connection-test"
	key := []byte("0123456789abcdef0123456789abcdef")
	keyring, err := storage.NewKeyring(keyID, map[string][]byte{keyID: key}, "")
	if err != nil {
		t.Fatal(err)
	}
	store, err := storage.OpenWithKeyring(filepath.Join(root, "nekodb.wal"), keyring)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	engine, err := nekodbcommand.New(store)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := engine.PutDefinition("nekotori", "nekotori", nekodbcommand.Definition{
		Name: "reminder", Version: 1, Kind: nekodbcommand.KindReminder, Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Compact(key); err != nil {
		t.Fatalf("upgrade synthetic store to the supported receipt format: %v", err)
	}

	svc, err := nekodbserver.New(nekodbserver.Config{
		Address: "127.0.0.1:0", ServerCertFile: serverCertPath, ServerKeyFile: serverKeyPath,
		ClientCAFile: caPath, MaxConnections: 4, RequestsPerMinute: 100,
		ReadTimeout: 150 * time.Millisecond, WriteTimeout: time.Second,
		Principals: loadExampleNekoDBPrincipals(t),
	}, store)
	if err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	serveResult := make(chan error, 1)
	go func() { serveResult <- svc.Serve(listener) }()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = svc.Shutdown(ctx)
		select {
		case <-serveResult:
		case <-time.After(2 * time.Second):
			t.Error("NekoDB idle-connection test server did not stop")
		}
	})

	endpoint := "tls://" + listener.Addr().String()
	parsed, err := url.Parse(endpoint)
	if err != nil {
		t.Fatal(err)
	}
	db, err := New(config.Config{DatabaseURL: endpoint, DatabaseAddress: parsed.Host,
		DatabaseName: "nekodb.test", DatabaseNamespace: "nekotori", DatabaseCA: caPath,
		ClientCert: clientCertPath, ClientKey: clientKeyPath, DatabaseTimeout: 2 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	if err := db.Health(ctx); err != nil {
		t.Fatalf("initial mTLS health request: %v", err)
	}
	// The server closes an idle connection after 150 ms while the client keeps
	// it pooled. The next claim must recover from that stale pooled socket.
	time.Sleep(300 * time.Millisecond)
	_, found, err := db.ClaimDueReminder(ctx, "0123456789abcdef0123456789abcdef")
	if err != nil || found {
		t.Fatalf("claim after idle connection close found=%v err=%v", found, err)
	}
}

func TestReminderAdapterBindsGuildMemberAndStableRequest(t *testing.T) {
	const guildID, userID, reminderID = "223456789012345678", "323456789012345678", "423456789012345678"
	now := time.Now().UTC().Truncate(time.Millisecond)
	item := nekodbv1.ReminderItem{GuildID: guildID, UserID: userID, ID: reminderID, Text: "drink water",
		PayloadDigest: "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
		DueAt:         now.Add(time.Hour), CreatedAt: now, ExpiresAt: now.Add(31 * 24 * time.Hour), State: "pending"}
	requester := &responseRequester{response: nekodbv1.Response{Version: nekodbv1.Version, OK: true,
		CommandResult: &nekodbv1.CommandResult{Name: "reminder", Kind: "utility.reminder.v1", Reminders: []nekodbv1.ReminderItem{item}}}}
	db, err := newWithRequester("nekotori", requester)
	if err != nil {
		t.Fatal(err)
	}
	items, err := db.ListReminders(context.Background(), guildID, userID, 10)
	if err != nil || len(items) != 1 || items[0].ID != reminderID {
		t.Fatalf("items=%+v err=%v", items, err)
	}
	if requester.request.Operation != "command-execute" || requester.request.Command != "reminder" ||
		requester.request.Namespace != "nekotori" || requester.request.GuildID != guildID || requester.request.UserID != userID ||
		requester.request.ReminderAction != "list" || requester.request.ReminderLimit != 10 {
		t.Fatalf("list request escaped its owner scope: %+v", requester.request)
	}
	changed := item
	changed.UserID = "523456789012345678"
	requester.response.CommandResult.Reminders = []nekodbv1.ReminderItem{changed}
	if _, err := db.ListReminders(context.Background(), guildID, userID, 10); err != ErrInvalidResponse {
		t.Fatalf("cross-member reminder error=%v", err)
	}
}

func TestCreateReminderCarriesAbsoluteDueTimeAndInteractionIdentity(t *testing.T) {
	const guildID, userID, interactionID = "223456789012345678", "323456789012345678", "423456789012345678"
	dueAt := time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)
	requester := &responseRequester{response: nekodbv1.Response{Version: nekodbv1.Version, OK: true,
		CommandResult: &nekodbv1.CommandResult{Name: "reminder", Kind: "utility.reminder.v1"}}}
	db, _ := newWithRequester("nekotori", requester)
	if duplicate, err := db.CreateReminder(context.Background(), guildID, userID, interactionID, "call home", dueAt); err != nil || duplicate {
		t.Fatalf("duplicate=%v err=%v", duplicate, err)
	}
	request := requester.request
	if request.GuildID != guildID || request.UserID != userID || request.ReminderID != interactionID ||
		request.ReminderText != "call home" || request.ReminderDueAt == nil || !request.ReminderDueAt.Equal(dueAt) {
		t.Fatalf("create request lost identity or schedule: %+v", request)
	}
	requester.response.CommandResult.Reminder = &nekodbv1.ReminderItem{}
	if _, err := db.CreateReminder(context.Background(), guildID, userID, interactionID, "call home", dueAt); err != ErrInvalidResponse {
		t.Fatalf("malformed create response error=%v", err)
	}
}
