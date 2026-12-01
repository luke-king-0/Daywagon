package httpapi

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"

	"github.com/luke-king-0/ReadyBorrow/api/internal/balance"
	"github.com/luke-king-0/ReadyBorrow/api/internal/blocks"
	"github.com/luke-king-0/ReadyBorrow/api/internal/bookings"
	"github.com/luke-king-0/ReadyBorrow/api/internal/calendar"
	"github.com/luke-king-0/ReadyBorrow/api/internal/config"
	"github.com/luke-king-0/ReadyBorrow/api/internal/notify"
	"github.com/luke-king-0/ReadyBorrow/api/internal/payments"
	"github.com/luke-king-0/ReadyBorrow/api/internal/reqlog"
	"github.com/luke-king-0/ReadyBorrow/api/internal/stock"
)

const (
	// maxReturnedCount bounds a tote or dolly count at collection: more than the whole stock is a typo.
	maxReturnedCount = 200
	maxReasonRunes   = 500
	defaultBlockDays = 90
	maxBlockRange    = 366
)

// bookingForAction reads the booking an admin action targets, answering 400, 404 and 503 itself.
func bookingForAction(ctx context.Context, w http.ResponseWriter, r *http.Request, store bookings.Store) (bookings.Booking, bool) {
	id := chi.URLParam(r, "id")
	if !bookings.ValidID(id) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_booking"})
		return bookings.Booking{}, false
	}
	if store == nil {
		storeUnavailable(w, "booking_unavailable")
		return bookings.Booking{}, false
	}
	reqlog.SetBookingID(ctx, id)
	b, err := store.Get(ctx, id)
	if errors.Is(err, bookings.ErrNotFound) {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "not_found"})
		return bookings.Booking{}, false
	}
	if err != nil {
		scheduleReadFailed(ctx, w, "admin booking read failed", err)
		return bookings.Booking{}, false
	}
	return b, true
}

func wrongStatus(w http.ResponseWriter) {
	writeJSON(w, http.StatusConflict, map[string]string{"error": "wrong_status"})
}

func nowEntry(action string, d bookings.HistoryDetails) bookings.HistoryEntry {
	return bookings.HistoryEntry{Action: action, At: time.Now().UTC().Format(time.RFC3339), Details: d}
}

// applyOrFail runs the transition and answers 409 or 503. It reports whether the caller may go on.
func applyOrFail(ctx context.Context, w http.ResponseWriter, store bookings.Store, id string, t bookings.Transition) bool {
	if !applyResult(ctx, w, store.Apply(ctx, id, t), t.Entry.Action) {
		return false
	}
	logTransition(ctx, t.Entry.Action)
	return true
}

// applyResult answers 409 or 503 for a failed Apply, and reports whether the caller may go on.
func applyResult(ctx context.Context, w http.ResponseWriter, err error, action string) bool {
	if errors.Is(err, bookings.ErrWrongStatus) || errors.Is(err, bookings.ErrTripChanged) {
		wrongStatus(w)
		return false
	}
	if err != nil {
		logOperationError(ctx, "booking.transition", transitionOperation(action), "admin action failed", err)
		storeUnavailable(w, "booking_unavailable")
		return false
	}
	return true
}

// adminDelivered records delivery against the displayed trip revision and then attempts the pinned balance intent.
// The delivery stands regardless of the payment outcome, which is returned separately.
func adminDelivered(store bookings.Store, pay payments.Checkout, notifier notify.Notifier) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), dayTimeout)
		defer cancel()
		b, ok := bookingForAction(ctx, w, r, store)
		if !ok {
			return
		}
		if b.Status != bookings.StatusConfirmed {
			wrongStatus(w)
			return
		}
		var req struct {
			Revision *int `json:"revision"`
			// Items is the count of each item left at the door. A party booking must give it; a tote booking has none.
			Items map[string]*int `json:"items"`
		}
		if !decodeJSON(w, r, maxBody, &req) {
			return
		}
		if req.Revision == nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "revision_required"})
			return
		}
		t := bookings.Transition{From: bookings.StatusConfirmed, To: bookings.StatusDelivered, Entry: nowEntry("delivered", bookings.HistoryDetails{}), ExpectedRevision: req.Revision}
		resp := map[string]any{"id": b.ID, "status": bookings.StatusDelivered}
		shortDelivery := false
		if isParty(b) {
			left, ok := parseCounts(req.Items, partyItemKeys)
			if !ok {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_counts"})
				return
			}
			t.CountsOut = &left
			t.Entry = nowEntry("delivered", bookings.HistoryDetails{Counts: &left})
			shortDelivery = left.Short(orderedCounts(b))
			resp["countsOut"], resp["shortDelivery"] = left, shortDelivery
		} else if len(req.Items) > 0 {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_counts"})
			return
		}
		if !applyOrFail(ctx, w, store, b.ID, t) {
			return
		}
		if shortDelivery {
			// Pause automatic balance collection when fewer items were left than ordered, so the owner adjusts before charging.
			resp["balance"] = "held"
		} else {
			resp["balance"] = chargeOnDelivery(r.Context(), store, pay, notifier, b)
		}
		writeJSON(w, http.StatusOK, resp)
	}
}

// chargeOnDelivery charges the balance of a booking just marked delivered and names the outcome for the admin.
func chargeOnDelivery(ctx context.Context, store bookings.Store, pay payments.Checkout, notifier notify.Notifier, b bookings.Booking) string {
	if pay == nil || bookings.EffectiveBalanceStatus(b) == bookings.BalanceNone {
		return bookings.BalanceNone
	}
	ctx, cancel := context.WithTimeout(ctx, moneyTimeout)
	defer cancel()
	res, err := balance.Charge(ctx, store, pay, notifier, b, balance.MaxAttempts)
	if err != nil {
		logOperationError(ctx, "balance.charge", "settle", "balance charge could not be reconciled", err)
		return string(balance.ResultAmbiguous) // the job picks it up
	}
	return chargeResultName(res)
}

// collectedRequest is the count of each item that came back, keyed by item: bigTotes, smallTotes and dollies for a
// tote booking, chairs, tables6 and coolers for a party booking.
type collectedRequest map[string]*int

func validCount(p *int) bool { return p != nil && *p >= 0 && *p <= maxReturnedCount }

// adminCollected records the returned counts, frees the stock for the days the kit no longer occupies and moves a
// delivered booking to collected.
//
// The stock write comes first and the booking write second. They are separate stores, so they cannot share a
// transaction, but each is idempotent (ShortenTo records the new end on the hold), so a failure between them is
// repaired by repeating the request, which the booking still accepts because it is still delivered.
func adminCollected(cfg config.Config, store bookings.Store, holdStore stock.Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var req collectedRequest
		if !decodeJSON(w, r, maxBody, &req) {
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), dayTimeout)
		defer cancel()
		b, ok := bookingForAction(ctx, w, r, store)
		if !ok {
			return
		}
		if b.Status != bookings.StatusDelivered {
			wrongStatus(w)
			return
		}
		if holdStore == nil {
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "hold_unavailable"})
			return
		}
		back, valid := parseCounts(req, countKeys(b))
		if !valid {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_counts"})
			return
		}
		// What went out is what the owner counted at the door, when the delivery recorded it, else the order.
		sent := orderedCounts(b)
		if b.CountsOut != nil {
			sent = b.CountsOut.Clone()
		}
		missing := back.Short(sent)

		cal := calendarFor(cfg)
		if err := freeStockOnCollection(ctx, holdStore, b, cal.Today(time.Now()), cal.BufferDays); err != nil {
			logOperationError(ctx, "stock.hold", "collection", "admin collected stock free failed", err)
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "hold_unavailable"})
			return
		}
		t := bookings.Transition{
			From: bookings.StatusDelivered, To: bookings.StatusCollected,
			Entry:     nowEntry("collected", bookings.HistoryDetails{Counts: &back}),
			CountsOut: &sent, CountsReturned: &back, MissingItems: missing,
		}
		if !applyOrFail(ctx, w, store, b.ID, t) {
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"id": b.ID, "status": bookings.StatusCollected, "countsOut": sent, "countsReturned": back, "missingItems": missing,
		})
	}
}

// freeStockOnCollection gives back the hold's days after the cleaning buffer. A hold that is gone or not confirmed
// has nothing to give back and is logged, not failed.
func freeStockOnCollection(ctx context.Context, holdStore stock.Store, b bookings.Booking, today calendar.Date, buffer int) error {
	err := holdStore.ShortenTo(ctx, b.HoldID, today.AddDays(buffer), today)
	if errors.Is(err, stock.ErrNotFound) {
		RequestLogger(ctx).WarnContext(ctx, "collected booking without hold", "event", "stock.hold", "operation", "collection", "outcome", "hold_missing")
		return nil
	}
	if errors.Is(err, stock.ErrNotConfirmed) {
		RequestLogger(ctx).WarnContext(ctx, "collected booking hold not confirmed", "event", "stock.hold", "operation", "collection", "outcome", "hold_not_confirmed")
		return nil
	}
	if err == nil {
		logOperation(ctx, "stock.hold", "collection", "released")
	}
	return err
}

type declineRequest struct {
	Reason string `json:"reason"`
}

// decodeOptionalJSON is decodeJSON that accepts an empty body as the zero value.
func decodeOptionalJSON(w http.ResponseWriter, r *http.Request, dst any) bool {
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBody))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_json"})
		return false
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		return true
	}
	r.Body = io.NopCloser(bytes.NewReader(raw))
	return decodeJSON(w, r, maxBody, dst)
}

// cleanReason trims the owner's note and rejects one that is too long.
func cleanReason(s string) (string, bool) {
	s = strings.TrimSpace(s)
	return s, utf8.RuneCountInString(s) <= maxReasonRunes
}

// adminDecline declines a booking in review. The status change, history entry and schedule delete are one
// transaction; the stock release follows. If the release fails the booking stays declined and the answer is 503, and
// repeating the request finishes the release (a declined booking answers 200 after releasing, with no new history).
// No money moves.
func adminDecline(store bookings.Store, holdStore stock.Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var req declineRequest
		if !decodeOptionalJSON(w, r, &req) {
			return
		}
		reason, ok := cleanReason(req.Reason)
		if !ok {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_reason"})
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), dayTimeout)
		defer cancel()
		b, ok := bookingForAction(ctx, w, r, store)
		if !ok {
			return
		}
		if holdStore == nil {
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "hold_unavailable"})
			return
		}
		switch b.Status {
		case bookings.StatusPendingReview:
			t := bookings.Transition{
				From: bookings.StatusPendingReview, To: bookings.StatusDeclined,
				Entry: nowEntry("declined", bookings.HistoryDetails{Reason: reason}),
			}
			if !applyOrFail(ctx, w, store, b.ID, t) {
				return
			}
		case bookings.StatusDeclined:
			// A repeat: only the release is retried.
		default:
			wrongStatus(w)
			return
		}
		if !releaseBookingStock(ctx, w, holdStore, b.HoldID, b.ID, "admin decline stock release failed") {
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"id": b.ID, "status": bookings.StatusDeclined})
	}
}

func blocksUnavailable(w http.ResponseWriter) {
	writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "blocks_unavailable"})
}

// adminBlocksList lists blocks from..to, default the next 90 days from today.
func adminBlocksList(cfg config.Config, blk blocks.Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if blk == nil {
			blocksUnavailable(w)
			return
		}
		q := r.URL.Query()
		from := calendarFor(cfg).Today(time.Now())
		to := from.AddDays(defaultBlockDays - 1)
		var ok bool
		if raw := q.Get("from"); raw != "" {
			if from, ok = parseDay(w, raw); !ok {
				return
			}
			to = from.AddDays(defaultBlockDays - 1)
		}
		if raw := q.Get("to"); raw != "" {
			if to, ok = parseDay(w, raw); !ok {
				return
			}
		}
		if to < from || from.DaysUntil(to)+1 > maxBlockRange {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_range"})
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), dayTimeout)
		defer cancel()
		bs, err := blk.List(ctx, from, to)
		if err != nil {
			logErrorKind(ctx, "admin blocks list failed", err)
			blocksUnavailable(w)
			return
		}
		cal := calendarFor(cfg)
		if bs == nil {
			bs = []blocks.Block{}
		}
		for i := range bs {
			if bs[i].WindowID != "" {
				bs[i].WindowLabel = windowLabel(cal.Windows, bs[i].WindowID)
			}
		}
		writeJSON(w, http.StatusOK, map[string]any{"from": from, "to": to, "blocks": bs})
	}
}

type blockRequest struct {
	Date     string `json:"date"`
	WindowID string `json:"windowId"`
	Reason   string `json:"reason"`
}

// adminBlockAdd blocks a date or single window on a date (today or later) and returns the stops already booked
// there, so the owner can be warned. Blocking an already blocked date/window replaces its reason.
func adminBlockAdd(cfg config.Config, store bookings.Store, blk blocks.Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var req blockRequest
		if !decodeJSON(w, r, maxBody, &req) {
			return
		}
		cal := calendarFor(cfg)
		date, err := calendar.ParseDate(req.Date)
		if err != nil || date < cal.Today(time.Now()) {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_date"})
			return
		}
		if req.WindowID != "" {
			validWin := false
			for _, win := range cal.WindowsOn(date) {
				if win.ID == req.WindowID {
					validWin = true
					break
				}
			}
			if !validWin {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_window"})
				return
			}
		}
		reason, ok := cleanReason(req.Reason)
		if !ok {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_reason"})
			return
		}
		if blk == nil {
			blocksUnavailable(w)
			return
		}
		if store == nil {
			storeUnavailable(w, "booking_unavailable")
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), dayTimeout)
		defer cancel()
		saved, err := blk.Put(ctx, blocks.Block{Date: date, WindowID: req.WindowID, Reason: reason})
		if err != nil {
			logErrorKind(ctx, "admin block add failed", err)
			blocksUnavailable(w)
			return
		}
		if saved.WindowID != "" {
			saved.WindowLabel = windowLabel(cal.Windows, saved.WindowID)
		}
		stops, err := dayStops(ctx, cal, store, date)
		if err != nil {
			// The block is saved; only the warning list is missing, so the client can say so.
			logErrorKind(ctx, "admin block stops read failed", err)
			writeJSON(w, http.StatusCreated, map[string]any{"block": saved, "existingStops": nil, "stopsUnavailable": true})
			return
		}
		if req.WindowID != "" {
			var filtered []stopJSON
			selected, _ := cal.FindWindow(req.WindowID, false)
			for _, s := range stops {
				win, found := cal.FindWindow(s.WindowID, s.Kind == bookings.KindHandoffPickup || s.Kind == bookings.KindHandoffReturn)
				if s.Kind != bookings.KindSelfReturn && found && win.Overlaps(selected) {
					filtered = append(filtered, s)
				}
			}
			stops = filtered
		}
		if stops == nil {
			stops = []stopJSON{}
		}
		writeJSON(w, http.StatusCreated, map[string]any{"block": saved, "existingStops": stops})
	}
}

// adminBlockDelete removes a whole-day block or (?window=<id>) a single-window block. A date/window with no block
// answers 204 too.
func adminBlockDelete(blk blocks.Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		date, ok := parseDay(w, chi.URLParam(r, "date"))
		if !ok {
			return
		}
		if blk == nil {
			blocksUnavailable(w)
			return
		}
		query, err := url.ParseQuery(r.URL.RawQuery)
		windowID := query.Get("window")
		if values, present := query["window"]; err != nil || (present && (len(values) != 1 || windowID == "" || windowID == "day")) {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_window"})
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), dayTimeout)
		defer cancel()
		if err := blk.Delete(ctx, date, windowID); err != nil {
			logErrorKind(ctx, "admin block delete failed", err)
			blocksUnavailable(w)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
}
