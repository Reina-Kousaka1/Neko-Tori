package config

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func validEnvironment() map[string]string {
	return map[string]string{
		"NEKOTORI_DISCORD_TOKEN":  "synthetic-token",
		"NEKOTORI_APPLICATION_ID": "123456789012345678",
		"NEKODB_ENDPOINT":         "tls://127.0.0.1:8721",
		"NEKODB_SERVER_NAME":      "nekodb.local",
		"NEKODB_NAMESPACE":        "nekotori",
		"NEKODB_CA_FILE":          filepath.Join(os.TempDir(), "nekotori-test-ca.pem"),
		"NEKODB_CLIENT_CERT_FILE": filepath.Join(os.TempDir(), "nekotori-test-client.pem"),
		"NEKODB_CLIENT_KEY_FILE":  filepath.Join(os.TempDir(), "nekotori-test-client-key.pem"),
	}
}

func loadValues(values map[string]string) (Config, error) {
	return Load(func(key string) (string, bool) {
		value, ok := values[key]
		return value, ok
	})
}

func TestLoadValidConfiguration(t *testing.T) {
	cfg, err := loadValues(validEnvironment())
	if err != nil {
		t.Fatal("valid synthetic configuration rejected")
	}
	if cfg.ApplicationID != "123456789012345678" || cfg.DatabaseName != "nekodb.local" || cfg.DatabaseNamespace != "nekotori" || cfg.DatabaseTimeout.String() != "5s" {
		t.Fatalf("unexpected non-secret configuration: app=%q database=%q", cfg.ApplicationID, cfg.DatabaseName)
	}
	if cfg.PresenceInterval != 120*time.Second || len(cfg.PresenceActivities) < 2 {
		t.Fatalf("default presence config interval=%s activities=%d", cfg.PresenceInterval, len(cfg.PresenceActivities))
	}
}

func TestLoadRejectsInvalidConfigurationWithoutReturningPartialValues(t *testing.T) {
	tests := map[string]func(map[string]string){
		"missing token":                       func(v map[string]string) { delete(v, "NEKOTORI_DISCORD_TOKEN") },
		"malformed application id":            func(v map[string]string) { v["NEKOTORI_APPLICATION_ID"] = "12x" },
		"plaintext endpoint":                  func(v map[string]string) { v["NEKODB_ENDPOINT"] = "tcp://127.0.0.1:8721" },
		"invalid port":                        func(v map[string]string) { v["NEKODB_ENDPOINT"] = "tls://127.0.0.1:99999" },
		"missing server name":                 func(v map[string]string) { v["NEKODB_SERVER_NAME"] = "" },
		"missing namespace":                   func(v map[string]string) { v["NEKODB_NAMESPACE"] = "" },
		"invalid namespace":                   func(v map[string]string) { v["NEKODB_NAMESPACE"] = "../other" },
		"invalid timeout":                     func(v map[string]string) { v["NEKODB_TIMEOUT"] = "0s" },
		"invalid command registration toggle": func(v map[string]string) { v["NEKOTORI_REGISTER_SLASH_COMMANDS"] = "sometimes" },
		"relative key path":                   func(v map[string]string) { v["NEKODB_CLIENT_KEY_FILE"] = "key.pem" },
		"URL user information":                func(v map[string]string) { v["NEKODB_ENDPOINT"] = "tls://user@127.0.0.1:8721" },
		"presence interval too short":         func(v map[string]string) { v["NEKOTORI_PRESENCE_INTERVAL"] = "30s" },
		"presence interval too long":          func(v map[string]string) { v["NEKOTORI_PRESENCE_INTERVAL"] = "25h" },
		"presence activity invalid":           func(v map[string]string) { v["NEKOTORI_PRESENCE_ACTIVITIES"] = "playing:ok|streaming:unsupported" },
		"presence activity list too short":    func(v map[string]string) { v["NEKOTORI_PRESENCE_ACTIVITIES"] = "playing:only one" },
		"presence activity too long": func(v map[string]string) {
			v["NEKOTORI_PRESENCE_ACTIVITIES"] = "playing:" + strings.Repeat("x", 129) + "|watching:valid"
		},
	}
	for name, mutate := range tests {
		t.Run(name, func(t *testing.T) {
			values := validEnvironment()
			mutate(values)
			cfg, err := loadValues(values)
			if err != ErrInvalidConfig {
				t.Fatalf("expected generic configuration error, got %v", err)
			}
			if !reflect.DeepEqual(cfg, Config{}) {
				t.Fatal("invalid configuration returned partially populated values")
			}
		})
	}
}

func TestLoadParsesTypedPresenceRotation(t *testing.T) {
	values := validEnvironment()
	values["NEKOTORI_PRESENCE_INTERVAL"] = "2m30s"
	values["NEKOTORI_PRESENCE_ACTIVITIES"] = " playing:Tea time |watching:the moon ♡|listening:soft bells "
	cfg, err := loadValues(values)
	if err != nil {
		t.Fatal("valid presence rotation rejected")
	}
	if cfg.PresenceInterval != 150*time.Second || len(cfg.PresenceActivities) != 3 ||
		cfg.PresenceActivities[0] != (PresenceActivity{Type: "playing", Text: "Tea time"}) ||
		cfg.PresenceActivities[2].Type != "listening" {
		t.Fatalf("parsed presence config=%+v", cfg)
	}
}

func TestLoadRejectsNilEnvironmentLookup(t *testing.T) {
	if cfg, err := Load(nil); err != ErrInvalidConfig || !reflect.DeepEqual(cfg, Config{}) {
		t.Fatalf("Load(nil) returned config=%+v err=%v", cfg, err)
	}
}

func TestLoadSupportsBoundedDiscordTokenFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "discord-token")
	if err := os.WriteFile(path, []byte("synthetic-file-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	values := validEnvironment()
	delete(values, "NEKOTORI_DISCORD_TOKEN")
	values["NEKOTORI_DISCORD_TOKEN_FILE"] = path
	cfg, err := loadValues(values)
	if err != nil || cfg.DiscordToken != "synthetic-file-token" {
		t.Fatalf("token-file configuration rejected or misread: err=%v", err)
	}
	if cfg, err := loadValues(validEnvironmentWithTokenFile(path)); err != ErrInvalidConfig || !reflect.DeepEqual(cfg, Config{}) {
		t.Fatal("simultaneous token sources were not rejected without partial config")
	}
	values["NEKOTORI_DISCORD_TOKEN_FILE"] = "relative-token"
	if cfg, err := loadValues(values); err != ErrInvalidConfig || !reflect.DeepEqual(cfg, Config{}) {
		t.Fatal("relative token file path was accepted")
	}
	values["NEKOTORI_DISCORD_TOKEN_FILE"] = filepath.Join(t.TempDir(), "missing-token")
	if cfg, err := loadValues(values); err != ErrInvalidConfig || !reflect.DeepEqual(cfg, Config{}) {
		t.Fatal("missing token file was accepted")
	}
	oversized := filepath.Join(t.TempDir(), "oversized-token")
	if err := os.WriteFile(oversized, make([]byte, maxDiscordTokenFileBytes+1), 0o600); err != nil {
		t.Fatal(err)
	}
	values["NEKOTORI_DISCORD_TOKEN_FILE"] = oversized
	if cfg, err := loadValues(values); err != ErrInvalidConfig || !reflect.DeepEqual(cfg, Config{}) {
		t.Fatal("oversized token file was accepted")
	}
}

func validEnvironmentWithTokenFile(path string) map[string]string {
	values := validEnvironment()
	values["NEKOTORI_DISCORD_TOKEN_FILE"] = path
	return values
}
