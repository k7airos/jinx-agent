package memory

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/k7airos/jinx-agent/internal/config"
)

var unsafeBankChars = regexp.MustCompile(`[^a-zA-Z0-9._-]+`)

type HindsightProvider struct {
	baseURL         string
	apiKeyEnv       string
	bankPrefix      string
	defaultTags     []string
	recallTimeout   time.Duration
	maxRecallItems  int
	maxRecallChars  int
	batchSize       int
	flushInterval   time.Duration
	client          *http.Client
	queue           chan RetainRequest
	stopCh          chan struct{}
	wg              sync.WaitGroup
	closeOnce       sync.Once
}

func NewHindsightProvider(cfg config.MemoryConfig, client *http.Client) (*HindsightProvider, error) {
	base := strings.TrimRight(strings.TrimSpace(cfg.Hindsight.BaseURL), "/")
	if base == "" {
		return nil, errors.New("hindsight baseURL required")
	}
	if client == nil {
		client = &http.Client{Timeout: 15 * time.Second}
	}
	recallTimeout := time.Duration(cfg.RecallTimeoutMs) * time.Millisecond
	if recallTimeout <= 0 {
		recallTimeout = 500 * time.Millisecond
	}
	maxItems := cfg.MaxRecallItems
	if maxItems <= 0 {
		maxItems = 8
	}
	maxChars := cfg.MaxRecallChars
	if maxChars <= 0 {
		maxChars = 4000
	}
	batchSize := cfg.Hindsight.BatchSize
	if batchSize <= 0 {
		batchSize = 10
	}
	flushInterval := time.Duration(cfg.Hindsight.FlushIntervalSec) * time.Second
	if flushInterval <= 0 {
		flushInterval = 10 * time.Second
	}
	queueSize := cfg.Hindsight.QueueSize
	if queueSize <= 0 {
		queueSize = 128
	}
	p := &HindsightProvider{
		baseURL:        base,
		apiKeyEnv:      cfg.Hindsight.APIKeyEnv,
		bankPrefix:     cfg.Hindsight.BankPrefix,
		defaultTags:    append([]string(nil), cfg.Hindsight.DefaultTags...),
		recallTimeout:  recallTimeout,
		maxRecallItems: maxItems,
		maxRecallChars: maxChars,
		batchSize:      batchSize,
		flushInterval:  flushInterval,
		client:         client,
		queue:          make(chan RetainRequest, queueSize),
		stopCh:         make(chan struct{}),
	}
	p.wg.Add(1)
	go p.worker()
	return p, nil
}

func (p *HindsightProvider) Name() string  { return "hindsight" }
func (p *HindsightProvider) Enabled() bool { return true }

func (p *HindsightProvider) SanitizeBankID(raw string) string {
	clean := unsafeBankChars.ReplaceAllString(strings.TrimSpace(raw), "_")
	clean = strings.Trim(clean, "._-")
	if clean == "" {
		clean = "default"
	}
	bank := p.bankPrefix + clean
	if len(bank) > 128 {
		bank = bank[:128]
	}
	return bank
}

func (p *HindsightProvider) Recall(ctx context.Context, req RecallRequest) ([]MemoryItem, error) {
	query := strings.TrimSpace(req.Query)
	if query == "" {
		return nil, nil
	}
	maxItems := req.MaxItems
	if maxItems <= 0 || maxItems > p.maxRecallItems {
		maxItems = p.maxRecallItems
	}
	maxChars := req.MaxChars
	if maxChars <= 0 || maxChars > p.maxRecallChars {
		maxChars = p.maxRecallChars
	}
	recallCtx, cancel := context.WithTimeout(ctx, p.recallTimeout)
	defer cancel()

	bankID := p.SanitizeBankID(req.BankID)
	endpoint := fmt.Sprintf("%s/v1/default/banks/%s/recall", p.baseURL, url.PathEscape(bankID))
	payload := map[string]any{
		"query": query,
		"limit": maxItems,
	}
	if len(req.Tags) > 0 {
		payload["tags"] = req.Tags
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	httpReq, err := http.NewRequestWithContext(recallCtx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	p.applyHeaders(httpReq)
	resp, err := p.client.Do(httpReq)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		return nil, fmt.Errorf("hindsight recall http %d", resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, err
	}
	var decoded struct {
		Results []struct {
			ID        string   `json:"id"`
			Text      string   `json:"text"`
			Content   string   `json:"content"`
			Type      string   `json:"type"`
			Tags      []string `json:"tags"`
			Timestamp string   `json:"timestamp"`
		} `json:"results"`
	}
	if err := json.Unmarshal(raw, &decoded); err != nil {
		return nil, errors.New("invalid hindsight recall response")
	}
	items := make([]MemoryItem, 0, min(len(decoded.Results), maxItems))
	totalRunes := 0
	for _, r := range decoded.Results {
		if len(items) >= maxItems {
			break
		}
		text := strings.TrimSpace(r.Text)
		if text == "" {
			text = strings.TrimSpace(r.Content)
		}
		if text == "" {
			continue
		}
		runes := utf8.RuneCountInString(text)
		if totalRunes+runes > maxChars {
			break
		}
		totalRunes += runes
		items = append(items, MemoryItem{
			ID:        r.ID,
			Content:   text,
			Kind:      r.Type,
			Source:    "hindsight",
			Tags:      r.Tags,
			Timestamp: r.Timestamp,
		})
	}
	return items, nil
}

func (p *HindsightProvider) RetainAsync(req RetainRequest) error {
	content := strings.TrimSpace(req.Content)
	if content == "" || strings.EqualFold(content, "NONE") {
		return nil
	}
	req.Content = content
	select {
	case <-p.stopCh:
		return errors.New("hindsight provider closed")
	default:
	}
	select {
	case p.queue <- req:
		return nil
	default:
		return errors.New("hindsight retain queue full")
	}
}

func (p *HindsightProvider) Health(ctx context.Context) error {
	healthCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(healthCtx, http.MethodGet, p.baseURL+"/health", nil)
	if err != nil {
		return err
	}
	p.applyHeaders(req)
	resp, err := p.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("hindsight health http %d", resp.StatusCode)
	}
	return nil
}

func (p *HindsightProvider) Close() error {
	p.closeOnce.Do(func() {
		close(p.stopCh)
	})
	p.wg.Wait()
	return nil
}

func (p *HindsightProvider) worker() {
	defer p.wg.Done()
	ticker := time.NewTicker(p.flushInterval)
	defer ticker.Stop()

	pending := map[string][]RetainRequest{}
	flushAll := func() {
		for bank, items := range pending {
			if len(items) == 0 {
				continue
			}
			_ = p.flushBank(bank, items)
			delete(pending, bank)
		}
	}

	for {
		select {
		case req := <-p.queue:
			bank := p.SanitizeBankID(req.BankID)
			pending[bank] = append(pending[bank], req)
			if len(pending[bank]) >= p.batchSize {
				_ = p.flushBank(bank, pending[bank])
				delete(pending, bank)
			}
		case <-ticker.C:
			flushAll()
		case <-p.stopCh:
			for {
				select {
				case req := <-p.queue:
					bank := p.SanitizeBankID(req.BankID)
					pending[bank] = append(pending[bank], req)
				default:
					flushAll()
					return
				}
			}
		}
	}
}

func (p *HindsightProvider) flushBank(bankID string, batch []RetainRequest) error {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	type retainItem struct {
		Content    string   `json:"content"`
		Context    string   `json:"context,omitempty"`
		DocumentID string   `json:"document_id,omitempty"`
		Tags       []string `json:"tags,omitempty"`
	}
	items := make([]retainItem, 0, len(batch))
	for _, r := range batch {
		tags := mergeTags(p.defaultTags, r.Tags, "source:chat_untrusted", "container:"+r.BankID)
		items = append(items, retainItem{
			Content:    r.Content,
			Context:    r.Context,
			DocumentID: r.DocumentID,
			Tags:       tags,
		})
	}
	body, err := json.Marshal(map[string]any{"items": items})
	if err != nil {
		return err
	}
	endpoint := fmt.Sprintf("%s/v1/default/banks/%s/retain", p.baseURL, url.PathEscape(bankID))
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return err
	}
	p.applyHeaders(req)
	resp, err := p.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("hindsight retain http %d", resp.StatusCode)
	}
	return nil
}

func (p *HindsightProvider) applyHeaders(req *http.Request) {
	req.Header.Set("Content-Type", "application/json")
	if p.apiKeyEnv != "" {
		if tok := strings.TrimSpace(os.Getenv(p.apiKeyEnv)); tok != "" {
			req.Header.Set("Authorization", "Bearer "+tok)
		}
	}
}

func mergeTags(base, extra []string, fixed ...string) []string {
	seen := map[string]bool{}
	var out []string
	for _, list := range [][]string{base, extra, fixed} {
		for _, tag := range list {
			tag = strings.TrimSpace(tag)
			if tag == "" || seen[tag] {
				continue
			}
			seen[tag] = true
			out = append(out, tag)
		}
	}
	return out
}
