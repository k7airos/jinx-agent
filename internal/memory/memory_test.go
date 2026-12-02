package memory

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/k7airos/jinx-agent/internal/config"
)

func TestNoneProviderIsNoop(t *testing.T) {
	p := NewNoneProvider()
	if p.Name() != "none" || p.Enabled() {
		t.Fatalf("unexpected none provider state")
	}
	items, err := p.Recall(context.Background(), RecallRequest{BankID: "g1", Query: "hi"})
	if err != nil || len(items) != 0 {
		t.Fatalf("expected empty recall: %+v %v", items, err)
	}
	if err := p.RetainAsync(RetainRequest{BankID: "g1", Content: "hi"}); err != nil {
		t.Fatal(err)
	}
	if err := p.Health(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := p.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestHindsightMockRecallTimeoutAndAsyncRetain(t *testing.T) {
	var (
		mu             sync.Mutex
		retainedPaths  []string
		retainedBodies []map[string]any
		slowRecall     bool
	)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/health":
			_, _ = io.WriteString(w, `{"status":"ok"}`)
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/recall"):
			mu.Lock()
			slow := slowRecall
			mu.Unlock()
			if slow {
				time.Sleep(200 * time.Millisecond)
			}
			_, _ = io.WriteString(w, `{"results":[{"id":"m1","text":"Group prefers Go over Python","type":"observation","tags":["source:chat_untrusted"]}]}`)
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/retain"):
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			retainedPaths = append(retainedPaths, r.URL.Path)
			retainedBodies = append(retainedBodies, body)
			mu.Unlock()
			_, _ = io.WriteString(w, `{"ok":true}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()

	p, err := NewHindsightProvider(config.MemoryConfig{
		Provider:        "hindsight",
		RecallTimeoutMs: 80,
		MaxRecallItems:  5,
		MaxRecallChars:  1000,
		Hindsight: config.HindsightConfig{
			BaseURL:          server.URL,
			BankPrefix:       "jinx-",
			BatchSize:        2,
			FlushIntervalSec: 1,
			QueueSize:        16,
		},
	}, server.Client())
	if err != nil {
		t.Fatal(err)
	}

	if err := p.Health(context.Background()); err != nil {
		t.Fatalf("health failed: %v", err)
	}

	items, err := p.Recall(context.Background(), RecallRequest{BankID: "100@chatroom", Query: "language preference"})
	if err != nil || len(items) != 1 || items[0].ID != "m1" {
		t.Fatalf("unexpected recall: %+v %v", items, err)
	}

	// Verify strict recall timeout triggers cleanly.
	mu.Lock()
	slowRecall = true
	mu.Unlock()
	if _, err := p.Recall(context.Background(), RecallRequest{BankID: "100@chatroom", Query: "slow"}); err == nil {
		t.Fatal("expected recall timeout error")
	}

	// Verify NONE is skipped and valid item is flushed on Close.
	if err := p.RetainAsync(RetainRequest{BankID: "100@chatroom", Content: "NONE"}); err != nil {
		t.Fatal(err)
	}
	if err := p.RetainAsync(RetainRequest{BankID: "100@chatroom", Content: "Alice asked about Go builds", DocumentID: "trace-1"}); err != nil {
		t.Fatal(err)
	}
	if err := p.Close(); err != nil {
		t.Fatal(err)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(retainedPaths) != 1 || retainedPaths[0] != "/v1/default/banks/jinx-100_chatroom/retain" {
		t.Fatalf("unexpected retain paths: %v", retainedPaths)
	}
	encoded, _ := json.Marshal(retainedBodies[0])
	if !strings.Contains(string(encoded), "source:chat_untrusted") || !strings.Contains(string(encoded), "container:100@chatroom") {
		t.Fatalf("missing expected isolation tags: %s", encoded)
	}
}
