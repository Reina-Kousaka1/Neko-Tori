// Package config validates Neko-Tori's process configuration without logging
// or printing credential values.
package config

import (
	"errors"
	"net"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
)

var ErrInvalidConfig = errors.New("Neko-Tori configuration is incomplete or invalid")

type LookupEnv func(string) (string, bool)

type Config struct {
	DiscordToken  string
	ApplicationID string
	DatabaseURL   string
	DatabaseName  string
	DatabaseCA    string
	ClientCert    string
	ClientKey     string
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
		DiscordToken:  get("NEKOTORI_DISCORD_TOKEN"),
		ApplicationID: get("NEKOTORI_APPLICATION_ID"),
		DatabaseURL:   get("NEKODB_ENDPOINT"),
		DatabaseName:  get("NEKODB_SERVER_NAME"),
		DatabaseCA:    get("NEKODB_CA_FILE"),
		ClientCert:    get("NEKODB_CLIENT_CERT_FILE"),
		ClientKey:     get("NEKODB_CLIENT_KEY_FILE"),
	}
	if cfg.DiscordToken == "" || strings.ContainsAny(cfg.DiscordToken, " \t\r\n") ||
		!decimalID(cfg.ApplicationID) || cfg.DatabaseName == "" || len(cfg.DatabaseName) > 253 ||
		strings.ContainsAny(cfg.DatabaseName, " \t\r\n") || !filepath.IsAbs(cfg.DatabaseCA) ||
		!filepath.IsAbs(cfg.ClientCert) || !filepath.IsAbs(cfg.ClientKey) {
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
	return cfg, nil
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
