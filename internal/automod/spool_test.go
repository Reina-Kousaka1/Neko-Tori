package automod

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Reina-Kousaka1/NekoDB/protocol/v1"
)

func TestSpoolPublicationDoesNotReplaceExistingRecord(t *testing.T) {
	directory := t.TempDir()
	tempPath := filepath.Join(directory, "pending.tmp")
	destination := filepath.Join(directory, "event.sealed")
	if err := os.WriteFile(tempPath, []byte("new record"), 0o600); err != nil {
		t.Fatal("write temporary record:", err)
	}
	if err := os.WriteFile(destination, []byte("existing record"), 0o600); err != nil {
		t.Fatal("write existing record:", err)
	}
	if err := publishSpoolRecord(tempPath, destination); !errors.Is(err, os.ErrExist) {
		t.Fatalf("publish over existing record error=%v, want os.ErrExist", err)
	}
	got, err := os.ReadFile(destination)
	if err != nil || string(got) != "existing record" {
		t.Fatalf("existing record changed to %q, err=%v", got, err)
	}
	if err := os.Remove(destination); err != nil {
		t.Fatal("remove existing record:", err)
	}
	if err := publishSpoolRecord(tempPath, destination); err != nil {
		t.Fatal("publish new record:", err)
	}
	got, err = os.ReadFile(destination)
	if err != nil || string(got) != "new record" {
		t.Fatalf("published record=%q, err=%v", got, err)
	}
}

func TestSpoolLockIsExclusiveAcrossProcesses(t *testing.T) {
	directory := t.TempDir()
	if err := os.Chmod(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	key := []byte("0123456789abcdef0123456789abcdef")
	spool, err := OpenSpool(directory, key)
	if err != nil {
		t.Fatal("open owning spool:", err)
	}
	defer spool.Close()

	command := exec.Command(os.Args[0], "-test.run=^TestSpoolLockSubprocessHelper$")
	command.Env = append(os.Environ(), "NEKOTORI_TEST_SPOOL_LOCK_DIRECTORY="+directory)
	output, err := command.CombinedOutput()
	if err != nil || !strings.Contains(string(output), "PASS") {
		t.Fatalf("second process did not complete its lock check: err=%v output=%q", err, output)
	}
}

func TestSpoolLockSubprocessHelper(t *testing.T) {
	directory := os.Getenv("NEKOTORI_TEST_SPOOL_LOCK_DIRECTORY")
	if directory == "" {
		return
	}
	if _, err := OpenSpool(directory, []byte("0123456789abcdef0123456789abcdef")); err == nil ||
		!strings.Contains(err.Error(), "already in use") {
		t.Fatalf("second process did not receive a busy-spool error: %v", err)
	}
}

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
	defer spool.Close()
	event := v1.AutoModEvent{GuildID: "123456789012345678", MessageID: "223456789012345678",
		ChannelID: "323456789012345678", UserID: "423456789012345678", RuleID: "invite-link",
		ObservedAt: time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)}
	if err := spool.Save(event); err != nil {
		t.Fatal("save event:", err)
	}
	if err := spool.Save(event); err != nil {
		t.Fatal("idempotent save:", err)
	}
	sealed, err := os.ReadFile(filepath.Join(directory, spoolName(event)))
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
	defer spool.Close()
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
	defer spool.Close()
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
	t.Cleanup(spool.Close)
	event := v1.AutoModEvent{GuildID: "123456789012345678", MessageID: "223456789012345678",
		ChannelID: "323456789012345678", UserID: "423456789012345678", RuleID: "invite-link", ObservedAt: time.Now().UTC()}
	if err := spool.Save(event); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(directory, spoolName(event))
	spool.Close()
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
	defer spool.Close()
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
	defer spool.Close()
	pending, err := spool.Pending()
	if err != nil || len(pending) != 1 || !sameDetection(pending[0], event) {
		t.Fatalf("recovered events=%+v err=%v", pending, err)
	}
}
