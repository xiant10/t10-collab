package server

import (
	"bytes"
	"context"
	"log/slog"
	"sync"
	"testing"

	"t10-collab/internal/telemetry"
)

// logs captures what collab logs while a test runs.
type logs struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (l *logs) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(p)
}

func (l *logs) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.String()
}

func captureLogs(t *testing.T) *logs {
	t.Helper()
	l := &logs{}
	before := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(l, nil)))
	t.Cleanup(func() { slog.SetDefault(before) })
	// As main does: the log handler that adds trace and tenant IDs, and a tracer
	// provider that exports nothing.
	if _, err := telemetry.Setup(context.Background(), ""); err != nil {
		t.Fatal(err)
	}
	return l
}
