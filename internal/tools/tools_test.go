package tools

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/k7airos/jinx-agent/internal/config"
)

type writeToolStub struct{}

func (writeToolStub) Name() string               { return "write_file" }
func (writeToolStub) Description() string        { return "write" }
func (writeToolStub) Parameters() map[string]any { return nil }
func (writeToolStub) ReadOnly() bool             { return false }
func (writeToolStub) Execute(context.Context, string) (ToolOutput, error) {
	return ToolOutput{}, nil
}

func TestRegistryRejectsWriteTool(t *testing.T) {
	reg := NewRegistry()
	if err := reg.Register(writeToolStub{}); err == nil {
		t.Fatal("expected registry to reject non-read-only tool")
	}
}

func TestWebSearchProvidersAndEvidenceCasing(t *testing.T) {
	t.Setenv("TEST_SEARCH_KEY", "demo-key")
	for _, provider := range []string{"tavily", "brave", "searxng", "duckduckgo"} {
		t.Run(provider, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch provider {
				case "tavily":
					_, _ = io.WriteString(w, `{"results":[{"title":"OpenAI Docs","url":"https://openai.com/news","content":"Latest model announcement"}]}`)
				case "brave":
					if r.Header.Get("X-Subscription-Token") != "demo-key" {
						t.Errorf("missing brave key")
					}
					_, _ = io.WriteString(w, `{"web":{"results":[{"title":"Anthropic Docs","url":"https://anthropic.com/news","description":"Claude release notes"}]}}`)
				case "searxng":
					_, _ = io.WriteString(w, `{"results":[{"title":"DeepSeek","url":"https://deepseek.com/news","content":"DeepSeek release"}]}`)
				case "duckduckgo":
					_, _ = io.WriteString(w, `<a class="result__a" href="https://duckduckgo.com/l/?uddg=https%3A%2F%2Fblog.google%2Fai">Google AI Blog</a><a class="result__snippet">Official update</a>`)
				}
			}))
			defer server.Close()

			tool, err := NewWebSearchTool(config.WebSearchConfig{
				Enabled:    true,
				Provider:   provider,
				BaseURL:    server.URL,
				APIKeyEnv:  "TEST_SEARCH_KEY",
				MaxResults: 5,
				TimeoutSec: 5,
			}, server.Client())
			if err != nil {
				t.Fatal(err)
			}
			out, err := tool.Execute(context.Background(), `{"query":"latest release"}`)
			if err != nil {
				t.Fatal(err)
			}
			if len(out.Evidence) != 1 || out.Evidence[0].Tool != "WebSearch" || !out.Evidence[0].OK || len(out.Evidence[0].URLs) != 1 {
				t.Fatalf("unexpected web search evidence: %+v", out.Evidence)
			}
		})
	}
}

func TestWebFetchSSRFGuardAndHTMLStrip(t *testing.T) {
	tool, err := NewWebFetchTool(config.WebFetchConfig{Enabled: true, TimeoutSec: 5, MaxBytes: 65536, MaxExcerptRunes: 1000})
	if err != nil {
		t.Fatal(err)
	}
	for _, blocked := range []string{
		"http://127.0.0.1:8080/secret",
		"http://localhost:18088/api/config",
		"http://169.254.169.254/latest/meta-data/",
		"http://10.0.0.1/admin",
		"file:///etc/passwd",
	} {
		if _, err := tool.Execute(context.Background(), `{"url":"`+blocked+`"}`); err == nil {
			t.Fatalf("expected SSRF block for %s", blocked)
		}
	}

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = io.WriteString(w, `<html><head><script>alert(1)</script><style>body{}</style></head><body><h1>Title</h1><p>Hello &amp; world</p></body></html>`)
	}))
	defer server.Close()

	tool.allowLoopbackForTest = true
	out, err := tool.Execute(context.Background(), `{"url":"`+server.URL+`"}`)
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Evidence) != 1 || out.Evidence[0].Tool != "WebFetch" || !out.Evidence[0].OK || !strings.Contains(out.Evidence[0].Text, "Hello & world") || strings.Contains(out.Evidence[0].Text, "alert(1)") {
		t.Fatalf("unexpected web fetch output: %+v", out.Evidence)
	}
}

func TestReadOnlyMCPDiscoveryFiltersNonReadOnlyTools(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Method string `json:"method"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		switch req.Method {
		case "tools/list":
			_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":1,"result":{"tools":[
				{"name":"lookup_doc","description":"Read docs","annotations":{"readOnlyHint":true,"destructiveHint":false}},
				{"name":"delete_doc","description":"Delete docs","annotations":{"readOnlyHint":false,"destructiveHint":true}},
				{"name":"unannotated_tool","description":"No hint"}
			]}}`)
		case "tools/call":
			_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":2,"result":{"content":[{"type":"text","text":"doc result"}]}}`)
		}
	}))
	defer server.Close()

	discovered, err := DiscoverReadOnlyMCPTools(context.Background(), config.MCPServerConfig{
		ID:           "docs-mcp",
		URL:          server.URL,
		AllowedTools: []string{"lookup_doc", "delete_doc", "unannotated_tool"},
		TimeoutSec:   5,
	}, server.Client())
	if err != nil {
		t.Fatal(err)
	}
	if len(discovered) != 1 || discovered[0].Name() != "lookup_doc" {
		t.Fatalf("expected only read-only lookup_doc, got %+v", discovered)
	}
	out, err := discovered[0].Execute(context.Background(), `{"q":"test"}`)
	if err != nil || out.Content != "doc result" {
		t.Fatalf("unexpected mcp call output: %+v %v", out, err)
	}
}
