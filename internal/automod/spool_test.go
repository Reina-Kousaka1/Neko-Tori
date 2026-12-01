package automod

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Reina-Kousaka1/NekoDB/protocol/v1"
)

func TestEncryptedSpoolSurvivesReopenAndAcknowledgesOnlyAfterWrite(t *testing.T) {
	directory := t.TempDir()
	if err := os.Chmod(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	key := []byte("0123456789abcdef0123456789abcdef")
	spool, err := OpenSpool(directory, key)
	if err != nil {
		t.Fatal("open spool:", err)
	}
	event := v1.AutoModEvent{GuildID: "123456789012345678", MessageID: "223456789012345678",
		ChannelID: "323456789012345678", UserID: "423456789012345678", RuleID: "invite-link",
		ObservedAt: time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)}
	if err := spool.Save(event); err != nil {
		t.Fatal("save event:", err)
	}
	if err := spool.Save(event); err != nil {
		t.Fatal("idempotent save:", err)
	}
	entries, err := os.ReadDir(directory)
	if err != nil || len(entries) != 1 {
		t.Fatalf("spool files=%d err=%v", len(entries), err)
	}
	sealed, err := os.ReadFile(filepath.Join(directory, entries[0].Name()))
	if err != nil {
		t.Fatal("read sealed event:", err)
	}
	for _, privateValue := range []string{event.GuildID, event.UserID, event.MessageID, event.RuleID} {
		if strings.Contains(string(sealed), privateValue) {
			t.Fatalf("spool contains plaintext field %q", privateValue)
		}
	}
	spool.Close()
	spool, err = OpenSpool(directory, key)
	if err != nil {
		t.Fatal("reopen spool:", err)
	}
	store := &memoryStore{}
	service, err := NewWithSpool(store, spool)
	if err != nil {
		t.Fatal("create service:", err)
	}
	if err := service.replaySpool(context.Background()); err != nil {
		t.Fatal("replay event:", err)
	}
	if len(store.events) != 1 || store.events[0].MessageID != event.MessageID || service.Pending() != 0 {
		t.Fatalf("replayed event=%+v pending=%d", store.events, service.Pending())
	}
}

func TestSpoolPersistsFailedDatabaseDetectionAndReplaysAfterRecovery(t *testing.T) {
	directory := t.TempDir()
	if err := os.Chmod(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	spool, err := OpenSpool(directory, []byte("0123456789abcdef0123456789abcdef"))
	if err != nil {
		t.Fatal(err)
	}
	store := &memoryStore{config: v1.AutoModConfig{GuildID: "123456789012345678", Enabled: true,
		Rules: []v1.AutoModRule{{ID: "invite-link", Enabled: true, Threshold: 1}}},
		writeFailures: map[string]int{"invite-link": writeAttempts}}
	service, err := NewWithSpool(store, spool)
	if err != nil {
		t.Fatal(err)
	}
	message := testMessage("111111111111111111", "https://discord.gg/synthetic", 0)
	if err := service.Process(context.Background(), message); err != nil {
		t.Fatalf("durable spool should accept the failed database write: %v", err)
	}
	if service.Pending() != 1 || len(store.events) != 0 {
		t.Fatalf("pending=%d database-events=%d", service.Pending(), len(store.events))
	}
	if err := service.replaySpool(context.Background()); err != nil {
		t.Fatal("replay after recovery:", err)
	}
	if service.Pending() != 0 || len(store.events) != 1 || store.events[0].MessageID != message.MessageID {
		t.Fatalf("pending=%d database-events=%+v", service.Pending(), store.events)
	}
}

func TestSpoolRejectsTamperingAndWrongKey(t *testing.T) {
	directory := t.TempDir()
	if err := os.Chmod(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	key := []byte("0123456789abcdef0123456789abcdef")
	spool, err := OpenSpool(directory, key)
	if err != nil {
		t.Fatal(err)
	}
	event := v1.AutoModEvent{GuildID: "123456789012345678", MessageID: "223456789012345678",
		ChannelID: "323456789012345678", UserID: "423456789012345678", RuleID: "invite-link", ObservedAt: time.Now().UTC()}
	if err := spool.Save(event); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(directory)
	if err != nil || len(entries) != 1 {
		t.Fatalf("entries=%d err=%v", len(entries), err)
	}
	path := filepath.Join(directory, entries[0].Name())
	if _, err := OpenSpool(directory, []byte("abcdef0123456789abcdef0123456789")); err == nil {
		t.Fatal("wrong key was accepted")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	data[len(data)-1] ^= 0x80
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	spool.Close()
	if _, err := OpenSpool(directory, key); err == nil {
		t.Fatal("tampered spool was accepted")
	}
	if err := os.WriteFile(path, []byte("NTAUTO1\x00truncated"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenSpool(directory, []byte("abcdef0123456789abcdef0123456789")); err == nil {
		t.Fatal("truncated record was accepted")
	}
}

func TestSpoolRecoversCompleteInterruptedPublication(t *testing.T) {
	directory := t.TempDir()
	if err := os.Chmod(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	key := []byte("0123456789abcdef0123456789abcdef")
	spool, err := OpenSpool(directory, key)
	if err != nil {
		t.Fatal(err)
	}
	event := v1.AutoModEvent{GuildID: "123456789012345678", MessageID: "223456789012345678",
		ChannelID: "323456789012345678", UserID: "423456789012345678", RuleID: "invite-link", ObservedAt: time.Now().UTC()}
	if err := spool.Save(event); err != nil {
		t.Fatal("save event:", err)
	}
	finalName := spoolName(event)
	tempName, err := randomSpoolTempName(finalName)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(filepath.Join(directory, finalName), filepath.Join(directory, tempName)); err != nil {
		t.Fatal("simulate interrupted publish:", err)
	}
	spool.Close()
	spool, err = OpenSpool(directory, key)
	if err != nil {
		t.Fatal("recover interrupted publish:", err)
	}
	pending, err := spool.Pending()
	if err != nil || len(pending) != 1 || !sameDetection(pending[0], event) {
		t.Fatalf("recovered events=%+v err=%v", pending, err)
	}
}
