package httpapi

import (
	"context"
	"net/http"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/luke-king-0/Daywagon/api/internal/waitlist"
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
	// Website is the honeypot: hidden on the page, so only a bot fills it.
	Website string `json:"website"`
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

// honeypotFilled reports whether a bot filled the hidden field and logs it. The log carries the route only, never
// the value or anything about the sender.
func honeypotFilled(ctx context.Context, website, route string) bool {
	if strings.TrimSpace(website) == "" {
		return false
	}
	RequestLogger(ctx).InfoContext(ctx, "bot honeypot", "event", "bot.honeypot", "route", route)
	return true
}

// joinWaitlist saves a sign-up. It never logs the email or notes.
// TODO: Retire the prelaunch signup after checking direct API consumers and retention of existing leads.
func joinWaitlist(store waitlist.Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var req waitlistRequest
		if !decodeJSON(w, r, maxBody, &req) {
			return
		}
		// A bot gets the normal answer so it learns nothing, but nothing is stored.
		if honeypotFilled(r.Context(), req.Website, "/api/waitlist") {
			writeJSON(w, http.StatusCreated, map[string]string{"status": "joined"})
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
			logErrorKind(ctx, "waitlist add failed", err)
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "waitlist_unavailable"})
			return
		}
		writeJSON(w, http.StatusCreated, map[string]string{"status": "joined"})
	}
}
