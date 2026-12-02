package llm

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestOpenAIClientOmitsToolChoiceWithoutToolsAndAcceptsRoutedModel(t *testing.T) {
	t.Setenv("TEST_MAGPIE_KEY", "demo-token-123")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/chat/completions" {
			t.Errorf("unexpected path: %s", r.URL.Path)
		}
		if r.Header.Get("Authorization") != "Bearer demo-token-123" {
			t.Errorf("missing auth header: %q", r.Header.Get("Authorization"))
		}
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		if _, hasTools := body["tools"]; hasTools {
			t.Errorf("tools must be omitted when empty: %+v", body)
		}
		if _, hasChoice := body["tool_choice"]; hasChoice {
			t.Errorf("tool_choice must be omitted when tools empty: %+v", body)
		}
		if body["max_tokens"] != float64(1024) {
			t.Errorf("unexpected max_tokens: %v", body["max_tokens"])
		}
		_, _ = io.WriteString(w, `{"model":"deepseek-chat-routed","choices":[{"finish_reason":"stop","message":{"content":"hello from magpie"}}]}`)
	}))
	defer server.Close()

	client, err := NewOpenAIClient(Options{BaseURL: server.URL + "/v1", APIKeyEnv: "TEST_MAGPIE_KEY", DefaultMaxTokens: 1024})
	if err != nil {
		t.Fatal(err)
	}
	resp, err := client.Chat(context.Background(), ChatRequest{
		Model:    "group/cheap-first",
		Messages: []Message{{Role: "system", Content: "sys"}, {Role: "user", Content: "hi"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if resp.Content != "hello from magpie" || resp.ModelUsed != "deepseek-chat-routed" {
		t.Fatalf("unexpected response: %+v", resp)
	}
}

func TestOpenAIClientToolCallsAndErrorClassification(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		model, _ := body["model"].(string)
		switch model {
		case "tool-model":
			if body["tool_choice"] != "auto" {
				t.Errorf("expected tool_choice=auto, got %v", body["tool_choice"])
			}
			_, _ = io.WriteString(w, `{"model":"tool-model","choices":[{"finish_reason":"tool_calls","message":{"content":null,"reasoning_content":"need search","tool_calls":[{"id":"call_1","type":"function","function":{"name":"web_search","arguments":"{\"query\":\"go\"}"}}]}}]}`)
		case "truncated":
			_, _ = io.WriteString(w, `{"model":"truncated","choices":[{"finish_reason":"length","message":{"content":"partial"}}]}`)
		case "rate-limit":
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = io.WriteString(w, "PRIVATE UPSTREAM RATE LIMIT BODY")
		case "end-turn":
			_, _ = io.WriteString(w, `{"model":"claude-routed","choices":[{"finish_reason":"end_turn","message":{"content":"ok"}}]}`)
		}
	}))
	defer server.Close()

	client, err := NewOpenAIClient(Options{BaseURL: server.URL})
	if err != nil {
		t.Fatal(err)
	}

	resp, err := client.Chat(context.Background(), ChatRequest{
		Model:    "tool-model",
		Messages: []Message{{Role: "user", Content: "search go"}},
		Tools:    []ToolDefinition{{Type: "function", Function: FunctionDefinition{Name: "web_search"}}},
	})
	if err != nil || len(resp.ToolCalls) != 1 || resp.ToolCalls[0].Function.Name != "web_search" || resp.ReasoningContent != "need search" {
		t.Fatalf("unexpected tool response: %+v %v", resp, err)
	}

	if resp, err := client.Chat(context.Background(), ChatRequest{Model: "end-turn", Messages: []Message{{Role: "user", Content: "hi"}}}); err != nil || resp.Content != "ok" {
		t.Fatalf("expected end_turn to succeed: %+v %v", resp, err)
	}

	_, err = client.Chat(context.Background(), ChatRequest{Model: "truncated", Messages: []Message{{Role: "user", Content: "hi"}}})
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.Code != "truncated_output" {
		t.Fatalf("expected truncated_output, got %v", err)
	}

	_, err = client.Chat(context.Background(), ChatRequest{Model: "rate-limit", Messages: []Message{{Role: "user", Content: "hi"}}})
	if !errors.As(err, &apiErr) || apiErr.Code != "rate_limited" || strings.Contains(err.Error(), "PRIVATE") {
		t.Fatalf("expected redacted rate_limited, got %v", err)
	}
}
