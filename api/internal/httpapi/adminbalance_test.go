package httpapi

import (
	"context"
	"net/http"
	"sync"
	"testing"

	"github.com/luke-king-0/ReadyBorrow/api/internal/balance"
	"github.com/luke-king-0/ReadyBorrow/api/internal/bookings"
	"github.com/luke-king-0/ReadyBorrow/api/internal/config"
	"github.com/luke-king-0/ReadyBorrow/api/internal/payments"
)

// payOpsEnv is an ops environment whose router has a fake Stripe, with a booking that has a saved card.
func payOpsEnv(t *testing.T) (*opsEnv, *payments.Fake, string) {
	t.Helper()
	e := newOpsEnv(t)
	pay := &payments.Fake{}
	e.h = NewRouter(config.Config{}, nil, nil, nil, nil, e.flaky, pay, e.store, &recordingNotifier{}, nil, nil, WithAdmin(e.svc), WithBlocks(e.blocks))
	id, _ := e.seedOps(t, today().AddDays(1), today().AddDays(8), bookings.StatusConfirmed)
	if err := e.store.SetPayment(context.Background(), id, bookings.PaymentFields{StripeCustomerID: "cus_1", PaymentMethodID: "pm_1"}); err != nil {
		t.Fatal(err)
	}
	return e, pay, id
}

func TestDeliveredChargesTheBalanceOnce(t *testing.T) {
	e, pay, id := payOpsEnv(t)
	w := e.act(id, "delivered", nil)
	wantStatus(t, w, http.StatusOK, "")
	if got := decode(t, w); got["status"] != "delivered" || got["balance"] != "paid" {
		t.Fatalf("body = %v", got)
	}
	b := e.booking(t, id)
	if b.BalanceStatus != bookings.BalancePaid || b.BalancePaymentIntentID == "" || b.Status != bookings.StatusDelivered {
		t.Fatalf("booking = %+v", b)
	}
	cs := pay.Charges()
	if len(cs) != 1 || cs[0].AmountCents != 7400 || cs[0].IdempotencyKey != "balance:"+id+":1" {
		t.Fatalf("charges = %+v", cs)
	}
	// A second delivered call is refused and charges nothing.
	wantStatus(t, e.act(id, "delivered", nil), http.StatusConflict, "wrong_status")
	if len(pay.Charges()) != 1 {
		t.Fatalf("charges = %d", len(pay.Charges()))
	}
	// The evening job finds nothing left to charge.
	job := &balance.Job{Store: e.store, Pay: pay, Cal: defaultCalendar()}
	if sum, err := job.Run(context.Background()); err != nil || sum.Considered != 0 || pay.CreatedCharges() != 1 {
		t.Fatalf("job = %+v, %v, charges %d", sum, err, pay.CreatedCharges())
	}
}

func TestDeliveredWithDeclinedCardStillSucceedsAndRecordsFailure(t *testing.T) {
	e, pay, id := payOpsEnv(t)
	pay.ChargeErr = payments.ErrCardDeclined
	w := e.act(id, "delivered", nil)
	wantStatus(t, w, http.StatusOK, "")
	if got := decode(t, w); got["status"] != "delivered" || got["balance"] != "failed" {
		t.Fatalf("body = %v", got)
	}
	b := e.booking(t, id)
	if b.Status != bookings.StatusDelivered || b.BalanceStatus != bookings.BalanceFailed || b.BalanceErrorKind != "card_declined" || b.BalanceAttempts != 1 {
		t.Fatalf("booking = %+v", b)
	}
}

func TestDeliveredSCAAndAmbiguousOutcomes(t *testing.T) {
	e, pay, id := payOpsEnv(t)
	pay.ChargeErr = payments.ErrAuthenticationRequired
	if got := decode(t, e.act(id, "delivered", nil))["balance"]; got != "action_required" {
		t.Fatalf("balance = %v", got)
	}
	e2, pay2, id2 := payOpsEnv(t)
	pay2.ChargeErr = context.DeadlineExceeded
	w := e2.act(id2, "delivered", nil)
	wantStatus(t, w, http.StatusOK, "")
	if got := decode(t, w)["balance"]; got != "ambiguous" {
		t.Fatalf("balance = %v", got)
	}
	if b := e2.booking(t, id2); b.BalanceStatus != bookings.BalanceCharging || b.Status != bookings.StatusDelivered {
		t.Fatalf("booking = %+v", b)
	}
	// The job retries under the same key and no second charge exists.
	pay2.ChargeErr = nil
	job := &balance.Job{Store: e2.store, Pay: pay2, Cal: defaultCalendar()}
	if sum, err := job.Run(context.Background()); err != nil || sum.Paid != 1 {
		t.Fatalf("job = %+v, %v", sum, err)
	}
	cs := pay2.Charges()
	if len(cs) != 2 || cs[0].IdempotencyKey != cs[1].IdempotencyKey || pay2.CreatedCharges() != 1 {
		t.Fatalf("charges = %+v", cs)
	}
}

func TestDeliveredWithoutPaymentsOrBalanceReportsNone(t *testing.T) {
	e := newOpsEnv(t) // no payments configured
	id, _ := e.seedOps(t, today().AddDays(1), today().AddDays(8), bookings.StatusConfirmed)
	if got := decode(t, e.act(id, "delivered", nil))["balance"]; got != "none" {
		t.Fatalf("balance = %v", got)
	}
}

func TestDeliveredConcurrentWithJobChargesOnce(t *testing.T) {
	e, pay, id := payOpsEnv(t)
	job := &balance.Job{Store: e.store, Pay: pay, Cal: defaultCalendar()}
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(2)
		go func() { defer wg.Done(); e.act(id, "delivered", nil) }()
		go func() { defer wg.Done(); _, _ = job.Run(context.Background()) }()
	}
	wg.Wait()
	if pay.CreatedCharges() != 1 {
		t.Fatalf("created charges = %d", pay.CreatedCharges())
	}
}
