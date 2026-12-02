package memory

import "context"

type RecallRequest struct {
	BankID   string
	Query    string
	Tags     []string
	MaxItems int
	MaxChars int
}

type MemoryItem struct {
	ID        string   `json:"id,omitempty"`
	Content   string   `json:"content"`
	Kind      string   `json:"kind,omitempty"`
	Source    string   `json:"source,omitempty"`
	Tags      []string `json:"tags,omitempty"`
	Timestamp string   `json:"timestamp,omitempty"`
}

type RetainRequest struct {
	BankID     string
	Content    string
	Tags       []string
	DocumentID string
	Context    string
}

type Provider interface {
	Name() string
	Enabled() bool
	Recall(ctx context.Context, req RecallRequest) ([]MemoryItem, error)
	RetainAsync(req RetainRequest) error
	Health(ctx context.Context) error
	Close() error
}
