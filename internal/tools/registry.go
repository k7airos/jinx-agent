package tools

import (
	"context"
	"errors"
	"fmt"
	"sort"

	"github.com/k7airos/jinx-agent/internal/llm"
)

type WebEvidence struct {
	Tool      string   `json:"tool"`
	URLs      []string `json:"urls"`
	CheckedAt string   `json:"checkedAt"`
	OK        bool     `json:"ok"`
	Text      string   `json:"text"`
}

type ToolOutput struct {
	Content  string
	Evidence []WebEvidence
}

type Tool interface {
	Name() string
	Description() string
	Parameters() map[string]any
	ReadOnly() bool
	Execute(ctx context.Context, argsJSON string) (ToolOutput, error)
}

type ToolInfo struct {
	ID        string `json:"id"`
	ReadOnly  bool   `json:"readOnly"`
	Available bool   `json:"available"`
}

type Registry struct {
	tools map[string]Tool
	order []string
}

func NewRegistry() *Registry {
	return &Registry{tools: map[string]Tool{}}
}

func (r *Registry) Register(t Tool) error {
	if t == nil || t.Name() == "" {
		return errors.New("tool name required")
	}
	if !t.ReadOnly() {
		return fmt.Errorf("tool %q rejected: v1 jinx-agent only allows strictly read-only tools", t.Name())
	}
	if _, exists := r.tools[t.Name()]; exists {
		return fmt.Errorf("duplicate tool %q", t.Name())
	}
	r.tools[t.Name()] = t
	r.order = append(r.order, t.Name())
	sort.Strings(r.order)
	return nil
}

func (r *Registry) Get(name string) (Tool, bool) {
	if r == nil {
		return nil, false
	}
	t, ok := r.tools[name]
	return t, ok
}

func (r *Registry) Catalog() []ToolInfo {
	if r == nil {
		return []ToolInfo{}
	}
	out := make([]ToolInfo, 0, len(r.order))
	for _, name := range r.order {
		t := r.tools[name]
		out = append(out, ToolInfo{ID: t.Name(), ReadOnly: t.ReadOnly(), Available: true})
	}
	return out
}

func (r *Registry) ActiveDefinitions(allowed []string) ([]llm.ToolDefinition, map[string]Tool) {
	if r == nil || len(allowed) == 0 {
		return nil, nil
	}
	defs := make([]llm.ToolDefinition, 0, len(allowed))
	active := make(map[string]Tool, len(allowed))
	for _, name := range allowed {
		if _, dup := active[name]; dup {
			continue
		}
		t, ok := r.tools[name]
		if !ok || !t.ReadOnly() {
			continue
		}
		active[name] = t
		defs = append(defs, llm.ToolDefinition{
			Type: "function",
			Function: llm.FunctionDefinition{
				Name:        t.Name(),
				Description: t.Description(),
				Parameters:  t.Parameters(),
			},
		})
	}
	return defs, active
}
