// Package config validates Neko-Tori's process configuration without logging
// or printing credential values.
package config

import (
	"encoding/hex"
	"errors"
	"io"
	"net"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

var ErrInvalidConfig = errors.New("Neko-Tori configuration is incomplete or invalid")

const maxDiscordTokenFileBytes = 4096
const maxLavalinkPasswordFileBytes = 4096
const maxAutoModSpoolKeyFileBytes = 66
const maxGamingSecretFileBytes = 4096
const defaultPresenceInterval = 120 * time.Second

// DefaultCommandTimeout bounds one Discord command execution independently of
// the shorter NekoDB request timeout.
const DefaultCommandTimeout = 30 * time.Second

var defaultPresenceActivities = []PresenceActivity{
	{Type: "playing", Text: "Playing dress-up, nya~"},
	{Type: "watching", Text: "Watching the snowflakes fall ♡"},
	{Type: "playing", Text: "Exploring the Neko Boutique"},
	{Type: "watching", Text: "Waiting for the Midnight Collection ✧"},
	{Type: "playing", Text: "Polishing my little claws"},
}

type PresenceActivity struct {
	Type string
	Text string
}

type LookupEnv func(string) (string, bool)

type Config struct {
	DiscordToken               string
	ApplicationID              string
	DatabaseURL                string
	DatabaseAddress            string
	DatabaseName               string
	DatabaseNamespace          string
	DatabaseTimeout            time.Duration
	CommandTimeout             time.Duration
	RegisterSlashCommands      bool
	SlashCommandGuildID        string
	ModmailTranscriptEnabled   bool
	ModmailDurableQueueEnabled bool
	DatabaseCA                 string
	ClientCert                 string
	ClientKey                  string
	NCAddress                  string
	NCServerName               string
	NCCAFile                   string
	NCCertFile                 string
	NCKeyFile                  string
	NCHeartbeatInterval        time.Duration
	PresenceInterval           time.Duration
	PresenceActivities         []PresenceActivity
	PresenceGuildID            string
	CountingChannelID          string
	SuggestionChannelID        string
	LavalinkEnabled            bool
	LavalinkAddress            string
	LavalinkPassword           string
	LavalinkSecure             bool
	AutoModSpoolDirectory      string
	AutoModSpoolKey            []byte
	FortniteAPIKey             string
	ArenyzeAPIKey              string
	OsuClientID                string
	OsuClientSecret            string
}

func Load(lookup LookupEnv) (Config, error) {
	if lookup == nil {
		return Config{}, ErrInvalidConfig
	}
	get := func(key string) string {
		value, _ := lookup(key)
		return strings.TrimSpace(value)
	}
	cfg := Config{
		ApplicationID:         get("NEKOTORI_APPLICATION_ID"),
		DatabaseURL:           get("NEKODB_ENDPOINT"),
		DatabaseName:          get("NEKODB_SERVER_NAME"),
		DatabaseNamespace:     get("NEKODB_NAMESPACE"),
		PresenceGuildID:       get("NEKOTORI_PRESENCE_GUILD_ID"),
		CountingChannelID:     get("NEKOTORI_COUNTING_CHANNEL_ID"),
		SuggestionChannelID:   get("NEKOTORI_SUGGESTION_CHANNEL_ID"),
		OsuClientID:           get("NEKOTORI_OSU_CLIENT_ID"),
		SlashCommandGuildID:   get("NEKOTORI_SLASH_COMMAND_GUILD_ID"),
		DatabaseCA:            get("NEKODB_CA_FILE"),
		ClientCert:            get("NEKODB_CLIENT_CERT_FILE"),
		ClientKey:             get("NEKODB_CLIENT_KEY_FILE"),
		AutoModSpoolDirectory: get("NEKOTORI_AUTOMOD_SPOOL_DIRECTORY"),
		PresenceInterval:      defaultPresenceInterval,
		CommandTimeout:        DefaultCommandTimeout,
		PresenceActivities:    append([]PresenceActivity(nil), defaultPresenceActivities...),
	}
	cfg.NCAddress = get("NEKOTORI_NC_ADDRESS")
	cfg.NCServerName = get("NEKOTORI_NC_SERVER_NAME")
	cfg.NCCAFile = get("NEKOTORI_NC_CA_FILE")
	cfg.NCCertFile = get("NEKOTORI_NC_CLIENT_CERT_FILE")
	cfg.NCKeyFile = get("NEKOTORI_NC_CLIENT_KEY_FILE")
	cfg.NCHeartbeatInterval = 10 * time.Second
	ncValues := []string{cfg.NCAddress, cfg.NCServerName, cfg.NCCAFile, cfg.NCCertFile, cfg.NCKeyFile}
	ncConfigured := 0
	for _, v := range ncValues {
		if v != "" {
			ncConfigured++
		}
	}
	if ncConfigured != 0 && ncConfigured != len(ncValues) {
		return Config{}, ErrInvalidConfig
	}
	if ncConfigured == len(ncValues) {
		if !filepath.IsAbs(cfg.NCCAFile) || !filepath.IsAbs(cfg.NCCertFile) || !filepath.IsAbs(cfg.NCKeyFile) {
			return Config{}, ErrInvalidConfig
		}
		host, port, splitErr := net.SplitHostPort(cfg.NCAddress)
		portNumber, portErr := strconv.Atoi(port)
		if splitErr != nil || host == "" || portErr != nil || portNumber < 1 || portNumber > 65535 {
			return Config{}, ErrInvalidConfig
		}
		if cfg.NCServerName == "" || len(cfg.NCServerName) > 253 || strings.ContainsAny(cfg.NCServerName, "* \t\r\n") {
			return Config{}, ErrInvalidConfig
		}
		if raw := get("NEKOTORI_NC_HEARTBEAT_INTERVAL"); raw != "" {
			d, err := time.ParseDuration(raw)
			if err != nil || d < time.Second || d > time.Minute {
				return Config{}, ErrInvalidConfig
			}
			cfg.NCHeartbeatInterval = d
		}
	}
	var secretErr error
	cfg.FortniteAPIKey, secretErr = configuredSecret(get, "NEKOTORI_FORTNITE_API_KEY", "NEKOTORI_FORTNITE_API_KEY_FILE")
	if secretErr != nil {
		return Config{}, ErrInvalidConfig
	}
	cfg.ArenyzeAPIKey, secretErr = configuredSecret(get, "NEKOTORI_ARENYZE_API_KEY", "NEKOTORI_ARENYZE_API_KEY_FILE")
	if secretErr != nil {
		return Config{}, ErrInvalidConfig
	}
	cfg.OsuClientSecret, secretErr = configuredSecret(get, "NEKOTORI_OSU_CLIENT_SECRET", "NEKOTORI_OSU_CLIENT_SECRET_FILE")
	if secretErr != nil || (cfg.OsuClientID == "") != (cfg.OsuClientSecret == "") ||
		len(cfg.OsuClientID) > 128 || strings.ContainsAny(cfg.OsuClientID, " \t\r\n") {
		return Config{}, ErrInvalidConfig
	}
	if interval := get("NEKOTORI_PRESENCE_INTERVAL"); interval != "" {
		parsed, err := time.ParseDuration(interval)
		if err != nil || parsed < defaultPresenceInterval || parsed > 24*time.Hour {
			return Config{}, ErrInvalidConfig
		}
		cfg.PresenceInterval = parsed
	}
	if entries := get("NEKOTORI_PRESENCE_ACTIVITIES"); entries != "" {
		activities, err := parsePresenceActivities(entries)
		if err != nil {
			return Config{}, ErrInvalidConfig
		}
		cfg.PresenceActivities = activities
	}
	tokenEnv, tokenFile := get("NEKOTORI_DISCORD_TOKEN"), get("NEKOTORI_DISCORD_TOKEN_FILE")
	if tokenEnv != "" && tokenFile != "" {
		return Config{}, ErrInvalidConfig
	}
	if tokenEnv != "" {
		cfg.DiscordToken = tokenEnv
	} else if tokenFile != "" {
		if !filepath.IsAbs(tokenFile) {
			return Config{}, ErrInvalidConfig
		}
		token, err := readTokenFile(tokenFile)
		if err != nil {
			return Config{}, ErrInvalidConfig
		}
		cfg.DiscordToken = token
	}
	registerCommands := get("NEKOTORI_REGISTER_SLASH_COMMANDS")
	if registerCommands != "" {
		parsed, err := strconv.ParseBool(registerCommands)
		if err != nil {
			return Config{}, ErrInvalidConfig
		}
		cfg.RegisterSlashCommands = parsed
	}
	if transcriptEnabled := get("NEKOTORI_MODMAIL_TRANSCRIPTS_ENABLED"); transcriptEnabled != "" {
		parsed, err := strconv.ParseBool(transcriptEnabled)
		if err != nil {
			return Config{}, ErrInvalidConfig
		}
		cfg.ModmailTranscriptEnabled = parsed
	}
	if queueEnabled := get("NEKOTORI_MODMAIL_DURABLE_QUEUE_ENABLED"); queueEnabled != "" {
		parsed, err := strconv.ParseBool(queueEnabled)
		if err != nil {
			return Config{}, ErrInvalidConfig
		}
		cfg.ModmailDurableQueueEnabled = parsed
	}
	autoModSpoolKeyFile := get("NEKOTORI_AUTOMOD_SPOOL_KEY_FILE")
	if (cfg.AutoModSpoolDirectory == "") != (autoModSpoolKeyFile == "") {
		return Config{}, ErrInvalidConfig
	}
	if cfg.AutoModSpoolDirectory != "" {
		if !filepath.IsAbs(cfg.AutoModSpoolDirectory) || !filepath.IsAbs(autoModSpoolKeyFile) {
			return Config{}, ErrInvalidConfig
		}
		encoded, err := readBoundedSecretFile(autoModSpoolKeyFile, maxAutoModSpoolKeyFileBytes)
		if err != nil || len(encoded) != 64 {
			return Config{}, ErrInvalidConfig
		}
		cfg.AutoModSpoolKey, err = hex.DecodeString(encoded)
		if err != nil || len(cfg.AutoModSpoolKey) != 32 {
			return Config{}, ErrInvalidConfig
		}
	}
	lavalinkURL, lavalinkPassword, lavalinkPasswordFile := get("NEKOTORI_LAVALINK_URL"),
		get("NEKOTORI_LAVALINK_PASSWORD"), get("NEKOTORI_LAVALINK_PASSWORD_FILE")
	if lavalinkURL == "" {
		if lavalinkPassword != "" || lavalinkPasswordFile != "" {
			return Config{}, ErrInvalidConfig
		}
	} else {
		if (lavalinkPassword == "") == (lavalinkPasswordFile == "") ||
			(lavalinkPassword != "" && strings.ContainsAny(lavalinkPassword, " \t\r\n")) {
			return Config{}, ErrInvalidConfig
		}
		parsed, err := url.Parse(lavalinkURL)
		if err != nil || parsed == nil || (parsed.Scheme != "ws" && parsed.Scheme != "wss") ||
			parsed.Host == "" || parsed.User != nil || parsed.Path != "" || parsed.RawQuery != "" || parsed.Fragment != "" {
			return Config{}, ErrInvalidConfig
		}
		host, port, splitErr := net.SplitHostPort(parsed.Host)
		portNumber, portErr := strconv.Atoi(port)
		if splitErr != nil || host == "" || portErr != nil || portNumber < 1 || portNumber > 65535 {
			return Config{}, ErrInvalidConfig
		}
		if lavalinkPasswordFile != "" {
			if !filepath.IsAbs(lavalinkPasswordFile) {
				return Config{}, ErrInvalidConfig
			}
			lavalinkPassword, err = readBoundedSecretFile(lavalinkPasswordFile, maxLavalinkPasswordFileBytes)
			if err != nil {
				return Config{}, ErrInvalidConfig
			}
		}
		if lavalinkPassword == "" || strings.ContainsAny(lavalinkPassword, " \t\r\n") {
			return Config{}, ErrInvalidConfig
		}
		cfg.LavalinkEnabled, cfg.LavalinkAddress, cfg.LavalinkPassword = true, parsed.Host, lavalinkPassword
		cfg.LavalinkSecure = parsed.Scheme == "wss"
	}
	timeout := get("NEKODB_TIMEOUT")
	if timeout == "" {
		cfg.DatabaseTimeout = 5 * time.Second
	} else if parsed, err := time.ParseDuration(timeout); err == nil && parsed >= 100*time.Millisecond && parsed <= 2*time.Minute {
		cfg.DatabaseTimeout = parsed
	} else {
		return Config{}, ErrInvalidConfig
	}
	commandTimeout := get("NEKOTORI_COMMAND_TIMEOUT")
	if commandTimeout != "" {
		parsed, err := time.ParseDuration(commandTimeout)
		if err != nil || parsed < time.Second || parsed > 2*time.Minute {
			return Config{}, ErrInvalidConfig
		}
		cfg.CommandTimeout = parsed
	}
	if cfg.DiscordToken == "" || strings.ContainsAny(cfg.DiscordToken, " \t\r\n") ||
		!decimalID(cfg.ApplicationID) || cfg.DatabaseName == "" || len(cfg.DatabaseName) > 253 ||
		(cfg.PresenceGuildID != "" && !decimalID(cfg.PresenceGuildID)) ||
		(cfg.CountingChannelID != "" && !decimalID(cfg.CountingChannelID)) ||
		(cfg.SuggestionChannelID != "" && !decimalID(cfg.SuggestionChannelID)) ||
		(cfg.SlashCommandGuildID != "" && !decimalID(cfg.SlashCommandGuildID)) ||
		strings.ContainsAny(cfg.DatabaseName, " \t\r\n") || !filepath.IsAbs(cfg.DatabaseCA) ||
		!validNamespace(cfg.DatabaseNamespace) || !filepath.IsAbs(cfg.ClientCert) || !filepath.IsAbs(cfg.ClientKey) {
		return Config{}, ErrInvalidConfig
	}
	endpoint, err := url.Parse(cfg.DatabaseURL)
	if err != nil || endpoint == nil || endpoint.Scheme != "tls" || endpoint.Host == "" || endpoint.User != nil ||
		endpoint.Path != "" || endpoint.RawQuery != "" || endpoint.Fragment != "" {
		return Config{}, ErrInvalidConfig
	}
	host, port, err := net.SplitHostPort(endpoint.Host)
	portNumber, portErr := strconv.Atoi(port)
	if err != nil || host == "" || portErr != nil || portNumber < 1 || portNumber > 65535 {
		return Config{}, ErrInvalidConfig
	}
	cfg.DatabaseAddress = endpoint.Host
	return cfg, nil
}

func configuredSecret(get func(string) string, envName, fileName string) (string, error) {
	envValue, filePath := get(envName), get(fileName)
	if envValue != "" && filePath != "" {
		return "", ErrInvalidConfig
	}
	if envValue != "" {
		if len(envValue) > maxGamingSecretFileBytes || strings.ContainsAny(envValue, "\r\n") {
			return "", ErrInvalidConfig
		}
		return envValue, nil
	}
	if filePath == "" {
		return "", nil
	}
	if !filepath.IsAbs(filePath) {
		return "", ErrInvalidConfig
	}
	return readBoundedSecretFile(filePath, maxGamingSecretFileBytes)
}

func parsePresenceActivities(raw string) ([]PresenceActivity, error) {
	entries := strings.Split(raw, "|")
	if len(entries) < 2 || len(entries) > 16 {
		return nil, ErrInvalidConfig
	}
	activities := make([]PresenceActivity, 0, len(entries))
	for _, entry := range entries {
		kind, text, found := strings.Cut(strings.TrimSpace(entry), ":")
		kind, text = strings.ToLower(strings.TrimSpace(kind)), strings.TrimSpace(text)
		if !found || (kind != "playing" && kind != "watching" && kind != "listening") ||
			text == "" || len([]rune(text)) > 128 || strings.ContainsAny(text, "\r\n") {
			return nil, ErrInvalidConfig
		}
		activities = append(activities, PresenceActivity{Type: kind, Text: text})
	}
	return activities, nil
}

func readTokenFile(path string) (string, error) {
	return readBoundedSecretFile(path, maxDiscordTokenFileBytes)
}

func readBoundedSecretFile(path string, limit int) (string, error) {
	file, err := openBoundedSecretFile(path)
	if err != nil {
		return "", ErrInvalidConfig
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, int64(limit+1)))
	if err != nil || len(data) == 0 || len(data) > limit {
		clear(data)
		return "", ErrInvalidConfig
	}
	token := strings.TrimSpace(string(data))
	clear(data)
	if token == "" || strings.ContainsAny(token, " \t\r\n") {
		return "", ErrInvalidConfig
	}
	return token, nil
}

func validNamespace(value string) bool {
	if value == "" || len(value) > 64 {
		return false
	}
	for i, ch := range value {
		valid := ch >= 'A' && ch <= 'Z' || ch >= 'a' && ch <= 'z' || ch >= '0' && ch <= '9' ||
			ch == '_' || ch == '-' || ch == '.'
		if !valid || (i == 0 && !(ch >= 'A' && ch <= 'Z' || ch >= 'a' && ch <= 'z' || ch >= '0' && ch <= '9')) {
			return false
		}
	}
	return true
}

func decimalID(value string) bool {
	if value == "" || len(value) > 20 {
		return false
	}
	for _, ch := range value {
		if ch < '0' || ch > '9' {
			return false
		}
	}
	return true
}
