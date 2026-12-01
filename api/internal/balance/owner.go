package balance

import (
	"context"
	"errors"

	"github.com/luke-king-0/ReadyBorrow/api/internal/bookings"
	"github.com/luke-king-0/ReadyBorrow/api/internal/calendar"
)

func outstandingBalance(b bookings.Booking) bool {
	if !b.HandoffConfirmed() || bookings.BalanceCents(b.Quote) == 0 {
		return false
	}
	status := bookings.EffectiveBalanceStatus(b)
	return status != bookings.BalancePaid && status != bookings.BalanceNone
}

func (j *Job) sendOwnerSummary(ctx context.Context, date calendar.Date, candidates []bookings.Booking) error {
	// Previously opened reminders remain actionable until the stop is resolved.
	open, err := j.Store.HandoffReminders(ctx)
	if err != nil {
		return err
	}
	handoffs := make(map[string]bool, len(open))
	for _, b := range open {
		handoffs[b.ID] = true
	}
	balances := 0
	for _, before := range candidates {
		if before.Status != bookings.StatusConfirmed && !outstandingBalance(before) {
			continue
		}
		// Check post-sweep state. Newly opened reminders can take a moment to
		// appear in the index, and a retried charge may already have paid.
		b, err := j.Store.Get(ctx, before.ID)
		if errors.Is(err, bookings.ErrNotFound) {
			delete(handoffs, before.ID)
			continue
		}
		if err != nil {
			return err
		}
		if b.Status == bookings.StatusConfirmed && b.HandoffReminder {
			handoffs[b.ID] = true
		} else {
			delete(handoffs, b.ID)
		}
		if outstandingBalance(b) {
			balances++
		}
	}
	if len(handoffs) == 0 && balances == 0 {
		return nil
	}
	return j.Owner.Send(ctx, date, len(handoffs), balances)
}
