package httpapi

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/luke-king-0/ReadyBorrow/api/internal/balance"
	"github.com/luke-king-0/ReadyBorrow/api/internal/bookings"
	"github.com/luke-king-0/ReadyBorrow/api/internal/notify"
	"github.com/luke-king-0/ReadyBorrow/api/internal/payments"
	"github.com/luke-king-0/ReadyBorrow/api/internal/reqlog"
	"github.com/luke-king-0/ReadyBorrow/api/internal/stock"
)

const (
	// maxWebhookBody caps the raw Stripe payload. Checkout events are a few KB.
	maxWebhookBody = 64 << 10
	// webhookTimeout bounds one delivery. It stays under the Lambda timeout (25 s, in infra/stack.go).
	webhookTimeout = 20 * time.Second
)

// stripeWebhook handles Checkout events. It reads the raw body itself, because the signature covers the exact
// bytes, so it avoids the JSON decoding helpers.
//
// An event that was already marked is acknowledged without work. Otherwise it is processed, and only then marked, so
// a delivery that fails or is cut off midway gets a 500 or no answer and Stripe retries it. Every step below is safe to
// repeat: ConfirmForBooking and ReleaseForBooking require the matching hold owner, and SetStatus requires the
// expected booking status. completed handles awaiting_payment and late or duplicate payments before returning on
// confirmed, settled, or card-saved bookings.
func stripeWebhook(pay payments.Checkout, store bookings.Store, holds stock.Store, notifier notify.Notifier) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if pay == nil || store == nil || holds == nil {
			unavailable(w, http.StatusServiceUnavailable)
			return
		}
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxWebhookBody))
		if err != nil {
			var tooBig *http.MaxBytesError
			if errors.As(err, &tooBig) {
				writeJSON(w, http.StatusRequestEntityTooLarge, map[string]string{"error": "payload_too_large"})
				return
			}
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_payload"})
			return
		}
		// Rejoin the header: the API Gateway v2 Lambda adapter splits header values on commas, so "t=…,v1=…" arrives
		// as several values and Header.Get would return only "t=…".
		ev, err := pay.Parse(body, strings.Join(r.Header.Values("Stripe-Signature"), ","))
		switch {
		case errors.Is(err, payments.ErrIgnored):
			logOperation(r.Context(), "payment.webhook", "delivery", "ignored")
			w.WriteHeader(http.StatusOK)
			return
		case err != nil || ev.ID == "":
			RequestLogger(r.Context()).WarnContext(r.Context(), "webhook invalid signature", "event", "payment.webhook", "operation", "delivery", "outcome", "invalid_signature")
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_signature"})
			return
		}

		ctx, cancel := context.WithTimeout(r.Context(), webhookTimeout)
		defer cancel()
		seen, err := store.HasEvent(ctx, ev.ID)
		if err != nil {
			logOperationError(ctx, "payment.webhook", "dedupe_read", "webhook marker read failed", err)
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "webhook_failed"})
			return
		}
		if seen {
			logOperation(ctx, "payment.webhook", "delivery", "duplicate")
			w.WriteHeader(http.StatusOK)
			return
		}
		if err := processEvent(ctx, ev, pay, store, holds, notifier); err != nil {
			logOperationError(ctx, "payment.webhook", "process", "webhook processing failed", err)
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "webhook_failed"})
			return
		}
		// If the mark fails, a retry repeats the idempotent work.
		if _, err := store.MarkEvent(ctx, ev.ID); err != nil {
			logOperationError(ctx, "payment.webhook", "dedupe_write", "webhook marker write failed", err)
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "webhook_failed"})
			return
		}
		logOperation(ctx, "payment.webhook", "delivery", "processed")
		w.WriteHeader(http.StatusOK)
	}
}

func processEvent(ctx context.Context, ev payments.Event, pay payments.Checkout, store bookings.Store, holds stock.Store, notifier notify.Notifier) error {
	var b bookings.Booking
	if bookings.ValidID(ev.BookingID) {
		reqlog.SetBookingID(ctx, ev.BookingID)
		var err error
		b, err = store.Get(ctx, ev.BookingID)
		if err != nil && !errors.Is(err, bookings.ErrNotFound) {
			return err
		}
		if err != nil {
			b = bookings.Booking{}
		}
	}
	if b.ID == "" {
		// Retrying would never help, so answer 200.
		RequestLogger(ctx).WarnContext(ctx, "webhook for unknown booking", "event", "payment.webhook", "operation", "process", "outcome", "unknown_booking")
		return nil
	}
	switch ev.Type {
	case payments.EventIntentSucceeded, payments.EventIntentFailed, payments.EventIntentCanceled:
		return (balance.Engine{Store: store, Pay: pay, Notifier: notifier}).Webhook(ctx, ev)
	}
	if ev.Purpose == payments.PurposeBalance {
		// Legacy balance Checkout events must never enter deposit processing.
		return nil
	}
	switch ev.Type {
	case payments.EventCompleted:
		return completed(ctx, ev, b, pay, store, holds, notifier)
	case payments.EventExpired:
		return expired(ctx, b, store, holds)
	}
	return nil
}

// paidDeposit is the ids and time a paid payment-mode session stores.
func paidDeposit(ev payments.Event, paymentMethodID string) *bookings.PaymentFields {
	return &bookings.PaymentFields{
		DepositPaymentIntentID: ev.PaymentIntentID, StripeCustomerID: ev.CustomerID, PaymentMethodID: paymentMethodID,
		DepositPaidAt: time.Now().UTC().Format(time.RFC3339),
	}
}

// intentPaymentMethod reads the payment method a paid session's PaymentIntent used, which the event does not carry.
// A booking with no PaymentIntent id in the event gets none.
func intentPaymentMethod(ctx context.Context, ev payments.Event, pay payments.Checkout) (string, error) {
	if ev.PaymentIntentID == "" {
		return "", nil
	}
	return pay.IntentPaymentMethod(ctx, ev.PaymentIntentID)
}

func hasAction(b bookings.Booking, action string) bool {
	for _, h := range b.History {
		if h.Action == action {
			return true
		}
	}
	return false
}

// lateRefundDue is true for a paid pay-link session whose booking was cancelled from awaiting_payment, with no refund
// recorded or failed yet.
func lateRefundDue(ev payments.Event, b bookings.Booking) bool {
	return b.Status == bookings.StatusCancelled && ev.Mode == string(payments.ModePayment) && ev.PaymentStatus == "paid" &&
		ev.PaymentIntentID != "" && b.DepositRefundID == "" && !b.DepositRefundFailed && hasAction(b, "approved_pay_link") && !hasAction(b, "paid")
}

// duplicatePayment is true for a paid payment-mode session whose PaymentIntent is not the one that paid this
// booking's deposit: the customer paid twice (an old and a new link, say), and the second payment is refunded.
func duplicatePayment(ev payments.Event, b bookings.Booking) bool {
	if ev.Mode != string(payments.ModePayment) || ev.PaymentStatus != "paid" || ev.PaymentIntentID == "" || b.DepositPaymentIntentID == "" ||
		b.DepositPaymentIntentID == ev.PaymentIntentID {
		return false
	}
	for _, h := range b.History {
		if h.Action == "refunded_duplicate" && h.Details.Reason == ev.PaymentIntentID {
			return false // already refunded
		}
	}
	return true
}

// refundDuplicatePayment refunds the extra payment under its own key and notes it in the history (the entry's reason
// holds the PaymentIntent id, which is not personal data). The booking's own deposit and refund fields are untouched.
// A failed refund sets refundFailed, for the owner to see.
func refundDuplicatePayment(ctx context.Context, ev payments.Event, b bookings.Booking, pay payments.Checkout, store bookings.Store) error {
	RequestLogger(ctx).WarnContext(ctx, "webhook duplicate payment", "event", "payment.webhook", "operation", "refund", "outcome", "duplicate_payment")
	yes := true
	_, err := pay.Refund(ctx, payments.RefundInput{PaymentIntentID: ev.PaymentIntentID, IdempotencyKey: "refund:" + b.ID + ":dup:" + ev.PaymentIntentID})
	if err != nil {
		logOperationError(ctx, "payment.webhook", "refund", "duplicate payment refund failed", err)
		return applyWebhookTransition(ctx, store, b.ID, bookings.Transition{
			From: b.Status, To: b.Status, Entry: nowEntry("refund_failed", bookings.HistoryDetails{Reason: ev.PaymentIntentID}),
			Payment: &bookings.PaymentFields{DepositRefundFailed: &yes},
		})
	}
	amount := b.Quote.DepositCents
	return applyWebhookTransition(ctx, store, b.ID, bookings.Transition{
		From: b.Status, To: b.Status, Entry: nowEntry("refunded_duplicate", bookings.HistoryDetails{Refunded: &amount, Reason: ev.PaymentIntentID}),
	})
}

// refundSupersededPayment refunds a deposit paid on a booking whose hold another booking has since taken over. The
// customer paid for dates this booking can no longer claim, and the new owner has its own session, so the money goes
// back automatically. The key makes a retried delivery replay the same refund. A setup session or an unpaid one holds
// no money. A failed refund fails the delivery, so Stripe retries it. The ERROR line is for the alarm: a paid session
// should never be superseded, so someone should look at how it happened.
func refundSupersededPayment(ctx context.Context, ev payments.Event, b bookings.Booking, pay payments.Checkout, store bookings.Store) error {
	if ev.Mode == string(payments.ModeSetup) || ev.PaymentStatus != "paid" || ev.PaymentIntentID == "" {
		return nil
	}
	if _, err := pay.Refund(ctx, payments.RefundInput{PaymentIntentID: ev.PaymentIntentID, IdempotencyKey: "refund:" + b.ID + ":superseded"}); err != nil {
		logOperationError(ctx, "payment.webhook", "refund", "superseded payment refund failed", err)
		return err
	}
	RequestLogger(ctx).LogAttrs(ctx, slog.LevelError, "webhook superseded payment refunded", slog.String("event", "payment.webhook"),
		slog.String("operation", "refund"), slog.String("outcome", "superseded_refunded"))
	amount := b.Quote.DepositCents
	err := applyWebhookTransition(ctx, store, b.ID, bookings.Transition{
		From: b.Status, To: b.Status, Entry: nowEntry("refunded_superseded", bookings.HistoryDetails{Refunded: &amount, Reason: ev.PaymentIntentID}),
	})
	if errors.Is(err, bookings.ErrWrongStatus) {
		return nil // the refund is made, and the note is only history
	}
	return err
}

// refundLatePayment refunds a pay link that was paid after the owner cancelled the booking. The customer paid for a
// trip that is cancelled, so the money goes back automatically, whatever the owner chose for the deposit at cancel
// (the owner's refund choice is about a deposit the customer had already paid). The key makes a retried delivery
// replay the same refund. A refund that fails is flagged so POST /refund can retry it, and the delivery is
// acknowledged.
func refundLatePayment(ctx context.Context, ev payments.Event, b bookings.Booking, pay payments.Checkout, store bookings.Store) error {
	RequestLogger(ctx).WarnContext(ctx, "webhook paid after cancel", "event", "payment.webhook", "operation", "refund", "outcome", "paid_after_cancel")
	if err := store.SetPayment(ctx, b.ID, bookings.PaymentFields{
		DepositPaymentIntentID: ev.PaymentIntentID, StripeCustomerID: ev.CustomerID, DepositPaidAt: time.Now().UTC().Format(time.RFC3339),
	}); err != nil {
		return err
	}
	yes, no := true, false
	res, err := pay.Refund(ctx, payments.RefundInput{PaymentIntentID: ev.PaymentIntentID, IdempotencyKey: "refund:" + b.ID + ":late"})
	if err != nil {
		logOperationError(ctx, "payment.webhook", "refund", "late payment refund failed", err)
		// A refund recorded meanwhile outranks this failure flag.
		err = applyWebhookTransition(ctx, store, b.ID, bookings.Transition{
			From: bookings.StatusCancelled, To: bookings.StatusCancelled, OnlyIfNoRefund: true,
			Entry: nowEntry("refund_failed", bookings.HistoryDetails{}), Payment: &bookings.PaymentFields{DepositRefundFailed: &yes},
		})
		if errors.Is(err, bookings.ErrRefundRecorded) {
			return nil
		}
		return err
	}
	amount := b.Quote.DepositCents
	err = applyWebhookTransition(ctx, store, b.ID, bookings.Transition{
		From: bookings.StatusCancelled, To: bookings.StatusCancelled, OnlyIfNoRefund: true,
		Entry: nowEntry("refunded_late", bookings.HistoryDetails{Refunded: &amount}),
		Payment: &bookings.PaymentFields{
			DepositRefundID: res.RefundID, DepositRefundedAt: time.Now().UTC().Format(time.RFC3339), DepositRefundFailed: &no,
		},
	})
	if errors.Is(err, bookings.ErrRefundRecorded) {
		return nil
	}
	return err
}

func applyWebhookTransition(ctx context.Context, store bookings.Store, id string, t bookings.Transition) error {
	err := store.Apply(ctx, id, t)
	if err == nil {
		logTransition(ctx, t.Entry.Action)
	}
	return err
}

// confirmAwaiting confirms a booking whose owner-approved pay link was paid. The hold is already confirmed. A setup
// session's completion, or an unpaid one, never confirms it.
func confirmAwaiting(ctx context.Context, ev payments.Event, b bookings.Booking, pay payments.Checkout, store bookings.Store, notifier notify.Notifier) error {
	if ev.Mode == string(payments.ModeSetup) || ev.PaymentStatus != "paid" {
		RequestLogger(ctx).WarnContext(ctx, "webhook session not paid", "event", "payment.webhook", "operation", "process", "outcome", "payment_not_paid")
		return nil
	}
	pm, err := intentPaymentMethod(ctx, ev, pay)
	if err != nil {
		return err
	}
	t := bookings.Transition{
		From: bookings.StatusAwaitingPayment, To: bookings.StatusConfirmed,
		Entry: nowEntry("paid", bookings.HistoryDetails{}), Payment: paidDeposit(ev, pm),
	}
	err = store.Apply(ctx, b.ID, t)
	if errors.Is(err, bookings.ErrWrongStatus) {
		// A repeat delivery, or the owner cancelled between the read and the write. In the second case the customer
		// has paid for a cancelled trip, so look again and refund.
		cur, gerr := store.Get(ctx, b.ID)
		if gerr != nil {
			return gerr
		}
		if lateRefundDue(ev, cur) {
			return refundLatePayment(ctx, ev, cur, pay, store)
		}
		return nil
	}
	if err != nil {
		return err
	}
	b.Status = bookings.StatusConfirmed
	logOperation(ctx, "booking.transition", "confirm", "confirmed")
	notifier.BookingConfirmed(ctx, b)
	return nil
}

func completed(ctx context.Context, ev payments.Event, b bookings.Booking, pay payments.Checkout, store bookings.Store, holds stock.Store, notifier notify.Notifier) error {
	if b.Status == bookings.StatusAwaitingPayment {
		return confirmAwaiting(ctx, ev, b, pay, store, notifier)
	}
	if lateRefundDue(ev, b) {
		return refundLatePayment(ctx, ev, b, pay, store)
	}
	if duplicatePayment(ev, b) {
		return refundDuplicatePayment(ctx, ev, b, pay, store)
	}
	if b.Mode == bookings.ModePayment && ev.PaymentStatus != "paid" {
		// A completed session that is not paid yet (a delayed payment method). Nothing is confirmed on it.
		RequestLogger(ctx).WarnContext(ctx, "webhook session not paid", "event", "payment.webhook", "operation", "process", "outcome", "payment_not_paid")
		return nil
	}
	if b.Status == bookings.StatusConfirmed || bookings.Settled(b.Status) || (b.Mode == bookings.ModeSetup && b.CardSaved) {
		return nil // already handled by an earlier delivery
	}
	if err := holds.ConfirmForBooking(ctx, b.HoldID, b.ID); err != nil {
		if errors.Is(err, stock.ErrOwnerChanged) {
			RequestLogger(ctx).WarnContext(ctx, "webhook hold owned by another booking", "event", "stock.hold", "operation", "confirm", "outcome", "owner_changed")
			return refundSupersededPayment(ctx, ev, b, pay, store)
		}
		if !errors.Is(err, stock.ErrNotPending) {
			return err
		}
		// If the hold can't be confirmed, keep the dates unconfirmed for the owner to review.
		RequestLogger(ctx).WarnContext(ctx, "webhook hold unavailable for confirmation", "event", "stock.hold", "operation", "confirm", "outcome", "hold_not_pending")
		return markNeedsAttention(ctx, store, b)
	}
	logOperation(ctx, "stock.hold", "confirm", "accepted")
	if b.SessionID == "" && ev.SessionID != "" {
		if err := store.SetSession(ctx, b.ID, ev.SessionID, ""); err != nil {
			return err
		}
	}

	if b.Mode == bookings.ModeSetup {
		if b.Status != bookings.StatusPendingReview {
			return markNeedsAttention(ctx, store, b)
		}
		// The ids are saved before the card-saved flag, which is the "done" marker a repeat delivery checks, so a
		// failure in between is retried from the top. The payment method is not in the event: one SetupIntent read.
		p := bookings.PaymentFields{StripeCustomerID: ev.CustomerID}
		if ev.SetupIntentID != "" {
			pm, err := pay.SetupPaymentMethod(ctx, ev.SetupIntentID)
			if err != nil {
				return err
			}
			p.PaymentMethodID = pm
		}
		if err := store.SetPayment(ctx, b.ID, p); err != nil {
			return err
		}
		// The owner still reviews the trip, so the customer is not told it is confirmed.
		if err := store.MarkCardSaved(ctx, b.ID); err != nil {
			return err
		}
		logOperation(ctx, "booking.transition", "save_card", "card_saved")
		return nil
	}

	if b.Status != bookings.StatusPendingPayment {
		// Paid after the booking was expired or failed, but the hold still held: not a normal confirmation.
		return markNeedsAttention(ctx, store, b)
	}
	// The ids are saved before the status, which a repeat delivery checks, so a failure in between is retried from the
	// top and a confirmed booking always has its ids.
	pm, err := intentPaymentMethod(ctx, ev, pay)
	if err != nil {
		return err
	}
	if err := store.SetPayment(ctx, b.ID, *paidDeposit(ev, pm)); err != nil {
		return err
	}
	err = store.SetStatus(ctx, b.ID, bookings.StatusPendingPayment, bookings.StatusConfirmed)
	if errors.Is(err, bookings.ErrWrongStatus) {
		// A concurrent delivery moved it. Re-read to see where it went.
		cur, gerr := store.Get(ctx, b.ID)
		if gerr != nil {
			return gerr
		}
		if cur.Status == bookings.StatusConfirmed {
			return nil
		}
		return markNeedsAttention(ctx, store, cur)
	}
	if err != nil {
		return err
	}
	logOperation(ctx, "booking.transition", "confirm", "confirmed")
	notifier.BookingConfirmed(ctx, b)
	return nil
}

func expired(ctx context.Context, b bookings.Booking, store bookings.Store, holds stock.Store) error {
	if b.Status == bookings.StatusConfirmed || bookings.Settled(b.Status) || b.CardSaved {
		return nil // never undo a booking that went through
	}
	// Release the hold only while this booking still owns it. A failed booking's hold may back a newer one.
	if err := holds.ReleaseForBooking(ctx, b.HoldID, b.ID); err != nil {
		if errors.Is(err, stock.ErrOwnerChanged) {
			logOperation(ctx, "stock.hold", "release", "owner_changed")
		} else if !errors.Is(err, stock.ErrNotFound) {
			return err
		}
	} else {
		logOperation(ctx, "stock.hold", "release", "accepted")
	}
	for _, from := range []string{bookings.StatusPendingPayment, bookings.StatusPendingReview} {
		if b.Status != from {
			continue
		}
		err := store.SetStatus(ctx, b.ID, from, bookings.StatusExpired)
		if errors.Is(err, bookings.ErrWrongStatus) {
			continue
		}
		if err != nil {
			return err
		}
		logOperation(ctx, "booking.transition", "expire", "expired")
	}
	return nil
}

// markNeedsAttention moves the booking out of its current status. A status that already changed is left alone.
func markNeedsAttention(ctx context.Context, store bookings.Store, b bookings.Booking) error {
	if b.Status == bookings.StatusNeedsAttention {
		return nil
	}
	err := store.SetStatus(ctx, b.ID, b.Status, bookings.StatusNeedsAttention)
	if errors.Is(err, bookings.ErrWrongStatus) {
		return nil
	}
	if err == nil {
		logOperation(ctx, "booking.transition", "confirm", "needs_attention")
	}
	return err
}
