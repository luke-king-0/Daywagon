package httpapi

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/luke-king-0/ReadyBorrow/api/internal/balance"
	"github.com/luke-king-0/ReadyBorrow/api/internal/blocks"
	"github.com/luke-king-0/ReadyBorrow/api/internal/bookings"
	"github.com/luke-king-0/ReadyBorrow/api/internal/calendar"
	"github.com/luke-king-0/ReadyBorrow/api/internal/config"
	"github.com/luke-king-0/ReadyBorrow/api/internal/payments"
	"github.com/luke-king-0/ReadyBorrow/api/internal/pricing"
	"github.com/luke-king-0/ReadyBorrow/api/internal/stock"
)

// cancelPolicy is the customer cancel and reschedule rule the handlers use. Tests replace it to try other numbers.
var cancelPolicy = bookings.DefaultCancelPolicy

// cancelPolicyFor returns the active cancel/reschedule policy for b: party rentals use the looser 48-hour weather
// window unless a test overrode cancelPolicy.
func cancelPolicyFor(b bookings.Booking) bookings.CancelPolicy {
	p := cancelPolicy()
	if b.Product == pricing.Party && p == bookings.DefaultCancelPolicy() {
		return bookings.PartyCancelPolicy()
	}
	return p
}

// History actions the customer's own changes record: a reschedule (with the old and new dates) and a cancel (with the
// refund and its reason).
const (
	actionRescheduledByCustomer = "rescheduled_by_customer"
	actionCancelledByCustomer   = "cancelled_by_customer"
)

type rescheduleRequest struct {
	PartyDate     string `json:"partyDate"`
	DropoffDate   string `json:"dropoffDate"`
	DropoffWindow string `json:"dropoffWindow"`
	PickupDate    string `json:"pickupDate"`
	PickupWindow  string `json:"pickupWindow"`
}

// lastReschedule is the dates the booking's latest customer reschedule moved it to.
func lastReschedule(b bookings.Booking) (bookings.TripDates, bool) {
	for i := len(b.History) - 1; i >= 0; i-- {
		if h := b.History[i]; h.Action == actionRescheduledByCustomer && h.Details.To != nil {
			return *h.Details.To, true
		}
	}
	return bookings.TripDates{}, false
}

// manageReschedule moves a booking's dates and windows in one atomic transaction across stock, hold, booking and
// schedule stops. Everything else (plan, packs, addresses, self-pickup and self-return) stays. The request is
// idempotent on its target: when the booking's latest reschedule already went to these dates, the answer is 200 with
// no new history entry.
func manageReschedule(cfg config.Config, store bookings.Store, holdStore stock.Store, blk blocks.Store, limiter AttemptLimiter) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		now := manageNow()
		b, ok := manageBooking(w, r, store, limiter, now)
		if !ok {
			return
		}
		var req rescheduleRequest
		if !decodeJSON(w, r, maxBody, &req) {
			return
		}
		cal := calendarFor(cfg)
		if !canRescheduleStatus(b.Status) {
			wrongStatus(w)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), moneyTimeout)
		defer cancel()
		to := bookings.TripDates{
			PartyDate:   calendar.Date(req.PartyDate),
			DropoffDate: calendar.Date(req.DropoffDate), DropoffWindow: req.DropoffWindow,
			PickupDate: calendar.Date(req.PickupDate), PickupWindow: req.PickupWindow,
		}
		if b.Product == pricing.Party && to.PartyDate == "" {
			to.PartyDate = calendar.InferPartyDate(cal, b.SelfPickup, to.DropoffDate, to.DropoffWindow, to.PickupDate)
		}
		from := bookings.DatesOf(b.Trip)
		if to == from {
			if last, ok := lastReschedule(b); ok && last == to {
				writeJSON(w, http.StatusOK, buildManageView(cfg, b, now))
				return
			}
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "no_change"})
			return
		}
		if reschedulesUsed(b) >= bookings.MaxReschedules {
			writeJSON(w, http.StatusConflict, map[string]string{"error": "too_many_changes"})
			return
		}
		if !bookings.AtLeastHoursBefore(cal, b, now, cancelPolicyFor(b).FullRefundHours) {
			writeJSON(w, http.StatusConflict, map[string]string{"error": "too_late"})
			return
		}
		if b.SelfPickup && !cal.Handoff.Enabled {
			writeSelfPickupUnavailable(w)
			return
		}
		if b.Product == pricing.Party {
			if req.PartyDate != "" {
				if err := calendar.ValidatePartyTrip(cal, now, b.SelfPickup, to.PartyDate, to.DropoffDate, to.DropoffWindow, to.PickupDate, to.PickupWindow, b.Trip.Plan); err != nil {
					writeHoldError(ctx, w, err)
					return
				}
			} else if err := calendar.ValidateTrip(cal, now, b.SelfPickup, to.DropoffDate, to.DropoffWindow, to.PickupDate, to.PickupWindow, b.Trip.Plan); err != nil {
				writeHoldError(ctx, w, err)
				return
			}
		} else {
			if req.PartyDate != "" {
				writeHoldError(ctx, w, calendar.ErrInvalidDate)
				return
			}
			if err := calendar.ValidateTrip(cal, now, b.SelfPickup, to.DropoffDate, to.DropoffWindow, to.PickupDate, to.PickupWindow, b.Trip.Plan); err != nil {
				writeHoldError(ctx, w, err)
				return
			}
		}
		if holdStore == nil {
			storeUnavailable(w, "hold_unavailable")
			return
		}
		blocked, err := blockedIndex(ctx, blk, to.DropoffDate, to.PickupDate)
		if err != nil {
			logErrorKind(ctx, "reschedule blocks read failed", err)
			storeUnavailable(w, "hold_unavailable")
			return
		}
		if tripBlocked(blocked, to.DropoffDate, to.DropoffWindow, to.PickupDate, to.PickupWindow, b.SelfReturn) {
			writeJSON(w, http.StatusConflict, map[string]string{"error": "date_blocked"})
			return
		}
		sweepExpired(ctx, holdStore, now)

		newDays := calendar.HeldDays(to.DropoffDate, to.PickupDate, cal.BufferDays)
		entry := nowEntry(actionRescheduledByCustomer, bookings.HistoryDetails{From: &from, To: &to})
		switch err := store.Reschedule(ctx, b.ID, bookings.Reschedule{From: from, To: to, Entry: entry, Days: newDays}); {
		case errors.Is(err, stock.ErrSoldOut):
			logOperation(ctx, "stock.hold", "reschedule", "sold_out")
			writeJSON(w, http.StatusConflict, map[string]string{"error": "sold_out"})
			return
		case errors.Is(err, stock.ErrDateBlocked):
			writeJSON(w, http.StatusConflict, map[string]string{"error": "date_blocked"})
			return
		case errors.Is(err, stock.ErrWindowFull):
			logOperation(ctx, "stock.hold", "reschedule", "window_full")
			writeJSON(w, http.StatusConflict, map[string]string{"error": "window_full"})
			return
		case errors.Is(err, stock.ErrNotConfirmed), errors.Is(err, bookings.ErrWrongStatus):
			wrongStatus(w)
			return
		case errors.Is(err, bookings.ErrTripChanged):
			writeJSON(w, http.StatusConflict, map[string]string{"error": "trip_changed"})
			return
		case errors.Is(err, stock.ErrNotFound):
			logOperationError(ctx, "stock.hold", "reschedule", "reschedule hold missing", err)
			storeUnavailable(w, "hold_unavailable")
			return
		case errors.Is(err, stock.ErrConflict):
			logOperationError(ctx, "stock.hold", "reschedule", "reschedule stock busy", err)
			storeUnavailable(w, "hold_busy")
			return
		case err != nil:
			logOperationError(ctx, "booking.transition", transitionOperation(actionRescheduledByCustomer), "reschedule failed", err)
			storeUnavailable(w, "booking_unavailable")
			return
		}
		logOperation(ctx, "stock.hold", "reschedule", "moved")
		logTransition(ctx, actionRescheduledByCustomer)
		b.Trip.PartyDate = to.PartyDate
		b.Trip.DropoffDate, b.Trip.DropoffWindow = to.DropoffDate, to.DropoffWindow
		b.Trip.PickupDate, b.Trip.PickupWindow = to.PickupDate, to.PickupWindow
		b.History = append(append([]bookings.HistoryEntry(nil), b.History...), entry)
		writeJSON(w, http.StatusOK, buildManageView(cfg, b, now))
	}
}

type manageCancelRequest struct {
	Confirm bool `json:"confirm"`
}

// customerRefundCents is the refund a customer cancel recorded, or 0 for none (an admin cancel records none, so a
// refund retry on it refunds the whole deposit).
func customerRefundCents(b bookings.Booking) int64 {
	for i := len(b.History) - 1; i >= 0; i-- {
		if h := b.History[i]; h.Action == actionCancelledByCustomer && h.Details.RefundCents != nil {
			return *h.Details.RefundCents
		}
	}
	return 0
}

// keptByPolicy reports whether a customer cancel on the booking's record kept a paid deposit.
func keptByPolicy(b bookings.Booking) bool {
	if b.DepositPaymentIntentID == "" {
		return false
	}
	for _, h := range b.History {
		if h.Action == actionCancelledByCustomer && h.Details.RefundCents != nil && *h.Details.RefundCents == 0 {
			return true
		}
	}
	return false
}

// cancelMessage is the sentence the customer sees after a cancel. kept is true when the customer's own cancel kept the
// paid deposit under the policy; an owner cancel that kept it says only that the booking is cancelled.
func cancelMessage(policy bookings.CancelPolicy, b bookings.Booking, refundCents int64, refundFailed, kept bool) string {
	deposit := bookings.Dollars(b.Quote.DepositCents)
	switch {
	case refundFailed:
		return "Your booking is cancelled. We couldn't send your refund automatically, so we will finish it by hand and be in touch."
	case refundCents >= b.Quote.DepositCents && refundCents > 0:
		return fmt.Sprintf("Your %s deposit is being refunded to your card (5–10 business days).", deposit)
	case refundCents > 0:
		return fmt.Sprintf("Your booking is cancelled. %s of your %s deposit is being refunded to your card (5–10 business days).", bookings.Dollars(refundCents), deposit)
	case kept:
		return fmt.Sprintf("Your booking is cancelled. The %s deposit is kept per our %d-hour policy.", deposit, policy.FullRefundHours)
	case b.DepositPaymentIntentID != "":
		return "Your booking is cancelled."
	}
	return "Your booking is cancelled. Nothing was charged."
}

// manageCancel cancels a booking for the customer under the refund rule (bookings.CancelPolicy). It reuses the admin
// cancel's steps: the move to cancelled with its history entry, expiring an open pay session, giving the stock back,
// and refunding the deposit with the idempotent key and the refundFailed flag (finishCancel). A refund that is due
// while payments are off answers 503 payments_unavailable and changes nothing; the dev fake counts as on. A repeat on
// a cancelled booking answers 200 with the recorded outcome and never refunds again.
func manageCancel(cfg config.Config, store bookings.Store, holdStore stock.Store, pay payments.Checkout, limiter AttemptLimiter) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		now := manageNow()
		b, ok := manageBooking(w, r, store, limiter, now)
		if !ok {
			return
		}
		var req manageCancelRequest
		if !decodeJSON(w, r, maxBody, &req) {
			return
		}
		if !req.Confirm {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "confirm_required"})
			return
		}
		repeat := b.Status == bookings.StatusCancelled
		if !repeat && !canCancelStatus(b.Status) {
			wrongStatus(w)
			return
		}
		if holdStore == nil {
			storeUnavailable(w, "hold_unavailable")
			return
		}
		policy := cancelPolicyFor(b)
		ctx, cancel := context.WithTimeout(r.Context(), moneyTimeout)
		defer cancel()

		refundCents, reason := int64(0), ""
		kept := false
		if !repeat {
			refundCents, reason = policy.RefundFor(calendarFor(cfg), b, now)
			kept = reason == bookings.RefundLate && b.DepositPaymentIntentID != ""
			if refundCents > 0 && pay == nil {
				unavailable(w, http.StatusServiceUnavailable)
				return
			}
			entry := nowEntry(actionCancelledByCustomer, bookings.HistoryDetails{RefundCents: &refundCents, Reason: reason})
			t := bookings.Transition{From: b.Status, To: bookings.StatusCancelled, Entry: entry}
			err := (balance.Engine{Store: store, Pay: pay}).Cancel(ctx, b.ID, t)
			if errors.Is(err, bookings.ErrWrongStatus) || errors.Is(err, bookings.ErrTripChanged) {
				// A parallel or double-tapped cancel won the race. If the booking ended up cancelled this caller
				// succeeds too, answering as a repeat from the winner's record. The deposit refund is keyed by the
				// booking, so it is never made twice.
				if cur, gerr := store.Get(ctx, b.ID); gerr == nil && cur.Status == bookings.StatusCancelled {
					b, repeat, err = cur, true, nil
				}
			}
			if !repeat {
				if errors.Is(err, balance.ErrProviderUnavailable) {
					unavailable(w, http.StatusServiceUnavailable)
					return
				}
				if !applyResult(ctx, w, err, t.Entry.Action) {
					return
				}
				logTransition(ctx, t.Entry.Action)
			}
		}
		if repeat {
			kept = keptByPolicy(b)
			refundCents = customerRefundCents(b)
			if refundCents == 0 && b.DepositRefundID != "" {
				refundCents = b.Quote.DepositCents // an admin cancel that refunded the whole deposit
			}
		}
		refundNeeded := refundCents > 0 && b.DepositPaymentIntentID != "" && b.DepositRefundID == ""
		if refundNeeded && pay == nil {
			unavailable(w, http.StatusServiceUnavailable)
			return
		}
		res, ok := finishCancel(ctx, w, store, holdStore, pay, b, repeat, refundNeeded, refundCents, "customer cancel stock release failed")
		if !ok {
			return
		}
		out := map[string]any{
			"status": bookings.StatusCancelled, "refundCents": refundCents,
			"message": cancelMessage(policy, b, refundCents, res.refundFailed, kept),
		}
		if res.refundFailed {
			out["refundFailed"] = true
		}
		if res.balanceRefundFailed {
			out["balanceRefundFailed"] = true
		}
		writeJSON(w, http.StatusOK, out)
	}
}
