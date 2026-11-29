package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/luke-king-0/ReadyBorrow/api/internal/waitlist"
)

const (
	maxWaitlistNotes  = 300
	maxWaitlistGuests = 500
)

type waitlistRequest struct {
	Email      string `json:"email"`
	Product    string `json:"product"`
	EventMonth string `json:"eventMonth"`
	Guests     *int   `json:"guests"`
	Notes      string `json:"notes"`
}

// entry validates and normalizes the request. ok is false for any bad input.
func (r waitlistRequest) entry() (waitlist.Entry, bool) {
	email := strings.TrimSpace(r.Email)
	notes := strings.TrimSpace(r.Notes)
	if r.Product != waitlist.ProductSeating || !plausibleEmail(email) ||
		utf8.RuneCountInString(notes) > maxWaitlistNotes || strings.ContainsFunc(notes, func(c rune) bool { return unicode.IsControl(c) && c != '\n' }) {
		return waitlist.Entry{}, false
	}
	e := waitlist.Entry{Email: email, Product: r.Product, Notes: notes}
	if r.EventMonth != "" {
		t, err := time.Parse("2006-01", r.EventMonth)
		if err != nil || t.Format("2006-01") != r.EventMonth {
			return waitlist.Entry{}, false
		}
		e.EventMonth = r.EventMonth
	}
	if r.Guests != nil {
		if *r.Guests < 1 || *r.Guests > maxWaitlistGuests {
			return waitlist.Entry{}, false
		}
		e.Guests = *r.Guests
	}
	return e, true
}

// joinWaitlist saves a sign-up. It never logs the email or notes.
func joinWaitlist(store waitlist.Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var req waitlistRequest
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBody))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_json"})
			return
		}
		if err := dec.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_json"})
			return
		}
		e, ok := req.entry()
		if !ok {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_waitlist"})
			return
		}
		if store == nil {
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "waitlist_unavailable"})
			return
		}
		e.CreatedAt = time.Now()
		ctx, cancel := context.WithTimeout(r.Context(), lookupTimeout)
		defer cancel()
		if err := store.Add(ctx, e); err != nil {
			logErrorKind("waitlist add failed", err)
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "waitlist_unavailable"})
			return
		}
		writeJSON(w, http.StatusCreated, map[string]string{"status": "joined"})
	}
}
