package httpapi

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/luke-king-0/ReadyBorrow/api/internal/admin"
	"github.com/luke-king-0/ReadyBorrow/api/internal/bookings"
	"github.com/luke-king-0/ReadyBorrow/api/internal/config"
	"github.com/luke-king-0/ReadyBorrow/api/internal/payments"
)

type balanceManageEnv struct {
	*manageEnv
	pay *payments.Fake
}

func newBalanceManageEnv(t *testing.T) *balanceManageEnv {
	t.Helper()
	e := newManageEnv(t)
	pay := &payments.Fake{}
	e.h = NewRouter(config.Config{PublicBaseURL: "https://rent.example.test"}, nil, nil, nil, nil, newMem(), pay, e.store, nil, nil, nil,
		WithManageLimiter(admin.NewMemory()))
	return &balanceManageEnv{manageEnv: e, pay: pay}
}

func (e *balanceManageEnv) payBalance(token string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodPost, "/api/manage/"+token+"/pay-balance", strings.NewReader("{}"))
	r.Header.Set("Content-Type", "application/json")
	e.h.ServeHTTP(w, r)
	return w
}

// failBalance puts the booking's balance into the failed state through the store, as a declined job run does.
func (e *balanceManageEnv) failBalance(id, status string) {
	e.t.Helper()
	ctx := context.Background()
	n, err := e.store.ClaimBalance(ctx, id, 5)
	if err != nil {
		e.t.Fatal(err)
	}
	if err := e.store.SetBalanceOutcome(ctx, id, n, bookings.BalanceOutcome{Status: status, ErrorKind: "card_declined"}); err != nil {
		e.t.Fatal(err)
	}
}

func TestManageViewShowsBalanceAndWhenItCanBePaid(t *testing.T) {
	e := newBalanceManageEnv(t)
	future := e.seed(bookings.StatusConfirmed, 30, nil)
	if v := e.view(future); v["balanceStatus"] != "due" || v["balanceCents"] != float64(7400) || v["canPayBalance"] != false {
		t.Fatalf("future view = %v", v)
	}
	today := e.seed(bookings.StatusConfirmed, 0, nil)
	if v := e.view(today); v["canPayBalance"] != true {
		t.Fatalf("drop-off day view = %v", v)
	}
	failed := e.seed(bookings.StatusConfirmed, 3, nil)
	e.failBalance(failed, bookings.BalanceFailed)
	if v := e.view(failed); v["balanceStatus"] != "failed" || v["canPayBalance"] != true {
		t.Fatalf("failed view = %v", v)
	}
	review := e.seed(bookings.StatusPendingReview, 3, nil)
	if v := e.view(review); v["balanceStatus"] != "" || v["canPayBalance"] != false {
		t.Fatalf("review view = %v", v)
	}
}

func TestPayBalanceCreatesBalanceSession(t *testing.T) {
	e := newBalanceManageEnv(t)
	id := e.seed(bookings.StatusConfirmed, 3, nil)
	e.failBalance(id, bookings.BalanceActionRequired)
	tok := e.token(id)
	w := e.payBalance(tok)
	wantStatus(t, w, http.StatusOK, "")
	if w.Header().Get("Cache-Control") != "no-store" {
		t.Errorf("cache-control = %q", w.Header().Get("Cache-Control"))
	}
	if got := decode(t, w)["url"]; got != "https://checkout.example.test/cs_fake_"+id {
		t.Fatalf("url = %v", got)
	}
	in := e.pay.Inputs()
	if len(in) != 1 || in[0].AmountCents != 7400 || in[0].Purpose != payments.PurposeBalance || in[0].Mode != payments.ModePayment ||
		in[0].BookingID != id || !strings.HasPrefix(in[0].IdempotencyKey, "balance-pay:"+id+":1:") ||
		in[0].SuccessURL != "https://rent.example.test/?manage="+tok+"&balance=success" {
		t.Fatalf("session input = %+v", in)
	}
	// A second tap in the same hour sends identical parameters.
	wantStatus(t, e.payBalance(tok), http.StatusOK, "")
	in = e.pay.Inputs()
	if len(in) != 2 || in[0].IdempotencyKey != in[1].IdempotencyKey || !in[0].ExpiresAt.Equal(in[1].ExpiresAt) {
		t.Fatalf("inputs = %+v", in)
	}
}

func TestPayBalanceRefusals(t *testing.T) {
	e := newBalanceManageEnv(t)
	future := e.seed(bookings.StatusConfirmed, 30, nil)
	wantStatus(t, e.payBalance(e.token(future)), http.StatusConflict, "wrong_status")
	paid := e.seed(bookings.StatusConfirmed, 0, nil)
	if err := e.store.MarkBalancePaid(context.Background(), paid, "pi_b", "2026-12-05T10:00:00Z"); err != nil {
		t.Fatal(err)
	}
	wantStatus(t, e.payBalance(e.token(paid)), http.StatusConflict, "wrong_status")
	cancelled := e.seed(bookings.StatusConfirmed, 0, nil)
	e.failBalance(cancelled, bookings.BalanceFailed)
	if err := e.store.SetStatus(context.Background(), cancelled, bookings.StatusConfirmed, bookings.StatusCancelled); err != nil {
		t.Fatal(err)
	}
	tok := e.token(cancelled)
	wantStatus(t, e.payBalance(tok), http.StatusConflict, "wrong_status")
	wantStatus(t, e.payBalance("nonsense"), http.StatusNotFound, "not_found")
	if len(e.pay.Inputs()) != 0 {
		t.Fatalf("sessions = %d", len(e.pay.Inputs()))
	}

	failed := e.seed(bookings.StatusConfirmed, 0, nil)
	e.failBalance(failed, bookings.BalanceFailed)
	e.pay.CreateErr = context.DeadlineExceeded
	wantStatus(t, e.payBalance(e.token(failed)), http.StatusBadGateway, "payments_unavailable")
}

func TestPayBalanceWithoutPaymentsAnswers503(t *testing.T) {
	e := newManageEnv(t) // router without payments
	id := e.seed(bookings.StatusConfirmed, 0, nil)
	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodPost, "/api/manage/"+e.token(id)+"/pay-balance", strings.NewReader("{}"))
	r.Header.Set("Content-Type", "application/json")
	e.h.ServeHTTP(w, r)
	wantStatus(t, w, http.StatusServiceUnavailable, "payments_unavailable")
}

func (e *balanceManageEnv) hook(id, evID, typ, pi string) *httptest.ResponseRecorder {
	e.pay.ParseEvent = payments.Event{
		ID: evID, Type: typ, BookingID: id, SessionID: "cs_bal", PaymentStatus: "paid", Mode: "payment",
		PaymentIntentID: pi, Purpose: payments.PurposeBalance,
	}
	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodPost, "/api/stripe/webhook", strings.NewReader("{}"))
	e.h.ServeHTTP(w, r)
	return w
}

func TestWebhookBalancePaidMarksBalanceOnceAndKeepsStatus(t *testing.T) {
	e := newBalanceManageEnv(t)
	id := e.seed(bookings.StatusConfirmed, 0, nil)
	e.failBalance(id, bookings.BalanceFailed)
	wantStatus(t, e.hook(id, "evt_b1", payments.EventCompleted, "pi_link"), http.StatusOK, "")
	b, _ := e.store.Get(context.Background(), id)
	if b.BalanceStatus != bookings.BalancePaid || b.BalancePaymentIntentID != "pi_link" || b.BalancePaidAt == "" || b.Status != bookings.StatusConfirmed || b.BalanceErrorKind != "" {
		t.Fatalf("booking = %+v", b)
	}
	if ok, _ := e.store.HasEvent(context.Background(), "evt_b1"); !ok {
		t.Fatal("event not marked")
	}
	// Redelivery, and a second event for the same payment, change nothing.
	wantStatus(t, e.hook(id, "evt_b1", payments.EventCompleted, "pi_link"), http.StatusOK, "")
	wantStatus(t, e.hook(id, "evt_b2", payments.EventCompleted, "pi_link"), http.StatusOK, "")
	if len(e.pay.Refunds()) != 0 {
		t.Fatalf("refunds = %+v", e.pay.Refunds())
	}
	if v := e.view(id); v["balanceStatus"] != "paid" || v["canPayBalance"] != false {
		t.Fatalf("view = %v", v)
	}
}

func TestWebhookBalanceExpiredOrUnpaidChangesNothing(t *testing.T) {
	e := newBalanceManageEnv(t)
	id := e.seed(bookings.StatusConfirmed, 0, nil)
	e.failBalance(id, bookings.BalanceFailed)
	wantStatus(t, e.hook(id, "evt_x", payments.EventExpired, ""), http.StatusOK, "")
	e.pay.ParseEvent.PaymentStatus, e.pay.ParseEvent.Type = "unpaid", payments.EventCompleted
	w := httptest.NewRecorder()
	e.h.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/api/stripe/webhook", strings.NewReader("{}")))
	wantStatus(t, w, http.StatusOK, "")
	b, _ := e.store.Get(context.Background(), id)
	if b.BalanceStatus != bookings.BalanceFailed {
		t.Fatalf("balance = %q", b.BalanceStatus)
	}
}

func TestWebhookBalancePaidTwiceRefundsTheSecondPayment(t *testing.T) {
	e := newBalanceManageEnv(t)
	id := e.seed(bookings.StatusConfirmed, 0, nil)
	if err := e.store.MarkBalancePaid(context.Background(), id, "pi_job", "2026-12-05T10:00:00Z"); err != nil {
		t.Fatal(err)
	}
	wantStatus(t, e.hook(id, "evt_dup", payments.EventCompleted, "pi_link"), http.StatusOK, "")
	rs := e.pay.Refunds()
	if len(rs) != 1 || rs[0].PaymentIntentID != "pi_link" {
		t.Fatalf("refunds = %+v", rs)
	}
	if b, _ := e.store.Get(context.Background(), id); b.BalancePaymentIntentID != "pi_job" {
		t.Fatalf("balance PI = %q", b.BalancePaymentIntentID)
	}
}

func TestWebhookBalancePaidAfterCancelRefundsInFull(t *testing.T) {
	e := newBalanceManageEnv(t)
	id := e.seed(bookings.StatusConfirmed, 0, nil)
	if err := e.store.SetStatus(context.Background(), id, bookings.StatusConfirmed, bookings.StatusCancelled); err != nil {
		t.Fatal(err)
	}
	wantStatus(t, e.hook(id, "evt_c", payments.EventCompleted, "pi_link"), http.StatusOK, "")
	rs := e.pay.Refunds()
	if len(rs) != 1 || rs[0].PaymentIntentID != "pi_link" || rs[0].IdempotencyKey != "refund:"+id+":balance" || rs[0].AmountCents != 0 {
		t.Fatalf("refunds = %+v", rs)
	}
	if b, _ := e.store.Get(context.Background(), id); b.BalanceRefundID != "re_fake_pi_link" {
		t.Fatalf("booking = %+v", b)
	}
}

func TestCustomerCancelRefundsAPaidBalance(t *testing.T) {
	e := newBalanceManageEnv(t)
	id := e.seed(bookings.StatusConfirmed, 30, nil)
	e.paid(id)
	if err := e.store.MarkBalancePaid(context.Background(), id, "pi_bal", "2026-12-05T10:00:00Z"); err != nil {
		t.Fatal(err)
	}
	cancel := func() *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		r := httptest.NewRequest(http.MethodPost, "/api/manage/"+e.token(id)+"/cancel", strings.NewReader(`{"confirm":true}`))
		r.Header.Set("Content-Type", "application/json")
		e.h.ServeHTTP(w, r)
		return w
	}
	wantStatus(t, cancel(), http.StatusOK, "")
	keys := map[string]string{}
	for _, r := range e.pay.Refunds() {
		keys[r.IdempotencyKey] = r.PaymentIntentID
	}
	if keys["refund:"+id+":balance"] != "pi_bal" || len(keys) != 2 {
		t.Fatalf("refunds = %v", keys)
	}
	b, _ := e.store.Get(context.Background(), id)
	if b.BalanceRefundID != "re_fake_pi_bal" || b.Status != bookings.StatusCancelled {
		t.Fatalf("booking = %+v", b)
	}
	// A repeat refunds nothing new.
	wantStatus(t, cancel(), http.StatusOK, "")
	if e.pay.CreatedRefunds() != 2 {
		t.Fatalf("created refunds = %d", e.pay.CreatedRefunds())
	}
}

func TestCancelWithFailedBalanceRefundFlagsAndRepeatRetries(t *testing.T) {
	e := newBalanceManageEnv(t)
	id := e.seed(bookings.StatusConfirmed, 30, nil)
	if err := e.store.MarkBalancePaid(context.Background(), id, "pi_bal", "2026-12-05T10:00:00Z"); err != nil {
		t.Fatal(err)
	}
	cancel := func() map[string]any {
		w := httptest.NewRecorder()
		r := httptest.NewRequest(http.MethodPost, "/api/manage/"+e.token(id)+"/cancel", strings.NewReader(`{"confirm":true}`))
		r.Header.Set("Content-Type", "application/json")
		e.h.ServeHTTP(w, r)
		wantStatus(t, w, http.StatusOK, "")
		return decode(t, w)
	}
	e.pay.RefundErr = context.DeadlineExceeded
	if got := cancel(); got["refundFailed"] != true {
		t.Fatalf("body = %v", got)
	}
	if b, _ := e.store.Get(context.Background(), id); !b.RefundFailed || b.BalanceRefundID != "" {
		t.Fatalf("booking = %+v", b)
	}
	e.pay.RefundErr = nil
	cancel()
	if b, _ := e.store.Get(context.Background(), id); b.BalanceRefundID == "" {
		t.Fatalf("booking = %+v", b)
	}
}
