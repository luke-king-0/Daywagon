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
		return expired(ctx, ev, b, store, holds)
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

// refundDuplicatePayment refunds a payment that lost to another one on the same booking, under its own key (one per
// PaymentIntent, so every redelivery replays the same refund), and notes it in the history (the entry's reason holds the
// PaymentIntent id, which is not personal data). The booking's own deposit and refund fields are untouched.
//
// A refund the API refuses fails the delivery, so Stripe retries the event until the money goes back. The ERROR line
// is for the alarm: the customer has paid twice and is not yet refunded.
func refundDuplicatePayment(ctx context.Context, ev payments.Event, b bookings.Booking, pay payments.Checkout, store bookings.Store) error {
	RequestLogger(ctx).WarnContext(ctx, "webhook duplicate payment", "event", "payment.webhook", "operation", "refund", "outcome", "duplicate_payment")
	_, err := pay.Refund(ctx, payments.RefundInput{PaymentIntentID: ev.PaymentIntentID, IdempotencyKey: "refund:" + b.ID + ":dup:" + ev.PaymentIntentID})
	if err != nil {
		logOperationError(ctx, "payment.webhook", "refund", "duplicate payment refund failed", err)
		return err
	}
	amount := b.Quote.DepositCents
	err = applyWebhookTransition(ctx, store, b.ID, bookings.Transition{
		From: b.Status, To: b.Status, Entry: nowEntry("refunded_duplicate", bookings.HistoryDetails{Refunded: &amount, Reason: ev.PaymentIntentID}),
	})
	if errors.Is(err, bookings.ErrWrongStatus) {
		// The status moved between the read and the write. The refund is made and the note is only history, but a
		// redelivery must still see it, so write the note again from the current status.
		cur, gerr := store.Get(ctx, b.ID)
		if gerr != nil {
			return gerr
		}
		if duplicatePayment(ev, cur) {
			return applyWebhookTransition(ctx, store, b.ID, bookings.Transition{
				From: cur.Status, To: cur.Status, Entry: nowEntry("refunded_duplicate", bookings.HistoryDetails{Refunded: &amount, Reason: ev.PaymentIntentID}),
			})
		}
		return nil
	}
	return err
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

// refundUnavailableCheckout settles an old checkout whose hold was fenced out
// before confirmation. It never creates schedule stops. Keep the refund key
// per intent so an older duplicate checkout payment is returned as well.
func refundUnavailableCheckout(ctx context.Context, ev payments.Event, b bookings.Booking, pay payments.Checkout, store bookings.Store) error {
	const action = "checkout_window_unavailable"
	paid := ev.Mode != string(payments.ModeSetup) && ev.PaymentStatus == "paid" && ev.PaymentIntentID != ""
	refunded := func(b bookings.Booking) bool {
		for _, h := range b.History {
			if h.Action == action && h.Details.Reason == ev.PaymentIntentID {
				return true
			}
		}
		return false
	}
	details := bookings.HistoryDetails{}
	if paid {
		if refunded(b) {
			return nil
		}
		result, err := pay.Refund(ctx, payments.RefundInput{PaymentIntentID: ev.PaymentIntentID, IdempotencyKey: "refund:" + b.ID + ":cutover:" + ev.PaymentIntentID})
		if err == nil && result.Status != payments.RefundSucceeded {
			// An idempotent create can replay the original pending status. Read the current refund by ID.
			var refunds []payments.RefundResult
			refunds, err = pay.ListRefunds(ctx, ev.PaymentIntentID)
			if err == nil {
				err = errors.New("cutover refund requires reconciliation")
				for _, refund := range refunds {
					if result.RefundID != "" && refund.RefundID == result.RefundID && refund.Status == payments.RefundSucceeded {
						err = nil
						break
					}
				}
			}
		}
		if err != nil {
			logOperationError(ctx, "payment.webhook", "refund", "unavailable checkout refund failed", err)
			return err
		}
		amount := b.Quote.DepositCents
		details.Refunded, details.Reason = &amount, ev.PaymentIntentID
		logOperation(ctx, "payment.webhook", "refund", "cutover_refunded")
	} else if b.Status == bookings.StatusFailed {
		return nil
	}
	entry := nowEntry(action, details)
	// Expiry or another completion can move the booking during the refund.
	// Preserve the recorded refund even when it is already failed.
	for range 3 {
		err := applyWebhookTransition(ctx, store, b.ID, bookings.Transition{From: b.Status, To: bookings.StatusFailed, Entry: entry})
		if !errors.Is(err, bookings.ErrWrongStatus) {
			return err
		}
		if b, err = store.Get(ctx, b.ID); err != nil {
			return err
		}
		if (paid && refunded(b)) || (!paid && b.Status == bookings.StatusFailed) {
			return nil
		}
	}
	return bookings.ErrWriteConflict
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
		From: bookings.StatusAwaitingPayment, To: bookings.StatusConfirmed, OnlyIfNoDeposit: true,
		Entry: nowEntry("paid", bookings.HistoryDetails{}), Payment: paidDeposit(ev, pm),
	}
	err = store.Apply(ctx, b.ID, t)
	if errors.Is(err, bookings.ErrWrongStatus) || errors.Is(err, bookings.ErrDepositRecorded) {
		// A repeat delivery, or the owner cancelled between the read and the write. In the second case the customer
		// has paid for a cancelled trip, so look again and refund.
		cur, gerr := store.Get(ctx, b.ID)
		if gerr != nil {
			return gerr
		}
		if lateRefundDue(ev, cur) {
			return refundLatePayment(ctx, ev, cur, pay, store)
		}
		if duplicatePayment(ev, cur) {
			return refundDuplicatePayment(ctx, ev, cur, pay, store)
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
	if err := holds.ConfirmForBooking(ctx, b.HoldID, b.ID, b.Trip); err != nil {
		if errors.Is(err, stock.ErrLegacyUnavailable) {
			return refundUnavailableCheckout(ctx, ev, b, pay, store)
		}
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
		return needsAttentionPaid(ctx, ev, b, pay, store)
	}
	// The deposit's ids and the confirmed status are ONE conditional write: the booking must still be pending payment
	// and must have no other deposit PaymentIntent. Of two completions racing for different sessions exactly one wins
	// it, so a booking never holds two deposits, and the loser is refunded (settleLostPayment).
	pm, err := intentPaymentMethod(ctx, ev, pay)
	if err != nil {
		return err
	}
	err = applyWebhookTransition(ctx, store, b.ID, bookings.Transition{
		From: bookings.StatusPendingPayment, To: bookings.StatusConfirmed, OnlyIfNoDeposit: true,
		Entry: nowEntry("paid", bookings.HistoryDetails{}), Payment: paidDeposit(ev, pm),
	})
	if errors.Is(err, bookings.ErrWrongStatus) || errors.Is(err, bookings.ErrDepositRecorded) {
		return settleLostPayment(ctx, ev, b.ID, pay, store)
	}
	if err != nil {
		return err
	}
	logOperation(ctx, "booking.transition", "confirm", "confirmed")
	b.Status = bookings.StatusConfirmed
	notifier.BookingConfirmed(ctx, b)
	return nil
}

// settleLostPayment decides what a paid completion does after its conditional confirm lost: another write got there
// first. It reads the booking again and
//   - does nothing when this PaymentIntent is the recorded deposit (a repeat delivery, or the other delivery of the same
//     payment);
//   - refunds this PaymentIntent when another one is the recorded deposit;
//   - otherwise (the booking left pending payment without a deposit, such as expired or failed) keeps the payment for the
//     owner, recorded on the booking, as needs attention.
//
// Every path that returns an error makes Stripe redeliver the event.
func settleLostPayment(ctx context.Context, ev payments.Event, id string, pay payments.Checkout, store bookings.Store) error {
	cur, err := store.Get(ctx, id)
	if err != nil {
		return err
	}
	if cur.DepositPaymentIntentID != "" && cur.DepositPaymentIntentID == ev.PaymentIntentID {
		return nil
	}
	if cur.DepositPaymentIntentID == "" && cur.Status == bookings.StatusConfirmed {
		return nil // confirmed with no PaymentIntent to compare: an earlier delivery of this payment
	}
	if duplicatePayment(ev, cur) {
		return refundDuplicatePayment(ctx, ev, cur, pay, store)
	}
	if cur.DepositPaymentIntentID != "" {
		return nil // another payment is recorded and this one was already refunded
	}
	return needsAttentionPaid(ctx, ev, cur, pay, store)
}

// needsAttentionPaid moves a booking that was paid but can no longer be confirmed to needs attention, and records the
// payment's PaymentIntent on it in the same write. The record is what lets a second payment on the booking be seen as
// a duplicate and refunded. An event that carries no payment just moves the status.
func needsAttentionPaid(ctx context.Context, ev payments.Event, b bookings.Booking, pay payments.Checkout, store bookings.Store) error {
	if ev.Mode == string(payments.ModeSetup) || ev.PaymentStatus != "paid" || ev.PaymentIntentID == "" {
		return markNeedsAttention(ctx, store, b)
	}
	pm, err := intentPaymentMethod(ctx, ev, pay)
	if err != nil {
		return err
	}
	for pass := 0; pass < 3; pass++ {
		if b.DepositPaymentIntentID == ev.PaymentIntentID {
			return nil
		}
		if duplicatePayment(ev, b) {
			return refundDuplicatePayment(ctx, ev, b, pay, store)
		}
		if b.DepositPaymentIntentID != "" {
			return nil // another payment is recorded and this one was already refunded
		}
		err = applyWebhookTransition(ctx, store, b.ID, bookings.Transition{
			From: b.Status, To: bookings.StatusNeedsAttention, OnlyIfNoDeposit: true,
			Entry: nowEntry("paid_needs_attention", bookings.HistoryDetails{}), Payment: paidDeposit(ev, pm),
		})
		if err == nil {
			logOperation(ctx, "booking.transition", "confirm", "needs_attention")
			return nil
		}
		if !errors.Is(err, bookings.ErrWrongStatus) && !errors.Is(err, bookings.ErrDepositRecorded) {
			return err
		}
		if b, err = store.Get(ctx, b.ID); err != nil {
			return err
		}
	}
	return bookings.ErrWriteConflict
}

// expired handles checkout.session.expired. Only the booking's active session may release its hold: a session that
// is not the saved one is an orphan (an extra the retry flow expired, or a session whose creation reply was lost), and
// its expiry says nothing about the session the customer may be paying right now.
func expired(ctx context.Context, ev payments.Event, b bookings.Booking, store bookings.Store, holds stock.Store) error {
	if b.Status == bookings.StatusConfirmed || bookings.Settled(b.Status) || b.CardSaved {
		return nil // never undo a booking that went through
	}
	if ev.SessionID == "" || ev.SessionID != b.SessionID {
		RequestLogger(ctx).WarnContext(ctx, "webhook expiry of a session that is not the booking's active one ignored", "event", "payment.webhook", "operation", "expire", "outcome", "orphan_session_ignored")
		return nil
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
