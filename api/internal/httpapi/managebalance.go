package httpapi

import (
	"context"
	"errors"
	"net/http"

	"github.com/luke-king-0/ReadyBorrow/api/internal/balance"
	"github.com/luke-king-0/ReadyBorrow/api/internal/bookings"
	"github.com/luke-king-0/ReadyBorrow/api/internal/config"
	"github.com/luke-king-0/ReadyBorrow/api/internal/payments"
)

func managePayBalance(cfg config.Config, store bookings.Store, pay payments.Checkout, limiter AttemptLimiter) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		b, ok := manageBooking(w, r, store, limiter, manageNow())
		if !ok {
			return
		}
		if !decodeOptionalJSON(w, r, &struct{}{}) {
			return
		}
		fake := cfg.FakePaymentsEnabled
		if pay == nil || (!fake && cfg.StripePublishableKey == "") {
			unavailable(w, http.StatusServiceUnavailable)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), moneyTimeout)
		defer cancel()
		pi, err := (balance.Engine{Store: store, Pay: pay}).PayableIntent(ctx, b.ID)
		if errors.Is(err, bookings.ErrBalanceNotDue) {
			wrongStatus(w)
			return
		}
		if err != nil {
			unavailable(w, http.StatusBadGateway)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, map[string]any{
			"clientSecret": pi.ClientSecret, "publishableKey": cfg.StripePublishableKey, "status": pi.Status, "fake": fake,
		})
	}
}

func manageFakePayBalance(store bookings.Store, pay *payments.DevFake, limiter AttemptLimiter) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		b, ok := manageBooking(w, r, store, limiter, manageNow())
		if !ok || !decodeOptionalJSON(w, r, &struct{}{}) {
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), moneyTimeout)
		defer cancel()
		engine := balance.Engine{Store: store, Pay: pay}
		pi, err := engine.PayableIntent(ctx, b.ID)
		if err != nil {
			wrongStatus(w)
			return
		}
		if _, err := pay.PayFakeIntent(ctx, pi.ID); err != nil {
			unavailable(w, http.StatusBadGateway)
			return
		}
		if err := engine.Webhook(ctx, payments.Event{BookingID: b.ID, Purpose: payments.PurposeBalance, PaymentIntentID: pi.ID}); err != nil {
			unavailable(w, http.StatusBadGateway)
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"status": bookings.BalancePaid})
	}
}
