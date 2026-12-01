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

func TestRunLeavesDropoffDayConfirmedBookingForDeliveredMark(t *testing.T) {
	e := newEnv()
	id := e.confirmed(t, today, nil)
	if sum, err := e.job.Run(context.Background()); err != nil || sum.Considered != 0 || len(e.pay.Confirmations()) != 0 {
		t.Fatalf("summary = %+v, %v", sum, err)
	}
	// The next evening the kit is assumed to have gone out.
	e.job.Now = fixed("2026-12-06", 19)
	if sum, _ := e.job.Run(context.Background()); sum.Paid != 1 || e.get(t, id).BalanceStatus != bookings.BalancePaid {
		t.Fatalf("summary = %+v", sum)
	}
}

func TestRunChargesBalanceAfterDropoffDay(t *testing.T) {
	e := newEnv()
	id := e.confirmed(t, yesterday, nil)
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
	id := e.confirmed(t, yesterday, nil)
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
	id := e.confirmed(t, yesterday, nil)
	e.pay.ChargeErr = errors.New("connection reset")
	sum, err := e.job.Run(context.Background())
	if err != nil || sum.Ambiguous != 1 {
		t.Fatalf("sum = %+v, %v", sum, err)
	}
	if got := e.get(t, id); got.BalanceStatus != bookings.BalanceCharging || got.BalanceAttempts != 1 {
		t.Fatalf("booking = %+v", got)
	}
	e.pay.ChargeErr = nil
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
			id := e.confirmed(t, "2026-12-01", nil) // dropped off days ago: still retried
			e.pay.ChargeErr = tc.err
			for range 7 {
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
	id := e.confirmed(t, yesterday, nil)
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

func TestRunNothingDueWhenDepositCoversTotal(t *testing.T) {
	e := newEnv()
	e.confirmed(t, yesterday, func(b *bookings.Booking) { b.Quote.DepositCents = b.Quote.TotalCents })
	if sum, _ := e.job.Run(context.Background()); sum.Considered != 0 || len(e.pay.Confirmations()) != 0 {
		t.Fatalf("summary = %+v", sum)
	}
}

func TestRunMissingSavedCardFails(t *testing.T) {
	e := newEnv()
	id := e.confirmed(t, yesterday, func(b *bookings.Booking) { b.StripeCustomerID, b.PaymentMethodID = "", "" })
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
	if sum, err := e.job.Run(context.Background()); err != nil || sum.Considered != 0 {
		t.Fatalf("sum = %+v, %v", sum, err)
	}
	if !strings.Contains(logs.String(), `"event":"balance.skipped"`) || !strings.Contains(logs.String(), `"reason":"no_payments"`) {
		t.Fatalf("log = %s", logs.String())
	}
	if e.get(t, id).BalanceStatus != bookings.BalanceDue {
		t.Fatal("booking changed")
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
	e.confirmed(t, yesterday, nil)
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
	e.confirmed(t, yesterday, nil)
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
