package httpapi

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/luke-king-0/ReadyBorrow/api/internal/balance"
	"github.com/luke-king-0/ReadyBorrow/api/internal/bookings"
	"github.com/luke-king-0/ReadyBorrow/api/internal/notify"
	"github.com/luke-king-0/ReadyBorrow/api/internal/payments"
)

const (
	maxExtraCents = 100000
	maxExtraNote  = 200
)

// adminChargeBalance lets the owner attempt the pinned intent past the automatic cap.
// It also returns the current provider state when a customer or Stripe is completing the payment.
func adminChargeBalance(store bookings.Store, pay payments.Checkout, notifier notify.Notifier) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), moneyTimeout)
		defer cancel()
		b, ok := bookingForAction(ctx, w, r, store)
		if !ok {
			return
		}
		if !balanceView(b).CanCharge {
			wrongStatus(w)
			return
		}
		if pay == nil {
			unavailable(w, http.StatusServiceUnavailable)
			return
		}
		res, err := balance.Charge(ctx, store, pay, notifier, b, 0)
		if err != nil {
			logOperationError(ctx, "balance.charge", "settle", "balance charge could not be reconciled", err)
			storeUnavailable(w, "booking_unavailable")
			return
		}
		out := chargeResultName(res)
		if out == bookings.BalanceNone {
			wrongStatus(w)
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"id": b.ID, "balance": out})
	}
}

// chargeResultName is the name the admin API gives a balance.Charge result.
func chargeResultName(res balance.Result) string {
	switch res {
	case balance.ResultPaid:
		return bookings.BalancePaid
	case balance.ResultDeclined:
		return bookings.BalanceFailed
	case balance.ResultActionRequired:
		return bookings.BalanceActionRequired
	case balance.ResultAmbiguous:
		return string(balance.ResultAmbiguous)
	}
	return bookings.BalanceNone
}

type extraRequest struct {
	SubmissionID string `json:"submissionId"`
	Kind         string `json:"kind"`
	AmountCents  int64  `json:"amountCents"`
	Note         string `json:"note"`
}

func validExtraKind(k string) bool {
	return k == bookings.ExtraExtension || k == bookings.ExtraLate || k == bookings.ExtraDamage || k == bookings.ExtraAdjustment
}

// adminSettleBalance marks a short party delivery's original quoted balance settled ("none") after the owner collects
// an adjusted charge or waives the balance.
func adminSettleBalance(store bookings.Store, pay payments.Checkout) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), moneyTimeout)
		defer cancel()
		b, ok := bookingForAction(ctx, w, r, store)
		if !ok {
			return
		}
		if !balanceView(b).CanSettle {
			wrongStatus(w)
			return
		}
		status, err := (balance.Engine{Store: store, Pay: pay}).SettleShortDelivery(ctx, b.ID)
		switch {
		case errors.Is(err, bookings.ErrWrongStatus):
			wrongStatus(w)
		case errors.Is(err, balance.ErrProviderUnavailable):
			unavailable(w, http.StatusServiceUnavailable)
		case err != nil:
			logOperationError(ctx, "balance.settle", "settle", "short-delivery balance settle failed", err)
			storeUnavailable(w, "booking_unavailable")
		default:
			writeJSON(w, http.StatusOK, map[string]string{"id": b.ID, "balance": status})
		}
	}
}

// adminAddCharge records the client's submission ID before attempting an extra on the saved card.
// A declined card or required authentication is shown to the owner. An unanswered request stays charging.
func adminAddCharge(store bookings.Store, pay payments.Checkout) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var req extraRequest
		if !decodeJSON(w, r, maxBody, &req) {
			return
		}
		note := strings.TrimSpace(req.Note)
		if !bookings.ValidSubmissionID(req.SubmissionID) || !validExtraKind(req.Kind) || req.AmountCents < 1 || req.AmountCents > maxExtraCents || utf8.RuneCountInString(note) > maxExtraNote {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_charge"})
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), moneyTimeout)
		defer cancel()
		b, ok := bookingForAction(ctx, w, r, store)
		if !ok {
			return
		}
		if !bookings.BalanceChargeable(b.Status) {
			wrongStatus(w)
			return
		}
		if b.StripeCustomerID == "" || b.PaymentMethodID == "" {
			writeJSON(w, http.StatusConflict, map[string]string{"error": "no_saved_card"})
			return
		}
		if pay == nil {
			unavailable(w, http.StatusServiceUnavailable)
			return
		}
		extra := bookings.ExtraCharge{
			ID: req.SubmissionID, Kind: req.Kind, AmountCents: req.AmountCents, Status: bookings.ExtraCharging, Note: note,
			CreatedAt: time.Now().UTC().Format(time.RFC3339),
		}
		extra, err := (balance.Engine{Store: store, Pay: pay}).AddExtra(ctx, b.ID, extra)
		switch {
		case errors.Is(err, balance.ErrSubmissionUsed):
			writeJSON(w, http.StatusConflict, map[string]string{"error": "submission_conflict"})
		case errors.Is(err, bookings.ErrWrongStatus):
			wrongStatus(w)
		case err != nil:
			logOperationError(ctx, "extra.charge", "settle", "extra charge could not be reconciled", err)
			storeUnavailable(w, "booking_unavailable")
		default:
			writeJSON(w, http.StatusCreated, extraResponse(extra))
		}
	}
}

func extraResponse(e bookings.ExtraCharge) extraJSON {
	return extraJSON{ID: e.ID, Kind: e.Kind, AmountCents: e.AmountCents, Status: e.Status, ErrorKind: e.ErrorKind, Note: e.Note, CreatedAt: e.CreatedAt}
}

// adminBalanceRefund retries only a cancelled booking's balance refund.
func adminBalanceRefund(store bookings.Store, pay payments.Checkout) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), moneyTimeout)
		defer cancel()
		b, ok := bookingForAction(ctx, w, r, store)
		if !ok {
			return
		}
		if b.Status != bookings.StatusCancelled || b.BalancePaymentIntentID == "" {
			wrongStatus(w)
			return
		}
		if pay == nil {
			unavailable(w, http.StatusServiceUnavailable)
			return
		}
		err := (balance.Engine{Store: store, Pay: pay}).RetryRefund(ctx, b.ID)
		cur, readErr := store.Get(ctx, b.ID)
		if readErr != nil || (err != nil && cur.BalanceRefundStatus != bookings.BalanceRefundFailed) {
			storeUnavailable(w, "booking_unavailable")
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"id": b.ID, "balanceRefundStatus": cur.BalanceRefundStatus})
	}
}
