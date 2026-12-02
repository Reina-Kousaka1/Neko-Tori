package community

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (fn roundTripFunc) RoundTrip(request *http.Request) (*http.Response, error) { return fn(request) }

func response(status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body)), Header: make(http.Header)}
}

func TestWikipediaSearchUsesBoundedOfficialReadRequestAndCleansMarkup(t *testing.T) {
	client := &Client{http: &http.Client{Transport: roundTripFunc(func(request *http.Request) (*http.Response, error) {
		if request.URL.Scheme != "https" || request.URL.Host != "en.wikipedia.org" || request.URL.Path != "/w/api.php" ||
			request.URL.Query().Get("action") != "query" || request.URL.Query().Get("list") != "search" ||
			request.URL.Query().Get("srsearch") != "tea party" || request.Header.Get("User-Agent") == "" {
			t.Fatalf("unexpected Wikipedia request: %s headers=%v", request.URL, request.Header)
		}
		return response(http.StatusOK, `{"query":{"search":[{"title":"Tea party","snippet":"A <span class=\"searchmatch\">tea</span> &amp; <b>party</b> @everyone"}]}}`), nil
	})}}
	article, err := client.WikipediaSearch(context.Background(), "tea party")
	if err != nil || article.Title != "Tea party" || article.Summary != "A tea & party @\u200beveryone" ||
		!strings.HasPrefix(article.URL, "https://en.wikipedia.org/w/index.php?title=") {
		t.Fatalf("article=%+v err=%v", article, err)
	}
}

func TestGitHubLookupValidatesRepositoryAndUsesOnlyCanonicalURL(t *testing.T) {
	client := &Client{http: &http.Client{Transport: roundTripFunc(func(request *http.Request) (*http.Response, error) {
		if request.URL.Scheme != "https" || request.URL.Host != "api.github.com" || request.URL.Path != "/repos/octo/cat" ||
			request.Header.Get("Accept") != "application/vnd.github+json" {
			t.Fatalf("unexpected GitHub request: %s headers=%v", request.URL, request.Header)
		}
		return response(http.StatusOK, `{"full_name":"octo/cat","description":"A curious cat.","html_url":"https://github.com/octo/cat","stargazers_count":12,"forks_count":3,"open_issues_count":2,"default_branch":"main","private":false}`), nil
	})}}
	repository, err := client.GitHubRepository(context.Background(), "octo/cat")
	if err != nil || repository.FullName != "octo/cat" || repository.Stars != 12 || repository.Forks != 3 ||
		repository.OpenIssues != 2 || repository.URL != "https://github.com/octo/cat" {
		t.Fatalf("repository=%+v err=%v", repository, err)
	}
	for _, invalid := range []string{"", "octo", "octo/cat/other", "../cat", "octo/..", "https://evil.test/octo/cat"} {
		if _, err := client.GitHubRepository(context.Background(), invalid); err != ErrInvalidQuery {
			t.Errorf("invalid repository %q error=%v", invalid, err)
		}
	}
}

func TestFandomSearchRestrictsHostAndUsesReadOnlyMediaWikiAPI(t *testing.T) {
	client := &Client{http: &http.Client{Transport: roundTripFunc(func(request *http.Request) (*http.Response, error) {
		if request.Method != http.MethodGet || request.URL.Scheme != "https" || request.URL.Host != "zelda.fandom.com" ||
			request.URL.Path != "/api.php" || request.URL.Query().Get("action") != "query" ||
			request.URL.Query().Get("list") != "search" || request.URL.Query().Get("srsearch") != "tea party" {
			t.Fatalf("unexpected Fandom request: %s method=%s", request.URL, request.Method)
		}
		return response(http.StatusOK, `{"query":{"search":[{"title":"Tea Party & Friends","snippet":"A <span class=\"searchmatch\">tea</span> &amp; friends"}]}}`), nil
	})}}
	article, err := client.FandomSearch(context.Background(), "Zelda.fandom.com", "tea party")
	if err != nil || article.Title != "Tea Party & Friends" || article.Summary != "A tea & friends" ||
		article.URL != "https://zelda.fandom.com/wiki/Tea_Party_&_Friends" {
		t.Fatalf("article=%+v err=%v", article, err)
	}
	for _, host := range []string{"", "fandom.com", "zelda.fandom.com.evil.test", "https://zelda.fandom.com", "evil.test"} {
		if _, err := client.FandomSearch(context.Background(), host, "cat"); err != ErrInvalidQuery {
			t.Errorf("host %q error=%v", host, err)
		}
	}
	if _, err := client.FandomSearch(context.Background(), "zelda.fandom.com", strings.Repeat("q", 161)); err != ErrInvalidQuery {
		t.Fatalf("oversized Fandom query error=%v", err)
	}
}

func TestPublicLookupHandlesRateLimitsMissingResultsAndOversizedResponses(t *testing.T) {
	for _, test := range []struct {
		name string
		resp *http.Response
		want error
	}{
		{"not found", response(http.StatusNotFound, `{}`), ErrNotFound},
		{"forbidden rate limit", response(http.StatusForbidden, `{}`), ErrRateLimited},
		{"too many requests", response(http.StatusTooManyRequests, `{}`), ErrRateLimited},
		{"invalid response", response(http.StatusOK, `{`), ErrUnavailable},
		{"oversized response", response(http.StatusOK, strings.Repeat("x", maxResponseBytes+1)), ErrUnavailable},
	} {
		t.Run(test.name, func(t *testing.T) {
			client := &Client{http: &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
				return test.resp, nil
			})}}
			_, err := client.WikipediaSearch(context.Background(), "cat")
			if err != test.want {
				t.Fatalf("error=%v, want %v", err, test.want)
			}
		})
	}
}

func TestPublicLookupRejectsOversizedSearchAndHonorsCancellation(t *testing.T) {
	client := &Client{http: &http.Client{Transport: roundTripFunc(func(request *http.Request) (*http.Response, error) {
		<-request.Context().Done()
		return nil, request.Context().Err()
	})}}
	if _, err := client.WikipediaSearch(context.Background(), strings.Repeat("q", 161)); err != ErrInvalidQuery {
		t.Fatalf("oversized Wikipedia search error=%v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := client.WikipediaSearch(ctx, "cat"); err != ErrUnavailable {
		t.Fatalf("cancelled lookup error=%v", err)
	}
}
