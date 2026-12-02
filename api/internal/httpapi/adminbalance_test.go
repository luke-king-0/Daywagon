package httpapi

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stripe/stripe-go/v87"

	"github.com/luke-king-0/Daywagon/api/internal/balance"
	"github.com/luke-king-0/Daywagon/api/internal/bookings"
	"github.com/luke-king-0/Daywagon/api/internal/calendar"
	"github.com/luke-king-0/Daywagon/api/internal/config"
	"github.com/luke-king-0/Daywagon/api/internal/payments"
)

// payOpsEnv is an ops environment whose router has a fake Stripe, with a booking that has a saved card.
func payOpsEnv(t *testing.T) (*opsEnv, *payments.Fake, string) {
	t.Helper()
	e := newOpsEnv(t)
	pay := &payments.Fake{}
	e.h = NewRouter(RouterDeps{
		Config:   config.Config{},
		Stock:    e.flaky,
		Payments: pay,
		Bookings: e.store,
		Notifier: &recordingNotifier{},
		Admin:    e.svc,
		Blocks:   e.blocks,
	})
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
	cs := pay.Confirmations()
	if len(cs) != 1 || cs[0].IntentID != b.BalancePaymentIntentID || cs[0].IdempotencyKey != "balance-confirm:"+b.BalancePaymentIntentID+":1" {
		t.Fatalf("charges = %+v", cs)
	}
	// A second delivered call is refused and charges nothing.
	wantStatus(t, e.act(id, "delivered", nil), http.StatusConflict, "wrong_status")
	if len(pay.Confirmations()) != 1 {
		t.Fatalf("charges = %d", len(pay.Confirmations()))
	}
	// The evening job reconciles the paid intent.
	job := &balance.Job{Store: e.store, Pay: pay, Cal: defaultCalendar()}
	if sum, err := job.Run(context.Background()); err != nil || sum.Paid != 1 || pay.CreatedCharges() != 1 {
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
	// The job retries against the same intent after retrieving it.
	pay2.ChargeErr = nil
	lastAttempt, err := time.ParseInLocation("2006-01-02", e2.booking(t, id2).BalanceLastAttemptDate.String(), calendar.NewYork())
	if err != nil {
		t.Fatal(err)
	}
	job := &balance.Job{Store: e2.store, Pay: pay2, Cal: defaultCalendar(), Now: func() time.Time { return lastAttempt }}
	if sum, err := job.Run(context.Background()); err != nil || sum.Skipped != 1 || len(pay2.Confirmations()) != 1 {
		t.Fatalf("same-day job = %+v, %v", sum, err)
	}
	job.Now = func() time.Time { return lastAttempt.AddDate(0, 0, 1) }
	if sum, err := job.Run(context.Background()); err != nil || sum.Paid != 1 {
		t.Fatalf("job = %+v, %v", sum, err)
	}
	cs := pay2.Confirmations()
	if len(cs) != 2 || cs[0].IntentID != cs[1].IntentID || cs[0].IdempotencyKey == cs[1].IdempotencyKey || pay2.CreatedCharges() != 1 {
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
	day := time.Now().In(calendar.NewYork())
	for range 6 {
		day = day.AddDate(0, 0, 1)
		job.Now = func() time.Time { return day }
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
	wantStatus(t, e.act(id, "charge-balance", nil), http.StatusConflict, "wrong_status")
	wantStatus(t, e.act(id, "delivered", nil), http.StatusOK, "")
	wantStatus(t, e.act(id, "charge-balance", nil), http.StatusServiceUnavailable, "payments_unavailable")
	wantStatus(t, e.act("not-an-id", "charge-balance", nil), http.StatusBadRequest, "invalid_booking")
	review, _ := e.seedOps(t, today().AddDays(20), today().AddDays(27), bookings.StatusPendingReview)
	wantStatus(t, e.act(review, "charge-balance", nil), http.StatusConflict, "wrong_status")
}

func TestAdminExtraChargesPaidDeclinedAndStored(t *testing.T) {
	e, pay, id := payOpsEnv(t)
	if err := e.store.SetStatus(context.Background(), id, bookings.StatusConfirmed, bookings.StatusDelivered); err != nil {
		t.Fatal(err)
	}
	body := map[string]any{"submissionId": "11223344-0000-4000-8000-112233445566", "kind": "late", "amountCents": 2500, "note": "Two days late"}
	w := e.act(id, "charges", body)
	wantStatus(t, w, http.StatusCreated, "")
	got := decode(t, w)
	if got["status"] != "paid" || got["kind"] != "late" || got["amountCents"] != float64(2500) || got["note"] != "Two days late" {
		t.Fatalf("body = %v", got)
	}
	cs := pay.Confirmations()
	if len(cs) != 1 || cs[0].IdempotencyKey != "extra-confirm:"+cs[0].IntentID+":1" {
		t.Fatalf("charges = %+v", cs)
	}

	pay.ChargeErr = payments.ErrCardDeclined
	w = e.act(id, "charges", map[string]any{"submissionId": "11223344-0000-4000-8000-112233445577", "kind": "damage", "amountCents": 9000})
	wantStatus(t, w, http.StatusCreated, "")
	if got := decode(t, w); got["status"] != "failed" || got["errorKind"] != "card_declined" {
		t.Fatalf("body = %v", got)
	}
	pay.ChargeErr = context.DeadlineExceeded
	w = e.act(id, "charges", map[string]any{"submissionId": "11223344-0000-4000-8000-112233445588", "kind": "extension", "amountCents": 1000})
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
	if err := e.store.SetStatus(context.Background(), id, bookings.StatusConfirmed, bookings.StatusDelivered); err != nil {
		t.Fatal(err)
	}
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
			body["submissionId"] = "11223344-0000-4000-8000-112233445566"
			wantStatus(t, e.act(id, "charges", body), http.StatusBadRequest, "invalid_charge")
		})
	}
	wantStatus(t, e.act(id, "charges", map[string]any{"submissionId": "11223344-0000-4000-8000-112233445566", "kind": "late", "amountCents": 100000, "note": strings.Repeat("x", 200)}), http.StatusCreated, "")
	if len(pay.Confirmations()) != 1 {
		t.Fatalf("charges = %d", len(pay.Confirmations()))
	}
	review, _ := e.seedOps(t, today().AddDays(20), today().AddDays(27), bookings.StatusPendingReview)
	wantStatus(t, e.act(review, "charges", map[string]any{"submissionId": "11223344-0000-4000-8000-112233445566", "kind": "late", "amountCents": 100}), http.StatusConflict, "wrong_status")
	noCard, _ := e.seedOps(t, today().AddDays(30), today().AddDays(37), bookings.StatusDelivered)
	wantStatus(t, e.act(noCard, "charges", map[string]any{"submissionId": "11223344-0000-4000-8000-112233445566", "kind": "late", "amountCents": 100}), http.StatusConflict, "no_saved_card")
	wantStatus(t, e.act("a0000000000000000000000000000fff", "charges", map[string]any{"submissionId": "11223344-0000-4000-8000-112233445566", "kind": "late", "amountCents": 100}), http.StatusNotFound, "not_found")
}

func TestAdminExtraChargeNeverLogsTheNoteOrStripeMessage(t *testing.T) {
	e, pay, id := payOpsEnv(t)
	if err := e.store.SetStatus(context.Background(), id, bookings.StatusConfirmed, bookings.StatusDelivered); err != nil {
		t.Fatal(err)
	}
	pay.ChargeErr = fmt.Errorf("%w: card for pat@example.com refused", payments.ErrCardDeclined)
	e.act(id, "charges", map[string]any{"submissionId": "11223344-0000-4000-8000-112233445566", "kind": "damage", "amountCents": 500, "note": "Broke the SECRETNOTE tote"})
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

func TestBalanceRefundRetryCannotUseTheDepositIntent(t *testing.T) {
	e, pay, id := payOpsEnv(t)
	ctx := context.Background()
	if err := e.store.SetPayment(ctx, id, bookings.PaymentFields{DepositPaymentIntentID: "pi_deposit_paid"}); err != nil {
		t.Fatal(err)
	}
	wantStatus(t, e.act(id, "delivered", nil), http.StatusOK, "")
	b := e.booking(t, id)
	pay.RefundErr = context.DeadlineExceeded
	w := e.act(id, "cancel", map[string]any{"refund": false})
	wantStatus(t, w, http.StatusOK, "")
	if got := decode(t, w); got["refundFailed"] != nil || got["balanceRefundFailed"] != true {
		t.Fatalf("cancel response = %v", got)
	}
	wantStatus(t, e.act(id, "refund", nil), http.StatusConflict, "wrong_status")
	pay.RefundErr = &stripe.Error{HTTPStatusCode: http.StatusBadRequest}
	w = e.act(id, "refund-balance", nil)
	wantStatus(t, w, http.StatusOK, "")
	if got := decode(t, w)["balanceRefundStatus"]; got != "failed" {
		t.Fatalf("failed retry status = %v", got)
	}
	if attempt := e.booking(t, id).BalanceRefundAttempt; attempt != 1 {
		t.Fatalf("refund attempt after a definite rejection = %d", attempt)
	}
	pay.RefundErr = nil
	w = e.act(id, "refund-balance", nil)
	wantStatus(t, w, http.StatusOK, "")
	if got := decode(t, w)["balanceRefundStatus"]; got != "refunded" {
		t.Fatalf("balance refund = %v", got)
	}
	refunds := pay.Refunds()
	if len(refunds) != 3 {
		t.Fatalf("refund requests = %d, want 3", len(refunds))
	}
	for i, r := range refunds {
		key := "refund:" + id + ":balance"
		if i == 2 {
			key += ":1"
		}
		if r.PaymentIntentID != b.BalancePaymentIntentID || r.IdempotencyKey != key {
			t.Fatal("balance retry used a different payment")
		}
	}
	b = e.booking(t, id)
	if b.DepositRefundID != "" || b.DepositRefundFailed || b.BalanceRefundStatus != bookings.BalanceRefundDone {
		t.Fatalf("deposit refund: %q, failed %v, balance: %s", b.DepositRefundID, b.DepositRefundFailed, b.BalanceRefundStatus)
	}
}

func TestDeliveredRejectsAnOlderTripRevision(t *testing.T) {
	e := newActEnv(t, true)
	d := newDayEnv(t)
	d.h = NewRouter(RouterDeps{
		Config:   config.Config{},
		Stock:    e.stock,
		Payments: e.pay,
		Bookings: e.store,
		Admin:    d.svc,
	})
	drop := today().AddDays(14)
	id, _ := e.seedTrip(bookings.StatusConfirmed, drop, drop.AddDays(7), "sat-am", true)
	b := e.booking(id)
	from := bookings.DatesOf(b.Trip)
	to := from
	to.DropoffDate, to.PickupDate = from.DropoffDate.AddDays(7), from.PickupDate.AddDays(7)
	err := e.store.Reschedule(context.Background(), id, bookings.Reschedule{
		From: from, To: to, Days: calendar.HeldDays(to.DropoffDate, to.PickupDate, 1),
	})
	if err != nil {
		t.Fatal(err)
	}
	w := d.do(adminReq{method: http.MethodPost, path: "/bookings/" + id + "/delivered", cookie: d.cookie,
		body: map[string]any{"revision": b.Revision}})
	wantStatus(t, w, http.StatusConflict, "wrong_status")
	if got := e.booking(id); got.Status != bookings.StatusConfirmed || got.BalancePaymentIntentID != "" || e.pay.CreatedCharges() != 0 {
		t.Fatal("obsolete delivered action moved the booking or took a payment")
	}
}

func TestExtraResubmissionRecoversLostResponse(t *testing.T) {
	e, pay, id := payOpsEnv(t)
	if err := e.store.SetStatus(context.Background(), id, bookings.StatusConfirmed, bookings.StatusDelivered); err != nil {
		t.Fatal(err)
	}
	body := map[string]any{"submissionId": "11223344-0000-4000-8000-112233445566", "kind": "late", "amountCents": 2500}
	pay.QueueIntentOutcomes(payments.FakeLostResponse)
	for range 2 {
		w := e.act(id, "charges", body)
		wantStatus(t, w, http.StatusCreated, "")
		if got := decode(t, w); got["id"] != body["submissionId"] || got["status"] != "paid" {
			t.Fatalf("extra: %v", got)
		}
	}
	body["amountCents"] = 1000
	wantStatus(t, e.act(id, "charges", body), http.StatusConflict, "submission_conflict")
	if pay.CreatedCharges() != 1 || len(e.booking(t, id).Extras) != 1 {
		t.Fatal("resubmission charged or recorded more than once")
	}
}

func TestOwnerReminderLinksToBookingAndResolvesOnHandoff(t *testing.T) {
	e, pay, id := payOpsEnv(t)
	ctx := context.Background()
	b := e.booking(t, id)
	if opened, err := e.store.FlagHandoffReminder(ctx, b); err != nil || !opened {
		t.Fatalf("flag = %v, %v", opened, err)
	}
	open := e.get("/handoff-reminders")["reminders"].([]any)
	if len(open) != 1 || open[0].(map[string]any)["bookingId"] != id {
		t.Fatalf("reminders = %v", open)
	}
	wantStatus(t, e.act(id, "charge-balance", nil), http.StatusConflict, "wrong_status")
	wantStatus(t, e.act(id, "charges", map[string]any{
		"submissionId": "11223344-0000-4000-8000-112233445566", "kind": "late", "amountCents": 500,
	}), http.StatusConflict, "wrong_status")
	if pay.CreatedCharges() != 0 {
		t.Fatal("unmarked booking reached provider")
	}
	wantStatus(t, e.act(id, "delivered", nil), http.StatusOK, "")
	if open := e.get("/handoff-reminders")["reminders"].([]any); len(open) != 0 || pay.CreatedCharges() != 1 {
		t.Fatalf("reminders after handoff = %v, charges = %d", open, pay.CreatedCharges())
	}
}
