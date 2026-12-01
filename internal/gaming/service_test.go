package gaming

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(request *http.Request) (*http.Response, error) { return f(request) }

func fixture(status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body))}
}

func testService(transport roundTripFunc, fortniteKey string) *Service {
	service := NewWithClient(fortniteKey, "client-id", "client-secret", &http.Client{Transport: transport, Timeout: requestTimeout})
	service.baseURLs = map[string]string{"fortnite": "https://fortnite.test", "overwatch": "https://overwatch.test", "osu": "https://osu.test", "rainbow": "https://rainbow.test"}
	return service
}

func TestFortniteMapsOnlyProviderStatsAndSendsConfiguredKey(t *testing.T) {
	service := testService(func(r *http.Request) (*http.Response, error) {
		if r.URL.Path != "/v2/stats/br/v2" || r.URL.Query().Get("name") != "Player One" || r.Header.Get("Authorization") != "test-key" {
			t.Errorf("unexpected request path/query/header: %s %q %q", r.URL.Path, r.URL.RawQuery, r.Header.Get("Authorization"))
		}
		return fixture(http.StatusOK, `{"data":{"account":{"name":"Player One"},"stats":{"all":{"overall":{"wins":12,"matches":30,"kd":1.5,"winRate":40,"privateThing":"no"}}}}}`), nil
	}, "test-key")
	profile, err := service.Lookup(context.Background(), "fortnite", "Player One")
	if err != nil {
		t.Fatal(err)
	}
	if len(profile.Metrics) != 4 || profile.Metrics[0].Name != "Wins" || profile.Metrics[3].Value != "40%" {
		t.Fatalf("unexpected provider metrics: %#v", profile.Metrics)
	}
}

func TestFortniteMissingCredentialAndProviderErrors(t *testing.T) {
	if _, err := New("", "", "").Lookup(context.Background(), "fortnite", "name"); err != ErrNotConfigured {
		t.Fatalf("missing key error=%v", err)
	}
	service := testService(func(*http.Request) (*http.Response, error) { return fixture(http.StatusTooManyRequests, `{}`), nil }, "key")
	if _, err := service.Lookup(context.Background(), "fortnite", "name"); err != ErrRateLimited {
		t.Fatalf("429 error=%v", err)
	}
}

func TestOverwatchBattleTagAndProviderMetrics(t *testing.T) {
	service := testService(func(r *http.Request) (*http.Response, error) {
		if r.URL.Path != "/players/Example-1234/stats/summary" {
			t.Errorf("path=%q", r.URL.Path)
		}
		return fixture(http.StatusOK, `{"general":{"games_won":{"label":"Games won","value":17},"winrate":53.5}}`), nil
	}, "")
	profile, err := service.Lookup(context.Background(), "overwatch", "Example#1234")
	if err != nil {
		t.Fatal(err)
	}
	if len(profile.Metrics) != 2 || profile.Metrics[0].Value != "17" {
		t.Fatalf("metrics=%#v", profile.Metrics)
	}
}

func TestRainbowUsesDocumentedProfileAPIAndPlatformSelection(t *testing.T) {
	platforms := []string{}
	service := testService(func(r *http.Request) (*http.Response, error) {
		if r.URL.Host != "rainbow.test" || r.URL.Path != "/r6/api/v2/profile" ||
			r.URL.Query().Get("nameOnPlatform") != "Player Name" ||
			r.Header.Get("api-key") != "synthetic-arenyze-key" {
			t.Errorf("unexpected Arenyze request: %s %q key-present=%v", r.URL.Path, r.URL.RawQuery, r.Header.Get("api-key") != "")
		}
		platforms = append(platforms, r.URL.Query().Get("platformType"))
		return fixture(http.StatusOK, `{"player":{"nameOnPlatform":"Player Name"},"account":{"level":80},"stats":{"rankPoints":3920,"kd":1.23,"wins":17,"matchesPlayed":30},"seasons":{"data":{"segments":[{"rank":"Emerald","winRate":58.2}]}}}`), nil
	}, "")
	service.arenyzeAPIKey = "synthetic-arenyze-key"
	profile, err := service.LookupRainbow(context.Background(), "Player Name", "psn")
	if err != nil {
		t.Fatal(err)
	}
	if profile.Game != "Rainbow Six Siege" || profile.Player != "Player Name · PlayStation" || profile.Source == "" || len(profile.Metrics) != 7 {
		t.Fatalf("profile=%+v", profile)
	}
	if profile.Metrics[0] != (Metric{Name: "Account level", Value: "80"}) {
		t.Fatalf("metrics=%#v", profile.Metrics)
	}
	if _, err := service.Lookup(context.Background(), "rainbow", "Player Name"); err != nil {
		t.Fatalf("default PC lookup: %v", err)
	}
	if len(platforms) != 2 || platforms[0] != "psn" || platforms[1] != "uplay" {
		t.Fatalf("platform requests=%v", platforms)
	}
}

func TestRainbowRequiresKeyAndValidPlatform(t *testing.T) {
	if _, err := New("", "", "").LookupRainbow(context.Background(), "name", "pc"); err != ErrNotConfigured {
		t.Fatalf("missing key error=%v", err)
	}
	service := New("", "", "", "api-key")
	if _, err := service.LookupRainbow(context.Background(), "name", "unsupported"); err != ErrInvalidPlayer {
		t.Fatalf("platform error=%v", err)
	}
}

func TestOsuOAuthAndPublicStats(t *testing.T) {
	tokenCalls, statsCalls := 0, 0
	service := testService(func(r *http.Request) (*http.Response, error) {
		switch r.URL.Path {
		case "/oauth/token":
			tokenCalls++
			if r.Method != http.MethodPost || !strings.Contains(r.Header.Get("Content-Type"), "application/x-www-form-urlencoded") {
				t.Errorf("OAuth request: %s %s", r.Method, r.Header.Get("Content-Type"))
			}
			return fixture(http.StatusOK, `{"access_token":"opaque","expires_in":3600,"token_type":"Bearer"}`), nil
		case "/api/v2/users/12345":
			statsCalls++
			if r.Header.Get("Authorization") != "Bearer opaque" {
				t.Errorf("authorization missing")
			}
			return fixture(http.StatusOK, `{"username":"Neko","statistics":{"global_rank":5,"country_rank":2,"pp":1234.5,"hit_accuracy":98.76,"play_count":42,"level":{"current":99}}}`), nil
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
			return fixture(http.StatusNotFound, `{}`), nil
		}
	}, "")
	for i := 0; i < 2; i++ {
		profile, err := service.Lookup(context.Background(), "osu", "12345")
		if err != nil {
			t.Fatal(err)
		}
		if len(profile.Metrics) != 6 || profile.Metrics[0].Value != "1234" {
			t.Fatalf("metrics=%#v", profile.Metrics)
		}
	}
	if tokenCalls != 1 || statsCalls != 2 {
		t.Fatalf("token calls=%d stats calls=%d", tokenCalls, statsCalls)
	}
}

func TestProviderStatusAndTimeoutAreClassified(t *testing.T) {
	service := testService(func(*http.Request) (*http.Response, error) { return fixture(http.StatusNotFound, `{}`), nil }, "key")
	if _, err := service.Lookup(context.Background(), "fortnite", "unknown"); err != ErrNotFound {
		t.Fatalf("404 error=%v", err)
	}
	blocking := testService(func(r *http.Request) (*http.Response, error) { <-r.Context().Done(); return nil, r.Context().Err() }, "key")
	ctx, cancel := context.WithTimeout(context.Background(), time.Millisecond)
	defer cancel()
	if _, err := blocking.Lookup(ctx, "fortnite", "slow"); err != ErrTimeout {
		t.Fatalf("timeout error=%v", err)
	}
}

func TestProviderResponsesAreSizeLimited(t *testing.T) {
	service := testService(func(*http.Request) (*http.Response, error) {
		return fixture(http.StatusOK, fmt.Sprintf(`{"data":"%s"}`, strings.Repeat("x", maxResponseBytes))), nil
	}, "key")
	if _, err := service.Lookup(context.Background(), "fortnite", "name"); err != ErrProvider {
		t.Fatalf("oversized response error=%v", err)
	}
}

func TestCredentialBearingRequestsDoNotFollowRedirects(t *testing.T) {
	calls := 0
	service := testService(func(r *http.Request) (*http.Response, error) {
		calls++
		if r.Header.Get("Authorization") != "synthetic-key" {
			t.Errorf("configured credential missing from original provider request")
		}
		response := fixture(http.StatusFound, "")
		response.Header.Set("Location", "https://attacker.invalid/collect")
		return response, nil
	}, "synthetic-key")
	if _, err := service.Lookup(context.Background(), "fortnite", "name"); err != ErrProvider {
		t.Fatalf("redirect response error=%v", err)
	}
	if calls != 1 {
		t.Fatalf("request followed redirect; transport calls=%d", calls)
	}
}

func TestUnsupportedGamesDoNotCallAnyProvider(t *testing.T) {
	if _, err := New("", "", "").Lookup(context.Background(), "valorant", "Name#TAG"); err != ErrUnavailable {
		t.Fatalf("valorant error=%v", err)
	}
}
