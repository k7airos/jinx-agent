package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"sync/atomic"
	"time"

	"github.com/k7airos/jinx-agent/internal/config"
)

type mcpToolAdapter struct {
	serverURL    string
	authTokenEnv string
	name         string
	description  string
	parameters   map[string]any
	client       *http.Client
	reqCounter   *atomic.Int64
}

func (m *mcpToolAdapter) Name() string               { return m.name }
func (m *mcpToolAdapter) Description() string        { return m.description }
func (m *mcpToolAdapter) Parameters() map[string]any { return m.parameters }
func (m *mcpToolAdapter) ReadOnly() bool             { return true }

func (m *mcpToolAdapter) Execute(ctx context.Context, argsJSON string) (ToolOutput, error) {
	var args map[string]any
	if strings.TrimSpace(argsJSON) != "" {
		if err := json.Unmarshal([]byte(argsJSON), &args); err != nil {
			return ToolOutput{}, errors.New("invalid mcp tool arguments")
		}
	}
	if args == nil {
		args = map[string]any{}
	}
	id := m.reqCounter.Add(1)
	res, err := mcpCall(ctx, m.client, m.serverURL, m.authTokenEnv, id, "tools/call", map[string]any{
		"name":      m.name,
		"arguments": args,
	})
	if err != nil {
		return ToolOutput{}, err
	}
	var payload struct {
		IsError bool `json:"isError"`
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
	}
	if err := json.Unmarshal(res, &payload); err != nil {
		return ToolOutput{}, errors.New("invalid mcp tool response")
	}
	var text strings.Builder
	for _, item := range payload.Content {
		if item.Text != "" {
			if text.Len() > 0 {
				text.WriteByte('\n')
			}
			text.WriteString(item.Text)
		}
	}
	if payload.IsError {
		return ToolOutput{}, errors.New("mcp tool returned error")
	}
	return ToolOutput{Content: text.String()}, nil
}

// DiscoverReadOnlyMCPTools queries an operator-configured MCP HTTP JSON-RPC server
// and returns ONLY tools that are both in cfg.AllowedTools AND declare annotations.readOnlyHint == true.
func DiscoverReadOnlyMCPTools(ctx context.Context, cfg config.MCPServerConfig, client *http.Client) ([]Tool, error) {
	if client == nil {
		client = &http.Client{Timeout: time.Duration(cfg.TimeoutSec) * time.Second}
	}
	allow := make(map[string]bool, len(cfg.AllowedTools))
	for _, name := range cfg.AllowedTools {
		allow[name] = true
	}
	counter := &atomic.Int64{}
	res, err := mcpCall(ctx, client, cfg.URL, cfg.AuthTokenEnv, counter.Add(1), "tools/list", map[string]any{})
	if err != nil {
		return nil, err
	}
	var listed struct {
		Tools []struct {
			Name        string         `json:"name"`
			Description string         `json:"description"`
			InputSchema map[string]any `json:"inputSchema"`
			Annotations *struct {
				ReadOnlyHint    bool `json:"readOnlyHint"`
				DestructiveHint bool `json:"destructiveHint"`
			} `json:"annotations"`
		} `json:"tools"`
	}
	if err := json.Unmarshal(res, &listed); err != nil {
		return nil, errors.New("invalid mcp tools/list response")
	}
	var out []Tool
	for _, item := range listed.Tools {
		if !allow[item.Name] {
			continue
		}
		if item.Annotations == nil || !item.Annotations.ReadOnlyHint || item.Annotations.DestructiveHint {
			continue
		}
		schema := item.InputSchema
		if schema == nil {
			schema = map[string]any{"type": "object", "properties": map[string]any{}}
		}
		out = append(out, &mcpToolAdapter{
			serverURL:    cfg.URL,
			authTokenEnv: cfg.AuthTokenEnv,
			name:         item.Name,
			description:  item.Description,
			parameters:   schema,
			client:       client,
			reqCounter:   counter,
		})
	}
	return out, nil
}

func mcpCall(ctx context.Context, client *http.Client, endpoint, authTokenEnv string, id int64, method string, params any) (json.RawMessage, error) {
	body, err := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"id":      id,
		"method":  method,
		"params":  params,
	})
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	if authTokenEnv != "" {
		if tok := strings.TrimSpace(os.Getenv(authTokenEnv)); tok != "" {
			req.Header.Set("Authorization", "Bearer "+tok)
		}
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("mcp http %d", resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if err != nil {
		return nil, err
	}
	var envelope struct {
		Result json.RawMessage `json:"result"`
		Error  *struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(raw, &envelope); err != nil {
		return nil, errors.New("invalid mcp json-rpc envelope")
	}
	if envelope.Error != nil {
		return nil, fmt.Errorf("mcp rpc error %d", envelope.Error.Code)
	}
	return envelope.Result, nil
}
