package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/k7airos/jinx-agent/internal/config"
)

type SearchItem struct {
	Title   string `json:"title"`
	URL     string `json:"url"`
	Snippet string `json:"snippet"`
}

type WebSearchTool struct {
	provider   string
	baseURL    string
	apiKeyEnv  string
	maxResults int
	client     *http.Client
}

func NewWebSearchTool(cfg config.WebSearchConfig, client *http.Client) (*WebSearchTool, error) {
	if !cfg.Enabled || cfg.Provider == "" || cfg.Provider == "disabled" {
		return nil, errors.New("web search disabled")
	}
	if client == nil {
		client = &http.Client{Timeout: time.Duration(cfg.TimeoutSec) * time.Second}
	}
	baseURL := strings.TrimRight(cfg.BaseURL, "/")
	switch cfg.Provider {
	case "tavily":
		if baseURL == "" {
			baseURL = "https://api.tavily.com/search"
		}
	case "brave":
		if baseURL == "" {
			baseURL = "https://api.search.brave.com/res/v1/web/search"
		}
	case "searxng":
		if baseURL == "" {
			return nil, errors.New("searxng requires baseURL")
		}
	case "duckduckgo":
		if baseURL == "" {
			baseURL = "https://html.duckduckgo.com/html/"
		}
	default:
		return nil, fmt.Errorf("unsupported web search provider %q", cfg.Provider)
	}
	maxResults := cfg.MaxResults
	if maxResults <= 0 {
		maxResults = 5
	}
	return &WebSearchTool{
		provider:   cfg.Provider,
		baseURL:    baseURL,
		apiKeyEnv:  cfg.APIKeyEnv,
		maxResults: maxResults,
		client:     client,
	}, nil
}

func (t *WebSearchTool) Name() string { return "web_search" }
func (t *WebSearchTool) Description() string {
	return "Search the public web for up-to-date facts, releases, or official documentation. Read-only."
}
func (t *WebSearchTool) ReadOnly() bool { return true }

func (t *WebSearchTool) Parameters() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"query": map[string]any{
				"type":        "string",
				"description": "Concise search query.",
			},
			"max_results": map[string]any{
				"type":        "integer",
				"description": "Optional number of results (1-10).",
			},
		},
		"required": []string{"query"},
	}
}

func (t *WebSearchTool) Execute(ctx context.Context, argsJSON string) (ToolOutput, error) {
	var args struct {
		Query      string `json:"query"`
		MaxResults int    `json:"max_results"`
	}
	if err := json.Unmarshal([]byte(argsJSON), &args); err != nil {
		return ToolOutput{}, errors.New("invalid web_search arguments")
	}
	query := strings.TrimSpace(args.Query)
	if query == "" || len(query) > 512 {
		return ToolOutput{}, errors.New("web_search query must be 1..512 bytes")
	}
	limit := t.maxResults
	if args.MaxResults > 0 && args.MaxResults < limit {
		limit = args.MaxResults
	}

	var (
		items []SearchItem
		err   error
	)
	switch t.provider {
	case "tavily":
		items, err = t.searchTavily(ctx, query, limit)
	case "brave":
		items, err = t.searchBrave(ctx, query, limit)
	case "searxng":
		items, err = t.searchSearXNG(ctx, query, limit)
	case "duckduckgo":
		items, err = t.searchDuckDuckGo(ctx, query, limit)
	default:
		err = errors.New("unsupported search provider")
	}
	checkedAt := time.Now().UTC().Format(time.RFC3339Nano)
	if err != nil {
		return ToolOutput{
			Evidence: []WebEvidence{{Tool: "WebSearch", CheckedAt: checkedAt, OK: false}},
		}, err
	}
	if len(items) > limit {
		items = items[:limit]
	}

	var urls []string
	var text strings.Builder
	for i, item := range items {
		if item.URL != "" {
			urls = append(urls, item.URL)
		}
		fmt.Fprintf(&text, "%d. %s\nURL: %s\n%s\n\n", i+1, item.Title, item.URL, item.Snippet)
	}
	formatted := strings.TrimSpace(text.String())
	if formatted == "" {
		formatted = "No search results found."
	}
	encoded, _ := json.Marshal(struct {
		Query   string       `json:"query"`
		Results []SearchItem `json:"results"`
	}{Query: query, Results: items})

	return ToolOutput{
		Content: string(encoded),
		Evidence: []WebEvidence{{
			Tool:      "WebSearch",
			URLs:      urls,
			CheckedAt: checkedAt,
			OK:        len(items) > 0,
			Text:      formatted,
		}},
	}, nil
}

func (t *WebSearchTool) apiKey() string {
	if t.apiKeyEnv == "" {
		return ""
	}
	return strings.TrimSpace(os.Getenv(t.apiKeyEnv))
}

func (t *WebSearchTool) searchTavily(ctx context.Context, query string, limit int) ([]SearchItem, error) {
	key := t.apiKey()
	if key == "" {
		return nil, errors.New("tavily api key not set")
	}
	body, _ := json.Marshal(map[string]any{
		"api_key":     key,
		"query":       query,
		"max_results": limit,
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, t.baseURL, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := t.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("tavily http %d", resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, err
	}
	var decoded struct {
		Results []struct {
			Title   string `json:"title"`
			URL     string `json:"url"`
			Content string `json:"content"`
		} `json:"results"`
	}
	if err := json.Unmarshal(raw, &decoded); err != nil {
		return nil, err
	}
	out := make([]SearchItem, 0, len(decoded.Results))
	for _, r := range decoded.Results {
		out = append(out, SearchItem{Title: strings.TrimSpace(r.Title), URL: strings.TrimSpace(r.URL), Snippet: strings.TrimSpace(r.Content)})
	}
	return out, nil
}

func (t *WebSearchTool) searchBrave(ctx context.Context, query string, limit int) ([]SearchItem, error) {
	key := t.apiKey()
	if key == "" {
		return nil, errors.New("brave api key not set")
	}
	endpoint := fmt.Sprintf("%s?q=%s&count=%d", t.baseURL, url.QueryEscape(query), limit)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("X-Subscription-Token", key)
	resp, err := t.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("brave http %d", resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, err
	}
	var decoded struct {
		Web struct {
			Results []struct {
				Title       string `json:"title"`
				URL         string `json:"url"`
				Description string `json:"description"`
			} `json:"results"`
		} `json:"web"`
	}
	if err := json.Unmarshal(raw, &decoded); err != nil {
		return nil, err
	}
	out := make([]SearchItem, 0, len(decoded.Web.Results))
	for _, r := range decoded.Web.Results {
		out = append(out, SearchItem{Title: strings.TrimSpace(r.Title), URL: strings.TrimSpace(r.URL), Snippet: strings.TrimSpace(r.Description)})
	}
	return out, nil
}

func (t *WebSearchTool) searchSearXNG(ctx context.Context, query string, limit int) ([]SearchItem, error) {
	endpoint := t.baseURL
	if !strings.HasSuffix(endpoint, "/search") {
		endpoint += "/search"
	}
	endpoint += "?format=json&q=" + url.QueryEscape(query)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	resp, err := t.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("searxng http %d", resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, err
	}
	var decoded struct {
		Results []struct {
			Title   string `json:"title"`
			URL     string `json:"url"`
			Content string `json:"content"`
		} `json:"results"`
	}
	if err := json.Unmarshal(raw, &decoded); err != nil {
		return nil, err
	}
	out := make([]SearchItem, 0, len(decoded.Results))
	for _, r := range decoded.Results {
		out = append(out, SearchItem{Title: strings.TrimSpace(r.Title), URL: strings.TrimSpace(r.URL), Snippet: strings.TrimSpace(r.Content)})
		if len(out) >= limit {
			break
		}
	}
	return out, nil
}

var (
	ddgLinkPattern    = regexp.MustCompile(`(?is)<a[^>]*class="[^"]*result__a[^"]*"[^>]*href="([^"]+)"[^>]*>(.*?)</a>`)
	ddgSnippetPattern = regexp.MustCompile(`(?is)<(?:a|div)[^>]*class="[^"]*result__snippet[^"]*"[^>]*>(.*?)</(?:a|div)>`)
)

func (t *WebSearchTool) searchDuckDuckGo(ctx context.Context, query string, limit int) ([]SearchItem, error) {
	endpoint := t.baseURL + "?q=" + url.QueryEscape(query)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "jinx-agent/0.1 (read-only)")
	resp, err := t.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("duckduckgo http %d", resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, err
	}
	page := string(raw)
	links := ddgLinkPattern.FindAllStringSubmatch(page, limit)
	snippets := ddgSnippetPattern.FindAllStringSubmatch(page, limit)
	out := make([]SearchItem, 0, len(links))
	for i, match := range links {
		rawURL := html.UnescapeString(strings.TrimSpace(match[1]))
		if parsed, err := url.Parse(rawURL); err == nil {
			if uddg := parsed.Query().Get("uddg"); uddg != "" {
				rawURL = uddg
			}
		}
		title := strings.TrimSpace(stripHTML(match[2]))
		snippet := ""
		if i < len(snippets) {
			snippet = strings.TrimSpace(stripHTML(snippets[i][1]))
		}
		if title == "" && rawURL == "" {
			continue
		}
		out = append(out, SearchItem{Title: title, URL: rawURL, Snippet: snippet})
	}
	return out, nil
}
