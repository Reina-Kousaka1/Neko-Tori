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
	if cfg.CommandTimeout != 30*time.Second {
		t.Fatalf("default command timeout=%s, want 30s", cfg.CommandTimeout)
	}
}

func TestLoadOptionalGamingCredentials(t *testing.T) {
	values := validEnvironment()
	values["NEKOTORI_FORTNITE_API_KEY"] = "synthetic-fortnite-key"
	values["NEKOTORI_ARENYZE_API_KEY"] = "synthetic-arenyze-key"
	values["NEKOTORI_OSU_CLIENT_ID"] = "synthetic-client-id"
	values["NEKOTORI_OSU_CLIENT_SECRET"] = "synthetic-osu-secret"
	cfg, err := loadValues(values)
	if err != nil || cfg.FortniteAPIKey != "synthetic-fortnite-key" || cfg.ArenyzeAPIKey != "synthetic-arenyze-key" || cfg.OsuClientID != "synthetic-client-id" || cfg.OsuClientSecret != "synthetic-osu-secret" {
		t.Fatalf("optional gaming configuration not loaded: client=%q key-present=%v err=%v", cfg.OsuClientID, cfg.FortniteAPIKey != "", err)
	}
	values["NEKOTORI_FORTNITE_API_KEY_FILE"] = filepath.Join(os.TempDir(), "synthetic-key-file")
	if _, err := loadValues(values); err != ErrInvalidConfig {
		t.Fatalf("conflicting API key sources error=%v", err)
	}
	values = validEnvironment()
	values["NEKOTORI_OSU_CLIENT_ID"] = "id-without-secret"
	if _, err := loadValues(values); err != ErrInvalidConfig {
		t.Fatalf("partial osu credentials error=%v", err)
	}
}

func TestLoadGamingSecretFromProtectedFilePath(t *testing.T) {
	secretPath := filepath.Join(t.TempDir(), "osu-client-secret")
	if err := os.WriteFile(secretPath, []byte("synthetic-osu-secret"), 0o600); err != nil {
		t.Fatal("create synthetic secret fixture")
	}
	values := validEnvironment()
	values["NEKOTORI_OSU_CLIENT_ID"] = "synthetic-client-id"
	values["NEKOTORI_OSU_CLIENT_SECRET_FILE"] = secretPath
	arenyzeSecretPath := filepath.Join(t.TempDir(), "arenyze-api-key")
	if err := os.WriteFile(arenyzeSecretPath, []byte("synthetic-arenyze-key"), 0o600); err != nil {
		t.Fatal("create synthetic Arenyze key fixture")
	}
	values["NEKOTORI_ARENYZE_API_KEY_FILE"] = arenyzeSecretPath
	cfg, err := loadValues(values)
	if err != nil || cfg.OsuClientSecret != "synthetic-osu-secret" || cfg.ArenyzeAPIKey != "synthetic-arenyze-key" {
		t.Fatalf("secret file configuration rejected (secret omitted): err=%v", err)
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
		"command timeout too short":           func(v map[string]string) { v["NEKOTORI_COMMAND_TIMEOUT"] = "500ms" },
		"command timeout too long":            func(v map[string]string) { v["NEKOTORI_COMMAND_TIMEOUT"] = "3m" },
		"invalid command timeout":             func(v map[string]string) { v["NEKOTORI_COMMAND_TIMEOUT"] = "sometime" },
		"invalid command registration toggle": func(v map[string]string) { v["NEKOTORI_REGISTER_SLASH_COMMANDS"] = "sometimes" },
		"invalid slash command guild":         func(v map[string]string) { v["NEKOTORI_SLASH_COMMAND_GUILD_ID"] = "test-guild" },
		"relative key path":                   func(v map[string]string) { v["NEKODB_CLIENT_KEY_FILE"] = "key.pem" },
		"URL user information":                func(v map[string]string) { v["NEKODB_ENDPOINT"] = "tls://user@127.0.0.1:8721" },
		"presence interval too short":         func(v map[string]string) { v["NEKOTORI_PRESENCE_INTERVAL"] = "30s" },
		"presence interval too long":          func(v map[string]string) { v["NEKOTORI_PRESENCE_INTERVAL"] = "25h" },
		"presence activity invalid":           func(v map[string]string) { v["NEKOTORI_PRESENCE_ACTIVITIES"] = "playing:ok|streaming:unsupported" },
		"presence activity list too short":    func(v map[string]string) { v["NEKOTORI_PRESENCE_ACTIVITIES"] = "playing:only one" },
		"presence activity too long": func(v map[string]string) {
			v["NEKOTORI_PRESENCE_ACTIVITIES"] = "playing:" + strings.Repeat("x", 129) + "|watching:valid"
		},
		"invalid presence guild": func(v map[string]string) { v["NEKOTORI_PRESENCE_GUILD_ID"] = "guild-one" },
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

func TestLoadParsesCommandTimeoutSeparatelyFromDatabaseTimeout(t *testing.T) {
	values := validEnvironment()
	values["NEKODB_TIMEOUT"] = "4s"
	values["NEKOTORI_COMMAND_TIMEOUT"] = "45s"
	cfg, err := loadValues(values)
	if err != nil {
		t.Fatal("valid separate database and command timeouts rejected")
	}
	if cfg.DatabaseTimeout != 4*time.Second || cfg.CommandTimeout != 45*time.Second {
		t.Fatalf("database timeout=%s, command timeout=%s", cfg.DatabaseTimeout, cfg.CommandTimeout)
	}
}

func TestLoadParsesOptionalPresenceGuild(t *testing.T) {
	values := validEnvironment()
	values["NEKOTORI_PRESENCE_GUILD_ID"] = "123456789012345678"
	cfg, err := loadValues(values)
	if err != nil || cfg.PresenceGuildID != "123456789012345678" {
		t.Fatalf("presence guild=%q err=%v", cfg.PresenceGuildID, err)
	}
}

func TestLoadParsesOptionalCountingChannel(t *testing.T) {
	values := validEnvironment()
	values["NEKOTORI_COUNTING_CHANNEL_ID"] = "123456789012345678"
	cfg, err := loadValues(values)
	if err != nil || cfg.CountingChannelID != "123456789012345678" {
		t.Fatalf("counting channel=%q err=%v", cfg.CountingChannelID, err)
	}
	values["NEKOTORI_COUNTING_CHANNEL_ID"] = "not-a-channel-id"
	if _, err := loadValues(values); err != ErrInvalidConfig {
		t.Fatalf("invalid counting channel ID error=%v", err)
	}
}

func TestLoadParsesOptionalSuggestionChannel(t *testing.T) {
	values := validEnvironment()
	values["NEKOTORI_SUGGESTION_CHANNEL_ID"] = "123456789012345678"
	cfg, err := loadValues(values)
	if err != nil || cfg.SuggestionChannelID != "123456789012345678" {
		t.Fatalf("suggestion channel=%q err=%v", cfg.SuggestionChannelID, err)
	}
	values["NEKOTORI_SUGGESTION_CHANNEL_ID"] = "not-a-channel-id"
	if _, err := loadValues(values); err != ErrInvalidConfig {
		t.Fatalf("invalid suggestion channel ID error=%v", err)
	}
}

func TestLoadParsesOptionalSlashCommandGuild(t *testing.T) {
	values := validEnvironment()
	values["NEKOTORI_REGISTER_SLASH_COMMANDS"] = "true"
	values["NEKOTORI_SLASH_COMMAND_GUILD_ID"] = "123456789012345678"
	cfg, err := loadValues(values)
	if err != nil || !cfg.RegisterSlashCommands || cfg.SlashCommandGuildID != "123456789012345678" {
		t.Fatalf("slash registration config=%+v err=%v", cfg, err)
	}

	delete(values, "NEKOTORI_SLASH_COMMAND_GUILD_ID")
	cfg, err = loadValues(values)
	if err != nil || cfg.SlashCommandGuildID != "" {
		t.Fatalf("default slash command scope=%q err=%v", cfg.SlashCommandGuildID, err)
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

func TestLoadAutoModEncryptedSpoolRequiresDirectoryAndHexKeyFile(t *testing.T) {
	directory := t.TempDir()
	keyPath := filepath.Join(t.TempDir(), "automod-spool.key")
	if err := os.WriteFile(keyPath, []byte(strings.Repeat("a", 64)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	values := validEnvironment()
	values["NEKOTORI_AUTOMOD_SPOOL_DIRECTORY"] = directory
	values["NEKOTORI_AUTOMOD_SPOOL_KEY_FILE"] = keyPath
	cfg, err := loadValues(values)
	if err != nil || cfg.AutoModSpoolDirectory != directory || len(cfg.AutoModSpoolKey) != 32 {
		t.Fatalf("valid encrypted spool configuration rejected: directory=%q key-bytes=%d err=%v",
			cfg.AutoModSpoolDirectory, len(cfg.AutoModSpoolKey), err)
	}
	tests := map[string]func(*testing.T, map[string]string){
		"directory without key": func(_ *testing.T, v map[string]string) { delete(v, "NEKOTORI_AUTOMOD_SPOOL_KEY_FILE") },
		"relative directory":    func(_ *testing.T, v map[string]string) { v["NEKOTORI_AUTOMOD_SPOOL_DIRECTORY"] = "spool" },
		"relative key path":     func(_ *testing.T, v map[string]string) { v["NEKOTORI_AUTOMOD_SPOOL_KEY_FILE"] = "key" },
		"invalid key bytes": func(t *testing.T, v map[string]string) {
			bad := filepath.Join(t.TempDir(), "bad.key")
			if err := os.WriteFile(bad, []byte(strings.Repeat("z", 64)), 0o600); err != nil {
				t.Fatal(err)
			}
			v["NEKOTORI_AUTOMOD_SPOOL_KEY_FILE"] = bad
		},
	}
	for name, mutate := range tests {
		t.Run(name, func(t *testing.T) {
			candidate := map[string]string{}
			for key, value := range values {
				candidate[key] = value
			}
			mutate(t, candidate)
			if got, err := loadValues(candidate); err != ErrInvalidConfig || !reflect.DeepEqual(got, Config{}) {
				t.Fatalf("invalid spool config accepted: key-bytes=%d err=%v", len(got.AutoModSpoolKey), err)
			}
		})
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

func TestBoundedSecretReaderRejectsSymlink(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "synthetic-secret")
	if err := os.WriteFile(target, []byte("synthetic-secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "secret-link")
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("symlink creation unavailable: %v", err)
	}
	if value, err := readBoundedSecretFile(link, 128); err == nil || value != "" {
		t.Fatalf("secret symlink was accepted: value=%q", value)
	}
}

func TestLoadOptionalLavalinkConfiguration(t *testing.T) {
	values := validEnvironment()
	cfg, err := loadValues(values)
	if err != nil || cfg.LavalinkEnabled {
		t.Fatalf("Lavalink should be disabled when no node is configured: enabled=%v err=%v", cfg.LavalinkEnabled, err)
	}
	values["NEKOTORI_LAVALINK_URL"] = "wss://lavalink.example:443"
	values["NEKOTORI_LAVALINK_PASSWORD"] = "synthetic-lavalink-secret"
	cfg, err = loadValues(values)
	if err != nil || !cfg.LavalinkEnabled || !cfg.LavalinkSecure || cfg.LavalinkAddress != "lavalink.example:443" ||
		cfg.LavalinkPassword != "synthetic-lavalink-secret" {
		t.Fatalf("valid secure Lavalink config rejected: enabled=%v secure=%v address=%q err=%v", cfg.LavalinkEnabled, cfg.LavalinkSecure, cfg.LavalinkAddress, err)
	}
	values["NEKOTORI_LAVALINK_URL"] = "ws://127.0.0.1:2333"
	cfg, err = loadValues(values)
	if err != nil || !cfg.LavalinkEnabled || cfg.LavalinkSecure {
		t.Fatalf("explicit local non-TLS Lavalink config rejected: enabled=%v secure=%v err=%v", cfg.LavalinkEnabled, cfg.LavalinkSecure, err)
	}
}

func TestModmailTranscriptRetentionIsExplicitOptIn(t *testing.T) {
	values := validEnvironment()
	cfg, err := loadValues(values)
	if err != nil || cfg.ModmailTranscriptEnabled {
		t.Fatalf("transcripts should default to disabled: enabled=%v err=%v", cfg.ModmailTranscriptEnabled, err)
	}
	values["NEKOTORI_MODMAIL_TRANSCRIPTS_ENABLED"] = "true"
	cfg, err = loadValues(values)
	if err != nil || !cfg.ModmailTranscriptEnabled {
		t.Fatalf("explicit transcript opt-in rejected: enabled=%v err=%v", cfg.ModmailTranscriptEnabled, err)
	}
	values["NEKOTORI_MODMAIL_TRANSCRIPTS_ENABLED"] = "not-a-bool"
	if cfg, err = loadValues(values); err != ErrInvalidConfig || !reflect.DeepEqual(cfg, Config{}) {
		t.Fatalf("invalid transcript option accepted: cfg=%+v err=%v", cfg, err)
	}
}

func TestModmailDurableQueueIsExplicitOptIn(t *testing.T) {
	values := validEnvironment()
	cfg, err := loadValues(values)
	if err != nil || cfg.ModmailDurableQueueEnabled {
		t.Fatalf("durable Modmail queue should default to disabled: enabled=%v err=%v", cfg.ModmailDurableQueueEnabled, err)
	}
	values["NEKOTORI_MODMAIL_DURABLE_QUEUE_ENABLED"] = "true"
	cfg, err = loadValues(values)
	if err != nil || !cfg.ModmailDurableQueueEnabled {
		t.Fatalf("explicit durable Modmail queue opt-in rejected: enabled=%v err=%v", cfg.ModmailDurableQueueEnabled, err)
	}
	values["NEKOTORI_MODMAIL_DURABLE_QUEUE_ENABLED"] = "not-a-bool"
	if cfg, err = loadValues(values); err != ErrInvalidConfig || !reflect.DeepEqual(cfg, Config{}) {
		t.Fatalf("invalid durable Modmail queue option accepted: cfg=%+v err=%v", cfg, err)
	}
}

func TestLoadRejectsIncompleteOrUnsafeLavalinkConfiguration(t *testing.T) {
	for name, set := range map[string]func(map[string]string){
		"password without endpoint": func(v map[string]string) { v["NEKOTORI_LAVALINK_PASSWORD"] = "synthetic-secret" },
		"endpoint without password": func(v map[string]string) { v["NEKOTORI_LAVALINK_URL"] = "wss://localhost:2333" },
		"both password sources": func(v map[string]string) {
			v["NEKOTORI_LAVALINK_URL"], v["NEKOTORI_LAVALINK_PASSWORD"], v["NEKOTORI_LAVALINK_PASSWORD_FILE"] = "wss://localhost:2333", "env-secret", filepath.Join(os.TempDir(), "password")
		},
		"unsupported scheme": func(v map[string]string) {
			v["NEKOTORI_LAVALINK_URL"], v["NEKOTORI_LAVALINK_PASSWORD"] = "http://localhost:2333", "synthetic-secret"
		},
		"endpoint path": func(v map[string]string) {
			v["NEKOTORI_LAVALINK_URL"], v["NEKOTORI_LAVALINK_PASSWORD"] = "wss://localhost:2333/path", "synthetic-secret"
		},
		"invalid port": func(v map[string]string) {
			v["NEKOTORI_LAVALINK_URL"], v["NEKOTORI_LAVALINK_PASSWORD"] = "wss://localhost:99999", "synthetic-secret"
		},
		"password whitespace": func(v map[string]string) {
			v["NEKOTORI_LAVALINK_URL"], v["NEKOTORI_LAVALINK_PASSWORD"] = "wss://localhost:2333", "secret with spaces"
		},
	} {
		t.Run(name, func(t *testing.T) {
			values := validEnvironment()
			set(values)
			cfg, err := loadValues(values)
			if err != ErrInvalidConfig || !reflect.DeepEqual(cfg, Config{}) {
				t.Fatalf("unsafe Lavalink config returned cfg=%+v err=%v", cfg, err)
			}
		})
	}
}

func TestLoadSupportsBoundedLavalinkPasswordFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "lavalink-password")
	if err := os.WriteFile(path, []byte("synthetic-lavalink-secret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	values := validEnvironment()
	values["NEKOTORI_LAVALINK_URL"] = "wss://lavalink.example:443"
	values["NEKOTORI_LAVALINK_PASSWORD_FILE"] = path
	cfg, err := loadValues(values)
	if err != nil || !cfg.LavalinkEnabled || cfg.LavalinkPassword != "synthetic-lavalink-secret" {
		t.Fatalf("password-file config rejected or misread: enabled=%v err=%v", cfg.LavalinkEnabled, err)
	}
	values["NEKOTORI_LAVALINK_PASSWORD_FILE"] = "relative-password"
	if cfg, err := loadValues(values); err != ErrInvalidConfig || !reflect.DeepEqual(cfg, Config{}) {
		t.Fatal("relative Lavalink password path was accepted")
	}
}

func validEnvironmentWithTokenFile(path string) map[string]string {
	values := validEnvironment()
	values["NEKOTORI_DISCORD_TOKEN_FILE"] = path
	return values
}

func TestControllerClientConfigurationIsOptInAndComplete(t *testing.T) {
	values := validEnvironment()
	if _, err := loadValues(values); err != nil {
		t.Fatalf("controller integration should remain disabled by default: %v", err)
	}
	values["NEKOTORI_NC_ADDRESS"] = "127.0.0.1:9443"
	if _, err := loadValues(values); err != ErrInvalidConfig {
		t.Fatal("partial controller configuration was accepted")
	}
	values["NEKOTORI_NC_SERVER_NAME"] = "nc.test"
	values["NEKOTORI_NC_CA_FILE"] = filepath.Join(os.TempDir(), "nc-ca.pem")
	values["NEKOTORI_NC_CLIENT_CERT_FILE"] = filepath.Join(os.TempDir(), "neko-tori.pem")
	values["NEKOTORI_NC_CLIENT_KEY_FILE"] = filepath.Join(os.TempDir(), "neko-tori-key.pem")
	cfg, err := loadValues(values)
	if err != nil {
		t.Fatalf("valid opt-in controller configuration rejected: %v", err)
	}
	if cfg.NCAddress != "127.0.0.1:9443" || cfg.NCHeartbeatInterval != 10*time.Second {
		t.Fatal("controller config was not retained with its safe default interval")
	}
	values["NEKOTORI_NC_HEARTBEAT_INTERVAL"] = "100ms"
	if _, err = loadValues(values); err != ErrInvalidConfig {
		t.Fatal("unsafe heartbeat interval was accepted")
	}
}
