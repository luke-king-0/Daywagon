// Package balance charges the rest of a booking (quote total minus deposit) to the saved card. The owner marking a
// booking delivered charges it at once (Charge), and a scheduled evening job is the safety net: it retries failed and
// unanswered charges and charges bookings that went out without being marked delivered. Everything is idempotent: the
// attempt number is claimed on the booking before Stripe is called, and it keys the charge.
package balance

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"time"

	"github.com/stripe/stripe-go/v87"

	"github.com/luke-king-0/ReadyBorrow/api/internal/bookings"
	"github.com/luke-king-0/ReadyBorrow/api/internal/calendar"
	"github.com/luke-king-0/ReadyBorrow/api/internal/notify"
	"github.com/luke-king-0/ReadyBorrow/api/internal/payments"
	"github.com/luke-king-0/ReadyBorrow/api/internal/reqlog"
)

// MaxAttempts is how many automatic tries a balance gets before it stays failed for the owner.
const MaxAttempts = 5

// Result is how one Charge ended.
type Result string

// Charge results.
const (
	ResultPaid           Result = "paid"
	ResultDeclined       Result = "declined"
	ResultActionRequired Result = "action_required"
	// ResultAmbiguous: Stripe gave no answer. The balance stays charging and the next run retries the same key.
	ResultAmbiguous Result = "ambiguous"
	// ResultSkipped: nothing to charge (paid, none, wrong status, attempts used up, or another run is on it).
	ResultSkipped   Result = "skipped"
	ResultExhausted Result = "exhausted"
)

// Summary counts the outcomes of one run.
type Summary struct {
	Considered     int `json:"considered"`
	Paid           int `json:"paid"`
	Declined       int `json:"declined"`
	ActionRequired int `json:"actionRequired"`
	Ambiguous      int `json:"ambiguous"`
	Skipped        int `json:"skipped"`
	Exhausted      int `json:"exhausted"`
	Errors         int `json:"errors"`
}

// Job is the scheduled balance run.
type Job struct {
	Store    bookings.Store
	Pay      payments.Checkout
	Notifier notify.Notifier
	Cal      calendar.Config
	Now      func() time.Time
}

// Run charges the balance of every booking that is delivered or collected, and of every confirmed booking whose drop-off
// date is before today (the kit went out without a delivered mark), when its balance is due, failed, action_required or
// charging (an unanswered charge, retried under the same key). A confirmed booking dropping off today waits for its
// delivered mark until the next run. It returns an error only when a store read or write failed, so the Lambda reports
// it; a declined card is not an error.
func (j *Job) Run(ctx context.Context) (Summary, error) {
	log := reqlog.Logger(ctx)
	var sum Summary
	if j.Store == nil {
		log.ErrorContext(ctx, "balance run skipped", "event", "balance.skipped", "reason", "no_store")
		return sum, errors.New("balance: no booking store")
	}
	if j.Pay == nil {
		log.InfoContext(ctx, "balance run skipped", "event", "balance.skipped", "reason", "no_payments")
		return sum, nil
	}
	now := time.Now
	if j.Now != nil {
		now = j.Now
	}
	today := j.Cal.Today(now())
	// Drop-off days of last month through the next two weeks (a booking can be delivered early): a failed card keeps
	// being retried for the days after, up to the cap.
	first := calendar.Date(string(today)[:7] + "-01")
	if t, err := time.Parse("2006-01-02", string(first)); err == nil {
		first = calendar.Date(t.AddDate(0, -1, 0).Format("2006-01-02"))
	}
	items, err := j.Store.Schedule(ctx, first, today.AddDays(14))
	if err != nil {
		log.ErrorContext(ctx, "balance run failed", "event", "balance.run", "outcome", "failed", "kind", errorKind(err))
		return sum, err
	}
	seen := map[string]bool{}
	var storeErr error
	for _, it := range items {
		if it.Leg != bookings.LegDropoff || !bookings.BalanceChargeable(it.Status) || seen[it.BookingID] {
			continue
		}
		seen[it.BookingID] = true
		b, err := j.Store.Get(ctx, it.BookingID)
		if err != nil {
			sum.Errors++
			storeErr = err
			log.ErrorContext(ctx, "balance booking read failed", "event", "balance.run", "outcome", "failed", "kind", errorKind(err))
			continue
		}
		if !dueNow(b, today) {
			continue
		}
		switch bookings.EffectiveBalanceStatus(b) {
		case bookings.BalanceDue, bookings.BalanceFailed, bookings.BalanceActionRequired, bookings.BalanceCharging:
		default:
			continue
		}
		sum.Considered++
		res, err := Charge(ctx, j.Store, j.Pay, j.Notifier, b, MaxAttempts)
		if err != nil {
			sum.Errors++
			storeErr = err
			continue
		}
		switch res {
		case ResultPaid:
			sum.Paid++
		case ResultDeclined:
			sum.Declined++
		case ResultActionRequired:
			sum.ActionRequired++
		case ResultAmbiguous:
			sum.Ambiguous++
		case ResultExhausted:
			sum.Exhausted++
		default:
			sum.Skipped++
		}
	}
	level := slog.LevelInfo
	if sum.Errors > 0 {
		level = slog.LevelError
	}
	log.LogAttrs(ctx, level, "balance run", slog.String("event", "balance.run"), slog.String("outcome", "done"),
		slog.Int("considered", sum.Considered), slog.Int("paid", sum.Paid), slog.Int("declined", sum.Declined),
		slog.Int("action_required", sum.ActionRequired), slog.Int("ambiguous", sum.Ambiguous), slog.Int("skipped", sum.Skipped),
		slog.Int("exhausted", sum.Exhausted), slog.Int("errors", sum.Errors))
	return sum, storeErr
}

// dueNow is true when the job should charge b: it was delivered or collected, or it is confirmed with a drop-off date
// before today.
func dueNow(b bookings.Booking, today calendar.Date) bool {
	switch b.Status {
	case bookings.StatusDelivered, bookings.StatusCollected:
		return true
	case bookings.StatusConfirmed:
		return b.Trip.DropoffDate < today
	}
	return false
}

// Charge claims the booking's next balance attempt and charges the saved card. limit is the cap on tries (0 lifts it,
// for the owner's "charge now"). It returns an error only when the store failed. A declined or authentication-needed
// card is recorded on the booking and notified; an unanswered request leaves the balance charging, and the next call
// repeats the same idempotency key.
func Charge(ctx context.Context, store bookings.Store, pay payments.Checkout, notifier notify.Notifier, b bookings.Booking, limit int) (Result, error) {
	log := reqlog.Logger(ctx)
	attempt, err := store.ClaimBalance(ctx, b.ID, limit)
	switch {
	case errors.Is(err, bookings.ErrAttemptsExhausted):
		log.WarnContext(ctx, "balance attempts used up", "event", "balance.charge", "outcome", "exhausted")
		return ResultExhausted, nil
	case errors.Is(err, bookings.ErrBalanceNotDue), errors.Is(err, bookings.ErrWrongStatus):
		return ResultSkipped, nil
	case err != nil:
		log.ErrorContext(ctx, "balance claim failed", "event", "balance.charge", "outcome", "failed", "kind", errorKind(err))
		return "", err
	}
	amount := bookings.BalanceCents(b.Quote)
	if b.StripeCustomerID == "" || b.PaymentMethodID == "" {
		return record(ctx, store, notifier, b, attempt, ResultDeclined, bookings.BalanceFailed, "no_saved_card")
	}
	charge, err := pay.ChargeOffSession(ctx, payments.ChargeInput{
		BookingID: b.ID, CustomerID: b.StripeCustomerID, PaymentMethodID: b.PaymentMethodID,
		AmountCents: amount, IdempotencyKey: "balance:" + b.ID + ":" + strconv.Itoa(attempt),
	})
	switch {
	case err == nil:
		out := bookings.BalanceOutcome{Status: bookings.BalancePaid, PaymentIntentID: charge.PaymentIntentID, PaidAt: time.Now().UTC().Format(time.RFC3339)}
		if err := store.SetBalanceOutcome(ctx, b.ID, attempt, out); err != nil {
			if errors.Is(err, bookings.ErrWrongStatus) {
				// A concurrent run or the pay link recorded it first.
				return ResultPaid, nil
			}
			log.ErrorContext(ctx, "balance paid write failed", "event", "balance.charge", "outcome", "failed", "kind", errorKind(err))
			return "", err
		}
		log.InfoContext(ctx, "balance charged", "event", "balance.charge", "outcome", "paid")
		return ResultPaid, nil
	case errors.Is(err, payments.ErrAuthenticationRequired):
		return record(ctx, store, notifier, b, attempt, ResultActionRequired, bookings.BalanceActionRequired, "authentication_required")
	case errors.Is(err, payments.ErrCardDeclined):
		return record(ctx, store, notifier, b, attempt, ResultDeclined, bookings.BalanceFailed, "card_declined")
	case payments.DefiniteFailure(err):
		return record(ctx, store, notifier, b, attempt, ResultDeclined, bookings.BalanceFailed, "stripe_rejected")
	}
	log.LogAttrs(ctx, slog.LevelError, "balance charge unanswered", append(errorAttrs(err), slog.String("event", "balance.charge"), slog.String("outcome", "ambiguous"))...)
	return ResultAmbiguous, nil
}

// record stores a definite failure, logs one ERROR line with the kind only, and notifies.
func record(ctx context.Context, store bookings.Store, notifier notify.Notifier, b bookings.Booking, attempt int, res Result, status, kind string) (Result, error) {
	log := reqlog.Logger(ctx)
	err := store.SetBalanceOutcome(ctx, b.ID, attempt, bookings.BalanceOutcome{Status: status, ErrorKind: kind})
	if err != nil && !errors.Is(err, bookings.ErrWrongStatus) {
		log.ErrorContext(ctx, "balance failure write failed", "event", "balance.charge", "outcome", "failed", "kind", errorKind(err))
		return "", err
	}
	log.ErrorContext(ctx, "balance charge failed", "event", "balance.charge", "outcome", "failed", "kind", kind, "balance_status", status, "attempt", attempt)
	if err == nil && notifier != nil {
		notifier.BalanceFailed(ctx, b)
	}
	return res, nil
}

// errorKind names an error without its message.
func errorKind(err error) string {
	var se *stripe.Error
	if errors.As(err, &se) {
		return "stripe_error"
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "timeout"
	}
	return fmt.Sprintf("%T", err)
}

func errorAttrs(err error) []slog.Attr {
	var se *stripe.Error
	if errors.As(err, &se) {
		return []slog.Attr{slog.String("kind", "stripe_error"), slog.String("stripe_code", string(se.Code)),
			slog.String("stripe_type", string(se.Type)), slog.Int("stripe_status", se.HTTPStatusCode)}
	}
	return []slog.Attr{slog.String("kind", errorKind(err))}
}
