package httpapi

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/luke-king-0/ReadyBorrow/api/internal/calendar"
	"github.com/luke-king-0/ReadyBorrow/api/internal/config"
	"github.com/luke-king-0/ReadyBorrow/api/internal/funnel"
)

func postEvent(c funnel.Counter, body string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	NewRouter(config.Config{}, nil, nil, nil, nil, nil, nil, nil, nil, c, nil).ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/api/events", strings.NewReader(body)))
	return w
}

func TestEventsCountsEachStep(t *testing.T) {
	m := funnel.NewMemory()
	for _, name := range funnel.Steps {
		if w := postEvent(m, `{"name":"`+name+`"}`); w.Code != http.StatusNoContent || w.Body.Len() != 0 {
			t.Fatalf("%s: %d %s", name, w.Code, w.Body)
		}
	}
	postEvent(m, `{"name":"page_view"}`)
	now := time.Now().In(calendar.NewYork())
	if got := m.Count(now.Format("2006-01"), now.Format("2006-01-02"), "page_view"); got != 2 {
		t.Errorf("page_view = %d", got)
	}
	if got := m.Count(now.Format("2006-01"), now.Format("2006-01-02"), "hold_created"); got != 1 {
		t.Errorf("hold_created = %d", got)
	}
}

func TestEventsRejectsBadInput(t *testing.T) {
	m := funnel.NewMemory()
	for name, tc := range map[string]struct{ body, code string }{
		"unknown name": {`{"name":"signup"}`, "invalid_event"},
		"empty name":   {`{}`, "invalid_event"},
		"bad json":     {`nope`, "invalid_json"},
		"extra field":  {`{"name":"page_view","id":"abc"}`, "invalid_json"},
		"trailing":     {`{"name":"page_view"}{}`, "invalid_json"},
		"too big":      {`{"name":"page_view","x":"` + strings.Repeat("a", 1100) + `"}`, "invalid_json"},
	} {
		w := postEvent(m, tc.body)
		if w.Code != http.StatusBadRequest || errCode(t, w) != tc.code {
			t.Errorf("%s: %d %s", name, w.Code, w.Body)
		}
	}
}

func TestEventsNilCounter(t *testing.T) {
	w := postEvent(nil, `{"name":"page_view"}`)
	if w.Code != http.StatusServiceUnavailable || errCode(t, w) != "events_unavailable" {
		t.Errorf("%d %s", w.Code, w.Body)
	}
	if w := postEvent(nil, `{"name":"nope"}`); w.Code != http.StatusBadRequest {
		t.Errorf("invalid name with nil counter = %d", w.Code)
	}
}

type failCounter struct{}

func (failCounter) Add(context.Context, string, time.Time) error { return errors.New("boom") }

func TestEventsCounterFailure(t *testing.T) {
	var buf bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	t.Cleanup(func() { slog.SetDefault(old) })
	w := postEvent(failCounter{}, `{"name":"page_view"}`)
	if w.Code != http.StatusServiceUnavailable || errCode(t, w) != "events_unavailable" {
		t.Errorf("%d %s", w.Code, w.Body)
	}
	if buf.Len() == 0 {
		t.Error("failure not logged")
	}
}
