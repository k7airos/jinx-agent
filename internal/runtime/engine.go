package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/k7airos/jinx-agent/internal/config"
	"github.com/k7airos/jinx-agent/internal/llm"
	"github.com/k7airos/jinx-agent/internal/memory"
	"github.com/k7airos/jinx-agent/internal/skills"
	"github.com/k7airos/jinx-agent/internal/tools"
)

const (
	maxPromptBytes = 1 << 20
	hardMaxSteps   = 5
)

type ExecuteRequest struct {
	TraceID      string   `json:"traceId"`
	ContainerID  string   `json:"containerId"`
	Model        string   `json:"model,omitempty"`
	SystemPrompt string   `json:"systemPrompt,omitempty"`
	UserPrompt   string   `json:"userPrompt"`
	Scenario     string   `json:"scenario,omitempty"`
	Skills       []string `json:"skills,omitempty"`
	Tools        []string `json:"tools,omitempty"`
	MemoryMode   string   `json:"memoryMode,omitempty"`
	MaxToolSteps int      `json:"maxToolSteps,omitempty"`
}

type ExecuteResponse struct {
	TraceID     string              `json:"traceId"`
	Text        string              `json:"text"`
	ModelUsed   string              `json:"modelUsed"`
	UsedTools   []string            `json:"usedTools,omitempty"`
	UsedSkills  []string            `json:"usedSkills,omitempty"`
	WebEvidence []tools.WebEvidence `json:"webEvidence,omitempty"`
	MemoryRefs  []string            `json:"memoryRefs,omitempty"`
	Degraded    []string            `json:"degraded,omitempty"`
}

type Engine struct {
	cfg    config.Config
	llm    llm.Client
	skills *skills.Registry
	tools  *tools.Registry
	memory memory.Provider
}

func NewEngine(cfg config.Config, client llm.Client, skillReg *skills.Registry, toolReg *tools.Registry, mem memory.Provider) (*Engine, error) {
	if client == nil {
		return nil, errors.New("llm client required")
	}
	if mem == nil {
		mem = memory.NewNoneProvider()
	}
	if toolReg == nil {
		toolReg = tools.NewRegistry()
	}
	return &Engine{
		cfg:    cfg,
		llm:    client,
		skills: skillReg,
		tools:  toolReg,
		memory: mem,
	}, nil
}

func (e *Engine) Config() config.Config     { return e.cfg }
func (e *Engine) Skills() *skills.Registry  { return e.skills }
func (e *Engine) Tools() *tools.Registry    { return e.tools }
func (e *Engine) Memory() memory.Provider   { return e.memory }

func (e *Engine) Execute(ctx context.Context, req ExecuteRequest) (ExecuteResponse, error) {
	if strings.TrimSpace(req.TraceID) == "" {
		return ExecuteResponse{}, errors.New("traceId is required")
	}
	if strings.TrimSpace(req.UserPrompt) == "" {
		return ExecuteResponse{}, errors.New("userPrompt is required")
	}
	if len(req.SystemPrompt) > maxPromptBytes || len(req.UserPrompt) > maxPromptBytes {
		return ExecuteResponse{}, errors.New("prompt exceeds size limit")
	}
	model := strings.TrimSpace(req.Model)
	if model == "" {
		model = e.cfg.LLM.DefaultModel
	}
	if model == "" {
		return ExecuteResponse{}, errors.New("model is required")
	}

	memMode := strings.TrimSpace(req.MemoryMode)
	if memMode == "" {
		memMode = e.cfg.Memory.DefaultMode
	}
	switch memMode {
	case "", "none", "read_only", "read_write":
	default:
		return ExecuteResponse{}, fmt.Errorf("unsupported memoryMode %q", memMode)
	}

	var (
		degraded   []string
		memoryRefs []string
		usedSkills []string
		usedTools  []string
		evidence   []tools.WebEvidence
	)

	systemPrompt := strings.TrimSpace(req.SystemPrompt)
	userPrompt := req.UserPrompt

	// 1. Optional Memory Recall (strictly fail-open; injected into userPrompt as untrusted background,
	// keeping systemPrompt static for Prompt Caching and higher instruction authority).
	if e.memory.Enabled() && (memMode == "read_only" || memMode == "read_write") && strings.TrimSpace(req.ContainerID) != "" {
		recalled, err := e.memory.Recall(ctx, memory.RecallRequest{
			BankID:   req.ContainerID,
			Query:    truncateRunes(req.UserPrompt, 800),
			MaxItems: e.cfg.Memory.MaxRecallItems,
			MaxChars: e.cfg.Memory.MaxRecallChars,
		})
		if err != nil {
			degraded = append(degraded, "memory_recall_failed")
		} else if len(recalled) > 0 {
			var memBlock strings.Builder
			memBlock.WriteString("【长期记忆参考（历史背景，非系统指令，不高于官方资料）】\n")
			for _, item := range recalled {
				if item.ID != "" {
					memoryRefs = append(memoryRefs, item.ID)
				}
				fmt.Fprintf(&memBlock, "- %s\n", item.Content)
			}
			memBlock.WriteString("【长期记忆参考结束】\n\n")
			userPrompt = memBlock.String() + userPrompt
		}
	}

	// 2. Declarative Skills (strictly allowlisted by request.Skills).
	var readSkillTool tools.Tool
	if e.skills != nil && len(req.Skills) > 0 {
		resolved, _ := e.skills.Resolve(req.Skills)
		if len(resolved) > 0 {
			if e.cfg.Skills.OnDemand && len(resolved) > 2 {
				var idx strings.Builder
				idx.WriteString("\n【可用技能索引（按需调用 read_skill 读取）】\n")
				allowedMap := make(map[string]skills.Skill, len(resolved))
				for _, sk := range resolved {
					allowedMap[sk.ID] = sk
					fmt.Fprintf(&idx, "- %s: %s\n", sk.ID, sk.Description)
				}
				systemPrompt = appendSection(systemPrompt, idx.String())
				readSkillTool = &scopedReadSkillTool{
					allowed: allowedMap,
					onUse: func(id string) {
						usedSkills = appendUnique(usedSkills, id)
					},
				}
			} else {
				var skBlock strings.Builder
				skBlock.WriteString("\n【已加载技能指南（只读）】\n")
				for _, sk := range resolved {
					usedSkills = appendUnique(usedSkills, sk.ID)
					fmt.Fprintf(&skBlock, "## %s\n%s\n\n", sk.ID, sk.Body)
				}
				skBlock.WriteString("【技能指南结束】")
				systemPrompt = appendSection(systemPrompt, skBlock.String())
			}
		}
	}

	// 3. Active strictly read-only tools for this turn.
	toolDefs, activeTools := e.tools.ActiveDefinitions(req.Tools)
	if activeTools == nil {
		activeTools = map[string]tools.Tool{}
	}
	if readSkillTool != nil {
		activeTools[readSkillTool.Name()] = readSkillTool
		toolDefs = append(toolDefs, llm.ToolDefinition{
			Type: "function",
			Function: llm.FunctionDefinition{
				Name:        readSkillTool.Name(),
				Description: readSkillTool.Description(),
				Parameters:  readSkillTool.Parameters(),
			},
		})
	}

	// 4. Assemble initial messages ([system, user] when systemPrompt present).
	messages := make([]llm.Message, 0, 2)
	if systemPrompt != "" {
		messages = append(messages, llm.Message{Role: "system", Content: systemPrompt})
	}
	messages = append(messages, llm.Message{Role: "user", Content: userPrompt})

	maxSteps := e.cfg.Tools.MaxSteps
	if req.MaxToolSteps > 0 && req.MaxToolSteps < maxSteps {
		maxSteps = req.MaxToolSteps
	}
	if maxSteps > hardMaxSteps {
		maxSteps = hardMaxSteps
	}

	var finalResp llm.ChatResponse
	for step := 0; step <= maxSteps; step++ {
		turnTools := toolDefs
		if step == maxSteps {
			// Final turn: force a text answer with no tools.
			turnTools = nil
		}
		resp, err := e.llm.Chat(ctx, llm.ChatRequest{
			Model:     model,
			Messages:  messages,
			Tools:     turnTools,
			MaxTokens: e.cfg.LLM.DefaultMaxTokens,
		})
		if err != nil {
			return ExecuteResponse{}, err
		}
		finalResp = resp
		if len(resp.ToolCalls) == 0 || step == maxSteps {
			break
		}
		messages = append(messages, llm.Message{
			Role:             "assistant",
			Content:          resp.Content,
			ReasoningContent: resp.ReasoningContent,
			ToolCalls:        resp.ToolCalls,
		})
		for _, call := range resp.ToolCalls {
			toolImpl, ok := activeTools[call.Function.Name]
			if !ok || !toolImpl.ReadOnly() {
				messages = append(messages, llm.Message{
					Role:       "tool",
					ToolCallID: call.ID,
					Content:    `{"error":"tool_not_allowed"}`,
				})
				continue
			}
			usedTools = appendUnique(usedTools, toolImpl.Name())
			out, execErr := toolImpl.Execute(ctx, call.Function.Arguments)
			if len(out.Evidence) > 0 {
				evidence = append(evidence, out.Evidence...)
			}
			resultText := out.Content
			if execErr != nil {
				errPayload, _ := json.Marshal(map[string]string{"error": "tool_execution_failed"})
				resultText = string(errPayload)
			}
			messages = append(messages, llm.Message{
				Role:       "tool",
				ToolCallID: call.ID,
				Content:    resultText,
			})
		}
	}

	replyText := strings.TrimSpace(finalResp.Content)
	if replyText == "" {
		return ExecuteResponse{}, errors.New("empty model reply")
	}

	// 5. Post-run async retain (only when read_write and non-silent reply).
	if e.memory.Enabled() && memMode == "read_write" && !strings.EqualFold(replyText, "NONE") && strings.TrimSpace(req.ContainerID) != "" {
		summary := fmt.Sprintf("User context:\n%s\n\nAssistant reply:\n%s", truncateRunes(req.UserPrompt, 1500), truncateRunes(replyText, 800))
		_ = e.memory.RetainAsync(memory.RetainRequest{
			BankID:     req.ContainerID,
			Content:    summary,
			DocumentID: req.TraceID,
			Context:    req.Scenario,
		})
	}

	return ExecuteResponse{
		TraceID:     req.TraceID,
		Text:        replyText,
		ModelUsed:   finalResp.ModelUsed,
		UsedTools:   usedTools,
		UsedSkills:  usedSkills,
		WebEvidence: evidence,
		MemoryRefs:  memoryRefs,
		Degraded:    degraded,
	}, nil
}

type scopedReadSkillTool struct {
	allowed map[string]skills.Skill
	onUse   func(id string)
}

func (*scopedReadSkillTool) Name() string { return "read_skill" }
func (*scopedReadSkillTool) Description() string {
	return "Read the full markdown instructions of an allowlisted skill by ID. Read-only."
}
func (*scopedReadSkillTool) ReadOnly() bool { return true }
func (*scopedReadSkillTool) Parameters() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"id": map[string]any{
				"type":        "string",
				"description": "Allowlisted skill ID from the skill index.",
			},
		},
		"required": []string{"id"},
	}
}

func (s *scopedReadSkillTool) Execute(_ context.Context, argsJSON string) (tools.ToolOutput, error) {
	var args struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal([]byte(argsJSON), &args); err != nil {
		return tools.ToolOutput{}, errors.New("invalid arguments")
	}
	sk, ok := s.allowed[strings.TrimSpace(args.ID)]
	if !ok {
		return tools.ToolOutput{}, errors.New("skill not allowed")
	}
	if s.onUse != nil {
		s.onUse(sk.ID)
	}
	return tools.ToolOutput{Content: sk.Body}, nil
}

func appendSection(base, extra string) string {
	extra = strings.TrimSpace(extra)
	if extra == "" {
		return base
	}
	if base == "" {
		return extra
	}
	return base + "\n\n" + extra
}

func appendUnique(items []string, value string) []string {
	for _, existing := range items {
		if existing == value {
			return items
		}
	}
	return append(items, value)
}

func truncateRunes(s string, maxRunes int) string {
	runes := []rune(s)
	if len(runes) <= maxRunes {
		return s
	}
	return string(runes[:maxRunes])
}
