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

	"github.com/luke-king-0/ReadyBorrow/api/internal/config"
	"github.com/luke-king-0/ReadyBorrow/api/internal/waitlist"
)

func postWaitlist(s waitlist.Store, body string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodPost, "/api/waitlist", strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	NewRouter(config.Config{}, nil, nil, nil, nil, nil, nil, nil, nil, nil, s).ServeHTTP(w, r)
	return w
}

func TestWaitlistJoin(t *testing.T) {
	m := waitlist.NewMemory()
	before := time.Now().Add(-time.Second)
	w := postWaitlist(m, `{"email":" pat@example.com ","product":"seating","eventMonth":"2027-06","guests":40,"notes":" Backyard party "}`)
	if w.Code != http.StatusCreated {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	got := m.Entries()
	if len(got) != 1 {
		t.Fatalf("entries = %+v", got)
	}
	e := got[0]
	if e.Email != "pat@example.com" || e.Product != "seating" || e.EventMonth != "2027-06" || e.Guests != 40 || e.Notes != "Backyard party" || e.CreatedAt.Before(before) {
		t.Errorf("entry = %+v", e)
	}
	// Only the email is required, and a repeat is stored twice.
	for range 2 {
		if w := postWaitlist(m, `{"email":"pat@example.com","product":"seating"}`); w.Code != http.StatusCreated {
			t.Fatalf("%d %s", w.Code, w.Body)
		}
	}
	if n := len(m.Entries()); n != 3 {
		t.Errorf("entries = %d, want 3", n)
	}
}

func TestWaitlistInvalid(t *testing.T) {
	m := waitlist.NewMemory()
	for name, body := range map[string]string{
		"no email":       `{"product":"seating"}`,
		"bad email":      `{"email":"nope","product":"seating"}`,
		"no domain dot":  `{"email":"a@b","product":"seating"}`,
		"no product":     `{"email":"a@b.co"}`,
		"other product":  `{"email":"a@b.co","product":"tents"}`,
		"month format":   `{"email":"a@b.co","product":"seating","eventMonth":"June 2027"}`,
		"month 13":       `{"email":"a@b.co","product":"seating","eventMonth":"2027-13"}`,
		"month with day": `{"email":"a@b.co","product":"seating","eventMonth":"2027-06-01"}`,
		"guests 0":       `{"email":"a@b.co","product":"seating","guests":0}`,
		"guests 501":     `{"email":"a@b.co","product":"seating","guests":501}`,
		"guests neg":     `{"email":"a@b.co","product":"seating","guests":-3}`,
		"notes long":     `{"email":"a@b.co","product":"seating","notes":"` + strings.Repeat("n", 301) + `"}`,
	} {
		if w := postWaitlist(m, body); w.Code != http.StatusBadRequest || errCode(t, w) != "invalid_waitlist" {
			t.Errorf("%s: %d %s", name, w.Code, w.Body)
		}
	}
	for name, body := range map[string]string{
		"not json":      `nope`,
		"unknown field": `{"email":"a@b.co","product":"seating","phone":"1"}`,
		"trailing":      `{"email":"a@b.co","product":"seating"}{}`,
		"guests string": `{"email":"a@b.co","product":"seating","guests":"4"}`,
	} {
		if w := postWaitlist(m, body); w.Code != http.StatusBadRequest || errCode(t, w) != "invalid_json" {
			t.Errorf("%s: %d %s", name, w.Code, w.Body)
		}
	}
	if len(m.Entries()) != 0 {
		t.Error("an invalid request was stored")
	}
	// Limits are inclusive.
	for _, body := range []string{
		`{"email":"a@b.co","product":"seating","guests":1}`,
		`{"email":"a@b.co","product":"seating","guests":500,"notes":"` + strings.Repeat("n", 300) + `"}`,
	} {
		if w := postWaitlist(m, body); w.Code != http.StatusCreated {
			t.Errorf("%d %s", w.Code, w.Body)
		}
	}
}

func TestWaitlistNilStore(t *testing.T) {
	w := postWaitlist(nil, `{"email":"a@b.co","product":"seating"}`)
	if w.Code != http.StatusServiceUnavailable || errCode(t, w) != "waitlist_unavailable" {
		t.Errorf("%d %s", w.Code, w.Body)
	}
	if w := postWaitlist(nil, `{"email":"bad","product":"seating"}`); w.Code != http.StatusBadRequest {
		t.Errorf("invalid with nil store = %d", w.Code)
	}
}

type failWaitlist struct{}

func (failWaitlist) Add(context.Context, waitlist.Entry) error {
	return errors.New("boom for pat@example.com")
}

func TestWaitlistFailureDoesNotLogPersonalData(t *testing.T) {
	var buf bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	t.Cleanup(func() { slog.SetDefault(old) })
	w := postWaitlist(failWaitlist{}, `{"email":"pat@example.com","product":"seating","notes":"secret note"}`)
	if w.Code != http.StatusServiceUnavailable || errCode(t, w) != "waitlist_unavailable" {
		t.Errorf("%d %s", w.Code, w.Body)
	}
	log := buf.String()
	if log == "" {
		t.Error("failure not logged")
	}
	for _, s := range []string{"pat@example.com", "secret note"} {
		if strings.Contains(log, s) {
			t.Errorf("log leaks %q: %s", s, log)
		}
	}
}

func TestWaitlistHoneypot(t *testing.T) {
	var buf bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	t.Cleanup(func() { slog.SetDefault(old) })
	m := waitlist.NewMemory()
	normal := postWaitlist(m, `{"email":"real@example.com","product":"seating"}`)
	bot := postWaitlist(m, `{"email":"bot@example.com","product":"seating","website":"spam.example"}`)
	if bot.Code != normal.Code || bot.Body.String() != normal.Body.String() {
		t.Errorf("bot got %d %s, real got %d %s", bot.Code, bot.Body, normal.Code, normal.Body)
	}
	if got := m.Entries(); len(got) != 1 || got[0].Email != "real@example.com" {
		t.Errorf("entries = %+v", got)
	}
	log := buf.String()
	if !strings.Contains(log, "bot.honeypot") || !strings.Contains(log, "/api/waitlist") {
		t.Errorf("log = %q", log)
	}
	for _, s := range []string{"bot@example.com", "spam.example"} {
		if strings.Contains(log, s) {
			t.Errorf("log leaks %q: %s", s, log)
		}
	}
	if w := postWaitlist(m, `{"email":"a@b.co","product":"seating","webSite":"x","phone":"1"}`); w.Code != http.StatusBadRequest || errCode(t, w) != "invalid_json" {
		t.Errorf("unknown field: %d %s", w.Code, w.Body)
	}
}

// A whitespace-only website counts as empty, so the sign-up is real.
func TestWaitlistBlankHoneypotIsStored(t *testing.T) {
	m := waitlist.NewMemory()
	normal := postWaitlist(waitlist.NewMemory(), `{"email":"real@example.com","product":"seating"}`)
	w := postWaitlist(m, `{"email":"real@example.com","product":"seating","website":"  "}`)
	if w.Code != normal.Code || w.Body.String() != normal.Body.String() {
		t.Errorf("blank honeypot got %d %s, normal got %d %s", w.Code, w.Body, normal.Code, normal.Body)
	}
	if got := m.Entries(); len(got) != 1 || got[0].Email != "real@example.com" {
		t.Errorf("entries = %+v", got)
	}
}
