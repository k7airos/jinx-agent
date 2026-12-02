package llm

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

const maxResponseBytes = 4 << 20

type APIError struct {
	Code       string
	StatusCode int
}

func (e *APIError) Error() string {
	if e.StatusCode > 0 {
		return fmt.Sprintf("llm %s (status=%d)", e.Code, e.StatusCode)
	}
	return "llm " + e.Code
}

type Message struct {
	Role             string     `json:"role"`
	Content          string     `json:"content,omitempty"`
	ReasoningContent string     `json:"reasoning_content,omitempty"`
	ToolCallID       string     `json:"tool_call_id,omitempty"`
	ToolCalls        []ToolCall `json:"tool_calls,omitempty"`
}

type ToolCall struct {
	ID       string       `json:"id"`
	Type     string       `json:"type"`
	Function FunctionCall `json:"function"`
}

type FunctionCall struct {
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

type ToolDefinition struct {
	Type     string             `json:"type"`
	Function FunctionDefinition `json:"function"`
}

type FunctionDefinition struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	Parameters  map[string]any `json:"parameters"`
}

type ChatRequest struct {
	Model     string
	Messages  []Message
	Tools     []ToolDefinition
	MaxTokens int
}

type ChatResponse struct {
	Content          string
	ReasoningContent string
	ToolCalls        []ToolCall
	FinishReason     string
	ModelUsed        string
}

type Client interface {
	Chat(ctx context.Context, req ChatRequest) (ChatResponse, error)
}

type Options struct {
	BaseURL          string
	APIKeyEnv        string
	DefaultMaxTokens int
	Timeout          time.Duration
	OmitToolChoice   bool
	HTTPClient       *http.Client
}

type OpenAIClient struct {
	endpoint         string
	apiKeyEnv        string
	defaultMaxTokens int
	omitToolChoice   bool
	client           *http.Client
}

func NewOpenAIClient(opts Options) (*OpenAIClient, error) {
	parsed, err := url.Parse(strings.TrimSpace(opts.BaseURL))
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
		return nil, errors.New("invalid llm baseURL")
	}
	base := strings.TrimRight(opts.BaseURL, "/")
	if strings.HasSuffix(base, "/v1") {
		base = strings.TrimSuffix(base, "/v1")
	}
	endpoint := base + "/v1/chat/completions"

	client := http.Client{Timeout: opts.Timeout}
	if opts.HTTPClient != nil {
		client = *opts.HTTPClient
	}
	if client.Timeout <= 0 {
		client.Timeout = 60 * time.Second
	}
	client.CheckRedirect = func(*http.Request, []*http.Request) error {
		return &APIError{Code: "redirect_forbidden"}
	}
	if client.Transport == nil {
		transport := http.DefaultTransport.(*http.Transport).Clone()
		host := parsed.Hostname()
		if strings.EqualFold(host, "localhost") || (net.ParseIP(host) != nil && net.ParseIP(host).IsLoopback()) {
			transport.Proxy = nil
		}
		client.Transport = transport
	}
	return &OpenAIClient{
		endpoint:         endpoint,
		apiKeyEnv:        opts.APIKeyEnv,
		defaultMaxTokens: opts.DefaultMaxTokens,
		omitToolChoice:   opts.OmitToolChoice,
		client:           &client,
	}, nil
}

func (c *OpenAIClient) Chat(ctx context.Context, req ChatRequest) (ChatResponse, error) {
	if strings.TrimSpace(req.Model) == "" || len(req.Messages) == 0 {
		return ChatResponse{}, &APIError{Code: "invalid_request"}
	}
	maxTokens := req.MaxTokens
	if maxTokens <= 0 {
		maxTokens = c.defaultMaxTokens
	}
	payload := struct {
		Model      string           `json:"model"`
		Messages   []Message        `json:"messages"`
		Stream     bool             `json:"stream"`
		MaxTokens  int              `json:"max_tokens,omitempty"`
		Tools      []ToolDefinition `json:"tools,omitempty"`
		ToolChoice string           `json:"tool_choice,omitempty"`
	}{
		Model:     req.Model,
		Messages:  req.Messages,
		Stream:    false,
		MaxTokens: maxTokens,
	}
	if len(req.Tools) > 0 {
		payload.Tools = req.Tools
		if !c.omitToolChoice {
			payload.ToolChoice = "auto"
		}
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return ChatResponse{}, &APIError{Code: "marshal_error"}
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint, bytes.NewReader(body))
	if err != nil {
		return ChatResponse{}, &APIError{Code: "request_build_error"}
	}
	httpReq.Header.Set("Content-Type", "application/json")
	if c.apiKeyEnv != "" {
		if token := strings.TrimSpace(os.Getenv(c.apiKeyEnv)); token != "" {
			httpReq.Header.Set("Authorization", "Bearer "+token)
		}
	}

	resp, err := c.client.Do(httpReq)
	if err != nil {
		if ctx.Err() != nil {
			return ChatResponse{}, ctx.Err()
		}
		return ChatResponse{}, &APIError{Code: "transport_error"}
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		return ChatResponse{}, &APIError{Code: classifyStatus(resp.StatusCode), StatusCode: resp.StatusCode}
	}

	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err != nil || len(raw) > maxResponseBytes {
		return ChatResponse{}, &APIError{Code: "invalid_output"}
	}

	var decoded struct {
		Model   string `json:"model"`
		Choices []struct {
			FinishReason string `json:"finish_reason"`
			Message      struct {
				Content          *string    `json:"content"`
				ReasoningContent string     `json:"reasoning_content"`
				ToolCalls        []ToolCall `json:"tool_calls"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(raw, &decoded); err != nil || len(decoded.Choices) == 0 {
		return ChatResponse{}, &APIError{Code: "invalid_output"}
	}
	choice := decoded.Choices[0]
	content := ""
	if choice.Message.Content != nil {
		content = *choice.Message.Content
	}
	modelUsed := strings.TrimSpace(decoded.Model)
	if modelUsed == "" {
		modelUsed = req.Model
	}
	if choice.FinishReason == "length" {
		return ChatResponse{}, &APIError{Code: "truncated_output"}
	}
	if len(choice.Message.ToolCalls) > 0 {
		return ChatResponse{
			Content:          content,
			ReasoningContent: choice.Message.ReasoningContent,
			ToolCalls:        choice.Message.ToolCalls,
			FinishReason:     choice.FinishReason,
			ModelUsed:        modelUsed,
		}, nil
	}
	if choice.FinishReason != "" && choice.FinishReason != "stop" && choice.FinishReason != "end_turn" {
		return ChatResponse{}, &APIError{Code: "invalid_output"}
	}
	if strings.TrimSpace(content) == "" {
		return ChatResponse{}, &APIError{Code: "empty_output"}
	}
	return ChatResponse{
		Content:          content,
		ReasoningContent: choice.Message.ReasoningContent,
		FinishReason:     choice.FinishReason,
		ModelUsed:        modelUsed,
	}, nil
}

func classifyStatus(code int) string {
	switch {
	case code == http.StatusTooManyRequests:
		return "rate_limited"
	case code == http.StatusUnauthorized || code == http.StatusForbidden:
		return "auth_error"
	case code >= 400 && code < 500:
		return "bad_request"
	default:
		return "upstream_error"
	}
}
