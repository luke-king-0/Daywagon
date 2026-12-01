package balance

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/luke-king-0/ReadyBorrow/api/internal/bookings"
	"github.com/luke-king-0/ReadyBorrow/api/internal/calendar"
	"github.com/luke-king-0/ReadyBorrow/api/internal/notify"
	"github.com/luke-king-0/ReadyBorrow/api/internal/payments"
	"github.com/luke-king-0/ReadyBorrow/api/internal/pricing"
	"github.com/luke-king-0/ReadyBorrow/api/internal/reqlog"
	"github.com/luke-king-0/ReadyBorrow/api/internal/stock"
)

type countNotifier struct {
	mu     sync.Mutex
	failed int
}

func (c *countNotifier) BookingConfirmed(context.Context, bookings.Booking) {}
func (c *countNotifier) BalanceFailed(context.Context, bookings.Booking) {
	c.mu.Lock()
	c.failed++
	c.mu.Unlock()
}

var _ notify.Notifier = (*countNotifier)(nil)

const (
	today     = "2026-12-05"
	yesterday = "2026-12-04"
)

func fixed(day string, hour int) func() time.Time {
	d, _ := time.ParseInLocation("2006-01-02", day, calendar.NewYork())
	return func() time.Time { return d.Add(time.Duration(hour) * time.Hour) }
}

type env struct {
	store *bookings.Memory
	pay   *payments.Fake
	note  *countNotifier
	job   *Job
}

func newEnv() *env {
	e := &env{store: bookings.NewMemory(), pay: &payments.Fake{}, note: &countNotifier{}}
	e.job = &Job{Store: e.store, Pay: e.pay, Notifier: e.note, Cal: calendar.DefaultConfig(), Now: fixed(today, 7)}
	return e
}

var holdSeq int

// confirmed makes a confirmed booking dropping off on dropoff, with a saved card and a 7400 cent balance.
func (e *env) confirmed(t *testing.T, dropoff string, mut func(*bookings.Booking)) string {
	t.Helper()
	holdSeq++
	b := bookings.Booking{
		Status: bookings.StatusPendingPayment, Mode: bookings.ModePayment, HoldID: fmt.Sprintf("%032x", holdSeq),
		Trip:    stock.Trip{DropoffDate: calendar.Date(dropoff), DropoffWindow: "sat-am", PickupDate: calendar.Date(dropoff).AddDays(7), PickupWindow: "sat-pm", Plan: "1w"},
		Contact: bookings.Contact{Name: "Pat Doe", Phone: "5135550100", Email: "pat@example.com", Notes: "Gate code 1"},
		Quote:   pricing.Result{TotalCents: 9900, DepositCents: 2500, PricingVersion: "v1"},

		StripeCustomerID: "cus_1", PaymentMethodID: "pm_1",
	}
	if mut != nil {
		mut(&b)
	}
	id, err := e.store.Create(context.Background(), b, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := e.store.SetStatus(context.Background(), id, bookings.StatusPendingPayment, bookings.StatusConfirmed); err != nil {
		t.Fatal(err)
	}
	if err := e.store.SetPayment(context.Background(), id, bookings.PaymentFields{StripeCustomerID: b.StripeCustomerID, PaymentMethodID: b.PaymentMethodID}); err != nil {
		t.Fatal(err)
	}
	return id
}

func (e *env) get(t *testing.T, id string) bookings.Booking {
	t.Helper()
	b, err := e.store.Get(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func (e *env) markDelivered(t *testing.T, id string) string {
	t.Helper()
	if err := e.store.SetStatus(context.Background(), id, bookings.StatusConfirmed, bookings.StatusDelivered); err != nil {
		t.Fatal(err)
	}
	return id
}

func (e *env) delivered(t *testing.T, date string, mut func(*bookings.Booking)) string {
	t.Helper()
	return e.markDelivered(t, e.confirmed(t, date, mut))
}

func TestRunOpensOnlyDueHandoffRemindersAndNeverCharges(t *testing.T) {
	e := newEnv()
	ctx := quietContext()
	e.job.Now = fixed("2026-12-07", 21)
	old := e.confirmed(t, yesterday, nil)
	before := e.confirmed(t, "2026-12-07", func(b *bookings.Booking) {
		b.Trip.DropoffWindow = "wkd-1700"
		b.Quote.DepositCents = b.Quote.TotalCents
	})
	later := e.confirmed(t, "2026-12-07", func(b *bookings.Booking) {
		b.Trip.DropoffWindow = "unknown-legacy-window"
	})
	future := e.confirmed(t, "2026-12-09", nil)
	if sum, err := e.job.Run(ctx); err != nil || sum.Reminders != 2 || sum.Considered != 0 {
		t.Fatalf("sweep = %+v, %v", sum, err)
	}
	if !e.get(t, old).HandoffReminder || !e.get(t, before).HandoffReminder ||
		e.get(t, later).HandoffReminder || e.get(t, future).HandoffReminder {
		t.Fatal("wrong reminder eligibility")
	}
	if sum, _ := e.job.Run(ctx); sum.Reminders != 0 {
		t.Fatalf("repeat sweep = %+v", sum)
	}
	e.job.Now = fixed("2026-12-08", 21)
	if sum, _ := e.job.Run(ctx); sum.Reminders != 1 || !e.get(t, later).HandoffReminder {
		t.Fatalf("next evening = %+v", sum)
	}
	if e.pay.CreatedCharges() != 0 || len(e.pay.Confirmations()) != 0 || e.note.failed != 0 {
		t.Fatal("reminders touched payment or customer notification")
	}
	e.markDelivered(t, old)
	if e.get(t, old).HandoffReminder {
		t.Fatal("handoff did not resolve the reminder")
	}
	if sum, _ := e.job.Run(ctx); sum.Paid != 1 {
		t.Fatalf("marked handoff not charged: %+v", sum)
	}
}

func TestRunRetriesAfterMarkedHandoff(t *testing.T) {
	e := newEnv()
	id := e.delivered(t, yesterday, nil)
	future := e.confirmed(t, "2026-12-06", nil)
	sum, err := e.job.Run(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if sum.Paid != 1 || sum.Considered != 1 {
		t.Fatalf("summary = %+v", sum)
	}
	b := e.get(t, id)
	if b.BalanceStatus != bookings.BalancePaid || b.BalancePaymentIntentID == "" || b.BalancePaidAt == "" {
		t.Fatalf("booking = %+v", b)
	}
	cs := e.pay.Confirmations()
	if len(cs) != 1 || cs[0].IntentID != b.BalancePaymentIntentID || cs[0].IdempotencyKey != "balance-confirm:"+b.BalancePaymentIntentID+":1" || cs[0].PaymentMethodID != "pm_1" {
		t.Fatalf("charges = %+v", cs)
	}
	if got := e.get(t, future).BalanceStatus; got != bookings.BalanceDue {
		t.Fatalf("future booking = %q", got)
	}
	// A second run does nothing more.
	if _, err := e.job.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if e.pay.CreatedCharges() != 1 || len(e.pay.Confirmations()) != 1 {
		t.Fatalf("charges after second run = %d", len(e.pay.Confirmations()))
	}
}

func TestRunConcurrentRunsChargeOnce(t *testing.T) {
	e := newEnv()
	id := e.delivered(t, yesterday, nil)
	var wg sync.WaitGroup
	for range 6 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := e.job.Run(context.Background()); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if e.pay.CreatedCharges() != 1 {
		t.Fatalf("created charges = %d, want 1", e.pay.CreatedCharges())
	}
	if e.get(t, id).BalanceStatus != bookings.BalancePaid {
		t.Fatal("not paid")
	}
}

func TestRunAmbiguousThenOKCreatesOneCharge(t *testing.T) {
	e := newEnv()
	id := e.delivered(t, yesterday, nil)
	e.pay.ChargeErr = errors.New("connection reset")
	sum, err := e.job.Run(context.Background())
	if err != nil || sum.Ambiguous != 1 {
		t.Fatalf("sum = %+v, %v", sum, err)
	}
	if got := e.get(t, id); got.BalanceStatus != bookings.BalanceCharging || got.BalanceAttempts != 1 {
		t.Fatalf("booking = %+v", got)
	}
	e.pay.ChargeErr = nil
	if sum, err = e.job.Run(context.Background()); err != nil || sum.Skipped != 1 || len(e.pay.Confirmations()) != 1 {
		t.Fatalf("same-day run attempted the intent again: %+v, %v", sum, err)
	}
	e.job.Now = fixed("2026-12-06", 7)
	if sum, err = e.job.Run(context.Background()); err != nil || sum.Paid != 1 {
		t.Fatalf("sum = %+v, %v", sum, err)
	}
	cs := e.pay.Confirmations()
	if len(cs) != 2 || cs[0].IntentID != cs[1].IntentID || cs[0].IdempotencyKey == cs[1].IdempotencyKey || e.pay.CreatedCharges() != 1 {
		t.Fatalf("charges = %+v created %d", cs, e.pay.CreatedCharges())
	}
	if e.note.failed != 0 {
		t.Fatal("an unanswered charge is not a customer-facing failure")
	}
}

func TestRunDeclinedAndSCARetryUpToFiveThenStop(t *testing.T) {
	for _, tc := range []struct {
		name   string
		err    error
		status string
	}{
		{"declined", payments.ErrCardDeclined, bookings.BalanceFailed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv()
			id := e.delivered(t, "2026-12-01", nil) // dropped off days ago: still retried
			e.pay.ChargeErr = tc.err
			for day := range 7 {
				now := fixed(today, 7)().AddDate(0, 0, day)
				e.job.Now = func() time.Time { return now }
				if _, err := e.job.Run(context.Background()); err != nil {
					t.Fatal(err)
				}
			}
			b := e.get(t, id)
			if b.BalanceStatus != tc.status || b.BalanceAttempts != MaxAttempts {
				t.Fatalf("booking = %+v", b)
			}
			if got := len(e.pay.Confirmations()); got != MaxAttempts {
				t.Fatalf("charge calls = %d, want %d", got, MaxAttempts)
			}
			keys := map[string]bool{}
			for _, c := range e.pay.Confirmations() {
				keys[c.IdempotencyKey] = true
			}
			if len(keys) != MaxAttempts {
				t.Fatalf("keys = %v", keys)
			}
			if e.note.failed != MaxAttempts {
				t.Fatalf("notified %d times", e.note.failed)
			}
			// A later success (the owner's forced try) still works.
			e.pay.ChargeErr = nil
			res, err := Charge(context.Background(), e.store, e.pay, e.note, b, 0)
			if err != nil || res != ResultPaid || e.get(t, id).BalanceStatus != bookings.BalancePaid {
				t.Fatalf("forced charge = %v, %v", res, err)
			}
		})
	}
}

func TestRunLeavesAnIntentAwaitingAuthenticationAlone(t *testing.T) {
	e := newEnv()
	id := e.delivered(t, yesterday, nil)
	e.pay.QueueIntentOutcomes(payments.FakeAuthenticate)
	for range 7 {
		if _, err := e.job.Run(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	b := e.get(t, id)
	if b.BalanceStatus != bookings.BalanceActionRequired || b.BalanceAttempts != 1 || len(e.pay.Confirmations()) != 1 {
		t.Fatalf("balance = %s after %d attempts", b.BalanceStatus, b.BalanceAttempts)
	}
}

func TestRunSkipsCancelledAndUnconfirmed(t *testing.T) {
	e := newEnv()
	cancelled := e.confirmed(t, yesterday, nil)
	if err := e.store.SetStatus(context.Background(), cancelled, bookings.StatusConfirmed, bookings.StatusCancelled); err != nil {
		t.Fatal(err)
	}
	review := e.confirmed(t, yesterday, nil)
	if err := e.store.SetStatus(context.Background(), review, bookings.StatusConfirmed, bookings.StatusNeedsAttention); err != nil {
		t.Fatal(err)
	}
	if _, err := e.job.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(e.pay.Confirmations()) != 0 {
		t.Fatalf("charges = %+v", e.pay.Confirmations())
	}
	if res, _ := Charge(context.Background(), e.store, e.pay, e.note, e.get(t, cancelled), 0); res != ResultSkipped {
		t.Fatalf("direct charge on cancelled = %v", res)
	}
}

func TestRunChargesDeliveredBookings(t *testing.T) {
	e := newEnv()
	id := e.confirmed(t, today, nil)
	if err := e.store.SetStatus(context.Background(), id, bookings.StatusConfirmed, bookings.StatusDelivered); err != nil {
		t.Fatal(err)
	}
	if sum, _ := e.job.Run(context.Background()); sum.Paid != 1 {
		t.Fatalf("summary = %+v", sum)
	}
}

func TestRunSettlesAnExtraInOldestCheckedOrder(t *testing.T) {
	e := newEnv()
	ctx := quietContext()
	newer := e.delivered(t, yesterday, nil)
	older := e.delivered(t, today, func(b *bookings.Booking) { b.Quote.DepositCents = b.Quote.TotalCents })
	for _, id := range []string{newer, older} {
		b := e.get(t, id)
		next := b.Money()
		next.CheckedAt = "2026-12-03"
		if id == older {
			next.CheckedAt = "2026-12-02"
			next.Extras = []bookings.ExtraCharge{{ID: submission, Kind: bookings.ExtraLate, Status: bookings.ExtraCharging, AmountCents: 1200}}
		}
		if err := e.store.SaveMoney(ctx, b, next); err != nil {
			t.Fatal(err)
		}
	}
	if sum, err := e.job.Run(ctx); err != nil || sum.Paid != 1 || sum.Considered != 1 {
		t.Fatalf("run = %+v, %v", sum, err)
	}
	extra := e.get(t, older).Extras[0]
	calls := e.pay.Confirmations()
	if extra.Status != bookings.ExtraPaid || len(calls) != 2 || calls[0].IntentID != extra.PaymentIntentID ||
		calls[1].IntentID != e.get(t, newer).BalancePaymentIntentID {
		t.Fatalf("checked order: extra %s, confirmations %+v", extra.Status, calls)
	}
}

func TestRunRepairsAnUnpinnedExtraOnAPreviousCancellation(t *testing.T) {
	e := newEnv()
	ctx := quietContext()
	id := e.confirmed(t, yesterday, nil)
	b := e.get(t, id)
	next := b.Money()
	next.Extras = []bookings.ExtraCharge{{ID: submission, Kind: bookings.ExtraLate, Status: bookings.ExtraCharging, AmountCents: 1200}}
	if err := e.store.SaveMoney(ctx, b, next); err != nil {
		t.Fatal(err)
	}
	// Model a cancellation from before Apply closed unpinned extras.
	if err := e.store.SetStatus(ctx, id, bookings.StatusConfirmed, bookings.StatusCancelled); err != nil {
		t.Fatal(err)
	}
	if sum, err := e.job.Run(ctx); err != nil || sum.Errors != 0 {
		t.Fatalf("run = %+v, %v", sum, err)
	}
	b = e.get(t, id)
	if extra := b.Extras[0]; extra.Status != bookings.ExtraFailed || extra.ErrorKind != "canceled" ||
		b.HasPendingMoney() || len(e.pay.Confirmations()) != 0 {
		t.Fatalf("extra = %+v, still pending = %v", extra, b.HasPendingMoney())
	}
}

type failMoneySave struct {
	bookings.Store
	id string
}

func (s failMoneySave) SaveMoney(ctx context.Context, b bookings.Booking, next bookings.MoneyState) error {
	if b.ID == s.id {
		return errors.New("failed money write")
	}
	return s.Store.SaveMoney(ctx, b, next)
}

func TestRunLogsBookingErrorsWithoutAskingSchedulerToRetry(t *testing.T) {
	e := newEnv()
	bad := e.delivered(t, yesterday, nil)
	good := e.delivered(t, yesterday, nil)
	e.job.Store = failMoneySave{Store: e.store, id: bad}
	logs := captureLogs(t)
	if sum, err := e.job.Run(context.Background()); err != nil || sum.Errors != 1 || sum.Paid != 1 {
		t.Fatalf("run = %+v, %v", sum, err)
	}
	if !strings.Contains(logs.String(), `"level":"ERROR"`) || !strings.Contains(logs.String(), `"event":"balance.run"`) ||
		!strings.Contains(logs.String(), `"truncated":0`) || e.get(t, good).BalanceStatus != bookings.BalancePaid {
		t.Fatalf("run log or paid booking missing: %s", logs.String())
	}
}

type staleMoneyQueue struct {
	bookings.Store
	ids   []string
	saved []string
}

func (s *staleMoneyQueue) PendingMoney(context.Context, int32) ([]string, error) {
	return s.ids, nil
}

func (s *staleMoneyQueue) SaveMoney(ctx context.Context, b bookings.Booking, next bookings.MoneyState) error {
	s.saved = append(s.saved, b.ID)
	return s.Store.SaveMoney(ctx, b, next)
}

func TestCandidatesClearStaleQueueRowsAndPreserveFutureWork(t *testing.T) {
	e := newEnv()
	ctx := quietContext()
	stale := e.confirmed(t, yesterday, nil)
	future := e.confirmed(t, today, nil)
	if err := e.store.SetStatus(ctx, stale, bookings.StatusConfirmed, bookings.StatusCancelled); err != nil {
		t.Fatal(err)
	}
	store := &staleMoneyQueue{Store: e.store, ids: []string{stale, future}}
	e.job.Store = store
	if candidates, truncated, err := e.job.candidates(ctx, time.Now(), e.job.Now()); err != nil || truncated != 0 || len(candidates) != 0 {
		t.Fatalf("candidates = %d, truncated = %d, err = %v", len(candidates), truncated, err)
	}
	if len(store.saved) != 1 || store.saved[0] != stale || !e.get(t, future).HasPendingMoney() {
		t.Fatalf("saved %v, future still pending = %v", store.saved, e.get(t, future).HasPendingMoney())
	}
	if _, truncated, _ := e.job.candidates(ctx, time.Now().Add(-startWorkBudget), e.job.Now()); truncated != 2 {
		t.Fatalf("truncated = %d, want 2", truncated)
	}
}

func TestExtraSubmissionConflictKeepsOriginalCharge(t *testing.T) {
	e := newEnv()
	id := e.delivered(t, today, nil)
	extra := bookings.ExtraCharge{ID: submission, Kind: bookings.ExtraDamage, AmountCents: 1200, Status: bookings.ExtraCharging}
	engine := newEngine(e)
	if _, err := engine.AddExtra(quietContext(), id, extra); err != nil {
		t.Fatal(err)
	}
	extra.AmountCents *= 2
	if original, err := engine.AddExtra(quietContext(), id, extra); !errors.Is(err, ErrSubmissionUsed) || original.AmountCents != 1200 {
		t.Fatalf("conflicting submission: %+v, %v", original, err)
	}
	if len(e.pay.Confirmations()) != 1 {
		t.Fatal("conflicting submission reached Stripe")
	}
}

func TestRunNothingDueWhenDepositCoversTotal(t *testing.T) {
	e := newEnv()
	e.confirmed(t, yesterday, func(b *bookings.Booking) { b.Quote.DepositCents = b.Quote.TotalCents })
	if sum, _ := e.job.Run(context.Background()); sum.Considered != 0 || len(e.pay.Confirmations()) != 0 {
		t.Fatalf("summary = %+v", sum)
	}
}

func TestRunMissingSavedCardFails(t *testing.T) {
	e := newEnv()
	id := e.delivered(t, yesterday, func(b *bookings.Booking) { b.StripeCustomerID, b.PaymentMethodID = "", "" })
	if _, err := e.job.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if b := e.get(t, id); b.BalanceStatus != bookings.BalanceFailed || b.BalanceErrorKind != "no_saved_card" || len(e.pay.Confirmations()) != 0 {
		t.Fatalf("booking = %+v", b)
	}
}

func TestRunSkipsWithoutPayments(t *testing.T) {
	e := newEnv()
	id := e.confirmed(t, yesterday, nil)
	e.job.Pay = nil
	logs := captureLogs(t)
	if sum, err := e.job.Run(context.Background()); err != nil || sum.Considered != 0 || sum.Reminders != 1 {
		t.Fatalf("sum = %+v, %v", sum, err)
	}
	if !strings.Contains(logs.String(), `"event":"balance.skipped"`) || !strings.Contains(logs.String(), `"reason":"no_payments"`) {
		t.Fatalf("log = %s", logs.String())
	}
	if e.get(t, id).BalanceStatus != bookings.BalanceDue {
		t.Fatal("booking changed")
	}
	logs.Reset()
	e.job.StripeConfigured = true
	if sum, err := e.job.Run(context.Background()); err != nil || sum.Errors != 1 {
		t.Fatalf("configured sum = %+v, %v", sum, err)
	}
	if !strings.Contains(logs.String(), `"level":"ERROR"`) {
		t.Fatalf("configured payments unavailable: %s", logs.String())
	}
}

func captureLogs(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&buf, nil)))
	t.Cleanup(func() { slog.SetDefault(old) })
	return &buf
}

func TestFailureLogsKindOnlyAndMatchAlarmFields(t *testing.T) {
	e := newEnv()
	e.delivered(t, yesterday, nil)
	logs := captureLogs(t)
	e.pay.ChargeErr = fmt.Errorf("%w: Your card was declined for pat@example.com", payments.ErrCardDeclined)
	ctx := reqlog.WithLogger(context.Background(), slog.Default())
	if _, err := e.job.Run(ctx); err != nil {
		t.Fatal(err)
	}
	out := logs.String()
	for _, leak := range []string{"pat@example.com", "Pat Doe", "Gate code", "5135550100", "cus_1", "pm_1", "declined for"} {
		if strings.Contains(out, leak) {
			t.Errorf("log leaks %q", leak)
		}
	}
	found := false
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		var m map[string]any
		if err := json.Unmarshal([]byte(line), &m); err != nil {
			t.Fatal(err)
		}
		if m["event"] == "balance.charge" && m["outcome"] == "failed" && m["level"] == "ERROR" && m["kind"] == "card_declined" {
			found = true
		}
	}
	if !found {
		t.Fatalf("no balance.charge failed ERROR line in %s", out)
	}
}

func TestAmbiguousLogsErrorLine(t *testing.T) {
	e := newEnv()
	e.delivered(t, yesterday, nil)
	logs := captureLogs(t)
	e.pay.ChargeErr = errors.New("timeout talking to card@example.com")
	if _, err := e.job.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	out := logs.String()
	if !strings.Contains(out, `"event":"balance.charge"`) || !strings.Contains(out, `"outcome":"ambiguous"`) || !strings.Contains(out, `"level":"ERROR"`) {
		t.Fatalf("log = %s", out)
	}
	if strings.Contains(out, "card@example.com") {
		t.Fatal("log leaks the error message")
	}
}

func TestDailyJobSkipsConfirmedPartyAndPinnedShortDelivery(t *testing.T) {
	ctx := context.Background()
	e := newEnv()

	// Confirmed party booking past dropoff date waits for delivery counts before automatic or manual collection.
	partyID := e.confirmed(t, yesterday, func(b *bookings.Booking) {
		b.Product = pricing.Party
		b.Items = map[string]int{"chairs": 24, "tables6": 4, "coolers": 1}
		b.Trip.Plan = pricing.PartyPlan
	})
	sum, err := e.job.Run(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if sum.Paid != 0 || len(e.pay.Confirmations()) != 0 || e.pay.CreatedCharges() != 0 {
		t.Fatalf("confirmed party booking was auto-charged: sum=%+v confirmations=%+v", sum, e.pay.Confirmations())
	}
	bPre, err := e.store.Get(ctx, partyID)
	if err != nil {
		t.Fatal(err)
	}
	if res, err := Charge(ctx, e.store, e.pay, e.note, bPre, 0); err != nil || res != ResultSkipped || len(e.pay.Confirmations()) != 0 {
		t.Fatalf("confirmed party manual Charge = (%s, %v) confirmations=%+v, want skipped", res, err, e.pay.Confirmations())
	}

	// Even if a balance intent was already pinned before a short delivery was recorded, neither Charge, the daily job,
	// nor PayableIntent may confirm or expose the unadjusted full-quote intent.
	b, err := e.store.Get(ctx, partyID)
	if err != nil {
		t.Fatal(err)
	}
	pi, err := e.pay.CreateIntent(ctx, payments.IntentInput{
		BookingID:       partyID,
		Purpose:         payments.PurposeBalance,
		AmountCents:     bookings.BalanceCents(b.Quote),
		CustomerID:      b.StripeCustomerID,
		PaymentMethodID: b.PaymentMethodID,
		IdempotencyKey:  "balance-pi:" + partyID + ":0",
	})
	if err != nil {
		t.Fatal(err)
	}
	m := b.Money()
	m.IntentID = pi.ID
	m.Status = bookings.BalanceFailed
	m.ErrorKind = "card_declined"
	if err := e.store.SaveMoney(ctx, b, m); err != nil {
		t.Fatal(err)
	}
	b, err = e.store.Get(ctx, partyID)
	if err != nil {
		t.Fatal(err)
	}
	short := bookings.Counts{"chairs": 20, "tables6": 4, "coolers": 1}
	rev := b.Revision
	if err := e.store.Apply(ctx, partyID, bookings.Transition{
		From:             bookings.StatusConfirmed,
		To:               bookings.StatusDelivered,
		CountsOut:        &short,
		ExpectedRevision: &rev,
		Entry:            bookings.HistoryEntry{Action: "delivered", At: "2026-12-05T12:00:00Z"},
	}); err != nil {
		t.Fatal(err)
	}

	b, _ = e.store.Get(ctx, partyID)
	res, err := Charge(ctx, e.store, e.pay, e.note, b, 0)
	if err != nil {
		t.Fatal(err)
	}
	if res == ResultPaid || len(e.pay.Confirmations()) != 0 {
		t.Fatalf("short delivery confirmed pinned intent: res=%s confirmations=%+v", res, e.pay.Confirmations())
	}
	if _, err := (Engine{Store: e.store, Pay: e.pay}).PayableIntent(ctx, partyID); !errors.Is(err, bookings.ErrBalanceNotDue) {
		t.Fatalf("PayableIntent on short delivery = %v, want ErrBalanceNotDue", err)
	}
	sum, err = e.job.Run(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if sum.Paid != 0 || len(e.pay.Confirmations()) != 0 {
		t.Fatalf("daily job confirmed pinned short-delivery intent: sum=%+v confirmations=%+v", sum, e.pay.Confirmations())
	}

	// Owner can settle the short-delivery balance, retiring the pinned intent and clearing BalanceStatus to none.
	eng := Engine{Store: e.store, Pay: e.pay}
	adj := bookings.ExtraCharge{
		ID: "22222222-2222-4222-8222-222222222222", Kind: bookings.ExtraAdjustment, AmountCents: 6000, Status: bookings.ExtraCharging,
	}
	// Adjustment is rejected while the original balance is not yet settled.
	if _, err := eng.AddExtra(ctx, partyID, adj); !errors.Is(err, bookings.ErrWrongStatus) {
		t.Fatalf("AddExtra(adjustment) before settle = %v, want ErrWrongStatus", err)
	}
	settled, err := eng.SettleShortDelivery(ctx, partyID)
	if err != nil || settled != bookings.BalanceNone {
		t.Fatalf("SettleShortDelivery = (%s, %v), want (none, nil)", settled, err)
	}
	bAfter, _ := e.store.Get(ctx, partyID)
	if bAfter.BalanceStatus != bookings.BalanceNone || bAfter.BalancePaymentIntentID != "" {
		t.Fatalf("after settle: status=%s intent=%s", bAfter.BalanceStatus, bAfter.BalancePaymentIntentID)
	}
	// Settled ("none") state is terminal: direct Charge cannot create or confirm a fresh full-quote intent.
	if res, err := Charge(ctx, e.store, e.pay, e.note, bAfter, 0); err != nil || res != ResultSkipped || len(e.pay.Confirmations()) != 0 {
		t.Fatalf("Charge after settle = (%s, %v) confirmations=%+v, want skipped", res, err, e.pay.Confirmations())
	}
	// Adjustment is now allowed once the original balance is cleared.
	if got, err := eng.AddExtra(ctx, partyID, adj); err != nil || got.Status != bookings.ExtraPaid {
		t.Fatalf("AddExtra(adjustment) after settle = (%+v, %v), want paid", got, err)
	}
}

func TestSettleShortDeliveryReconcilesProcessingAndSucceededIntents(t *testing.T) {
	ctx := context.Background()
	e := newEnv()
	eng := Engine{Store: e.store, Pay: e.pay}

	partyID := e.confirmed(t, yesterday, func(b *bookings.Booking) {
		b.Product = pricing.Party
		b.Items = map[string]int{"chairs": 24, "tables6": 4}
		b.Trip.Plan = pricing.PartyPlan
	})
	b, err := e.store.Get(ctx, partyID)
	if err != nil {
		t.Fatal(err)
	}
	// Pin a processing intent, then mark short delivery.
	pi, err := e.pay.CreateIntent(ctx, payments.IntentInput{
		BookingID: partyID, Purpose: payments.PurposeBalance, AmountCents: bookings.BalanceCents(b.Quote),
		CustomerID: b.StripeCustomerID, PaymentMethodID: b.PaymentMethodID, IdempotencyKey: "balance-pi:" + partyID + ":0",
	})
	if err != nil {
		t.Fatal(err)
	}
	e.pay.QueueIntentOutcomes(payments.IntentProcessing)
	if _, err := e.pay.ConfirmIntent(ctx, payments.ConfirmIntentInput{IntentID: pi.ID, PaymentMethodID: b.PaymentMethodID, IdempotencyKey: "proc-1"}); err != nil {
		t.Fatal(err)
	}
	m := b.Money()
	m.IntentID, m.Status = pi.ID, bookings.BalanceCharging
	if err := e.store.SaveMoney(ctx, b, m); err != nil {
		t.Fatal(err)
	}
	b, _ = e.store.Get(ctx, partyID)
	short := bookings.Counts{"chairs": 20, "tables6": 4}
	rev := b.Revision
	if err := e.store.Apply(ctx, partyID, bookings.Transition{
		From: bookings.StatusConfirmed, To: bookings.StatusDelivered, CountsOut: &short, ExpectedRevision: &rev,
		Entry: bookings.HistoryEntry{Action: "delivered", At: "2026-12-05T12:00:00Z"},
	}); err != nil {
		t.Fatal(err)
	}

	// While processing, settlement refuses and adjustment is blocked.
	if _, err := eng.SettleShortDelivery(ctx, partyID); !errors.Is(err, bookings.ErrWrongStatus) {
		t.Fatalf("SettleShortDelivery while processing = %v, want ErrWrongStatus", err)
	}
	adj := bookings.ExtraCharge{ID: "33333333-3333-4333-8333-333333333333", Kind: bookings.ExtraAdjustment, AmountCents: 6000, Status: bookings.ExtraCharging}
	if _, err := eng.AddExtra(ctx, partyID, adj); !errors.Is(err, bookings.ErrWrongStatus) {
		t.Fatalf("AddExtra(adjustment) while processing = %v, want ErrWrongStatus", err)
	}

	// Once the pinned intent finishes succeeded in Stripe, settlement reconciles it as paid instead of canceling it,
	// and adjustment stays blocked so both balances cannot be collected.
	e.pay.FinishFakeProcessing(pi.ID, true)
	status, err := eng.SettleShortDelivery(ctx, partyID)
	if err != nil || status != bookings.BalancePaid {
		t.Fatalf("SettleShortDelivery after succeeded = (%s, %v), want (paid, nil)", status, err)
	}
	bPaid, _ := e.store.Get(ctx, partyID)
	if bPaid.BalanceStatus != bookings.BalancePaid {
		t.Fatalf("booking BalanceStatus = %s, want paid", bPaid.BalanceStatus)
	}
	if _, err := eng.AddExtra(ctx, partyID, adj); !errors.Is(err, bookings.ErrWrongStatus) {
		t.Fatalf("AddExtra(adjustment) after original paid = %v, want ErrWrongStatus", err)
	}
}
