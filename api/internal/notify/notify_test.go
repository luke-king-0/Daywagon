package notify

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"testing"

	"github.com/luke-king-0/ReadyBorrow/api/internal/bookings"
)

func TestNoopLogsKindOnly(t *testing.T) {
	var buf bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	t.Cleanup(func() { slog.SetDefault(old) })

	b := bookings.Booking{ID: "abc", HoldID: "hold1", Contact: bookings.Contact{Name: "Pat Doe", Email: "pat@example.com", Phone: "5135550100"}}
	Noop{}.BookingConfirmed(context.Background(), b)
	log := buf.String()
	if !strings.Contains(log, "booking_confirmed") {
		t.Errorf("log = %q", log)
	}
	for _, s := range []string{"Pat Doe", "pat@example.com", "5135550100", "abc", "hold1"} {
		if strings.Contains(log, s) {
			t.Errorf("log leaks %q", s)
		}
	}
}
