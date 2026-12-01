package httpapi

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/luke-king-0/ReadyBorrow/api/internal/config"
	"github.com/luke-king-0/ReadyBorrow/api/internal/funnel"
)

func postEvent(c funnel.Counter, body string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodPost, "/api/events", strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	NewRouter(config.Config{}, nil, nil, nil, nil, nil, nil, nil, nil, c, nil).ServeHTTP(w, r)
	return w
}

type recordedEvents []string

func (r *recordedEvents) Add(_ context.Context, name string, _ time.Time) error {
	*r = append(*r, name)
	return nil
}

func TestEventsCountsEachStep(t *testing.T) {
	var recorded recordedEvents
	want := append(slices.Clone(funnel.Steps[:]), "page_view")
	for _, name := range want {
		if w := postEvent(&recorded, `{"name":"`+name+`"}`); w.Code != http.StatusNoContent || w.Body.Len() != 0 {
			t.Fatalf("%s: %d %s", name, w.Code, w.Body)
		}
	}
	if !slices.Equal(recorded, want) {
		t.Errorf("counted %v, want %v", recorded, want)
	}
}

func TestEventsRejectsBadInput(t *testing.T) {
	m := funnel.NewMemory()
	for name, tc := range map[string]struct{ body, code string }{
		"unknown name":    {`{"name":"signup"}`, "invalid_event"},
		"unknown product": {`{"name":"page_view","product":"tents"}`, "invalid_event"},
		"empty name":      {`{}`, "invalid_event"},
		"bad json":        {`nope`, "invalid_json"},
		"extra field":     {`{"name":"page_view","id":"abc"}`, "invalid_json"},
		"trailing":        {`{"name":"page_view"}{}`, "invalid_json"},
	} {
		w := postEvent(m, tc.body)
		if w.Code != http.StatusBadRequest || errCode(t, w) != tc.code {
			t.Errorf("%s: %d %s", name, w.Code, w.Body)
		}
	}
}

func TestEventsPartyProductPrefix(t *testing.T) {
	var recorded recordedEvents
	for _, body := range []string{
		`{"name":"quote_shown","product":"party"}`,
		`{"name":"quote_shown","product":"moving"}`,
	} {
		if w := postEvent(&recorded, body); w.Code != http.StatusNoContent {
			t.Fatalf("%s: %d %s", body, w.Code, w.Body)
		}
	}
	want := []string{"party_quote_shown", "quote_shown"}
	if !slices.Equal(recorded, want) {
		t.Errorf("counted %v, want %v", recorded, want)
	}
}

func TestEventsBodyLimit(t *testing.T) {
	var recorded recordedEvents
	const event = `{"name":"page_view"}`
	atLimit := event + strings.Repeat(" ", 1024-len(event))
	if w := postEvent(&recorded, atLimit); w.Code != http.StatusNoContent {
		t.Errorf("at limit: %d %s", w.Code, w.Body)
	}
	if w := postEvent(&recorded, atLimit+" "); w.Code != http.StatusBadRequest || errCode(t, w) != "invalid_json" {
		t.Errorf("above limit: %d %s", w.Code, w.Body)
	}
	if len(recorded) != 1 {
		t.Errorf("counted %v, want only one event", recorded)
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
