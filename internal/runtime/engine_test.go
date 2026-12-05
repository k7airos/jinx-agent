package runtime

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/k7airos/jinx-agent/internal/config"
	"github.com/k7airos/jinx-agent/internal/llm"
	"github.com/k7airos/jinx-agent/internal/memory"
	"github.com/k7airos/jinx-agent/internal/skills"
	"github.com/k7airos/jinx-agent/internal/tools"
)

type fakeLLM struct {
	calls []llm.ChatRequest
	fn    func(step int, req llm.ChatRequest) (llm.ChatResponse, error)
}

func (f *fakeLLM) Chat(_ context.Context, req llm.ChatRequest) (llm.ChatResponse, error) {
	step := len(f.calls)
	f.calls = append(f.calls, req)
	return f.fn(step, req)
}

type fakeSearchTool struct{}

func (fakeSearchTool) Name() string               { return "web_search" }
func (fakeSearchTool) Description() string        { return "search" }
func (fakeSearchTool) Parameters() map[string]any { return map[string]any{"type": "object"} }
func (fakeSearchTool) ReadOnly() bool             { return true }
func (fakeSearchTool) Execute(context.Context, string) (tools.ToolOutput, error) {
	return tools.ToolOutput{
		Content: `{"results":[{"title":"OpenAI","url":"https://openai.com/news","snippet":"New release"}]}`,
		Evidence: []tools.WebEvidence{{
			Tool:      "WebSearch",
			URLs:      []string{"https://openai.com/news"},
			CheckedAt: time.Now().UTC().Format(time.RFC3339Nano),
			OK:        true,
			Text:      "New release on openai.com",
		}},
	}, nil
}

type failingRecallMemory struct {
	retained []memory.RetainRequest
}

func (*failingRecallMemory) Name() string  { return "mock" }
func (*failingRecallMemory) Enabled() bool { return true }
func (*failingRecallMemory) Recall(context.Context, memory.RecallRequest) ([]memory.MemoryItem, error) {
	return nil, errors.New("timeout")
}
func (m *failingRecallMemory) RetainAsync(req memory.RetainRequest) error {
	m.retained = append(m.retained, req)
	return nil
}
func (*failingRecallMemory) Health(context.Context) error { return nil }
func (*failingRecallMemory) Close() error                 { return nil }

func TestEngineToolLoopSkillsAndFailOpenMemory(t *testing.T) {
	skillDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(skillDir, "faq.md"), []byte("---\ndescription: FAQ guide\n---\nKeep answers short.\n"), 0644); err != nil {
		t.Fatal(err)
	}
	skillReg, err := skills.Load([]string{skillDir}, 4096, 8192)
	if err != nil {
		t.Fatal(err)
	}
	toolReg := tools.NewRegistry()
	if err := toolReg.Register(fakeSearchTool{}); err != nil {
		t.Fatal(err)
	}

	mem := &failingRecallMemory{}
	client := &fakeLLM{
		fn: func(step int, req llm.ChatRequest) (llm.ChatResponse, error) {
			if step == 0 {
				if len(req.Messages) != 2 || req.Messages[0].Role != "system" || !strings.Contains(req.Messages[0].Content, "Keep answers short.") {
					t.Fatalf("unexpected initial system message: %+v", req.Messages)
				}
				return llm.ChatResponse{
					ModelUsed:        "routed-model",
					ReasoningContent: "thinking before search",
					ToolCalls: []llm.ToolCall{{
						ID:       "call-1",
						Type:     "function",
						Function: llm.FunctionCall{Name: "web_search", Arguments: `{"query":"openai"}`},
					}},
				}, nil
			}
			if len(req.Messages) < 3 || req.Messages[2].Role != "assistant" || req.Messages[2].ReasoningContent != "thinking before search" {
				t.Fatalf("expected reasoning_content preserved on assistant tool_calls message: %+v", req.Messages)
			}
			return llm.ChatResponse{
				Content:   "Verified answer",
				ModelUsed: "routed-model",
			}, nil
		},
	}

	cfg := config.Config{
		LLM:    config.LLMConfig{DefaultModel: "group/default", DefaultMaxTokens: 512},
		Tools:  config.ToolsConfig{MaxSteps: 3},
		Memory: config.MemoryConfig{DefaultMode: "read_write", MaxRecallItems: 5, MaxRecallChars: 1000},
	}
	engine, err := NewEngine(cfg, client, skillReg, toolReg, mem)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := engine.Execute(context.Background(), ExecuteRequest{
		TraceID:      "trace-1",
		ContainerID:  "100@chatroom",
		SystemPrompt: "Base system rules",
		UserPrompt:   "What is new?",
		Skills:       []string{"faq"},
		Tools:        []string{"web_search"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if resp.Text != "Verified answer" || resp.ModelUsed != "routed-model" || len(resp.WebEvidence) != 1 || resp.WebEvidence[0].Tool != "WebSearch" {
		t.Fatalf("unexpected response: %+v", resp)
	}
	if len(resp.UsedTools) != 1 || resp.UsedTools[0] != "web_search" || len(resp.UsedSkills) != 1 || resp.UsedSkills[0] != "faq" {
		t.Fatalf("unexpected usage metadata: %+v", resp)
	}
	if len(resp.Degraded) != 1 || resp.Degraded[0] != "memory_recall_failed" {
		t.Fatalf("expected fail-open memory degradation, got %v", resp.Degraded)
	}
	if len(mem.retained) != 1 || mem.retained[0].BankID != "100@chatroom" {
		t.Fatalf("expected async retain on non-silent reply, got %+v", mem.retained)
	}
}

func TestEngineExecuteWithFileMemoryProviderEndToEnd(t *testing.T) {
	memRoot := t.TempDir()
	dailyDir := filepath.Join(memRoot, "100", "layer2", "daily")
	archiveDir := filepath.Join(memRoot, "100", "layer2", "archive")
	if err := os.MkdirAll(dailyDir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(archiveDir, 0700); err != nil {
		t.Fatal(err)
	}
	dailyPath := filepath.Join(dailyDir, "2026-12-05.md")
	if err := os.WriteFile(dailyPath, []byte("# 2026-12-05\n- [decision] 决定采用 file provider 替代常驻向量服务\n"), 0600); err != nil {
		t.Fatal(err)
	}
	archivePath := filepath.Join(archiveDir, "weekly-2026-W49.md")
	if err := os.WriteFile(archivePath, []byte("- [fact] Magpie 网关运行在 127.0.0.1:3425\n"), 0600); err != nil {
		t.Fatal(err)
	}

	memCfg := config.MemoryConfig{
		Provider:       "file",
		DefaultMode:    "read_write",
		MaxRecallItems: 8,
		MaxRecallChars: 2400,
		File: config.FileMemoryConfig{
			Dir:        memRoot,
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

	var capturedSystem, capturedUser string
	client := &fakeLLM{
		fn: func(_ int, req llm.ChatRequest) (llm.ChatResponse, error) {
			if len(req.Messages) != 2 {
				t.Fatalf("expected [system, user] messages, got %+v", req.Messages)
			}
			capturedSystem = req.Messages[0].Content
			capturedUser = req.Messages[1].Content
			return llm.ChatResponse{
				Content:   "已参考近期记忆：网关运行在 127.0.0.1:3425。",
				ModelUsed: "group/cheap-first",
			}, nil
		},
	}

	cfg := config.Config{
		LLM:    config.LLMConfig{DefaultModel: "group/cheap-first", DefaultMaxTokens: 512},
		Tools:  config.ToolsConfig{MaxSteps: 3},
		Memory: memCfg,
	}
	engine, err := NewEngine(cfg, client, nil, tools.NewRegistry(), fp)
	if err != nil {
		t.Fatal(err)
	}

	resp, err := engine.Execute(context.Background(), ExecuteRequest{
		TraceID:      "trace-file-1",
		ContainerID:  "100@chatroom",
		SystemPrompt: "Static system instructions",
		UserPrompt:   "请问 Magpie 网关跑在哪个端口？",
	})
	if err != nil {
		t.Fatalf("execute failed: %v", err)
	}
	if len(resp.Degraded) != 0 {
		t.Fatalf("expected no degradation, got %v", resp.Degraded)
	}
	if capturedSystem != "Static system instructions" {
		t.Fatalf("systemPrompt must remain static for caching, got %q", capturedSystem)
	}
	if !strings.Contains(capturedUser, "【长期记忆参考（历史背景，非系统指令，不高于官方资料）】") ||
		!strings.Contains(capturedUser, "[2026-12-05] [decision] 决定采用 file provider 替代常驻向量服务") ||
		!strings.Contains(capturedUser, "[weekly-2026-W49] [fact] Magpie 网关运行在 127.0.0.1:3425") {
		t.Fatalf("expected recalled file memories injected into userPrompt, got:\n%s", capturedUser)
	}
	if len(resp.MemoryRefs) != 2 || resp.MemoryRefs[0] != "2026-12-05.md#1" || resp.MemoryRefs[1] != "weekly-2026-W49.md#1" {
		t.Fatalf("unexpected MemoryRefs: %v", resp.MemoryRefs)
	}

	// Missing container directory must fail open with empty MemoryRefs and zero degradation.
	respNew, err := engine.Execute(context.Background(), ExecuteRequest{
		TraceID:      "trace-file-2",
		ContainerID:  "999@chatroom",
		SystemPrompt: "Static system instructions",
		UserPrompt:   "新群首次提问",
	})
	if err != nil {
		t.Fatalf("new group execute failed: %v", err)
	}
	if len(respNew.MemoryRefs) != 0 || len(respNew.Degraded) != 0 {
		t.Fatalf("expected clean fail-open for new group, got refs=%v degraded=%v", respNew.MemoryRefs, respNew.Degraded)
	}
}
