package httpapi

import (
	"context"
	"log/slog"
	"strings"
	"sync"
)

func newTextLogger(buf *strings.Builder) *slog.Logger {
	return slog.New(slog.NewTextHandler(buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
}

type fakeCatalog struct {
	items []CatalogItem
	err   error
}

func (f *fakeCatalog) ListPublished(context.Context) ([]CatalogItem, error) {
	return f.items, f.err
}

type fakeFeedback struct {
	mu     sync.Mutex
	inputs []FeedbackInput
	id     string
	err    error
}

func (f *fakeFeedback) InsertFeedback(_ context.Context, input FeedbackInput) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return "", f.err
	}
	f.inputs = append(f.inputs, input)
	if f.id != "" {
		return f.id, nil
	}
	return "11111111-1111-4111-8111-111111111111", nil
}

func (f *fakeFeedback) calls() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.inputs)
}
