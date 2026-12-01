package httpapi

import (
	"context"
	"fmt"
	"net/http"
	"strings"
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

func TestAdminBookingDetailShowsBalanceAndExtras(t *testing.T) {
	e, pay, id := payOpsEnv(t)
	pay.ChargeErr = payments.ErrCardDeclined
	e.act(id, "delivered", nil)
	got := e.get("/bookings/" + id)
	bal, _ := got["balance"].(map[string]any)
	if bal["status"] != "failed" || bal["cents"] != float64(7400) || bal["attempts"] != float64(1) || bal["maxAttempts"] != float64(5) ||
		bal["errorKind"] != "card_declined" || bal["canCharge"] != true {
		t.Fatalf("balance = %v", bal)
	}
	if ex, ok := got["extras"].([]any); !ok || len(ex) != 0 {
		t.Fatalf("extras = %v", got["extras"])
	}
	day := e.get("/day?date=" + today().AddDays(1).String())["stops"].([]any)
	if len(day) == 0 || day[0].(map[string]any)["balanceStatus"] != "failed" {
		t.Fatalf("day = %v", day)
	}
}

func TestAdminChargeBalanceNowRetriesPastTheCap(t *testing.T) {
	e, pay, id := payOpsEnv(t)
	pay.ChargeErr = payments.ErrCardDeclined
	e.act(id, "delivered", nil)
	job := &balance.Job{Store: e.store, Pay: pay, Cal: defaultCalendar()}
	for range 6 {
		if _, err := job.Run(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	if b := e.booking(t, id); b.BalanceAttempts != balance.MaxAttempts || b.BalanceStatus != bookings.BalanceFailed {
		t.Fatalf("booking = %+v", b)
	}
	// Still declined: another recorded attempt, answered 200 failed.
	w := e.act(id, "charge-balance", nil)
	wantStatus(t, w, http.StatusOK, "")
	if got := decode(t, w)["balance"]; got != "failed" || e.booking(t, id).BalanceAttempts != balance.MaxAttempts+1 {
		t.Fatalf("body = %v, attempts = %d", got, e.booking(t, id).BalanceAttempts)
	}
	pay.ChargeErr = nil
	w = e.act(id, "charge-balance", nil)
	wantStatus(t, w, http.StatusOK, "")
	if got := decode(t, w)["balance"]; got != "paid" || e.booking(t, id).BalanceStatus != bookings.BalancePaid {
		t.Fatalf("body = %v", got)
	}
	wantStatus(t, e.act(id, "charge-balance", nil), http.StatusConflict, "wrong_status")
	if pay.CreatedCharges() != 1 {
		t.Fatalf("created charges = %d", pay.CreatedCharges())
	}
}

func TestAdminChargeBalanceRefusals(t *testing.T) {
	e := newOpsEnv(t)
	id, _ := e.seedOps(t, today().AddDays(1), today().AddDays(8), bookings.StatusConfirmed)
	wantStatus(t, e.act(id, "charge-balance", nil), http.StatusServiceUnavailable, "payments_unavailable")
	wantStatus(t, e.act("not-an-id", "charge-balance", nil), http.StatusBadRequest, "invalid_booking")
	review, _ := e.seedOps(t, today().AddDays(20), today().AddDays(27), bookings.StatusPendingReview)
	wantStatus(t, e.act(review, "charge-balance", nil), http.StatusConflict, "wrong_status")
}

func TestAdminExtraChargesPaidDeclinedAndStored(t *testing.T) {
	e, pay, id := payOpsEnv(t)
	body := map[string]any{"kind": "late", "amountCents": 2500, "note": "Two days late"}
	w := e.act(id, "charges", body)
	wantStatus(t, w, http.StatusCreated, "")
	got := decode(t, w)
	if got["status"] != "paid" || got["kind"] != "late" || got["amountCents"] != float64(2500) || got["note"] != "Two days late" {
		t.Fatalf("body = %v", got)
	}
	cs := pay.Charges()
	if len(cs) != 1 || cs[0].AmountCents != 2500 || cs[0].IdempotencyKey != "extra:"+id+":"+got["id"].(string) {
		t.Fatalf("charges = %+v", cs)
	}

	pay.ChargeErr = payments.ErrCardDeclined
	w = e.act(id, "charges", map[string]any{"kind": "damage", "amountCents": 9000})
	wantStatus(t, w, http.StatusCreated, "")
	if got := decode(t, w); got["status"] != "failed" || got["errorKind"] != "card_declined" {
		t.Fatalf("body = %v", got)
	}
	pay.ChargeErr = context.DeadlineExceeded
	w = e.act(id, "charges", map[string]any{"kind": "extension", "amountCents": 1000})
	wantStatus(t, w, http.StatusCreated, "")
	if got := decode(t, w); got["status"] != "charging" {
		t.Fatalf("body = %v", got)
	}

	b := e.booking(t, id)
	if len(b.Extras) != 3 || b.Extras[0].Status != "paid" || b.Extras[0].PaymentIntentID == "" || b.Extras[1].Status != "failed" || b.Extras[2].Status != "charging" {
		t.Fatalf("extras = %+v", b.Extras)
	}
	detail := e.get("/bookings/" + id)["extras"].([]any)
	if len(detail) != 3 || detail[0].(map[string]any)["note"] != "Two days late" {
		t.Fatalf("detail extras = %v", detail)
	}
	if _, leaked := detail[0].(map[string]any)["paymentIntentId"]; leaked {
		t.Fatal("detail leaks the PaymentIntent id")
	}
	// The balance is untouched by extras.
	if b.BalanceStatus != bookings.BalanceDue {
		t.Fatalf("balance = %q", b.BalanceStatus)
	}
}

func TestAdminExtraChargeValidationAndRefusals(t *testing.T) {
	e, pay, id := payOpsEnv(t)
	long := strings.Repeat("x", 201)
	for name, body := range map[string]map[string]any{
		"unknown kind": {"kind": "tip", "amountCents": 100},
		"zero":         {"kind": "late", "amountCents": 0},
		"negative":     {"kind": "late", "amountCents": -5},
		"too much":     {"kind": "late", "amountCents": 100001},
		"long note":    {"kind": "late", "amountCents": 100, "note": long},
		"missing kind": {"amountCents": 100},
	} {
		t.Run(name, func(t *testing.T) {
			wantStatus(t, e.act(id, "charges", body), http.StatusBadRequest, "invalid_charge")
		})
	}
	wantStatus(t, e.act(id, "charges", map[string]any{"kind": "late", "amountCents": 100000, "note": strings.Repeat("x", 200)}), http.StatusCreated, "")
	if len(pay.Charges()) != 1 {
		t.Fatalf("charges = %d", len(pay.Charges()))
	}
	review, _ := e.seedOps(t, today().AddDays(20), today().AddDays(27), bookings.StatusPendingReview)
	wantStatus(t, e.act(review, "charges", map[string]any{"kind": "late", "amountCents": 100}), http.StatusConflict, "wrong_status")
	noCard, _ := e.seedOps(t, today().AddDays(30), today().AddDays(37), bookings.StatusConfirmed)
	wantStatus(t, e.act(noCard, "charges", map[string]any{"kind": "late", "amountCents": 100}), http.StatusConflict, "no_saved_card")
	wantStatus(t, e.act("a0000000000000000000000000000fff", "charges", map[string]any{"kind": "late", "amountCents": 100}), http.StatusNotFound, "not_found")
}

func TestAdminExtraChargeNeverLogsTheNoteOrStripeMessage(t *testing.T) {
	e, pay, id := payOpsEnv(t)
	pay.ChargeErr = fmt.Errorf("%w: card for pat@example.com refused", payments.ErrCardDeclined)
	e.act(id, "charges", map[string]any{"kind": "damage", "amountCents": 500, "note": "Broke the SECRETNOTE tote"})
	out := e.log.String()
	for _, leak := range []string{"SECRETNOTE", "pat@example.com", "refused"} {
		if strings.Contains(out, leak) {
			t.Errorf("log leaks %q", leak)
		}
	}
}

func TestAdminBalanceRoutesNeedASession(t *testing.T) {
	e, _, id := payOpsEnv(t)
	for _, p := range []string{"charge-balance", "charges"} {
		w := e.do(adminReq{method: http.MethodPost, path: "/bookings/" + id + "/" + p, body: map[string]any{}})
		wantStatus(t, w, http.StatusUnauthorized, "unauthorized")
	}
}
