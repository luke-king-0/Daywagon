package httpapi

import (
	"context"
	"net/http"
	"strconv"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/luke-king-0/ReadyBorrow/api/internal/bookings"
	"github.com/luke-king-0/ReadyBorrow/api/internal/calendar"
	"github.com/luke-king-0/ReadyBorrow/api/internal/config"
	"github.com/luke-king-0/ReadyBorrow/api/internal/payments"
)

// canPayBalance is true when the customer may pay the balance by Checkout: it is failed or needs the customer, or it is
// still due and the drop-off day has come. A balance that is charging, paid or none, or a booking that is not confirmed,
// delivered or collected, cannot.
func canPayBalance(b bookings.Booking, today calendar.Date) bool {
	if !bookings.BalanceChargeable(b.Status) || bookings.BalanceCents(b.Quote) <= 0 {
		return false
	}
	switch bookings.EffectiveBalanceStatus(b) {
	case bookings.BalanceFailed, bookings.BalanceActionRequired:
		return true
	case bookings.BalanceDue:
		return b.Trip.DropoffDate <= today
	}
	return false
}

// managePayBalance makes a Checkout session for the balance and answers its URL. The return URLs lead back to the
// manage page. The session's idempotency key and expiry are fixed within the hour, so a double tap returns the same
// session. The webhook marks the balance paid when the session completes.
func managePayBalance(cfg config.Config, store bookings.Store, pay payments.Checkout, limiter AttemptLimiter) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		now := manageNow()
		b, ok := manageBooking(w, r, store, limiter, now)
		if !ok {
			return
		}
		if !decodeOptionalJSON(w, r, &struct{}{}) {
			return
		}
		if !canPayBalance(b, calendar.DefaultConfig().Today(now)) {
			wrongStatus(w)
			return
		}
		if pay == nil {
			unavailable(w, http.StatusServiceUnavailable)
			return
		}
		base, ok := checkoutBase(cfg, r)
		if !ok {
			unavailable(w, http.StatusServiceUnavailable)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), moneyTimeout)
		defer cancel()
		bucket := now.UTC().Truncate(time.Hour)
		token := chi.URLParam(r, "token")
		sess, err := pay.CreateSession(ctx, payments.SessionInput{
			BookingID: b.ID, Mode: payments.ModePayment, Purpose: payments.PurposeBalance,
			AmountCents: bookings.BalanceCents(b.Quote), Email: b.Contact.Email,
			// Stripe wants 30 minutes to 24 hours ahead: 22 to 23 hours from any moment inside the bucket.
			ExpiresAt:      bucket.Add(23 * time.Hour),
			SuccessURL:     base + "/?manage=" + token + "&balance=success",
			CancelURL:      base + "/?manage=" + token + "&balance=cancel",
			IdempotencyKey: "balance-pay:" + b.ID + ":" + strconv.Itoa(b.BalanceAttempts) + ":" + strconv.FormatInt(bucket.Unix(), 10),
		})
		if err != nil {
			logOperationError(ctx, "payment.balance_link", "create", "balance pay link failed", err)
			unavailable(w, http.StatusBadGateway)
			return
		}
		logOperation(ctx, "payment.balance_link", "create", "created")
		writeJSON(w, http.StatusOK, map[string]string{"url": sess.URL})
	}
}
