// Package balance settles saved-card balances and extra charges.
package balance

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"slices"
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
	// ResultAmbiguous: Stripe gave no answer. The next run reads the pinned intent to determine the outcome.
	ResultAmbiguous Result = "ambiguous"
	// ResultSkipped: nothing to charge (paid, none, wrong status, attempts used up, or another run is on it).
	ResultSkipped   Result = "skipped"
	ResultExhausted Result = "exhausted"
)

// Summary counts the outcomes of one run.
type Summary struct {
	Reminders      int `json:"reminders"`
	Considered     int `json:"considered"`
	Paid           int `json:"paid"`
	Declined       int `json:"declined"`
	ActionRequired int `json:"actionRequired"`
	Ambiguous      int `json:"ambiguous"`
	Skipped        int `json:"skipped"`
	Exhausted      int `json:"exhausted"`
	Errors         int `json:"errors"`
	// Truncated counts discovered bookings deferred by the work budget.
	Truncated int `json:"truncated"`
}

// Job is the scheduled balance run.
type Job struct {
	Store            bookings.Store
	Pay              payments.Checkout
	StripeConfigured bool
	Notifier         notify.Notifier
	Owner            notify.OwnerSummary
	Cal              calendar.Config
	Now              func() time.Time
}

const (
	startWorkBudget = 15 * time.Second
	runBudget       = 20 * time.Second
	ownerBudget     = 4 * time.Second
	ownerHour       = 21
)

// Run reconciles and attempts eligible payments within the nightly invocation budget.
func (j *Job) Run(ctx context.Context) (Summary, error) {
	return j.run(ctx, time.Time{})
}

// RunScheduled uses the intended Eastern sweep date so a delayed retry cannot send a second day's digest.
func (j *Job) RunScheduled(ctx context.Context, at time.Time) (Summary, error) {
	return j.run(ctx, at)
}

func (j *Job) run(ctx context.Context, scheduled time.Time) (Summary, error) {
	log := reqlog.Logger(ctx)
	var sum Summary
	if j.Store == nil {
		log.ErrorContext(ctx, "balance run skipped", "event", "balance.skipped", "reason", "no_store")
		return sum, errors.New("balance: no booking store")
	}
	if j.Pay == nil {
		level := slog.LevelInfo
		if j.StripeConfigured {
			level = slog.LevelError
			sum.Errors++
		}
		log.Log(ctx, level, "balance payments skipped", "event", "balance.skipped", "reason", "no_payments")
	}
	start := time.Now()
	ctx, cancel := context.WithTimeout(ctx, runBudget)
	defer cancel()
	now := time.Now
	if j.Now != nil {
		now = j.Now
	}
	at := now()
	today := j.Cal.Today(at)
	sendOwner := false
	if !scheduled.IsZero() {
		if j.Cal.Today(scheduled) != today || scheduled.After(at) {
			return sum, nil
		}
		at = scheduled
		sendOwner = j.Owner != nil && scheduled.In(calendar.NewYork()).Hour() == ownerHour
	}
	candidates, truncated, storeErr := j.candidates(ctx, start, at)
	sum.Truncated = truncated
	discoveryComplete := storeErr == nil && truncated == 0
	if storeErr != nil {
		sum.Errors++
		log.ErrorContext(ctx, "balance candidates unavailable", "event", "balance.run", "outcome", "failed", "kind", errorKind(storeErr))
	}
	// Record owner tasks before calling Stripe so a slow payment cannot
	// consume the reminder pass. Each write is independent of money state.
	for _, b := range candidates {
		if !handoffReminderDue(b, j.Cal, at) {
			continue
		}
		if time.Since(start) >= startWorkBudget || ctx.Err() != nil {
			sum.Truncated++
			discoveryComplete = false
			continue
		}
		opened, err := j.Store.FlagHandoffReminder(ctx, b)
		if err != nil {
			sum.Errors++
			discoveryComplete = false
			log.ErrorContext(ctx, "owner handoff reminder failed", "event", "balance.run", "kind", errorKind(err))
		} else if opened {
			sum.Reminders++
		}
	}
	moneyCtx := ctx
	if sendOwner {
		var cancelMoney context.CancelFunc
		moneyCtx, cancelMoney = context.WithDeadline(ctx, start.Add(runBudget-ownerBudget))
		defer cancelMoney()
	}
	engine := Engine{Store: j.Store, Pay: j.Pay, Notifier: j.Notifier}
	for _, b := range candidates {
		if j.Pay == nil || !needsMoneyWork(b) {
			continue
		}
		if time.Since(start) >= startWorkBudget || moneyCtx.Err() != nil {
			sum.Truncated++
			continue
		}
		// Mark the booking before starting provider work so slow or broken payments yield to older work.
		next := b.Money()
		next.CheckedAt = time.Now().UTC().Format("2006-01-02T15:04:05.000000000Z")
		if next.Status == "" {
			next.Status = bookings.EffectiveBalanceStatus(b)
		}
		if err := j.Store.SaveMoney(moneyCtx, b, next); err != nil {
			if !errors.Is(err, bookings.ErrMoneyChanged) {
				sum.Errors++
			}
			continue
		}
		if balanceWork(b) {
			sum.Considered++
			res, _, err := engine.run(moneyCtx, b.ID, target{}, work{confirm: true, limit: MaxAttempts, reconcile: true, revokeUnhanded: true, autoDate: today})
			if err != nil {
				sum.Errors++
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
		for _, extra := range b.Extras {
			if extra.Status != bookings.ExtraCharging {
				continue
			}
			if time.Since(start) >= startWorkBudget || moneyCtx.Err() != nil {
				sum.Truncated++
				break
			}
			if _, _, err := engine.run(moneyCtx, b.ID, target{extraID: extra.ID}, work{confirm: true, reconcile: true}); err != nil {
				sum.Errors++
			}
		}
	}
	var ownerErr error
	if sendOwner {
		if discoveryComplete {
			ownerErr = j.sendOwnerSummary(ctx, today, candidates)
		} else {
			ownerErr = errors.New("owner summary discovery incomplete")
		}
		if ownerErr != nil {
			sum.Errors++
			log.ErrorContext(ctx, "owner reminder summary failed", "event", "balance.run", "kind", errorKind(ownerErr))
		}
	}
	level := slog.LevelInfo
	// Truncated work is retried tomorrow, but a backlog that recurs nightly must reach the owner.
	if sum.Errors > 0 || sum.Truncated > 0 {
		level = slog.LevelError
	}
	log.LogAttrs(ctx, level, "balance run", slog.String("event", "balance.run"), slog.String("outcome", "done"),
		slog.Int("considered", sum.Considered), slog.Int("paid", sum.Paid), slog.Int("declined", sum.Declined),
		slog.Int("action_required", sum.ActionRequired), slog.Int("ambiguous", sum.Ambiguous), slog.Int("skipped", sum.Skipped),
		slog.Int("reminders", sum.Reminders), slog.Int("exhausted", sum.Exhausted), slog.Int("errors", sum.Errors), slog.Int("truncated", sum.Truncated))
	if ownerErr != nil {
		return sum, errors.New("owner reminder summary failed")
	}
	return sum, nil
}

func (j *Job) candidates(ctx context.Context, start, at time.Time) ([]bookings.Booking, int, error) {
	today := j.Cal.Today(at)
	// Separate deadlines, so a long pending queue can't starve the schedule sweep.
	queueCtx, cancelQueue := context.WithDeadline(ctx, start.Add(startWorkBudget/8))
	defer cancelQueue()
	ids, firstErr := j.Store.PendingMoney(queueCtx, 100)
	queued := len(ids)
	// Keep a schedule sweep for pre-index bookings and reconciliation of already settled balances.
	// The durable pending index also covers older trips and cancelled rows removed from the schedule.
	first, _ := time.Parse("2006-01-02", string(today)[:7]+"-01")
	listCtx, cancelList := context.WithDeadline(ctx, start.Add(startWorkBudget/4))
	defer cancelList()
	items, err := j.Store.Schedule(listCtx, calendar.Date(first.AddDate(0, -1, 0).Format("2006-01-02")), today.AddDays(14))
	if firstErr == nil {
		firstErr = err
	}
	for _, it := range items {
		if it.Leg == bookings.LegDropoff && bookings.BalanceChargeable(it.Status) {
			ids = append(ids, it.BookingID)
		}
	}
	seen := map[string]bool{}
	var candidates []bookings.Booking
	truncated := 0
	for i, id := range ids {
		if seen[id] {
			continue
		}
		seen[id] = true
		if time.Since(start) >= startWorkBudget/2 || ctx.Err() != nil {
			truncated++
			continue
		}
		b, err := j.Store.Get(ctx, id)
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		if needsMoneyWork(b) || outstandingBalance(b) || handoffReminderDue(b, j.Cal, at) {
			candidates = append(candidates, b)
		} else if i < queued && !b.HasPendingMoney() {
			if err := j.Store.SaveMoney(ctx, b, b.Money()); err != nil && !errors.Is(err, bookings.ErrMoneyChanged) && firstErr == nil {
				firstErr = err
			}
		}
	}
	slices.SortFunc(candidates, func(a, b bookings.Booking) int {
		return cmp.Or(cmp.Compare(a.MoneyCheckedAt, b.MoneyCheckedAt), cmp.Compare(a.ID, b.ID))
	})
	return candidates, truncated, firstErr
}

func balanceWork(b bookings.Booking) bool {
	return (!b.BalanceBlocked() && bookings.EffectiveBalanceStatus(b) != bookings.BalanceNone) ||
		(b.BalancePaymentIntentID != "" && (bookings.BalanceChargeable(b.Status) || b.Status == bookings.StatusCancelled))
}

func needsMoneyWork(b bookings.Booking) bool {
	if balanceWork(b) {
		return true
	}
	return slices.ContainsFunc(b.Extras, func(e bookings.ExtraCharge) bool { return e.Status == bookings.ExtraCharging })
}

// Same-day reminders wait until both the evening sweep time and the end of the
// selected window. Unknown windows are treated as occupying the whole day.
func handoffReminderDue(b bookings.Booking, cal calendar.Config, at time.Time) bool {
	date := b.Trip.DropoffDate
	if b.Status != bookings.StatusConfirmed || b.HandoffReminder || !date.Valid() {
		return false
	}
	local := at.In(calendar.NewYork())
	today := cal.Today(at)
	if date != today {
		return date < today
	}
	window, ok := cal.FindWindow(b.Trip.DropoffWindow, b.SelfPickup)
	minute := local.Hour()*60 + local.Minute()
	return ok && window.EndMinute > window.StartMinute && minute >= max(ownerHour*60, window.EndMinute)
}

// errorKind names an error without its message.
func errorKind(err error) string {
	var se *stripe.Error
	if errors.As(err, &se) {
		return "stripe_error"
	}
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	case errors.Is(err, context.Canceled):
		return "canceled"
	case errors.Is(err, notify.ErrOwnerPublishRejected):
		return "sns_rejected"
	case errors.Is(err, notify.ErrOwnerPublishUnknown):
		return "sns_outcome_unknown"
	case errors.Is(err, notify.ErrOwnerClaimRelease):
		return "owner_claim_release_failed"
	case errors.Is(err, ErrProviderUnavailable):
		return "provider_unavailable"
	case errors.Is(err, errRefundUnconfirmed):
		return "refund_unconfirmed"
	case errors.Is(err, errIntentMismatch):
		return "intent_mismatch"
	case errors.Is(err, payments.ErrCardDeclined):
		return "card_declined"
	case errors.Is(err, payments.ErrAuthenticationRequired):
		return "authentication_required"
	}
	return reqlog.TypeName(err)
}
