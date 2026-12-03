package httpapi

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/luke-king-0/Daywagon/api/internal/balance"
	"github.com/luke-king-0/Daywagon/api/internal/bookings"
	"github.com/luke-king-0/Daywagon/api/internal/config"
	"github.com/luke-king-0/Daywagon/api/internal/payments"
	"github.com/luke-king-0/Daywagon/api/internal/stock"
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
func adminApprove(cfg config.Config, store bookings.Store, pay payments.Checkout) http.HandlerFunc {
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
	if cur.DepositPaymentIntentID != "" && cur.DepositPaymentIntentID != paymentIntentID {
		ev := payments.Event{Mode: string(payments.ModePayment), PaymentStatus: "paid", PaymentIntentID: paymentIntentID}
		if duplicatePayment(ev, cur) {
			if err := refundDuplicatePayment(ctx, ev, cur, pay, store); err != nil {
				logOperationError(ctx, "payment.refund", "approve_race", "approve race duplicate refund failed", err)
			}
		}
	} else {
		refundApproveRace(ctx, store, pay, b, paymentIntentID, paidAt)
	}
	wrongStatus(w)
}

// refundApproveRace refunds a deposit that was charged for an approve whose booking write lost a race, and records
// the ids on the booking.
func refundApproveRace(ctx context.Context, store bookings.Store, pay payments.Checkout, b bookings.Booking, paymentIntentID, paidAt string) {
	// One event for the whole incident: started here, then failed on either follow-up error below. Filter event = payment.refund to see every line.
	RequestLogger(ctx).ErrorContext(ctx, "approve lost a race after the charge", "event", "payment.refund", "operation", "approve_race", "outcome", "started")
	p := bookings.PaymentFields{DepositPaymentIntentID: paymentIntentID, DepositPaidAt: paidAt}
	if err := refundUnattachedDeposit(ctx, store, pay, b.ID, p, "approve-race", "refunded"); err != nil {
		logOperationError(ctx, "payment.refund", "approve_race", "approve race refund failed", err)
	}
}

type cancelRequest struct {
	Refund *bool  `json:"refund"`
	Reason string `json:"reason"`
}

// depositRefundRequest returns the last request and whether it is still pending.
func depositRefundRequest(b bookings.Booking) (bookings.HistoryDetails, bool) {
	for i := len(b.History) - 1; i >= 0; i-- {
		h := b.History[i]
		switch h.Action {
		case "refund_pending", "refund_failed":
			return h.Details, h.Action == "refund_pending"
		}
	}
	return bookings.HistoryDetails{}, false
}

func refundDeposit(ctx context.Context, w http.ResponseWriter, store bookings.Store, pay payments.Checkout, b bookings.Booking, amount int64) (refunded, ok bool) {
	err := processDepositRefund(ctx, store, pay, b, amount, "", "refunded")
	if !applyResult(ctx, w, err, "refund") {
		return false, false
	}
	cur, err := store.Get(ctx, b.ID)
	if err != nil {
		storeUnavailable(w, "booking_unavailable")
		return false, false
	}
	return confirmedDepositRefund(cur) != nil, true
}

func refundUnattachedDeposit(ctx context.Context, store bookings.Store, pay payments.Checkout, id string, payment bookings.PaymentFields, key, action string) error {
	b, err := store.Get(ctx, id)
	if err != nil {
		return err
	}
	if b.Status != bookings.StatusCancelled {
		return bookings.ErrWrongStatus
	}
	if b.DepositPaymentIntentID == "" && b.DepositRefundID == "" && !b.DepositRefundFailed {
		amount := b.Quote.DepositCents
		err := store.Apply(ctx, id, bookings.Transition{
			From: b.Status, To: b.Status, ExpectedRevision: &b.Revision, OnlyIfNoRefund: true, OnlyIfNoDeposit: true,
			Entry: nowEntry("refund_pending", bookings.HistoryDetails{RefundCents: &amount, RefundKeySuffix: key}), Payment: &payment,
		})
		if err != nil && !errors.Is(err, bookings.ErrTripChanged) && !errors.Is(err, bookings.ErrRefundRecorded) && !errors.Is(err, bookings.ErrDepositRecorded) {
			return err
		}
		b, err = store.Get(ctx, id)
		if err != nil {
			return err
		}
	}
	// Route against the current attachment before checking the primary refund outcome.
	if b.DepositPaymentIntentID != payment.DepositPaymentIntentID {
		if b.DepositPaymentIntentID == "" {
			return bookings.ErrWriteConflict
		}
		ev := payments.Event{Mode: string(payments.ModePayment), PaymentStatus: "paid", PaymentIntentID: payment.DepositPaymentIntentID}
		if duplicatePayment(ev, b) {
			return refundDuplicatePayment(ctx, ev, b, pay, store)
		}
		return nil
	}
	if b.DepositRefundID != "" || b.DepositRefundFailed {
		return nil
	}
	return processDepositRefund(ctx, store, pay, b, b.Quote.DepositCents, key, action)
}

func processDepositRefund(ctx context.Context, store bookings.Store, pay payments.Checkout, b bookings.Booking, amount int64, key, successAction string) error {
	if b.DepositRefundID != "" {
		return nil
	}
	attempt, _ := strconv.Atoi(b.DepositRefundAttempt)
	request, pending := depositRefundRequest(b)
	if request.RefundCents != nil {
		amount = *request.RefundCents
		key = request.RefundKeySuffix
	} else if policyAmount := customerRefundCents(b); policyAmount > 0 {
		amount = policyAmount
	}
	if amount <= 0 {
		amount = b.Quote.DepositCents
	}
	var res payments.RefundResult
	var err error
	if pending && request.PendingRefundID != "" {
		refunds, lookupErr := pay.ListRefunds(ctx, b.DepositPaymentIntentID)
		if lookupErr != nil {
			return nil
		}
		for _, refund := range refunds {
			if refund.RefundID == request.PendingRefundID {
				res = refund
				break
			}
		}
		if res.Status != payments.RefundSucceeded && res.Status != payments.RefundFailed && res.Status != "canceled" {
			return nil
		}
	} else {
		suffix := key
		if suffix == "" {
			suffix = strconv.Itoa(attempt)
		}
		res, err = pay.Refund(ctx, payments.RefundInput{
			PaymentIntentID: b.DepositPaymentIntentID, IdempotencyKey: "refund:" + b.ID + ":" + suffix,
			AmountCents: partialAmount(amount, b.Quote.DepositCents),
		})
	}
	details := bookings.HistoryDetails{RefundCents: &amount, RefundKeySuffix: key}
	terminal := payments.DefiniteFailure(err) || (err == nil && (res.Status == payments.RefundFailed || res.Status == "canceled"))
	failed := true
	fields := bookings.PaymentFields{DepositRefundFailed: &failed}
	action := "refund_failed"
	switch {
	case err == nil && res.Status == payments.RefundSucceeded && res.RefundID != "":
		failed = false
		action = successAction
		confirmed := res.AmountCents
		if confirmed <= 0 {
			confirmed = amount
		}
		details = bookings.HistoryDetails{Refunded: &confirmed, RefundConfirmed: true}
		fields.DepositRefundID, fields.DepositRefundedAt = res.RefundID, time.Now().UTC().Format(time.RFC3339)
	case terminal:
		fields.DepositRefundAttempt = strconv.Itoa(attempt + 1)
		details.RefundKeySuffix = ""
	default:
		failed = false
		action = "refund_pending"
		if err == nil {
			details.PendingRefundID = res.RefundID
		}
	}
	if err != nil {
		switch key {
		case "approve-race":
			logOperationError(ctx, "payment.refund", "approve_race", "approve race refund failed", err)
		case "late":
			logOperationError(ctx, "payment.webhook", "refund", "late payment refund failed", err)
		default:
			logErrorKind(ctx, "deposit refund failed", err)
		}
	}
	if pending && action == "refund_pending" && request.PendingRefundID == details.PendingRefundID {
		return nil
	}
	err = store.Apply(ctx, b.ID, bookings.Transition{
		From: b.Status, To: b.Status, OnlyIfNoRefund: true, ExpectedRevision: &b.Revision,
		Entry: nowEntry(action, details), Payment: &fields,
	})
	if errors.Is(err, bookings.ErrRefundRecorded) {
		return nil
	}
	if errors.Is(err, bookings.ErrTripChanged) {
		cur, readErr := store.Get(ctx, b.ID)
		if readErr != nil {
			return readErr
		}
		next, nextPending := depositRefundRequest(cur)
		if cur.DepositRefundID != "" || cur.DepositRefundAttempt != b.DepositRefundAttempt ||
			next.PendingRefundID != request.PendingRefundID || nextPending != pending {
			return nil // another request recorded a refund outcome
		}
		return bookings.ErrWriteConflict // no outcome was saved; retry the same provider operation
	}
	if err == nil {
		logTransition(ctx, action)
	}
	return err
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
		refundNeeded := wantRefund && b.DepositPaymentIntentID != "" && b.DepositRefundID == ""
		if refundNeeded && pay == nil {
			unavailable(w, http.StatusServiceUnavailable)
			return
		}
		if !repeat {
			t := bookings.Transition{
				From: b.Status, To: bookings.StatusCancelled,
				Entry: nowEntry("cancelled", bookings.HistoryDetails{Refund: req.Refund, Reason: reason}),
			}
			if !cancelOrFail(ctx, w, store, pay, b.ID, t) {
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
		if res.refundPending {
			out["refundPending"] = true
		}
		if res.balanceRefundFailed {
			out["balanceRefundFailed"] = true
		}
		writeJSON(w, http.StatusOK, out)
	}
}

// cancelResult carries the recorded deposit and balance outcomes after cancellation.
type cancelResult struct {
	refunded, refundFailed, refundPending, balanceRefundFailed bool
	booking                                                    bookings.Booking
}

// finishCancel is the part of a cancel that follows the booking's move to cancelled, shared by the admin and the
// customer cancel: it expires an open pay-now session (first cancel only, so the link is not payable and a late
// payment is refunded by the webhook), gives the stock back (idempotent, so a repeat finishes a failed release), and
// refunds the deposit when refundNeeded (amount is cents, 0 for the whole deposit). It writes the 503 itself when the
// stock release or a booking write fails, and ok=false then.
func finishCancel(ctx context.Context, w http.ResponseWriter, store bookings.Store, holdStore stock.Store, pay payments.Checkout, b bookings.Booking, repeat, refundNeeded bool, amount int64, releaseMsg string) (cancelResult, bool) {
	if !repeat && pay != nil && b.Status == bookings.StatusAwaitingPayment && b.PaySessionID != "" {
		expireSession(ctx, pay, b.PaySessionID)
	}
	// Settle the balance before a stock or deposit error can end this request. The cancellation
	// transition made any outstanding balance refund durable for the webhook and nightly run.
	cur, err := store.Get(ctx, b.ID)
	if err != nil {
		storeUnavailable(w, "booking_unavailable")
		return cancelResult{}, false
	}
	balanceRefundFailed := cur.BalancePaymentIntentID != "" &&
		(balance.Engine{Store: store, Pay: pay}).RetryRefund(ctx, b.ID) != nil
	if !releaseBookingStock(ctx, w, holdStore, b.HoldID, b.ID, releaseMsg) {
		return cancelResult{}, false
	}
	if refundNeeded && cur.DepositRefundID == "" {
		if _, ok := refundDeposit(ctx, w, store, pay, cur, amount); !ok {
			return cancelResult{}, false
		}
		cur, err = store.Get(ctx, b.ID)
		if err != nil {
			storeUnavailable(w, "booking_unavailable")
			return cancelResult{}, false
		}
	}
	_, pending := depositRefundRequest(cur)
	refunded := confirmedDepositRefund(cur) != nil
	res := cancelResult{refunded: refunded, refundFailed: cur.DepositRefundFailed,
		refundPending: !refunded && (pending || cur.DepositRefundID != ""), balanceRefundFailed: balanceRefundFailed, booking: cur}
	return res, true
}

func cancelOrFail(ctx context.Context, w http.ResponseWriter, store bookings.Store, pay payments.Checkout, id string, t bookings.Transition) bool {
	err := (balance.Engine{Store: store, Pay: pay}).Cancel(ctx, id, t)
	if errors.Is(err, balance.ErrProviderUnavailable) {
		unavailable(w, http.StatusServiceUnavailable)
		return false
	}
	if !applyResult(ctx, w, err, t.Entry.Action) {
		return false
	}
	logTransition(ctx, t.Entry.Action)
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
		_, pending := depositRefundRequest(b)
		if b.Status != bookings.StatusCancelled || (!b.DepositRefundFailed && !pending) || b.DepositPaymentIntentID == "" || b.DepositRefundID != "" {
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
			cur, err := store.Get(ctx, b.ID)
			if err != nil {
				storeUnavailable(w, "booking_unavailable")
				return
			}
			_, pending := depositRefundRequest(cur)
			out["refunded"] = confirmedDepositRefund(cur) != nil
			if pending && cur.DepositRefundID == "" {
				out["refundPending"] = true
			}
			if cur.DepositRefundFailed {
				out["refundFailed"] = true
			}
		}
		writeJSON(w, http.StatusOK, out)
	}
}
