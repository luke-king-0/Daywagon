package notify

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"strings"
	"testing"

	"github.com/luke-king-0/ReadyBorrow/api/internal/bookings"
	"github.com/luke-king-0/ReadyBorrow/api/internal/reqlog"
)

func TestNoopLogsKindOnly(t *testing.T) {
	var buf bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&buf, nil)))
	t.Cleanup(func() { slog.SetDefault(old) })

	b := bookings.Booking{ID: "abc", HoldID: "hold1", Contact: bookings.Contact{Name: "Pat Doe", Email: "pat@example.com", Phone: "5135550100"}}
	ctx := reqlog.WithLogger(context.Background(), slog.Default().With("request_id", "req-notify-1"))
	Noop{}.BookingConfirmed(ctx, b)
	log := buf.String()
	for _, s := range []string{"Pat Doe", "pat@example.com", "5135550100", "abc", "hold1"} {
		if strings.Contains(log, s) {
			t.Errorf("log leaks %q", s)
		}
	}
	var record map[string]any
	if err := json.Unmarshal(buf.Bytes(), &record); err != nil {
		t.Fatalf("decode log: %v", err)
	}
	for field, want := range map[string]string{
		"msg": "notification skipped", "event": "notification.skipped", "kind": "booking_confirmed", "request_id": "req-notify-1",
	} {
		if record[field] != want {
			t.Errorf("%s = %v, want %q", field, record[field], want)
		}
	}
}
