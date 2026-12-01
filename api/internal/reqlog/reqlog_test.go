package reqlog

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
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

func TestTypeNameNamesTheRealType(t *testing.T) {
	for name, tc := range map[string]struct {
		err  error
		want string
	}{
		"plain errors.New":    {errors.New("boom"), "untyped_error"},
		"wrapped errors.New":  {fmt.Errorf("a: %w", fmt.Errorf("b: %w", errors.New("boom"))), "untyped_error"},
		"wrapped typed error": {fmt.Errorf("read: %w", &fs.PathError{Op: "open", Path: "x", Err: errors.New("no")}), "*fs.PathError"},
		"joined typed error":  {errors.Join(&fs.PathError{}, errors.New("x")), "*fs.PathError"},
		"nil":                 {nil, "nil"},
	} {
		if got := TypeName(tc.err); got != tc.want {
			t.Errorf("%s: TypeName = %q, want %q", name, got, tc.want)
		}
	}
}

func TestHandlerAddsBookingIDFromContext(t *testing.T) {
	var buf bytes.Buffer
	logger := slog.New(NewHandler(slog.NewJSONHandler(&buf, nil))).With("request_id", "r1")
	ctx := WithLogger(context.Background(), logger)
	Logger(ctx).InfoContext(ctx, "before")
	SetBookingID(ctx, "abc")
	child, cancel := context.WithCancel(ctx)
	defer cancel()
	Logger(ctx).InfoContext(child, "after")
	lines := strings.Split(strings.TrimSpace(buf.String()), "\n")
	if len(lines) != 2 || strings.Contains(lines[0], "booking_id") || !strings.Contains(lines[1], `"booking_id":"abc"`) || !strings.Contains(lines[1], `"request_id":"r1"`) {
		t.Fatalf("lines = %q", lines)
	}
}
