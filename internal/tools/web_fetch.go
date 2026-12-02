package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/k7airos/jinx-agent/internal/config"
)

var (
	scriptStylePattern = regexp.MustCompile(`(?is)<(?:script|style|noscript)[^>]*>.*?</(?:script|style|noscript)>`)
	htmlTagPattern     = regexp.MustCompile(`(?s)<[^>]+>`)
	multiSpacePattern  = regexp.MustCompile(`[ \t\r\f\v]+`)
	multiNewline       = regexp.MustCompile(`\n{3,}`)
)

var blockedPrefixes = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),
	netip.MustParsePrefix("10.0.0.0/8"),
	netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("127.0.0.0/8"),
	netip.MustParsePrefix("169.254.0.0/16"),
	netip.MustParsePrefix("172.16.0.0/12"),
	netip.MustParsePrefix("192.0.0.0/24"),
	netip.MustParsePrefix("192.168.0.0/16"),
	netip.MustParsePrefix("224.0.0.0/4"),
	netip.MustParsePrefix("240.0.0.0/4"),
	netip.MustParsePrefix("::/128"),
	netip.MustParsePrefix("::1/128"),
	netip.MustParsePrefix("fc00::/7"),
	netip.MustParsePrefix("fe80::/10"),
	netip.MustParsePrefix("ff00::/8"),
}

func isBlockedIP(ip net.IP) bool {
	addr, ok := netip.AddrFromSlice(ip)
	if !ok {
		return true
	}
	addr = addr.Unmap()
	for _, prefix := range blockedPrefixes {
		if prefix.Contains(addr) {
			return true
		}
	}
	return !addr.IsGlobalUnicast()
}

type WebFetchTool struct {
	maxBytes            int
	maxExcerptRunes     int
	userAgent           string
	client              *http.Client
	allowLoopbackForTest bool
}

func NewWebFetchTool(cfg config.WebFetchConfig) (*WebFetchTool, error) {
	if !cfg.Enabled {
		return nil, errors.New("web fetch disabled")
	}
	t := &WebFetchTool{
		maxBytes:        cfg.MaxBytes,
		maxExcerptRunes: cfg.MaxExcerptRunes,
		userAgent:       cfg.UserAgent,
	}
	if t.maxBytes <= 0 {
		t.maxBytes = 262144
	}
	if t.maxExcerptRunes <= 0 {
		t.maxExcerptRunes = 8000
	}
	if t.userAgent == "" {
		t.userAgent = "jinx-agent/0.1 (read-only)"
	}
	timeout := time.Duration(cfg.TimeoutSec) * time.Second
	if timeout <= 0 {
		timeout = 15 * time.Second
	}
	dialer := &net.Dialer{Timeout: 8 * time.Second}
	transport := &http.Transport{
		Proxy: nil,
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			host, port, err := net.SplitHostPort(addr)
			if err != nil {
				return nil, err
			}
			ips, err := net.DefaultResolver.LookupIPAddr(ctx, host)
			if err != nil || len(ips) == 0 {
				return nil, errors.New("dns resolution failed")
			}
			for _, ipAddr := range ips {
				if !t.allowLoopbackForTest && isBlockedIP(ipAddr.IP) {
					return nil, errors.New("blocked private or loopback destination")
				}
			}
			return dialer.DialContext(ctx, network, net.JoinHostPort(ips[0].IP.String(), port))
		},
	}
	t.client = &http.Client{
		Timeout:   timeout,
		Transport: transport,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 3 {
				return errors.New("too many redirects")
			}
			return t.validateURL(req.URL)
		},
	}
	return t, nil
}

func (t *WebFetchTool) Name() string { return "web_fetch" }
func (t *WebFetchTool) Description() string {
	return "Fetch and extract readable text from a public http(s) URL. Read-only, private/local addresses blocked."
}
func (t *WebFetchTool) ReadOnly() bool { return true }

func (t *WebFetchTool) Parameters() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"url": map[string]any{
				"type":        "string",
				"description": "Public http or https URL to fetch.",
			},
		},
		"required": []string{"url"},
	}
}

func (t *WebFetchTool) validateURL(u *url.URL) error {
	if u == nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil {
		return errors.New("only public http(s) URLs without credentials are allowed")
	}
	host := strings.ToLower(u.Hostname())
	if !t.allowLoopbackForTest && (host == "localhost" || strings.HasSuffix(host, ".local") || strings.HasSuffix(host, ".internal")) {
		return errors.New("blocked local hostname")
	}
	if ip := net.ParseIP(host); ip != nil && !t.allowLoopbackForTest && isBlockedIP(ip) {
		return errors.New("blocked private or loopback IP")
	}
	return nil
}

func (t *WebFetchTool) Execute(ctx context.Context, argsJSON string) (ToolOutput, error) {
	var args struct {
		URL string `json:"url"`
	}
	if err := json.Unmarshal([]byte(argsJSON), &args); err != nil {
		return ToolOutput{}, errors.New("invalid web_fetch arguments")
	}
	parsed, err := url.Parse(strings.TrimSpace(args.URL))
	if err != nil {
		return ToolOutput{}, errors.New("invalid URL")
	}
	if err := t.validateURL(parsed); err != nil {
		return ToolOutput{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, parsed.String(), nil)
	if err != nil {
		return ToolOutput{}, err
	}
	req.Header.Set("User-Agent", t.userAgent)
	req.Header.Set("Accept", "text/html,text/plain,application/json;q=0.9,*/*;q=0.5")

	checkedAt := time.Now().UTC().Format(time.RFC3339Nano)
	resp, err := t.client.Do(req)
	if err != nil {
		return ToolOutput{
			Evidence: []WebEvidence{{Tool: "WebFetch", URLs: []string{parsed.String()}, CheckedAt: checkedAt, OK: false}},
		}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return ToolOutput{
			Evidence: []WebEvidence{{Tool: "WebFetch", URLs: []string{parsed.String()}, CheckedAt: checkedAt, OK: false}},
		}, fmt.Errorf("web_fetch http %d", resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, int64(t.maxBytes)))
	if err != nil {
		return ToolOutput{}, err
	}
	text := string(raw)
	contentType := strings.ToLower(resp.Header.Get("Content-Type"))
	if strings.Contains(contentType, "html") || strings.Contains(strings.ToLower(text[:min(len(text), 512)]), "<html") {
		text = stripHTML(text)
	}
	text = strings.TrimSpace(text)
	if utf8.RuneCountInString(text) > t.maxExcerptRunes {
		runes := []rune(text)
		text = string(runes[:t.maxExcerptRunes]) + "\n[truncated]"
	}
	finalURL := parsed.String()
	if resp.Request != nil && resp.Request.URL != nil {
		finalURL = resp.Request.URL.String()
	}
	encoded, _ := json.Marshal(map[string]any{
		"url":     finalURL,
		"content": text,
	})
	return ToolOutput{
		Content: string(encoded),
		Evidence: []WebEvidence{{
			Tool:      "WebFetch",
			URLs:      []string{finalURL},
			CheckedAt: checkedAt,
			OK:        text != "",
			Text:      text,
		}},
	}, nil
}

func stripHTML(in string) string {
	clean := scriptStylePattern.ReplaceAllString(in, " ")
	clean = htmlTagPattern.ReplaceAllString(clean, "\n")
	clean = html.UnescapeString(clean)
	lines := strings.Split(clean, "\n")
	var out []string
	for _, line := range lines {
		trimmed := strings.TrimSpace(multiSpacePattern.ReplaceAllString(line, " "))
		if trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return multiNewline.ReplaceAllString(strings.Join(out, "\n"), "\n\n")
}
