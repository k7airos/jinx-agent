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
