package balance

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/luke-king-0/ReadyBorrow/api/internal/bookings"
	"github.com/luke-king-0/ReadyBorrow/api/internal/calendar"
	"github.com/luke-king-0/ReadyBorrow/api/internal/payments"
	"github.com/luke-king-0/ReadyBorrow/api/internal/pricing"
)

type ownerCall struct {
	date               calendar.Date
	handoffs, balances int
}

type ownerRecorder []ownerCall

func (o *ownerRecorder) Send(_ context.Context, date calendar.Date, handoffs, balances int) error {
	*o = append(*o, ownerCall{date, handoffs, balances})
	return nil
}

func TestScheduledSweepSummarizesPersistedHandoffsAndRemainingBalances(t *testing.T) {
	e := newEnv()
	ctx := quietContext()
	var sent ownerRecorder
	e.job.Owner = &sent
	e.job.Now = fixed("2026-12-07", 21)
	e.job.Cal.Windows = append(e.job.Cal.Windows, calendar.Window{ID: "late", StartMinute: 20 * 60, EndMinute: 22 * 60})
	scheduled := e.job.Now().UTC()
	late := e.confirmed(t, "2026-12-07", func(b *bookings.Booking) { b.Trip.DropoffWindow = "late" })
	unmarked := e.confirmed(t, "2026-12-07", func(b *bookings.Booking) { b.Trip.DropoffWindow = "wkd-1900" })
	old := e.confirmed(t, "2026-10-05", func(b *bookings.Booking) { b.Quote.DepositCents = b.Quote.TotalCents })
	if opened, err := e.store.FlagHandoffReminder(ctx, e.get(t, old)); err != nil || !opened {
		t.Fatalf("old reminder open = %v, %v", opened, err)
	}
	prepaidMiss := e.confirmed(t, "2026-11-09", func(b *bookings.Booking) { b.Quote.DepositCents = b.Quote.TotalCents })
	paid := e.delivered(t, "2026-12-04", func(b *bookings.Booking) { b.StripeCustomerID = "cus_paid" })
	declined := e.delivered(t, "2026-10-05", func(b *bookings.Booking) { b.StripeCustomerID = "cus_declined" })
	short := e.confirmed(t, "2026-12-06", func(b *bookings.Booking) {
		b.Product = pricing.Party
		b.Items = map[string]int{"chairs": 20}
	})
	out := bookings.Counts{"chairs": 15}
	if err := e.store.Apply(ctx, short, bookings.Transition{From: bookings.StatusConfirmed, To: bookings.StatusDelivered, CountsOut: &out}); err != nil {
		t.Fatal(err)
	}
	for i, id := range []string{paid, declined} {
		b := e.get(t, id)
		m := b.Money()
		m.CheckedAt = []string{"a", "b"}[i]
		if err := e.store.SaveMoney(ctx, b, m); err != nil {
			t.Fatal(err)
		}
	}
	e.pay.QueueIntentOutcomes("", payments.FakeDecline)
	sum, err := e.job.RunScheduled(ctx, scheduled)
	if err != nil || sum.Errors != 0 || sum.Reminders != 2 || sum.Paid != 1 || sum.Declined != 1 {
		t.Fatalf("sweep = %+v, %v", sum, err)
	}
	if want := (ownerRecorder{{"2026-12-07", 3, 2}}); !reflect.DeepEqual(sent, want) {
		t.Fatalf("summary = %+v, want %+v", sent, want)
	}
	if e.get(t, late).HandoffReminder || !e.get(t, unmarked).HandoffReminder || !e.get(t, prepaidMiss).HandoffReminder ||
		e.get(t, unmarked).BalancePaymentIntentID != "" || len(e.pay.Confirmations()) != 2 {
		t.Fatal("an unmarked or not-yet-due booking triggered collection")
	}
}

func TestScheduledSummaryUsesEasternDateAndIgnoresStaleRuns(t *testing.T) {
	for _, date := range []string{"2026-07-07", "2026-12-07"} {
		t.Run(date, func(t *testing.T) {
			e := newEnv()
			ctx := quietContext()
			var sent ownerRecorder
			e.job.Owner = &sent
			e.job.Now = fixed(date, 21)
			scheduled := e.job.Now().UTC()
			if scheduled.Day() == e.job.Now().Day() {
				t.Fatal("expected scheduled UTC date to differ")
			}
			e.confirmed(t, date, func(b *bookings.Booking) { b.Trip.DropoffWindow = "wkd-1900" })
			if _, err := e.job.Run(ctx); err != nil || len(sent) != 0 {
				t.Fatalf("unscheduled run sent email: %v, %v", sent, err)
			}
			if _, err := e.job.RunScheduled(ctx, scheduled); err != nil || len(sent) != 1 || sent[0].date.String() != date {
				t.Fatalf("scheduled run = %v, %v", sent, err)
			}
			e.job.Now = func() time.Time { return scheduled.Add(5 * time.Hour) }
			if _, err := e.job.RunScheduled(ctx, scheduled); err != nil || len(sent) != 1 {
				t.Fatalf("stale retry = %v, %v", sent, err)
			}
		})
	}
}

func TestScheduledSweepOmitsQuietEvening(t *testing.T) {
	e := newEnv()
	var sent ownerRecorder
	e.job.Owner = &sent
	e.job.Now = fixed("2026-12-07", 21)
	e.confirmed(t, "2026-12-08", nil)
	if _, err := e.job.RunScheduled(quietContext(), e.job.Now()); err != nil || len(sent) != 0 {
		t.Fatalf("quiet run = %v, %v", sent, err)
	}
}

type failingOwner struct{}

func (failingOwner) Send(context.Context, calendar.Date, int, int) error {
	return context.DeadlineExceeded
}

func TestOwnerPublishFailureSurfacesToLambdaWithoutUndoingReminder(t *testing.T) {
	e := newEnv()
	e.job.Owner = failingOwner{}
	e.job.Now = fixed("2026-12-07", 21)
	id := e.confirmed(t, yesterday, nil)
	sum, err := e.job.RunScheduled(quietContext(), e.job.Now())
	if err == nil || sum.Errors != 1 || sum.Reminders != 1 || !e.get(t, id).HandoffReminder {
		t.Fatalf("sweep = %+v, %v", sum, err)
	}
	if e.pay.CreatedCharges() != 0 {
		t.Fatal("unmarked booking was charged")
	}
}

type partialPendingMoney struct {
	bookings.Store
}

func (p partialPendingMoney) PendingMoney(context.Context, int32) ([]string, error) {
	return nil, context.DeadlineExceeded
}

func TestIncompleteDiscoveryDoesNotClaimDigestAndReturnsForRetry(t *testing.T) {
	e := newEnv()
	ctx := quietContext()
	var sent ownerRecorder
	e.job.Owner = &sent
	e.job.Now = fixed("2026-12-07", 21)
	e.job.Store = partialPendingMoney{e.store}
	id := e.confirmed(t, yesterday, nil)
	sum, err := e.job.RunScheduled(ctx, e.job.Now())
	if err == nil || sum.Errors == 0 || !e.get(t, id).HandoffReminder || len(sent) != 0 {
		t.Fatalf("partial discovery = %+v, reminders sent = %v, err = %v", sum, sent, err)
	}
	e.job.Store = e.store
	if _, err := e.job.RunScheduled(ctx, e.job.Now()); err != nil || !reflect.DeepEqual(sent, ownerRecorder{{"2026-12-07", 1, 0}}) {
		t.Fatalf("retry = %v, %v", sent, err)
	}
}

type failedReminderStore struct {
	bookings.Store
}

func (f failedReminderStore) FlagHandoffReminder(context.Context, bookings.Booking) (bool, error) {
	return false, errors.New("failed reminder write")
}

func TestFailedReminderWriteDoesNotClaimDigest(t *testing.T) {
	e := newEnv()
	ctx := quietContext()
	var sent ownerRecorder
	e.job.Owner = &sent
	e.job.Now = fixed("2026-12-07", 21)
	e.job.Store = failedReminderStore{e.store}
	e.confirmed(t, yesterday, nil)
	sum, err := e.job.RunScheduled(ctx, e.job.Now())
	if err == nil || sum.Errors == 0 || len(sent) != 0 {
		t.Fatalf("failed reminder = %+v, reminders sent = %v, err = %v", sum, sent, err)
	}
}
