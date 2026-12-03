package httpapi

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/luke-king-0/Daywagon/api/internal/balance"
	"github.com/luke-king-0/Daywagon/api/internal/bookings"
	"github.com/luke-king-0/Daywagon/api/internal/config"
	"github.com/luke-king-0/Daywagon/api/internal/payments"
)

type balanceManageEnv struct {
	*manageEnv
	pay *payments.Fake
}

func newBalanceManageEnv(t *testing.T) *balanceManageEnv {
	t.Helper()
	e := newManageEnv(t)
	pay := &payments.Fake{}
	e.h = fixtureRouter(RouterDeps{
		Config:   config.Config{StripePublishableKey: "pk_test_example"},
		Stock:    newMem(),
		Payments: pay,
		Bookings: e.store,
	})
	return &balanceManageEnv{manageEnv: e, pay: pay}
}

func (e *balanceManageEnv) post(token, action, body string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodPost, "/api/manage/"+token+"/"+action, strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	e.h.ServeHTTP(w, r)
	return w
}

func (e *balanceManageEnv) charge(id, outcome string) bookings.Booking {
	e.t.Helper()
	ctx := context.Background()
	e.paid(id)
	if err := e.store.SetStatus(ctx, id, bookings.StatusConfirmed, bookings.StatusDelivered); err != nil {
		e.t.Fatal(err)
	}
	e.pay.QueueIntentOutcomes(outcome)
	if _, err := balance.Charge(ctx, e.store, e.pay, bookings.Booking{ID: id}, 0); err != nil {
		e.t.Fatal(err)
	}
	b, err := e.store.Get(ctx, id)
	if err != nil {
		e.t.Fatal(err)
	}
	return b
}

func (e *balanceManageEnv) webhook(ev payments.Event) *httptest.ResponseRecorder {
	e.pay.ParseEvent = ev
	w := httptest.NewRecorder()
	e.h.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/api/stripe/webhook", strings.NewReader("{}")))
	return w
}

func TestManagePayBalanceReturnsOnlyThePinnedIntent(t *testing.T) {
	e := newBalanceManageEnv(t)
	id := e.seed(bookings.StatusConfirmed, 0, nil)
	token := e.token(id)
	if out := decode(t, e.get(token)); out["balanceCents"] != float64(7400) || out["canPayBalance"] != false {
		t.Fatalf("due balance: %v", out)
	}
	wantStatus(t, e.post(token, "pay-balance", "{}"), http.StatusConflict, "wrong_status")
	b := e.charge(id, payments.FakeDecline)
	if out := decode(t, e.get(token)); out["balanceStatus"] != "failed" || out["canPayBalance"] != true || out["paidCents"] != float64(2500) || out["remainingCents"] != float64(7400) {
		t.Fatalf("declined balance: %v", out)
	}
	for range 2 {
		w := e.post(token, "pay-balance", "{}")
		wantStatus(t, w, http.StatusOK, "")
		out := decode(t, w)
		if out["clientSecret"] != b.BalancePaymentIntentID+"_secret_fake" || out["publishableKey"] != "pk_test_example" ||
			out["status"] != payments.IntentNeedsMethod || w.Header().Get("Cache-Control") != "no-store" || len(e.pay.Inputs()) != 0 {
			t.Fatalf("pay balance: %v", out)
		}
	}
	wantStatus(t, e.post("invalid-token", "pay-balance", "{}"), http.StatusUnauthorized, "verification_required")
}

func TestManageHidesTheFormWithoutAPublishableKey(t *testing.T) {
	e := newBalanceManageEnv(t)
	id := e.seed(bookings.StatusConfirmed, 0, nil)
	e.charge(id, payments.FakeAuthenticate)
	e.h = fixtureRouter(RouterDeps{Config: config.Config{}, Stock: newMem(), Payments: e.pay, Bookings: e.store})
	token := e.token(id)
	if out := decode(t, e.get(token)); out["canPayBalance"] != false {
		t.Fatalf("balance: %v", out)
	}
	wantStatus(t, e.post(token, "pay-balance", "{}"), http.StatusServiceUnavailable, "payments_unavailable")
	wantStatus(t, e.post(token, "pay-balance/fake", "{}"), http.StatusNotFound, "not_found")
}

func TestManageFakeBalanceFormConfirmsAndSettlesTheSameIntent(t *testing.T) {
	e := newBalanceManageEnv(t)
	id := e.seed(bookings.StatusConfirmed, 0, nil)
	e.paid(id)
	if err := e.store.SetStatus(context.Background(), id, bookings.StatusConfirmed, bookings.StatusDelivered); err != nil {
		t.Fatal(err)
	}
	fake := payments.NewDevFake()
	e.h = fixtureRouter(RouterDeps{
		Config:   config.Config{Stage: "local"},
		Stock:    newMem(),
		Payments: fake,
		Bookings: e.store,
	})
	ctx := context.Background()
	if res, err := balance.Charge(ctx, e.store, fake, bookings.Booking{ID: id}, 0); res != balance.ResultActionRequired || err != nil {
		t.Fatalf("charge = %s, %v", res, err)
	}
	token := e.token(id)
	if out := decode(t, e.post(token, "pay-balance", "{}")); out["fake"] != true {
		t.Fatalf("payment form: %v", out)
	}
	wantStatus(t, e.post(token, "pay-balance/fake", "{}"), http.StatusOK, "")
	wantStatus(t, e.post(token, "pay-balance/fake", "{}"), http.StatusConflict, "wrong_status")
	if got := decode(t, e.get(token)); got["balanceStatus"] != "paid" || got["paidCents"] != float64(9900) || got["remainingCents"] != float64(0) || fake.CreatedCharges() != 1 {
		t.Fatalf("balance = %v", got)
	}
}

func TestBalanceWebhooksRetrieveCurrentStateAndIgnoreUnpinnedEvents(t *testing.T) {
	e := newBalanceManageEnv(t)
	id := e.seed(bookings.StatusConfirmed, 0, nil)
	b := e.charge(id, payments.FakeDecline)
	ev := payments.Event{ID: "evt_unknown", Type: payments.EventIntentSucceeded, BookingID: id,
		Purpose: payments.PurposeBalance, PaymentIntentID: "pi_untracked"}
	wantStatus(t, e.webhook(ev), http.StatusOK, "")
	if got, _ := e.store.Get(context.Background(), id); got.BalanceStatus != bookings.BalanceFailed {
		t.Fatalf("untracked event changed balance to %s", got.BalanceStatus)
	}
	if _, err := e.pay.PayFakeIntent(context.Background(), b.BalancePaymentIntentID); err != nil {
		t.Fatal(err)
	}
	ev.PaymentIntentID = b.BalancePaymentIntentID
	ev.Type, ev.ID = payments.EventIntentFailed, "evt_old_failure"
	wantStatus(t, e.webhook(ev), http.StatusOK, "")
	paid, _ := e.store.Get(context.Background(), id)
	ev.Type, ev.ID = payments.EventIntentCanceled, "evt_stale_canceled"
	wantStatus(t, e.webhook(ev), http.StatusOK, "")
	wantStatus(t, e.webhook(ev), http.StatusOK, "")
	got, _ := e.store.Get(context.Background(), id)
	if got.BalanceStatus != bookings.BalancePaid || got.BalancePaidAt == "" || got.MoneyVersion != paid.MoneyVersion ||
		got.Status != bookings.StatusDelivered {
		t.Fatalf("webhook state = %s, %s, version %d", got.Status, got.BalanceStatus, got.MoneyVersion)
	}
}

func TestCustomerCancelRefundsTheBalanceAndDepositIndependently(t *testing.T) {
	e := newBalanceManageEnv(t)
	id := e.seed(bookings.StatusConfirmed, 30, nil)
	// Model a balance already paid by the old date-based collection path.
	e.paid(id)
	ctx := context.Background()
	b, _ := e.store.Get(ctx, id)
	deposit, err := e.pay.CreateIntent(ctx, payments.IntentInput{BookingID: id, Purpose: payments.PurposeDeposit,
		AmountCents: b.Quote.DepositCents, CustomerID: b.StripeCustomerID, IdempotencyKey: "deposit-" + id})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.pay.PayFakeIntent(ctx, deposit.ID); err != nil {
		t.Fatal(err)
	}
	if err := e.store.SetPayment(ctx, id, bookings.PaymentFields{DepositPaymentIntentID: deposit.ID}); err != nil {
		t.Fatal(err)
	}
	pi, err := e.pay.CreateIntent(ctx, payments.IntentInput{BookingID: id, Purpose: payments.PurposeBalance,
		AmountCents: bookings.BalanceCents(b.Quote), CustomerID: b.StripeCustomerID, IdempotencyKey: "legacy-balance-" + id})
	if err != nil {
		t.Fatal(err)
	}
	next := b.Money()
	next.IntentID = pi.ID
	if err := e.store.SaveMoney(ctx, b, next); err != nil {
		t.Fatal(err)
	}
	b.BalancePaymentIntentID = pi.ID
	if _, err := e.pay.PayFakeIntent(ctx, pi.ID); err != nil {
		t.Fatal(err)
	}
	token := e.token(id)
	e.pay.LoseNextRefundResponse()
	out := decode(t, e.post(token, "cancel", `{"confirm":true}`))
	if out["balanceRefundFailed"] != true || out["refundFailed"] != nil {
		t.Fatalf("cancel response: %v", out)
	}
	cur, _ := e.store.Get(context.Background(), id)
	if cur.DepositRefundID == "" || cur.DepositRefundFailed || cur.BalanceRefundStatus != bookings.BalanceRefundFailed {
		t.Fatalf("refund state = %s, deposit failed %v", cur.BalanceRefundStatus, cur.DepositRefundFailed)
	}
	wantStatus(t, e.post(token, "cancel", `{"confirm":true}`), http.StatusOK, "")
	cur, _ = e.store.Get(context.Background(), id)
	if cur.BalanceRefundStatus != bookings.BalanceRefundDone || e.pay.CreatedRefunds() != 2 {
		t.Fatalf("refund state = %s, provider refunds %d", cur.BalanceRefundStatus, e.pay.CreatedRefunds())
	}
	got := decode(t, e.get(token))
	if got["balanceRefundStatus"] != "refunded" || got["balanceCents"] != float64(7400) ||
		got["paidCents"] != float64(9900) || got["remainingCents"] != float64(0) ||
		got["refund"].(map[string]any)["cents"] != float64(2500) {
		t.Fatalf("manage refund outcome: %v", got)
	}
	if admin := balanceView(cur); !admin.Refunded || admin.Cents != 7400 {
		t.Fatalf("admin balance: %+v", admin)
	}
	refunds, err := e.pay.ListRefunds(ctx, pi.ID)
	if err != nil || len(refunds) != 1 || refunds[0].AmountCents != 7400 {
		t.Fatalf("processor balance refunds: %+v, %v", refunds, err)
	}
	depositRefunds, err := e.pay.ListRefunds(ctx, deposit.ID)
	if err != nil || len(depositRefunds) != 1 || depositRefunds[0].AmountCents != 2500 {
		t.Fatalf("processor deposit refunds: %+v, %v", depositRefunds, err)
	}
	for _, r := range e.pay.Refunds() {
		if r.IdempotencyKey == "refund:"+id+":balance" && r.PaymentIntentID != b.BalancePaymentIntentID {
			t.Fatal("balance refund used a different PaymentIntent")
		}
	}
}

func TestConfirmedLegacyBalanceCannotBePaidFromManageLink(t *testing.T) {
	e := newBalanceManageEnv(t)
	id := e.seed(bookings.StatusConfirmed, 30, nil)
	e.paid(id)
	ctx := context.Background()
	b, err := e.store.Get(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	pi, err := e.pay.CreateIntent(ctx, payments.IntentInput{BookingID: id, Purpose: payments.PurposeBalance,
		AmountCents: bookings.BalanceCents(b.Quote), CustomerID: b.StripeCustomerID, IdempotencyKey: "legacy-open-" + id})
	if err != nil {
		t.Fatal(err)
	}
	next := b.Money()
	next.IntentID, next.Status = pi.ID, bookings.BalanceFailed
	if err := e.store.SaveMoney(ctx, b, next); err != nil {
		t.Fatal(err)
	}
	token := e.token(id)
	if out := decode(t, e.get(token)); out["balanceStatus"] != "awaiting_handoff" || out["canPayBalance"] != false {
		t.Fatalf("unhanded balance = %v", out)
	}
	wantStatus(t, e.post(token, "pay-balance", "{}"), http.StatusConflict, "wrong_status")
	job := balance.Job{Store: e.store, Pay: e.pay, Cal: defaultCalendar()}
	if sum, err := job.Run(ctx); err != nil || sum.Errors != 0 || len(e.pay.Confirmations()) != 0 {
		t.Fatalf("sweep = %+v, %v", sum, err)
	}
	if got, err := e.pay.RetrieveIntent(ctx, pi.ID); err != nil || got.Status != payments.IntentCanceled {
		t.Fatalf("legacy link was not invalidated: %s, %v", got.Status, err)
	}
}
