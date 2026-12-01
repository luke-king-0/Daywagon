package balance

import (
	"context"
	"errors"
	"strconv"

	"github.com/luke-king-0/ReadyBorrow/api/internal/bookings"
	"github.com/luke-king-0/ReadyBorrow/api/internal/payments"
	"github.com/luke-king-0/ReadyBorrow/api/internal/reqlog"
)

var (
	// ErrProviderUnavailable means the booking has an intent but payments are disabled.
	ErrProviderUnavailable = errors.New("balance: payment provider unavailable")
	errRefundUnconfirmed   = errors.New("balance: payment provider did not confirm refund")
)

// Cancel invalidates any payable balance before completing the status transition. The transition
// compares the money version, so a first attachment or an extra added in flight forces a retry.
func (e Engine) Cancel(ctx context.Context, id string, t bookings.Transition) error {
	for range moneyPasses {
		b, err := e.Store.Get(ctx, id)
		if err != nil {
			return err
		}
		if b.Status != t.From {
			return bookings.ErrWrongStatus
		}
		pi, err := e.stopIntent(ctx, b, target{}, b.BalancePaymentIntentID)
		if err != nil {
			return err
		}
		for _, extra := range b.Extras {
			if extra.Status == bookings.ExtraCharging && extra.PaymentIntentID != "" {
				if _, err := e.stopIntent(ctx, b, target{extraID: extra.ID}, extra.PaymentIntentID); err != nil {
					return err
				}
			}
		}
		t.ExpectedBalanceIntent, t.ExpectedMoneyVersion = &b.BalancePaymentIntentID, &b.MoneyVersion
		if pi.Status == payments.IntentSucceeded || pi.Status == payments.IntentProcessing {
			t.Payment = &bookings.PaymentFields{BalanceRefundStatus: bookings.BalanceRefundOwed}
		}
		err = e.Store.Apply(ctx, id, t)
		if !errors.Is(err, bookings.ErrMoneyChanged) {
			return err
		}
	}
	return bookings.ErrMoneyChanged
}

func (e Engine) stopIntent(ctx context.Context, b bookings.Booking, t target, pin string) (payments.Intent, error) {
	if pin == "" {
		if t.extraID == "" && b.BalanceAttempts > 0 && b.BalanceIntentGeneration == 0 {
			return payments.Intent{}, errLegacyAttempt
		}
		return payments.Intent{}, nil
	}
	if e.Pay == nil {
		return payments.Intent{}, ErrProviderUnavailable
	}
	pi, err := e.retrieve(ctx, b, t, pin)
	if err != nil {
		return pi, err
	}
	switch pi.Status {
	case payments.IntentCanceled, payments.IntentSucceeded:
		return pi, nil
	}
	// A failed cancel may mean Stripe concurrently moved into processing/succeeded.
	_, cancelErr := e.Pay.CancelIntent(ctx, pin)
	pi, err = e.retrieve(ctx, b, t, pin)
	if err != nil {
		return pi, err
	}
	switch pi.Status {
	case payments.IntentCanceled, payments.IntentSucceeded, payments.IntentProcessing:
		return pi, nil
	}
	if cancelErr != nil {
		return pi, cancelErr
	}
	return pi, errIntentMismatch
}

// RetryRefund settles the balance only. The deposit has its own operation and idempotency key.
func (e Engine) RetryRefund(ctx context.Context, id string) error {
	if e.Pay == nil {
		return ErrProviderUnavailable
	}
	_, _, err := e.run(ctx, id, target{}, work{})
	return err
}

func (e Engine) settleCancelled(ctx context.Context, b bookings.Booking, pi payments.Intent, reconcile bool) error {
	switch pi.Status {
	case payments.IntentSucceeded, payments.IntentCanceled, payments.IntentProcessing:
	default:
		var err error
		pi, err = e.stopIntent(ctx, b, target{}, pi.ID)
		if err != nil {
			return err
		}
	}
	if pi.Status != payments.IntentSucceeded {
		next := b.Money()
		next.Status, next.ErrorKind, _ = observation(pi, next.Attempts)
		if pi.Status == payments.IntentCanceled {
			next.RefundStatus = ""
		} else {
			next.RefundStatus = bookings.BalanceRefundOwed
		}
		if next.Status == b.BalanceStatus && next.RefundStatus == b.BalanceRefundStatus && next.ErrorKind == b.BalanceErrorKind {
			return nil
		}
		if err := e.Store.SaveMoney(ctx, b, next); err != nil {
			return err
		}
		if reconcile {
			logReconciled(ctx, target{}, next.Status)
		}
		return nil
	}
	if b.BalanceRefundStatus == bookings.BalanceRefundDone || (b.BalanceRefundID != "" && b.BalanceRefundStatus == "") {
		_, err := e.saveObservation(ctx, b, target{}, pi, reconcile)
		return err
	}
	next := b.Money()
	next.Status, next.ErrorKind = bookings.BalancePaid, ""
	if next.PaidAt == "" {
		next.PaidAt = timestamp()
	}
	refund, err := e.refund(ctx, b, pi)
	switch {
	case err != nil:
		next.RefundStatus = bookings.BalanceRefundFailed
		if payments.DefiniteFailure(err) {
			next.RefundAttempt++
		}
		reqlog.Logger(ctx).ErrorContext(ctx, "balance refund needs attention", "event", "balance.charge", "outcome", "refund_failed", "kind", errorKind(err))
	case refund.Status == payments.RefundSucceeded:
		next.RefundID, next.RefundStatus = refund.RefundID, bookings.BalanceRefundDone
	default:
		next.RefundStatus = bookings.BalanceRefundPending
	}
	if next.RefundStatus != b.BalanceRefundStatus || next.RefundAttempt != b.BalanceRefundAttempt ||
		next.RefundID != b.BalanceRefundID || next.Status != b.BalanceStatus {
		if writeErr := e.Store.SaveMoney(ctx, b, next); writeErr != nil {
			return writeErr
		}
		if reconcile && next.Status != b.BalanceStatus {
			logReconciled(ctx, target{}, next.Status)
		}
		if next.RefundStatus == bookings.BalanceRefundDone {
			log := reqlog.Logger(ctx)
			if b.BalanceStatus == bookings.BalancePaid {
				log.InfoContext(ctx, "balance refunded", "event", "balance.charge", "outcome", "refunded")
			} else {
				log.ErrorContext(ctx, "cancelled booking balance refunded", "event", "balance.charge", "outcome", "refunded_after_cancel")
			}
		}
	}
	return err
}

func (e Engine) refund(ctx context.Context, b bookings.Booking, pi payments.Intent) (payments.RefundResult, error) {
	refunds, err := e.Pay.ListRefunds(ctx, pi.ID)
	if err != nil {
		return payments.RefundResult{}, err
	}
	var settled int64
	var pending bool
	var last, mostRecentFailed string
	for _, refund := range refunds {
		switch refund.Status {
		case payments.RefundSucceeded:
			settled += refund.AmountCents
			last = refund.RefundID
		case payments.RefundFailed, "canceled":
			if mostRecentFailed == "" {
				mostRecentFailed = refund.RefundID
			}
		default:
			pending = true
		}
	}
	if settled >= pi.ReceivedCents {
		return payments.RefundResult{RefundID: last, Status: payments.RefundSucceeded}, nil
	}
	if pending {
		return payments.RefundResult{Status: payments.RefundPending}, nil
	}
	key := "refund:" + b.ID + ":balance"
	if mostRecentFailed != "" {
		key += ":" + mostRecentFailed
	}
	if b.BalanceRefundAttempt > 0 {
		key += ":" + strconv.Itoa(b.BalanceRefundAttempt)
	}
	result, err := e.Pay.Refund(ctx, payments.RefundInput{PaymentIntentID: pi.ID, IdempotencyKey: key})
	if err == nil && (result.RefundID == "" || result.Status == payments.RefundFailed || result.Status == "canceled") {
		return result, errRefundUnconfirmed
	}
	return result, err
}
