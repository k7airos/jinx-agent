package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/k7airos/jinx-agent/internal/config"
	"github.com/k7airos/jinx-agent/internal/llm"
	"github.com/k7airos/jinx-agent/internal/memory"
	"github.com/k7airos/jinx-agent/internal/runtime"
	"github.com/k7airos/jinx-agent/internal/skills"
	"github.com/k7airos/jinx-agent/internal/tools"
)

type stubLLM struct{}

func (stubLLM) Chat(_ context.Context, req llm.ChatRequest) (llm.ChatResponse, error) {
	return llm.ChatResponse{Content: "hello reply", ModelUsed: req.Model}, nil
}

func TestHealthCatalogAuthAndExecute(t *testing.T) {
	t.Setenv("JINX_AGENT_TEST_TOKEN", "secret-local-token")
	cfg := config.Config{
		SchemaVersion: "1",
		Server:        config.ServerConfig{ListenAddr: "127.0.0.1:18100", AuthTokenEnv: "JINX_AGENT_TEST_TOKEN"},
		LLM:           config.LLMConfig{BaseURL: "http://127.0.0.1:3425", DefaultModel: "group/cheap-first", DefaultMaxTokens: 512, Models: []config.ModelSpec{{ID: "group/cheap-first", Label: "Cheap"}}},
		Tools:         config.ToolsConfig{MaxSteps: 3},
		Memory:        config.MemoryConfig{Provider: "none", DefaultMode: "none"},
	}
	skillReg, _ := skills.Load(nil, 4096, 8192)
	engine, err := runtime.NewEngine(cfg, stubLLM{}, skillReg, tools.NewRegistry(), memory.NewNoneProvider())
	if err != nil {
		t.Fatal(err)
	}
	srv := New(engine)

	// Health requires no auth
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/health", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"readOnly":true`) {
		t.Fatalf("unexpected health response: %d %s", rec.Code, rec.Body.String())
	}

	// Catalog requires auth
	rec = httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/catalog", nil))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 without token, got %d", rec.Code)
	}

	// Execute with auth succeeds
	req := httptest.NewRequest(http.MethodPost, "/v1/execute", strings.NewReader(`{"traceId":"t1","containerId":"100@chatroom","userPrompt":"hi"}`))
	req.Header.Set("Authorization", "Bearer secret-local-token")
	rec = httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d %s", rec.Code, rec.Body.String())
	}
	var resp runtime.ExecuteResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil || resp.Text != "hello reply" || resp.ModelUsed != "group/cheap-first" {
		t.Fatalf("unexpected execute response: %+v %v", resp, err)
	}
}

func TestHealthAndCatalogWithFileMemoryProvider(t *testing.T) {
	memDir := t.TempDir()
	memCfg := config.MemoryConfig{
		Provider:    "file",
		DefaultMode: "read_only",
		File: config.FileMemoryConfig{
			Dir:        memDir,
			WindowDays: 7,
			MaxItems:   8,
			MaxRunes:   2400,
		},
	}
	fp, err := memory.NewFileProvider(memCfg)
	if err != nil {
		t.Fatal(err)
	}
	defer fp.Close()

	cfg := config.Config{
		SchemaVersion: "1",
		Server:        config.ServerConfig{ListenAddr: "127.0.0.1:18100"},
		LLM:           config.LLMConfig{BaseURL: "http://127.0.0.1:3425", DefaultModel: "group/cheap-first", DefaultMaxTokens: 512},
		Tools:         config.ToolsConfig{MaxSteps: 3},
		Memory:        memCfg,
	}
	skillReg, _ := skills.Load(nil, 4096, 8192)
	engine, err := runtime.NewEngine(cfg, stubLLM{}, skillReg, tools.NewRegistry(), fp)
	if err != nil {
		t.Fatal(err)
	}
	srv := New(engine)

	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/health", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}
	var health struct {
		Memory struct {
			Provider string `json:"provider"`
			Enabled  bool   `json:"enabled"`
			Healthy  bool   `json:"healthy"`
		} `json:"memory"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &health); err != nil {
		t.Fatal(err)
	}
	if health.Memory.Provider != "file" || !health.Memory.Enabled || !health.Memory.Healthy {
		t.Fatalf("unexpected file memory health: %+v", health.Memory)
	}
	if strings.Contains(rec.Body.String(), memDir) {
		t.Fatalf("health response must not leak local directory path: %s", rec.Body.String())
	}

	// Catalog reports provider name without leaking local path.
	rec = httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/catalog", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"memoryProvider":"file"`) || strings.Contains(rec.Body.String(), memDir) {
		t.Fatalf("unexpected catalog response: %d %s", rec.Code, rec.Body.String())
	}
}
