// Package community provides bounded, read-only lookups for public community
// services used by Neko-Tori commands.
package community

import (
	"context"
	"encoding/json"
	"errors"
	"html"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"
)

var (
	ErrInvalidQuery = errors.New("invalid public lookup query")
	ErrNotFound     = errors.New("public lookup result not found")
	ErrRateLimited  = errors.New("public lookup rate limited")
	ErrUnavailable  = errors.New("public lookup unavailable")
)

const maxResponseBytes = 256 << 10

var githubRepositoryPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,99}/[A-Za-z0-9][A-Za-z0-9_.-]{0,99}$`)
var fandomHostPattern = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?\.fandom\.com$`)
var htmlTagPattern = regexp.MustCompile(`<[^>]{0,256}>`)

type WikipediaArticle struct {
	Title   string
	Summary string
	URL     string
}

type GitHubRepository struct {
	FullName      string
	Description   string
	URL           string
	Stars         int64
	Forks         int64
	OpenIssues    int64
	DefaultBranch string
}

type FandomArticle struct {
	Title   string
	Summary string
	URL     string
}

type Lookup interface {
	WikipediaSearch(context.Context, string) (WikipediaArticle, error)
	GitHubRepository(context.Context, string) (GitHubRepository, error)
}

// FandomLookup searches one explicitly selected Fandom-hosted wiki.
type FandomLookup interface {
	FandomSearch(context.Context, string, string) (FandomArticle, error)
}

type Client struct{ http *http.Client }

func NewClient() *Client {
	return &Client{http: &http.Client{Timeout: 4 * time.Second}}
}

func (c *Client) WikipediaSearch(ctx context.Context, query string) (WikipediaArticle, error) {
	query = strings.TrimSpace(query)
	if c == nil || c.http == nil || query == "" || len(query) > 160 {
		return WikipediaArticle{}, ErrInvalidQuery
	}
	values := url.Values{"action": {"query"}, "list": {"search"}, "srsearch": {query},
		"srlimit": {"1"}, "format": {"json"}, "formatversion": {"2"}}
	endpoint := "https://en.wikipedia.org/w/api.php?" + values.Encode()
	var payload struct {
		Query struct {
			Search []struct {
				Title   string `json:"title"`
				Snippet string `json:"snippet"`
			} `json:"search"`
		} `json:"query"`
	}
	if err := c.getJSON(ctx, endpoint, "application/json", &payload); err != nil {
		return WikipediaArticle{}, err
	}
	if len(payload.Query.Search) == 0 || payload.Query.Search[0].Title == "" {
		return WikipediaArticle{}, ErrNotFound
	}
	item := payload.Query.Search[0]
	title := cleanText(item.Title, 200)
	if title == "" {
		return WikipediaArticle{}, ErrUnavailable
	}
	link := "https://en.wikipedia.org/w/index.php?title=" + url.QueryEscape(item.Title)
	return WikipediaArticle{Title: title, Summary: cleanText(item.Snippet, 900), URL: link}, nil
}

func (c *Client) GitHubRepository(ctx context.Context, name string) (GitHubRepository, error) {
	name = strings.TrimSpace(name)
	if c == nil || c.http == nil || len(name) > 201 || !githubRepositoryPattern.MatchString(name) ||
		strings.Contains(name, "/../") || strings.HasSuffix(name, "/..") {
		return GitHubRepository{}, ErrInvalidQuery
	}
	parts := strings.SplitN(name, "/", 2)
	endpoint := "https://api.github.com/repos/" + url.PathEscape(parts[0]) + "/" + url.PathEscape(parts[1])
	var payload struct {
		FullName      string `json:"full_name"`
		Description   string `json:"description"`
		HTMLURL       string `json:"html_url"`
		Stars         int64  `json:"stargazers_count"`
		Forks         int64  `json:"forks_count"`
		OpenIssues    int64  `json:"open_issues_count"`
		DefaultBranch string `json:"default_branch"`
		Private       bool   `json:"private"`
	}
	if err := c.getJSON(ctx, endpoint, "application/vnd.github+json", &payload); err != nil {
		return GitHubRepository{}, err
	}
	if payload.Private || payload.FullName == "" || payload.Stars < 0 || payload.Forks < 0 || payload.OpenIssues < 0 ||
		!strings.HasPrefix(payload.HTMLURL, "https://github.com/") {
		return GitHubRepository{}, ErrUnavailable
	}
	return GitHubRepository{FullName: cleanText(payload.FullName, 200), Description: cleanText(payload.Description, 900),
		URL: payload.HTMLURL, Stars: payload.Stars, Forks: payload.Forks, OpenIssues: payload.OpenIssues,
		DefaultBranch: cleanText(payload.DefaultBranch, 100)}, nil
}

// FandomSearch performs a read-only MediaWiki search on a single Fandom subdomain.
func (c *Client) FandomSearch(ctx context.Context, host, query string) (FandomArticle, error) {
	host = strings.ToLower(strings.TrimSpace(host))
	query = strings.TrimSpace(query)
	if c == nil || c.http == nil || !fandomHostPattern.MatchString(host) || query == "" || len(query) > 160 {
		return FandomArticle{}, ErrInvalidQuery
	}
	values := url.Values{"action": {"query"}, "list": {"search"}, "srsearch": {query},
		"srlimit": {"1"}, "format": {"json"}, "formatversion": {"2"}}
	endpoint := "https://" + host + "/api.php?" + values.Encode()
	var payload struct {
		Query struct {
			Search []struct {
				Title   string `json:"title"`
				Snippet string `json:"snippet"`
			} `json:"search"`
		} `json:"query"`
	}
	if err := c.getJSON(ctx, endpoint, "application/json", &payload); err != nil {
		return FandomArticle{}, err
	}
	if len(payload.Query.Search) == 0 || payload.Query.Search[0].Title == "" {
		return FandomArticle{}, ErrNotFound
	}
	item := payload.Query.Search[0]
	title := cleanText(item.Title, 200)
	if title == "" {
		return FandomArticle{}, ErrUnavailable
	}
	pagePath := strings.ReplaceAll(item.Title, " ", "_")
	return FandomArticle{Title: title, Summary: cleanText(item.Snippet, 900),
		URL: "https://" + host + "/wiki/" + url.PathEscape(pagePath)}, nil
}

func (c *Client) getJSON(ctx context.Context, endpoint, accept string, output any) error {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return ErrInvalidQuery
	}
	request.Header.Set("Accept", accept)
	request.Header.Set("User-Agent", "Neko-Tori/1.0 (read-only community lookup)")
	response, err := c.http.Do(request)
	if err != nil {
		return ErrUnavailable
	}
	defer response.Body.Close()
	switch response.StatusCode {
	case http.StatusOK:
	case http.StatusNotFound:
		return ErrNotFound
	case http.StatusForbidden, http.StatusTooManyRequests:
		return ErrRateLimited
	default:
		return ErrUnavailable
	}
	data, err := io.ReadAll(io.LimitReader(response.Body, maxResponseBytes+1))
	if err != nil || len(data) > maxResponseBytes {
		return ErrUnavailable
	}
	if err := json.Unmarshal(data, output); err != nil {
		return ErrUnavailable
	}
	return nil
}

func cleanText(value string, limit int) string {
	value = htmlTagPattern.ReplaceAllString(value, "")
	value = html.UnescapeString(value)
	value = strings.NewReplacer("@everyone", "@​everyone", "@here", "@​here", "<@", "<​@").Replace(value)
	value = strings.Join(strings.Fields(value), " ")
	if utf8.RuneCountInString(value) > limit {
		value = string([]rune(value)[:limit])
	}
	return value
}
