// Package gaming contains bounded, read-only adapters for public game-stat APIs.
package gaming

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	maxResponseBytes = 1 << 20
	requestTimeout   = 8 * time.Second
)

var (
	ErrInvalidPlayer = errors.New("invalid player identifier")
	ErrUnavailable   = errors.New("supported public stats API unavailable")
	ErrNotConfigured = errors.New("stats provider is not configured")
)

type Metric struct{ Name, Value string }

type Profile struct {
	Game, Player, Source string
	Metrics              []Metric
}

// Service retrieves real player data. It never stores profiles or statistics.
type Service struct {
	client          *http.Client
	fortniteAPIKey  string
	arenyzeAPIKey   string
	osuClientID     string
	osuClientSecret string
	osuMu           sync.Mutex
	osuToken        string
	osuTokenExpiry  time.Time
	baseURLs        map[string]string
}

func New(fortniteAPIKey, osuClientID, osuClientSecret string, arenyzeAPIKey ...string) *Service {
	return NewWithClient(fortniteAPIKey, osuClientID, osuClientSecret, &http.Client{Timeout: requestTimeout}, arenyzeAPIKey...)
}

// NewWithClient permits deterministic HTTP tests; production callers should use New.
func NewWithClient(fortniteAPIKey, osuClientID, osuClientSecret string, client *http.Client, arenyzeAPIKey ...string) *Service {
	if client == nil {
		client = &http.Client{Timeout: requestTimeout}
	}
	// Provider requests may carry API credentials. Never forward them through an
	// HTTP redirect to a different endpoint.
	clientCopy := *client
	clientCopy.CheckRedirect = func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}
	key := ""
	if len(arenyzeAPIKey) > 0 {
		key = arenyzeAPIKey[0]
	}
	return &Service{client: &clientCopy, fortniteAPIKey: fortniteAPIKey, arenyzeAPIKey: key, osuClientID: osuClientID,
		osuClientSecret: osuClientSecret, baseURLs: map[string]string{
			"fortnite": "https://fortnite-api.com", "overwatch": "https://overfast-api.tekrop.fr",
			"rainbow": "https://public-api.arenyze.com",
			"osu":     "https://osu.ppy.sh",
		}}
}

func (s *Service) Lookup(ctx context.Context, game, player string) (Profile, error) {
	player = strings.TrimSpace(player)
	if ctx == nil || player == "" || len([]rune(player)) > 80 || strings.ContainsAny(player, "\r\n\x00") {
		return Profile{}, ErrInvalidPlayer
	}
	switch game {
	case "fortnite":
		return s.fortnite(ctx, player)
	case "overwatch":
		return s.overwatch(ctx, player)
	case "rainbow":
		return s.rainbow(ctx, player, "uplay")
	case "osu":
		return s.osu(ctx, player)
	case "valorant":
		return Profile{}, ErrUnavailable
	default:
		return Profile{}, ErrUnavailable
	}
}

// LookupRainbow resolves a public R6 player profile on the requested platform.
func (s *Service) LookupRainbow(ctx context.Context, player, platform string) (Profile, error) {
	player = strings.TrimSpace(player)
	if ctx == nil || player == "" || len([]rune(player)) > 80 || strings.ContainsAny(player, "\r\n\x00") {
		return Profile{}, ErrInvalidPlayer
	}
	switch platform {
	case "pc", "uplay":
		platform = "uplay"
	case "playstation", "psn":
		platform = "psn"
	case "xbox", "xbl":
		platform = "xbl"
	default:
		return Profile{}, ErrInvalidPlayer
	}
	return s.rainbow(ctx, player, platform)
}

func (s *Service) rainbow(ctx context.Context, player, platform string) (Profile, error) {
	if s.arenyzeAPIKey == "" {
		return Profile{}, ErrNotConfigured
	}
	query := url.Values{"nameOnPlatform": {player}, "platformType": {platform}}
	endpoint := s.baseURLs["rainbow"] + "/r6/api/v2/profile?" + query.Encode()
	var payload map[string]any
	if err := s.getJSON(ctx, endpoint, map[string]string{"api-key": s.arenyzeAPIKey}, &payload); err != nil {
		return Profile{}, err
	}
	metrics := []Metric{}
	if account, ok := payload["account"].(map[string]any); ok {
		if level := scalar(account["level"]); level != "" {
			metrics = append(metrics, Metric{"Account level", level})
		}
	}
	if stats, ok := payload["stats"].(map[string]any); ok {
		metrics = append(metrics, r6Metrics(stats, 0)...)
	}
	if seasons, ok := payload["seasons"].(map[string]any); ok {
		metrics = append(metrics, r6Metrics(seasons, 0)...)
	}
	metrics = dedupeMetrics(metrics, 10)
	if len(metrics) == 0 {
		return Profile{}, ErrNoPublicStats
	}
	name := player
	if account, ok := payload["player"].(map[string]any); ok {
		if actual := scalar(account["nameOnPlatform"]); actual != "" {
			name = actual
		}
	}
	platformLabel := map[string]string{"uplay": "PC", "psn": "PlayStation", "xbl": "Xbox"}[platform]
	return Profile{"Rainbow Six Siege", name + " · " + platformLabel, "Arenyze API (third-party, read-only)", metrics}, nil
}

func r6Metrics(value any, depth int) []Metric {
	if depth > 7 {
		return nil
	}
	allowed := map[string]string{"rank": "Rank", "rankname": "Rank", "rankpoints": "Rank points", "mmr": "MMR", "kd": "K/D", "winrate": "Win rate", "wins": "Wins", "losses": "Losses", "matchesplayed": "Matches", "kills": "Kills", "deaths": "Deaths", "level": "Account level", "hours": "Hours played", "totalhours": "Hours played"}
	var metrics []Metric
	switch node := value.(type) {
	case map[string]any:
		keys := make([]string, 0, len(node))
		for key := range node {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		for _, key := range keys {
			if label, ok := allowed[strings.ToLower(strings.ReplaceAll(key, "_", ""))]; ok {
				if formatted := scalar(node[key]); formatted != "" {
					metrics = append(metrics, Metric{label, formatted})
					continue
				}
			}
			metrics = append(metrics, r6Metrics(node[key], depth+1)...)
		}
	case []any:
		for _, item := range node {
			metrics = append(metrics, r6Metrics(item, depth+1)...)
		}
	}
	return metrics
}

func dedupeMetrics(metrics []Metric, limit int) []Metric {
	seen := make(map[string]bool)
	out := make([]Metric, 0, limit)
	for _, metric := range metrics {
		if !seen[metric.Name] {
			seen[metric.Name] = true
			out = append(out, metric)
			if len(out) == limit {
				break
			}
		}
	}
	return out
}

func (s *Service) fortnite(ctx context.Context, player string) (Profile, error) {
	if s.fortniteAPIKey == "" {
		return Profile{}, ErrNotConfigured
	}
	endpoint := s.baseURLs["fortnite"] + "/v2/stats/br/v2?name=" + url.QueryEscape(player)
	var payload struct {
		Status int `json:"status"`
		Data   struct {
			Account struct {
				Name string `json:"name"`
			} `json:"account"`
			Stats struct {
				All struct {
					Overall map[string]json.RawMessage `json:"overall"`
				} `json:"all"`
			} `json:"stats"`
		} `json:"data"`
	}
	if err := s.getJSON(ctx, endpoint, map[string]string{"Authorization": s.fortniteAPIKey}, &payload); err != nil {
		return Profile{}, err
	}
	metrics := []Metric{}
	for _, key := range []string{"wins", "matches", "kills", "deaths", "kd", "winRate", "minutesPlayed", "score"} {
		if raw, ok := payload.Data.Stats.All.Overall[key]; ok {
			var value any
			if json.Unmarshal(raw, &value) == nil {
				if formatted := scalar(value); formatted != "" {
					label := map[string]string{"winRate": "Win rate", "minutesPlayed": "Minutes played"}[key]
					if label == "" {
						label = strings.ToUpper(key[:1]) + key[1:]
					}
					if key == "winRate" {
						formatted += "%"
					}
					metrics = append(metrics, Metric{label, formatted})
				}
			}
		}
	}
	if len(metrics) == 0 {
		return Profile{}, ErrNoPublicStats
	}
	name := payload.Data.Account.Name
	if name == "" {
		name = player
	}
	return Profile{"Fortnite Battle Royale", name, "Fortnite-API.com (third-party)", metrics}, nil
}

func (s *Service) overwatch(ctx context.Context, player string) (Profile, error) {
	if strings.Contains(player, "#") {
		player = strings.ReplaceAll(player, "#", "-")
	}
	endpoint := s.baseURLs["overwatch"] + "/players/" + url.PathEscape(player) + "/stats/summary"
	var payload map[string]any
	if err := s.getJSON(ctx, endpoint, nil, &payload); err != nil {
		return Profile{}, err
	}
	general, ok := payload["general"].(map[string]any)
	if !ok {
		return Profile{}, ErrNoPublicStats
	}
	metrics := flattenMetrics(general, 0)
	if len(metrics) == 0 {
		return Profile{}, ErrNoPublicStats
	}
	if len(metrics) > 10 {
		metrics = metrics[:10]
	}
	return Profile{"Overwatch 2", player, "OverFast API (unofficial; public profile data)", metrics}, nil
}

func (s *Service) osu(ctx context.Context, player string) (Profile, error) {
	if s.osuClientID == "" || s.osuClientSecret == "" {
		return Profile{}, ErrNotConfigured
	}
	token, err := s.osuAccessToken(ctx)
	if err != nil {
		return Profile{}, err
	}
	endpoint := s.baseURLs["osu"] + "/api/v2/users/" + url.PathEscape(player)
	var payload struct {
		Username string `json:"username"`
		Country  struct {
			Code string `json:"code"`
		} `json:"country"`
		Statistics struct {
			GlobalRank  *int64   `json:"global_rank"`
			CountryRank *int64   `json:"country_rank"`
			PP          *float64 `json:"pp"`
			Accuracy    *float64 `json:"hit_accuracy"`
			PlayCount   *int64   `json:"play_count"`
			Level       struct {
				Current int `json:"current"`
			} `json:"level"`
		} `json:"statistics"`
	}
	if err := s.getJSON(ctx, endpoint, map[string]string{"Authorization": "Bearer " + token}, &payload); err != nil {
		return Profile{}, err
	}
	metrics := []Metric{}
	addInt := func(label string, value *int64) {
		if value != nil {
			metrics = append(metrics, Metric{label, strconv.FormatInt(*value, 10)})
		}
	}
	if payload.Statistics.PP != nil {
		metrics = append(metrics, Metric{"Performance points", strconv.FormatFloat(*payload.Statistics.PP, 'f', 0, 64)})
	}
	if payload.Statistics.Accuracy != nil {
		metrics = append(metrics, Metric{"Accuracy", strconv.FormatFloat(*payload.Statistics.Accuracy, 'f', 2, 64) + "%"})
	}
	addInt("Global rank", payload.Statistics.GlobalRank)
	addInt("Country rank", payload.Statistics.CountryRank)
	addInt("Play count", payload.Statistics.PlayCount)
	metrics = append(metrics, Metric{"Level", strconv.Itoa(payload.Statistics.Level.Current)})
	if len(metrics) == 1 && payload.Statistics.Level.Current == 0 {
		return Profile{}, ErrNoPublicStats
	}
	name := payload.Username
	if name == "" {
		name = player
	}
	return Profile{"osu!", name, "osu! official API", metrics}, nil
}

var ErrNoPublicStats = errors.New("provider returned no public statistics")

func (s *Service) osuAccessToken(ctx context.Context) (string, error) {
	s.osuMu.Lock()
	defer s.osuMu.Unlock()
	if s.osuToken != "" && time.Until(s.osuTokenExpiry) > 30*time.Second {
		return s.osuToken, nil
	}
	form := url.Values{"client_id": {s.osuClientID}, "client_secret": {s.osuClientSecret},
		"grant_type": {"client_credentials"}, "scope": {"public"}}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.baseURLs["osu"]+"/oauth/token", strings.NewReader(form.Encode()))
	if err != nil {
		return "", ErrProvider
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	response, err := s.client.Do(req)
	if err != nil {
		return "", classifyTransportError(ctx, err)
	}
	defer response.Body.Close()
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return "", classifyStatus(response)
	}
	var payload struct {
		AccessToken string `json:"access_token"`
		ExpiresIn   int64  `json:"expires_in"`
		TokenType   string `json:"token_type"`
	}
	if err := decodeLimited(response.Body, &payload); err != nil || payload.AccessToken == "" || payload.ExpiresIn < 1 || !strings.EqualFold(payload.TokenType, "Bearer") {
		return "", ErrProvider
	}
	s.osuToken = payload.AccessToken
	s.osuTokenExpiry = time.Now().Add(time.Duration(payload.ExpiresIn) * time.Second)
	return s.osuToken, nil
}

var ErrRateLimited = errors.New("provider rate limit")
var ErrNotFound = errors.New("player not found")
var ErrProvider = errors.New("provider request failed")
var ErrTimeout = errors.New("provider request timed out")

func (s *Service) getJSON(ctx context.Context, endpoint string, headers map[string]string, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return ErrProvider
	}
	req.Header.Set("Accept", "application/json")
	for key, value := range headers {
		req.Header.Set(key, value)
	}
	response, err := s.client.Do(req)
	if err != nil {
		return classifyTransportError(ctx, err)
	}
	defer response.Body.Close()
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return classifyStatus(response)
	}
	return decodeLimited(response.Body, out)
}

func decodeLimited(reader io.Reader, out any) error {
	data, err := io.ReadAll(io.LimitReader(reader, maxResponseBytes+1))
	if err != nil || len(data) > maxResponseBytes {
		return ErrProvider
	}
	if err := json.Unmarshal(data, out); err != nil {
		return ErrProvider
	}
	return nil
}

func classifyStatus(response *http.Response) error {
	switch response.StatusCode {
	case http.StatusNotFound:
		return ErrNotFound
	case http.StatusTooManyRequests:
		return ErrRateLimited
	default:
		return ErrProvider
	}
}

func classifyTransportError(ctx context.Context, err error) error {
	if ctx.Err() != nil || errors.Is(err, context.DeadlineExceeded) {
		return ErrTimeout
	}
	return ErrProvider
}

func scalar(value any) string {
	switch v := value.(type) {
	case string:
		return bounded(v, 80)
	case json.Number:
		return string(v)
	case float64:
		return strconv.FormatFloat(v, 'f', -1, 64)
	case bool:
		return strconv.FormatBool(v)
	default:
		return ""
	}
}

func flattenMetrics(values map[string]any, depth int) []Metric {
	if depth > 3 {
		return nil
	}
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	metrics := []Metric{}
	for _, key := range keys {
		value := values[key]
		if object, ok := value.(map[string]any); ok {
			if raw, found := object["value"]; found {
				if formatted := scalar(raw); formatted != "" {
					metrics = append(metrics, Metric{humanize(key), formatted})
					continue
				}
			}
			metrics = append(metrics, flattenMetrics(object, depth+1)...)
			continue
		}
		if formatted := scalar(value); formatted != "" {
			metrics = append(metrics, Metric{humanize(key), formatted})
		}
	}
	return metrics
}

func humanize(value string) string {
	value = strings.ReplaceAll(value, "_", " ")
	if value == "" {
		return "Stat"
	}
	return strings.ToUpper(value[:1]) + value[1:]
}

func bounded(value string, max int) string {
	if len(value) > max {
		return value[:max]
	}
	return value
}

func (p Profile) Validate() error {
	if p.Game == "" || p.Player == "" || p.Source == "" || len(p.Metrics) == 0 || len(p.Metrics) > 25 {
		return fmt.Errorf("%w: malformed provider response", ErrProvider)
	}
	return nil
}
