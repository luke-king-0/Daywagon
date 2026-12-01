package httpapi

import (
	"context"
	"crypto/rand"
	"encoding/hex"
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

// adminChargeBalance is the owner's "Charge balance now": one more attempt on a due, failed or action_required balance,
// past the automatic cap, or the retry of an unanswered one under its same key. The answer names the outcome; a declined
// card is a 200 with balance "failed", as for the delivered mark.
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
	Kind        string `json:"kind"`
	AmountCents int64  `json:"amountCents"`
	Note        string `json:"note"`
}

func validExtraKind(k string) bool {
	return k == bookings.ExtraExtension || k == bookings.ExtraLate || k == bookings.ExtraDamage
}

// adminAddCharge charges an extension, late or damage amount to the saved card at once. The charge is recorded on the
// booking first (status charging) and settled after Stripe answers, under the key "extra:<booking>:<charge>". A card
// that is declined or needs the customer is a 201 with the charge's status "failed" or "action_required": the owner
// handles it by phone. An unanswered request leaves it "charging". The note is stored for the owner and never logged.
func adminAddCharge(store bookings.Store, pay payments.Checkout) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var req extraRequest
		if !decodeJSON(w, r, maxBody, &req) {
			return
		}
		note := strings.TrimSpace(req.Note)
		if !validExtraKind(req.Kind) || req.AmountCents < 1 || req.AmountCents > maxExtraCents || utf8.RuneCountInString(note) > maxExtraNote {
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
		id, err := newChargeID()
		if err != nil {
			storeUnavailable(w, "booking_unavailable")
			return
		}
		extra := bookings.ExtraCharge{
			ID: id, Kind: req.Kind, AmountCents: req.AmountCents, Status: bookings.ExtraCharging, Note: note,
			CreatedAt: time.Now().UTC().Format(time.RFC3339),
		}
		if err := store.AddExtra(ctx, b.ID, extra); err != nil {
			logOperationError(ctx, "extra.charge", "record", "extra charge record failed", err)
			storeUnavailable(w, "booking_unavailable")
			return
		}
		status, kind, pi := bookings.ExtraPaid, "", ""
		charge, err := pay.ChargeOffSession(ctx, payments.ChargeInput{
			BookingID: b.ID, CustomerID: b.StripeCustomerID, PaymentMethodID: b.PaymentMethodID,
			AmountCents: req.AmountCents, IdempotencyKey: "extra:" + b.ID + ":" + id,
		})
		switch {
		case err == nil:
			pi = charge.PaymentIntentID
			logOperation(ctx, "extra.charge", "charge", "paid")
		case errors.Is(err, payments.ErrAuthenticationRequired):
			status, kind = bookings.ExtraActionRequired, "authentication_required"
			logOperationWarn(ctx, "extra.charge", "charge", "action_required", "extra charge needs the customer", err)
		case errors.Is(err, payments.ErrCardDeclined):
			status, kind = bookings.ExtraFailed, "card_declined"
			logOperationWarn(ctx, "extra.charge", "charge", "declined", "extra charge declined", err)
		case payments.DefiniteFailure(err):
			status, kind = bookings.ExtraFailed, "stripe_rejected"
			logOperationError(ctx, "extra.charge", "charge", "extra charge rejected", err)
		default:
			// No answer: the charge may exist. Leave it charging for the owner to check in Stripe.
			logOperationError(ctx, "extra.charge", "charge", "extra charge unanswered", err)
			writeJSON(w, http.StatusCreated, extraResponse(extra))
			return
		}
		if err := store.SetExtraOutcome(ctx, b.ID, id, status, pi, kind); err != nil {
			logOperationError(ctx, "extra.charge", "settle", "extra charge outcome write failed", err)
			storeUnavailable(w, "booking_unavailable")
			return
		}
		extra.Status, extra.ErrorKind = status, kind
		writeJSON(w, http.StatusCreated, extraResponse(extra))
	}
}

func extraResponse(e bookings.ExtraCharge) extraJSON {
	return extraJSON{ID: e.ID, Kind: e.Kind, AmountCents: e.AmountCents, Status: e.Status, ErrorKind: e.ErrorKind, Note: e.Note, CreatedAt: e.CreatedAt}
}

// newChargeID is a random 16 hex digit id for an extra charge, and part of its idempotency key.
func newChargeID() (string, error) {
	raw := make([]byte, 8)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	return hex.EncodeToString(raw), nil
}
