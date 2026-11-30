package reqlog

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"testing"
)

func TestLoggerFallsBackToDefaultAndUsesContextLogger(t *testing.T) {
	var defBuf bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&defBuf, nil)))
	t.Cleanup(func() { slog.SetDefault(old) })

	Logger(context.Background()).Info("default")
	if !strings.Contains(defBuf.String(), "default") {
		t.Fatalf("expected default logger output, got %q", defBuf.String())
	}

	var reqBuf bytes.Buffer
	reqLogger := slog.New(slog.NewTextHandler(&reqBuf, nil)).With("request_id", "req-123")
	ctx := WithLogger(context.Background(), reqLogger)
	Logger(ctx).Info("scoped")
	if !strings.Contains(reqBuf.String(), "request_id=req-123") || !strings.Contains(reqBuf.String(), "scoped") {
		t.Fatalf("expected scoped logger output, got %q", reqBuf.String())
	}
}
