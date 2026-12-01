package httpapi

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/luke-king-0/ReadyBorrow/api/internal/bookings"
	"github.com/luke-king-0/ReadyBorrow/api/internal/config"
	"github.com/luke-king-0/ReadyBorrow/api/internal/notify"
	"github.com/luke-king-0/ReadyBorrow/api/internal/payments"
	"github.com/luke-king-0/ReadyBorrow/api/internal/stock"
)

const (
	// moneyTimeout bounds an admin action that calls Stripe (a charge or session, then a store write).
	moneyTimeout = 20 * time.Second
	// payLinkLifetime is how long the pay-now Checkout link lives. Stripe allows at most 24 hours, so stay a little under.
	// The booking's hold is already confirmed, so nothing about it expires with the link.
	payLinkLifetime = 24*time.Hour - 5*time.Minute
)

// countActions counts the history entries with the action.
func countActions(b bookings.Booking, action string) int {
	n := 0
	for _, h := range b.History {
		if h.Action == action {
			n++
		}
	}
	return n
}

// adminApprove approves a booking in review: it charges the deposit to the saved card off-session. If the card needs
// authentication or is declined, or no card ids were saved, it makes a pay-now Checkout link instead and moves the
// booking to awaiting_payment, and the webhook confirms it when the link is paid. On an awaiting_payment booking
// (a link that expired or was lost) it makes a fresh link without charging.
//
// The charge's idempotency key is "approve:<id>", so a repeat after a failed booking write replays the same charge
// and never takes a second one. The pay link's key is "pay-<id>-<n>", n the count of earlier links, and its expiry is
// written to the booking before the Stripe call, so a retry sends identical parameters under the same key. Other
// Stripe failures change nothing (502).
func adminApprove(cfg config.Config, store bookings.Store, pay payments.Checkout, notifier notify.Notifier) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), moneyTimeout)
		defer cancel()
		b, ok := bookingForAction(ctx, w, r, store)
		if !ok {
			return
		}
		review := b.Status == bookings.StatusPendingReview && b.CardSaved
		if !review && b.Status != bookings.StatusAwaitingPayment {
			wrongStatus(w)
			return
		}
		if pay == nil {
			unavailable(w, http.StatusServiceUnavailable)
			return
		}
		deposit := b.Quote.DepositCents
		if review && b.StripeCustomerID != "" && b.PaymentMethodID != "" {
			charge, err := pay.ChargeOffSession(ctx, payments.ChargeInput{
				BookingID: b.ID, CustomerID: b.StripeCustomerID, PaymentMethodID: b.PaymentMethodID,
				AmountCents: deposit, IdempotencyKey: "approve:" + b.ID,
			})
			switch {
			case err == nil:
				paidAt := time.Now().UTC().Format(time.RFC3339)
				err := store.Apply(ctx, b.ID, bookings.Transition{
					From: bookings.StatusPendingReview, To: bookings.StatusConfirmed,
					Entry:   nowEntry("approved", bookings.HistoryDetails{Charged: &deposit}),
					Payment: &bookings.PaymentFields{DepositPaymentIntentID: charge.PaymentIntentID, DepositPaidAt: paidAt},
				})
				if errors.Is(err, bookings.ErrWrongStatus) {
					approveLostRace(ctx, w, store, pay, b, charge.PaymentIntentID, paidAt, deposit)
					return
				}
				if err != nil {
					logOperationError(ctx, "booking.transition", "approve", "admin action failed", err)
					storeUnavailable(w, "booking_unavailable")
					return
				}
				logTransition(ctx, "approved")
				b.Status = bookings.StatusConfirmed
				notifier.BookingConfirmed(ctx, b)
				writeJSON(w, http.StatusOK, map[string]any{"id": b.ID, "status": bookings.StatusConfirmed, "charged": deposit})
				return
			case errors.Is(err, payments.ErrAuthenticationRequired), errors.Is(err, payments.ErrCardDeclined):
				// An expected outcome (declined or needs the customer), not an outage: the owner sends a pay link instead.
				logOperationWarn(ctx, "payment.charge", "approve", "needs_pay_link", "admin approve charge needs a pay link", err)
			default:
				logErrorKind(ctx, "admin approve charge failed", err)
				unavailable(w, http.StatusBadGateway)
				return
			}
		}
		// No card to charge (ids missing), or the card needs the customer: send them a Checkout page.
		base, ok := checkoutBase(cfg, r)
		if !ok {
			unavailable(w, http.StatusServiceUnavailable)
			return
		}
		attempt, expires := payLinkPlan(b, time.Now())
		if attempt != b.PayLinkAttempt {
			plan := bookings.PaymentFields{PayLinkAttempt: attempt, PayLinkExpiresAt: expires.Format(time.RFC3339)}
			if err := store.SetPayment(ctx, b.ID, plan); err != nil {
				logErrorKind(ctx, "admin approve pay link plan failed", err)
				storeUnavailable(w, "booking_unavailable")
				return
			}
		}
		sess, err := pay.CreateSession(ctx, payments.SessionInput{
			BookingID: b.ID, Mode: payments.ModePayment, AmountCents: deposit, Email: b.Contact.Email,
			ExpiresAt:      expires,
			SuccessURL:     base + "/?booking=" + b.ID + "&status=success",
			CancelURL:      base + "/?booking=" + b.ID + "&status=cancel",
			IdempotencyKey: "pay-" + b.ID + "-" + attempt, // not "checkout-<id>": the setup session used that with other parameters
		})
		if err != nil {
			logErrorKind(ctx, "admin approve pay link failed", err)
			unavailable(w, http.StatusBadGateway)
			return
		}
		t := bookings.Transition{
			From: b.Status, To: bookings.StatusAwaitingPayment,
			Entry:   nowEntry("approved_pay_link", bookings.HistoryDetails{}),
			Payment: &bookings.PaymentFields{CheckoutURL: sess.URL, PaySessionID: sess.ID},
		}
		if !applyOrFail(ctx, w, store, b.ID, t) {
			return
		}
		if b.Status == bookings.StatusAwaitingPayment && b.PaySessionID != "" {
			expireSession(ctx, pay, b.PaySessionID) // the old link must not be payable beside the new one
		}
		writeJSON(w, http.StatusOK, map[string]string{"id": b.ID, "status": bookings.StatusAwaitingPayment, "payLink": sess.URL})
	}
}

// payLinkPlan is the key suffix and expiry for the booking's next pay link. The suffix is the number of earlier links,
// and the plan is written to the booking before the Stripe call, so a retry of the same link sends identical
// parameters under the same key. A stored expiry is reused only while it is at least 30 minutes away (Stripe's minimum
// session life); a staler one gets a new expiry under a new key suffix, "<n>-r<k>".
func payLinkPlan(b bookings.Booking, now time.Time) (suffix string, expires time.Time) {
	base := strconv.Itoa(countActions(b, "approved_pay_link"))
	fresh := now.Add(payLinkLifetime).UTC().Truncate(time.Second)
	stored := b.PayLinkAttempt
	if stored != base && !strings.HasPrefix(stored, base+"-r") {
		return base, fresh
	}
	if t, err := time.Parse(time.RFC3339, b.PayLinkExpiresAt); err == nil && t.After(now.Add(30*time.Minute)) {
		return stored, t
	}
	k, _ := strconv.Atoi(strings.TrimPrefix(strings.TrimPrefix(stored, base), "-r"))
	return base + "-r" + strconv.Itoa(k+1), fresh
}

// expireSession expires a Checkout session, logging the kind of a failure. A session that is already complete or
// expired fails here, which is fine.
func expireSession(ctx context.Context, pay payments.Checkout, sessionID string) {
	if err := pay.ExpireSession(ctx, sessionID); err != nil {
		logErrorKind(ctx, "expire checkout session failed", err)
	}
}

// approveLostRace handles an approve whose booking write found the booking in another status after the card was
// charged. A double tap shares the charge (same idempotency key, same PaymentIntent), so when the booking now holds
// this very PaymentIntent in a paid status the other request won: answer as a repeat and refund nothing. Only a
// booking that was not paid by this PaymentIntent (cancelled, say) gets the refund. If the booking cannot be read
// nothing is refunded, because a wrong refund of a confirmed deposit is worse than a delayed one.
func approveLostRace(ctx context.Context, w http.ResponseWriter, store bookings.Store, pay payments.Checkout, b bookings.Booking, paymentIntentID, paidAt string, deposit int64) {
	cur, err := store.Get(ctx, b.ID)
	if err != nil {
		logOperationError(ctx, "payment.refund", "approve_race", "approve race read failed", err)
		storeUnavailable(w, "booking_unavailable")
		return
	}
	switch cur.Status {
	case bookings.StatusConfirmed, bookings.StatusDelivered, bookings.StatusCollected:
		if cur.DepositPaymentIntentID == paymentIntentID {
			writeJSON(w, http.StatusOK, map[string]any{"id": b.ID, "status": cur.Status, "charged": deposit})
			return
		}
	}
	refundApproveRace(ctx, store, pay, b, paymentIntentID, paidAt)
	wrongStatus(w)
}

// refundApproveRace refunds a deposit that was charged for an approve whose booking write lost a race, and records
// the ids on the booking.
func refundApproveRace(ctx context.Context, store bookings.Store, pay payments.Checkout, b bookings.Booking, paymentIntentID, paidAt string) {
	// One event for the whole incident: started here, then failed on either follow-up error below. Filter event = payment.refund to see every line.
	RequestLogger(ctx).ErrorContext(ctx, "approve lost a race after the charge", "event", "payment.refund", "operation", "approve_race", "outcome", "started")
	p := bookings.PaymentFields{DepositPaymentIntentID: paymentIntentID, DepositPaidAt: paidAt}
	failed := true
	res, err := pay.Refund(ctx, payments.RefundInput{PaymentIntentID: paymentIntentID, IdempotencyKey: "refund:" + b.ID + ":approve-race"})
	if err != nil {
		logOperationError(ctx, "payment.refund", "approve_race", "approve race refund failed", err)
	} else {
		failed = false
		p.RefundID, p.RefundedAt = res.RefundID, time.Now().UTC().Format(time.RFC3339)
	}
	p.RefundFailed = &failed
	if err := store.SetPayment(ctx, b.ID, p); err != nil {
		logOperationError(ctx, "payment.refund", "approve_race", "approve race save failed", err)
	}
}

type cancelRequest struct {
	Refund *bool  `json:"refund"`
	Reason string `json:"reason"`
}

// refundDeposit refunds the booking's deposit PaymentIntent and records the result on the cancelled booking:
// refundId and refundedAt with a "refunded" entry, or refundFailed with a "refund_failed" entry. The key is
// "refund:<id>:<attempt>". The attempt moves on only after Stripe definitely refused, so a retry after a timeout
// replays the same refund. Either write fails with ErrRefundRecorded when a concurrent request recorded the
// refund first, which counts as refunded. amount is the cents to refund, or 0 for the whole deposit (the admin cancel;
// a customer cancel may refund less under its policy). It returns refunded, and ok=false only after writing an error
// response.
func refundDeposit(ctx context.Context, w http.ResponseWriter, store bookings.Store, pay payments.Checkout, b bookings.Booking, amount int64) (refunded, ok bool) {
	attempt, _ := strconv.Atoi(b.RefundAttempt)
	res, err := pay.Refund(ctx, payments.RefundInput{
		PaymentIntentID: b.DepositPaymentIntentID, IdempotencyKey: "refund:" + b.ID + ":" + strconv.Itoa(attempt),
		AmountCents: partialAmount(amount, b.Quote.DepositCents),
	})
	yes, no := true, false
	if err != nil {
		logErrorKind(ctx, "admin refund failed", err)
		p := &bookings.PaymentFields{RefundFailed: &yes}
		if payments.DefiniteFailure(err) {
			p.RefundAttempt = strconv.Itoa(attempt + 1)
		}
		t := bookings.Transition{
			From: bookings.StatusCancelled, To: bookings.StatusCancelled, OnlyIfNoRefund: true,
			Entry: nowEntry("refund_failed", bookings.HistoryDetails{}), Payment: p,
		}
		// A concurrent request already refunded: the money moved, so don't show "failed".
		err = store.Apply(ctx, b.ID, t)
		if errors.Is(err, bookings.ErrRefundRecorded) {
			return true, true
		}
		if !applyResult(ctx, w, err, "refund_failed") {
			return false, false
		}
		logTransition(ctx, "refund_failed")
		return false, true
	}
	if amount <= 0 {
		amount = b.Quote.DepositCents
	}
	t := bookings.Transition{
		From: bookings.StatusCancelled, To: bookings.StatusCancelled, OnlyIfNoRefund: true,
		Entry: nowEntry("refunded", bookings.HistoryDetails{Refunded: &amount}),
		Payment: &bookings.PaymentFields{
			RefundID: res.RefundID, RefundedAt: time.Now().UTC().Format(time.RFC3339), RefundFailed: &no,
		},
	}
	err = store.Apply(ctx, b.ID, t)
	if errors.Is(err, bookings.ErrRefundRecorded) {
		return true, true
	}
	if !applyResult(ctx, w, err, "refunded") {
		return true, false
	}
	logTransition(ctx, "refunded")
	return true, true
}

// partialAmount is the Refund AmountCents for refunding amount of a deposit: zero (the whole payment) unless it is
// a positive part of the deposit.
func partialAmount(amount, deposit int64) int64 {
	if amount <= 0 || amount >= deposit {
		return 0
	}
	return amount
}

// adminCancel cancels a booking and, if the owner chose to, refunds the deposit.
//
// The refund choice is required: the owner is always asked. With a refund chosen and a deposit paid, payments must be
// configured, or the answer is 503 before anything changes. The booking write (status, history, schedule delete) is
// one transaction; the stock release follows; the refund is last. A failed refund leaves the booking cancelled with
// refundFailed set, and the answer is still 200. Repeating a cancel with a refund on a cancelled booking retries the release and,
// if a deposit is recorded and no refund is, the refund (this also returns a payment that arrived after the cancel). The key "refund:<id>:<attempt>" and the stored
// refundId stop a second refund.
func adminCancel(store bookings.Store, holdStore stock.Store, pay payments.Checkout) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var req cancelRequest
		if !decodeOptionalJSON(w, r, &req) {
			return
		}
		if req.Refund == nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "refund_required"})
			return
		}
		reason, ok := cleanReason(req.Reason)
		if !ok {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_reason"})
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), moneyTimeout)
		defer cancel()
		b, ok := bookingForAction(ctx, w, r, store)
		if !ok {
			return
		}
		if holdStore == nil {
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "hold_unavailable"})
			return
		}
		wantRefund := *req.Refund
		repeat := b.Status == bookings.StatusCancelled
		switch b.Status {
		case bookings.StatusConfirmed, bookings.StatusDelivered:
			if wantRefund && b.DepositPaymentIntentID == "" {
				// A deposit that was never recorded (a booking from before ids were stored) cannot be refunded here.
				writeJSON(w, http.StatusConflict, map[string]string{"error": "no_deposit_on_record"})
				return
			}
		case bookings.StatusPendingReview, bookings.StatusAwaitingPayment, bookings.StatusCancelled:
		default:
			wrongStatus(w)
			return
		}
		refundNeeded := wantRefund && b.DepositPaymentIntentID != "" && b.RefundID == ""
		if refundNeeded && pay == nil {
			unavailable(w, http.StatusServiceUnavailable)
			return
		}
		if !repeat {
			t := bookings.Transition{
				From: b.Status, To: bookings.StatusCancelled,
				Entry: nowEntry("cancelled", bookings.HistoryDetails{Refund: req.Refund, Reason: reason}),
			}
			if !applyOrFail(ctx, w, store, b.ID, t) {
				return
			}
		}
		res, ok := finishCancel(ctx, w, store, holdStore, pay, b, repeat, refundNeeded, 0, "admin cancel stock release failed")
		if !ok {
			return
		}
		out := map[string]any{"id": b.ID, "status": bookings.StatusCancelled, "refunded": res.refunded}
		if res.refundFailed {
			out["refundFailed"] = true
		}
		writeJSON(w, http.StatusOK, out)
	}
}

// cancelResult is how the money side of a cancel ended: refunded is true when a refund is recorded (now or before),
// and refundFailed when one was asked for and Stripe did not take it.
type cancelResult struct{ refunded, refundFailed bool }

// finishCancel is the part of a cancel that follows the booking's move to cancelled, shared by the admin and the
// customer cancel: it expires an open pay-now session (first cancel only, so the link is not payable and a late
// payment is refunded by the webhook), gives the stock back (idempotent, so a repeat finishes a failed release), and
// refunds the deposit when refundNeeded (amount is cents, 0 for the whole deposit). It writes the 503 itself when the
// stock release or a booking write fails, and ok=false then.
func finishCancel(ctx context.Context, w http.ResponseWriter, store bookings.Store, holdStore stock.Store, pay payments.Checkout, b bookings.Booking, repeat, refundNeeded bool, amount int64, releaseMsg string) (cancelResult, bool) {
	if !repeat && pay != nil && b.Status == bookings.StatusAwaitingPayment && b.PaySessionID != "" {
		expireSession(ctx, pay, b.PaySessionID)
	}
	if !releaseBookingStock(ctx, w, holdStore, b.HoldID, b.ID, releaseMsg) {
		return cancelResult{}, false
	}
	res := cancelResult{refunded: b.RefundID != ""}
	if refundNeeded {
		refunded, ok := refundDeposit(ctx, w, store, pay, b, amount)
		if !ok {
			return cancelResult{}, false
		}
		res = cancelResult{refunded: refunded, refundFailed: !refunded}
	} else if b.RefundFailed {
		res.refundFailed = true
	}
	if balanceRefundDue(b) && !refundBalance(ctx, store, pay, b) {
		res.refundFailed = true
	}
	return res, true
}

// balanceRefundDue is true for a paid balance with no refund recorded. A cancel refunds it in full, whatever the owner
// chose for the deposit.
func balanceRefundDue(b bookings.Booking) bool {
	return b.BalanceStatus == bookings.BalancePaid && b.BalancePaymentIntentID != "" && b.BalanceRefundID == ""
}

// refundBalance refunds a paid balance under the key "refund:<id>:balance", so a retry replays the same refund, and
// records the refund id. On a Stripe failure it sets refundFailed for the owner and reports false. Repeating the
// cancel retries it.
func refundBalance(ctx context.Context, store bookings.Store, pay payments.Checkout, b bookings.Booking) bool {
	yes := true
	if pay == nil {
		_ = store.SetPayment(ctx, b.ID, bookings.PaymentFields{RefundFailed: &yes})
		return false
	}
	res, err := pay.Refund(ctx, payments.RefundInput{PaymentIntentID: b.BalancePaymentIntentID, IdempotencyKey: "refund:" + b.ID + ":balance"})
	if err != nil {
		logOperationError(ctx, "payment.refund", "balance", "balance refund failed", err)
		if serr := store.SetPayment(ctx, b.ID, bookings.PaymentFields{RefundFailed: &yes}); serr != nil {
			logOperationError(ctx, "payment.refund", "balance", "balance refund flag failed", serr)
		}
		return false
	}
	if err := store.SetPayment(ctx, b.ID, bookings.PaymentFields{BalanceRefundID: res.RefundID}); err != nil {
		logOperationError(ctx, "payment.refund", "balance", "balance refund save failed", err)
		return false
	}
	logOperation(ctx, "payment.refund", "balance", "refunded")
	return true
}

// releaseBookingStock gives a booking's stock back after it is declined or cancelled, writing the 503 itself on
// failure. A confirmed hold is released with ReleaseConfirmedForBooking; one still pending uses ReleaseForBooking.
// A hold that is gone or owned by a replacement booking is left alone.
func releaseBookingStock(ctx context.Context, w http.ResponseWriter, holdStore stock.Store, holdID, bookingID, msg string) bool {
	err := holdStore.ReleaseConfirmedForBooking(ctx, holdID, bookingID)
	if errors.Is(err, stock.ErrNotConfirmed) {
		err = holdStore.ReleaseForBooking(ctx, holdID, bookingID)
	}
	if errors.Is(err, stock.ErrOwnerChanged) {
		logOperation(ctx, "stock.hold", "release", "owner_changed")
		return true
	}
	if err != nil && !errors.Is(err, stock.ErrNotFound) {
		logOperationError(ctx, "stock.hold", "release", msg, err)
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "hold_unavailable"})
		return false
	}
	logOperation(ctx, "stock.hold", "release", "accepted")
	return true
}

// adminRefund retries a deposit refund that failed on a cancelled booking.
func adminRefund(store bookings.Store, pay payments.Checkout) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), moneyTimeout)
		defer cancel()
		b, ok := bookingForAction(ctx, w, r, store)
		if !ok {
			return
		}
		if b.Status != bookings.StatusCancelled || !b.RefundFailed || b.DepositPaymentIntentID == "" || b.RefundID != "" {
			wrongStatus(w)
			return
		}
		if pay == nil {
			unavailable(w, http.StatusServiceUnavailable)
			return
		}
		refunded, ok := refundDeposit(ctx, w, store, pay, b, customerRefundCents(b))
		if !ok {
			return
		}
		out := map[string]any{"id": b.ID, "status": bookings.StatusCancelled, "refunded": refunded}
		if !refunded {
			out["refundFailed"] = true
		}
		writeJSON(w, http.StatusOK, out)
	}
}
