package httpapi

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/luke-king-0/ReadyBorrow/api/internal/blocks"
	"github.com/luke-king-0/ReadyBorrow/api/internal/bookings"
	"github.com/luke-king-0/ReadyBorrow/api/internal/calendar"
	"github.com/luke-king-0/ReadyBorrow/api/internal/config"
	"github.com/luke-king-0/ReadyBorrow/api/internal/payments"
	"github.com/luke-king-0/ReadyBorrow/api/internal/stock"
)

// cancelPolicy is the customer cancel and reschedule rule the handlers use. Tests replace it to try other numbers.
var cancelPolicy = bookings.DefaultCancelPolicy

// History actions the customer's own changes record: a reschedule (with the old and new dates) and a cancel (with the
// refund and its reason).
const (
	actionRescheduledByCustomer = "rescheduled_by_customer"
	actionCancelledByCustomer   = "cancelled_by_customer"
)

type rescheduleRequest struct {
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

// settleHold gives back the days a hold still holds that the booking no longer uses: the second half of a
// reschedule. It is idempotent (it frees nothing once settled), so a repeat of the request finishes a release that
// failed. A hold that is gone or not confirmed has nothing to settle.
func settleHold(ctx context.Context, holdStore stock.Store, holdID string, keep []calendar.Date) error {
	info, err := holdStore.Get(ctx, holdID)
	if errors.Is(err, stock.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if info.Status != stock.StatusConfirmed {
		return nil
	}
	left := stock.Leftover(info, keep)
	if len(left) == 0 {
		return nil
	}
	err = holdStore.FreeDays(ctx, holdID, left)
	if errors.Is(err, stock.ErrNotConfirmed) || errors.Is(err, stock.ErrNotFound) {
		return nil
	}
	if err == nil {
		logOperation(ctx, "stock.hold", "reschedule_release", "released")
	}
	return err
}

// manageReschedule moves a booking's dates and windows. Everything else (plan, packs, addresses, self-pickup and
// self-return) stays, so the new trip is validated as a hold would be, then the stock moves:
//
//  1. stock.Reschedule takes only the days the hold does not hold yet, and swaps the hold's trip and day list, in one
//     transaction. Sold out leaves everything unchanged (409 sold_out). The old days stay held for now.
//  2. The booking write (dates, history, schedule items, token expiry) is one transaction conditioned on the dates
//     that were read, so two requests that race cannot both apply.
//  3. settleHold gives back the old days outside the new trip. If it fails the move still stands (the answer is 200),
//     the failure is logged by kind, and a repeat of the same request finishes the release.
//
// A failure between the steps can only over-hold days, never under-hold, and a cancel frees everything not freed.
// The request is idempotent on its target: when the booking's latest reschedule already went to these dates, the
// answer is 200 with no new history entry.
func manageReschedule(cfg config.Config, store bookings.Store, holdStore stock.Store, blk blocks.Store, limiter AttemptLimiter) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		now := time.Now()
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
			DropoffDate: calendar.Date(req.DropoffDate), DropoffWindow: req.DropoffWindow,
			PickupDate: calendar.Date(req.PickupDate), PickupWindow: req.PickupWindow,
		}
		from := bookings.DatesOf(b.Trip)
		if to == from {
			if last, ok := lastReschedule(b); ok && last == to {
				// A repeat of a move that succeeded: finish the release if it failed, and answer as before.
				if holdStore != nil {
					keep := calendar.HeldDays(to.DropoffDate, to.PickupDate, cal.BufferDays)
					if err := settleHold(ctx, holdStore, b.HoldID, keep); err != nil {
						logOperationError(ctx, "stock.hold", "reschedule_release", "reschedule release failed", err)
					}
				}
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
		if !bookings.AtLeastHoursBefore(cal, b, now, cancelPolicy().FullRefundHours) {
			writeJSON(w, http.StatusConflict, map[string]string{"error": "too_late"})
			return
		}
		if b.SelfPickup && !cal.Handoff.Enabled {
			writeSelfPickupUnavailable(w)
			return
		}
		if err := calendar.ValidateTrip(cal, now, b.SelfPickup, to.DropoffDate, to.DropoffWindow, to.PickupDate, to.PickupWindow, b.Trip.Plan); err != nil {
			writeHoldError(ctx, w, err)
			return
		}
		if holdStore == nil {
			storeUnavailable(w, "hold_unavailable")
			return
		}
		blocked, err := blockedDays(ctx, blk, to.DropoffDate, to.PickupDate)
		if err != nil {
			logErrorKind(ctx, "reschedule blocks read failed", err)
			storeUnavailable(w, "hold_unavailable")
			return
		}
		if blocked[to.DropoffDate] || blocked[to.PickupDate] {
			writeJSON(w, http.StatusConflict, map[string]string{"error": "date_blocked"})
			return
		}
		sweepExpired(ctx, holdStore, now)

		newDays := calendar.HeldDays(to.DropoffDate, to.PickupDate, cal.BufferDays)
		trip := b.Trip
		trip.DropoffDate, trip.DropoffWindow, trip.PickupDate, trip.PickupWindow = to.DropoffDate, to.DropoffWindow, to.PickupDate, to.PickupWindow
		switch err := holdStore.Reschedule(ctx, b.HoldID, newDays, trip); {
		case errors.Is(err, stock.ErrSoldOut):
			logOperation(ctx, "stock.hold", "reschedule", "sold_out")
			writeJSON(w, http.StatusConflict, map[string]string{"error": "sold_out"})
			return
		case errors.Is(err, stock.ErrNotConfirmed):
			wrongStatus(w) // the hold is pending or released: the booking is not in a state to move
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
			logOperationError(ctx, "stock.hold", "reschedule", "reschedule stock move failed", err)
			storeUnavailable(w, "hold_unavailable")
			return
		}
		logOperation(ctx, "stock.hold", "reschedule", "moved")

		entry := nowEntry(actionRescheduledByCustomer, bookings.HistoryDetails{From: &from, To: &to})
		switch err := store.Reschedule(ctx, b.ID, bookings.Reschedule{From: from, To: to, Entry: entry}); {
		case errors.Is(err, bookings.ErrWrongStatus):
			realignHold(ctx, store, holdStore, cal, b)
			wrongStatus(w)
			return
		case errors.Is(err, bookings.ErrTripChanged):
			realignHold(ctx, store, holdStore, cal, b)
			writeJSON(w, http.StatusConflict, map[string]string{"error": "trip_changed"})
			return
		case err != nil:
			// The extra days stay held: a retry of this request finds them held, and a cancel frees them.
			logOperationError(ctx, "booking.transition", actionRescheduledByCustomer, "reschedule booking write failed", err)
			storeUnavailable(w, "booking_unavailable")
			return
		}
		logOperation(ctx, "booking.transition", actionRescheduledByCustomer, "stored")
		if err := settleHold(ctx, holdStore, b.HoldID, newDays); err != nil {
			logOperationError(ctx, "stock.hold", "reschedule_release", "reschedule release failed", err)
		}
		b.Trip = trip
		b.History = append(append([]bookings.HistoryEntry(nil), b.History...), entry)
		writeJSON(w, http.StatusOK, buildManageView(cfg, b, now))
	}
}

// realignHold makes the hold match the booking after a reschedule lost the booking write (another reschedule won, or
// the status moved). It re-reads the booking, points the hold at the booking's CURRENT trip (taking any of its days the
// hold no longer covers) and frees every other day, so the end state is exact: hold trip = booking trip and counters =
// the booking's days. A failure is logged by kind; the next reschedule or a cancel still settles the hold, and days
// are only ever over-held meanwhile.
func realignHold(ctx context.Context, store bookings.Store, holdStore stock.Store, cal calendar.Config, was bookings.Booking) {
	cur, err := store.Get(ctx, was.ID)
	if err != nil {
		logErrorKind(ctx, "reschedule realign read failed", err)
		return
	}
	keep := calendar.HeldDays(cur.Trip.DropoffDate, cur.Trip.PickupDate, cal.BufferDays)
	err = holdStore.Reschedule(ctx, cur.HoldID, keep, cur.Trip)
	if errors.Is(err, stock.ErrNotConfirmed) || errors.Is(err, stock.ErrNotFound) {
		return // cancelled or released: the cancel frees what is held
	}
	if err != nil {
		logOperationError(ctx, "stock.hold", "reschedule", "reschedule realign failed", err)
		return
	}
	if err := settleHold(ctx, holdStore, cur.HoldID, keep); err != nil {
		logOperationError(ctx, "stock.hold", "reschedule_release", "reschedule realign release failed", err)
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
		now := time.Now()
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
		policy := cancelPolicy()
		ctx, cancel := context.WithTimeout(r.Context(), moneyTimeout)
		defer cancel()

		refundCents, reason := int64(0), ""
		kept := false
		if repeat {
			kept = keptByPolicy(b)
			refundCents = customerRefundCents(b)
			if refundCents == 0 && b.RefundID != "" {
				refundCents = b.Quote.DepositCents // an admin cancel that refunded the whole deposit
			}
		} else {
			refundCents, reason = policy.RefundFor(calendarFor(cfg), b, now)
			kept = reason == bookings.RefundLate && b.DepositPaymentIntentID != ""
			if refundCents > 0 && pay == nil {
				unavailable(w, http.StatusServiceUnavailable)
				return
			}
			entry := nowEntry(actionCancelledByCustomer, bookings.HistoryDetails{RefundCents: &refundCents, Reason: reason})
			t := bookings.Transition{From: b.Status, To: bookings.StatusCancelled, Entry: entry}
			if !applyOrFail(ctx, w, store, b.ID, t) {
				return
			}
		}
		refundNeeded := refundCents > 0 && b.DepositPaymentIntentID != "" && b.RefundID == ""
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
		writeJSON(w, http.StatusOK, out)
	}
}
