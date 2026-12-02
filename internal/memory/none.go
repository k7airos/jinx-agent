package memory

import "context"

type NoneProvider struct{}

func NewNoneProvider() *NoneProvider { return &NoneProvider{} }

func (*NoneProvider) Name() string  { return "none" }
func (*NoneProvider) Enabled() bool { return false }
func (*NoneProvider) Recall(context.Context, RecallRequest) ([]MemoryItem, error) {
	return nil, nil
}
func (*NoneProvider) RetainAsync(RetainRequest) error { return nil }
func (*NoneProvider) Health(context.Context) error    { return nil }
func (*NoneProvider) Close() error                    { return nil }
