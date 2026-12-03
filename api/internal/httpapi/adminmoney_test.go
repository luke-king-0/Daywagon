package httpapi

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stripe/stripe-go/v87"

	"github.com/luke-king-0/Daywagon/api/internal/bookings"
	"github.com/luke-king-0/Daywagon/api/internal/calendar"
	"github.com/luke-king-0/Daywagon/api/internal/config"
	"github.com/luke-king-0/Daywagon/api/internal/payments"
	"github.com/luke-king-0/Daywagon/api/internal/stock"
)

type moneyEnv struct {
	*opsEnv
	pay *payments.Fake
}

// newMoneyEnv is the ops env with the fake payments client wired in, or with no payments at all.
func newMoneyEnv(t *testing.T, configured bool) *moneyEnv {
	t.Helper()
	e := &moneyEnv{opsEnv: newOpsEnv(t), pay: &payments.Fake{}}
	var pay payments.Checkout
	if configured {
		pay = e.pay
	}
	e.h = fixtureRouter(RouterDeps{
		Config:   config.Config{PublicBaseURL: "https://rb.test"},
		Stock:    e.flaky,
		Payments: pay,
		Bookings: e.store,
		Admin:    e.svc,
		Blocks:   e.blocks,
	})
	return e
}

var (
	moneyDrop = func() calendar.Date { return today().AddDays(3) }
	moneyPick = func() calendar.Date { return today().AddDays(10) }
)

// seedPaid seeds a confirmed booking whose deposit was paid by Checkout.
func (e *moneyEnv) seedPaid(t *testing.T) (id, hold string) {
	t.Helper()
	id, hold = e.seedOps(t, moneyDrop(), moneyPick(), bookings.StatusConfirmed)
	err := e.store.SetPayment(context.Background(), id, bookings.PaymentFields{
		StripeCustomerID: "cus_secret", DepositPaymentIntentID: "pi_secret", DepositPaidAt: "2026-11-01T10:00:00Z",
	})
	if err != nil {
		t.Fatal(err)
	}
	return id, hold
}

// seedReview seeds a booking in review whose card was saved with the given Stripe ids.
func (e *moneyEnv) seedReview(t *testing.T, ids bool) (id, hold string) {
	t.Helper()
	id, hold = e.seedOps(t, moneyDrop(), moneyPick(), bookings.StatusPendingReview)
	if ids {
		if err := e.store.SetPayment(context.Background(), id, bookings.PaymentFields{StripeCustomerID: "cus_secret", PaymentMethodID: "pm_secret"}); err != nil {
			t.Fatal(err)
		}
	}
	return id, hold
}

func (e *moneyEnv) stockFree(t *testing.T) bool {
	t.Helper()
	for _, perDay := range e.used(t, moneyDrop().AddDays(-1), moneyPick().AddDays(2)) {
		for _, n := range perDay {
			if n != 0 {
				return false
			}
		}
	}
	return true
}

func (e *moneyEnv) detail(t *testing.T, id string) (map[string]any, string) {
	t.Helper()
	w := e.do(adminReq{method: http.MethodGet, path: "/bookings/" + id, cookie: e.cookie})
	wantStatus(t, w, http.StatusOK, "")
	return decode(t, w), w.Body.String()
}

// stripeIDPattern matches a Stripe object id prefix at the start of a token. The leading boundary excludes the
// base64url alphabet, so a random manage token that happens to contain "pm_" doesn't count.
var stripeIDPattern = regexp.MustCompile(`(^|[^A-Za-z0-9_-])(cus|pm|pi|re|seti)_[A-Za-z0-9]|cs_secret`)

func noStripeIDs(t *testing.T, body string) {
	t.Helper()
	if m := stripeIDPattern.FindString(body); m != "" {
		t.Errorf("response exposes a Stripe id (%s): %s", m, body)
	}
}

func actions(b bookings.Booking) []string {
	var out []string
	for _, h := range b.History {
		out = append(out, h.Action)
	}
	return out
}

func sameStrings(a, b []string) bool { return strings.Join(a, ",") == strings.Join(b, ",") }

func TestMoneyActionsNeedASession(t *testing.T) {
	e := newMoneyEnv(t, true)
	id, _ := e.seedReview(t, true)
	for _, action := range []string{"approve", "cancel", "refund"} {
		wantStatus(t, e.do(adminReq{method: http.MethodPost, path: "/bookings/" + id + "/" + action, body: map[string]any{"refund": true}}), http.StatusUnauthorized, "unauthorized")
	}
	if e.booking(t, id).Status != bookings.StatusPendingReview || len(e.pay.Charges()) != 0 {
		t.Error("an unauthenticated call changed the booking")
	}
}

func TestApproveChargesTheSavedCard(t *testing.T) {
	e := newMoneyEnv(t, true)
	id, _ := e.seedReview(t, true)

	w := e.act(id, "approve", nil)
	wantStatus(t, w, http.StatusOK, "")
	got := decode(t, w)
	if got["status"] != "confirmed" || got["charged"] != float64(2500) || got["id"] != id {
		t.Errorf("body = %v", got)
	}
	noStripeIDs(t, w.Body.String())
	charges := e.pay.Charges()
	if len(charges) != 1 || charges[0] != (payments.ChargeInput{
		BookingID: id, CustomerID: "cus_secret", PaymentMethodID: "pm_secret", AmountCents: 2500, IdempotencyKey: "approve:" + id,
	}) {
		t.Fatalf("charges = %+v", charges)
	}
	b := e.booking(t, id)
	if b.Status != bookings.StatusConfirmed || b.DepositPaymentIntentID != "pi_fake_"+id || b.DepositPaidAt == "" {
		t.Errorf("booking = %+v", b)
	}
	if len(b.History) != 1 || b.History[0].Action != "approved" || b.History[0].Details.Charged == nil || *b.History[0].Details.Charged != 2500 {
		t.Errorf("history = %+v", b.History)
	}
	if items := scheduleFor(t, e.store, id); len(items) != 2 || items[0].Status != bookings.StatusConfirmed {
		t.Errorf("schedule = %+v", items)
	}
	d, body := e.detail(t, id)
	noStripeIDs(t, body)
	if d["depositPaid"] != true || d["depositPaidAt"] == "" || d["refunded"] != false || d["refundFailed"] != false {
		t.Errorf("detail = %v", d)
	}
	if _, has := d["payLink"]; has {
		t.Error("a confirmed booking has no pay link")
	}
	// A second approve is refused and charges nothing more.
	wantStatus(t, e.act(id, "approve", nil), http.StatusConflict, "wrong_status")
	if len(e.pay.Charges()) != 1 {
		t.Error("a refused approve charged")
	}
}

func TestApproveFallsBackToAPayLink(t *testing.T) {
	for name, chargeErr := range map[string]error{
		"authentication required": payments.ErrAuthenticationRequired,
		"declined":                payments.ErrCardDeclined,
		"wrapped decline":         errors.Join(payments.ErrCardDeclined, errors.New("stripe says no")),
	} {
		t.Run(name, func(t *testing.T) {
			e := newMoneyEnv(t, true)
			e.pay.ChargeErr = chargeErr
			id, _ := e.seedReview(t, true)

			w := e.act(id, "approve", nil)
			wantStatus(t, w, http.StatusOK, "")
			got := decode(t, w)
			link := "https://checkout.example.test/cs_fake_" + id
			if got["status"] != "awaiting_payment" || got["payLink"] != link {
				t.Fatalf("body = %v", got)
			}
			ins := e.pay.Inputs()
			if len(ins) != 1 {
				t.Fatalf("sessions = %+v", ins)
			}
			in := ins[0]
			if in.Mode != payments.ModePayment || in.AmountCents != 2500 || in.BookingID != id || in.Email != "pat@example.com" ||
				in.IdempotencyKey != "pay-"+id+"-0" || in.SuccessURL != "https://rb.test/?booking="+id+"&status=success" ||
				in.CancelURL != "https://rb.test/?booking="+id+"&status=cancel" {
				t.Errorf("session input = %+v", in)
			}
			if d := time.Until(in.ExpiresAt); d > 24*time.Hour || d < 23*time.Hour {
				t.Errorf("link expires in %v, want just under Stripe's 24 hour max", d)
			}
			b := e.booking(t, id)
			if b.Status != bookings.StatusAwaitingPayment || b.CheckoutURL != link || b.DepositPaymentIntentID != "" {
				t.Errorf("booking = %+v", b)
			}
			if !sameStrings(actions(b), []string{"approved_pay_link"}) {
				t.Errorf("history = %v", actions(b))
			}
			// It stays on the day view, and the hold stays confirmed.
			if items := scheduleFor(t, e.store, id); len(items) != 2 || items[0].Status != bookings.StatusAwaitingPayment {
				t.Errorf("schedule = %+v", items)
			}
			d, body := e.detail(t, id)
			noStripeIDs(t, body)
			if d["payLink"] != link || d["depositPaid"] != false {
				t.Errorf("detail = %v", d)
			}
			// The customer's return page can show it too.
			pub := httptest.NewRecorder()
			e.h.ServeHTTP(pub, httptest.NewRequest(http.MethodGet, "/api/bookings/"+id, nil))
			if got := decode(t, pub); got["status"] != "awaiting_payment" || got["payLink"] != nil {
				t.Errorf("public = %v", got)
			}
			noStripeIDs(t, pub.Body.String())
		})
	}
}

func TestApproveWithoutSavedIdsGoesStraightToAPayLink(t *testing.T) {
	e := newMoneyEnv(t, true)
	id, _ := e.seedReview(t, false)
	w := e.act(id, "approve", nil)
	wantStatus(t, w, http.StatusOK, "")
	if decode(t, w)["status"] != "awaiting_payment" || len(e.pay.Charges()) != 0 {
		t.Errorf("body = %s, charges = %v", w.Body, e.pay.Charges())
	}
}

func TestApproveFailures(t *testing.T) {
	t.Run("other Stripe error", func(t *testing.T) {
		e := newMoneyEnv(t, true)
		e.pay.ChargeErr = errors.New("stripe is down")
		id, _ := e.seedReview(t, true)
		wantStatus(t, e.act(id, "approve", nil), http.StatusBadGateway, "payments_unavailable")
		if b := e.booking(t, id); b.Status != bookings.StatusPendingReview || len(b.History) != 0 || len(e.pay.Inputs()) != 0 {
			t.Errorf("a failed approve changed things: %+v, sessions %v", b, e.pay.Inputs())
		}
	})
	t.Run("pay link fails", func(t *testing.T) {
		e := newMoneyEnv(t, true)
		e.pay.ChargeErr = payments.ErrCardDeclined
		e.pay.CreateErr = errors.New("stripe is down")
		id, _ := e.seedReview(t, true)
		wantStatus(t, e.act(id, "approve", nil), http.StatusBadGateway, "payments_unavailable")
		if b := e.booking(t, id); b.Status != bookings.StatusPendingReview || len(b.History) != 0 {
			t.Errorf("booking = %+v", b)
		}
	})
	t.Run("unconfigured", func(t *testing.T) {
		e := newMoneyEnv(t, false)
		id, _ := e.seedReview(t, true)
		wantStatus(t, e.act(id, "approve", nil), http.StatusServiceUnavailable, "payments_unavailable")
		if b := e.booking(t, id); b.Status != bookings.StatusPendingReview || len(b.History) != 0 {
			t.Errorf("booking = %+v", b)
		}
	})
	t.Run("wrong status", func(t *testing.T) {
		e := newMoneyEnv(t, true)
		for i, st := range []string{bookings.StatusConfirmed, bookings.StatusDelivered, bookings.StatusDeclined} {
			off := 30 * (i + 1) // apart, so the three holds never compete for stock
			id, _ := e.seedOps(t, moneyDrop().AddDays(off), moneyPick().AddDays(off), st)
			wantStatus(t, e.act(id, "approve", nil), http.StatusConflict, "wrong_status")
		}
		// In review but the card is not saved yet.
		hid, err := e.stock.Hold(context.Background(), stock.HoldReq{Days: calendar.HeldDays(moneyDrop().AddDays(120), moneyPick().AddDays(120), 1), Need: opsNeed(), ExpiresAt: time.Now().Add(time.Hour)})
		if err != nil {
			t.Fatal(err)
		}
		id := e.seed(hid, bookings.StatusPendingPayment, func(b *bookings.Booking) {
			b.Status, b.Mode = bookings.StatusPendingReview, bookings.ModeSetup
		})
		wantStatus(t, e.act(id, "approve", nil), http.StatusConflict, "wrong_status")
		wantStatus(t, e.act("a0000000000000000000000000000fff", "approve", nil), http.StatusNotFound, "not_found")
		if len(e.pay.Charges()) != 0 {
			t.Error("a refused approve charged")
		}
	})
	t.Run("no checkout base", func(t *testing.T) {
		e := newMoneyEnv(t, true)
		e.pay.ChargeErr = payments.ErrCardDeclined
		e.h = fixtureRouter(RouterDeps{
			Config:   config.Config{Stage: "prod"},
			Stock:    e.flaky,
			Payments: e.pay,
			Bookings: e.store,
			Admin:    e.svc,
			Blocks:   e.blocks,
		})
		id, _ := e.seedReview(t, true)
		wantStatus(t, e.act(id, "approve", nil), http.StatusServiceUnavailable, "payments_unavailable")
		if e.booking(t, id).Status != bookings.StatusPendingReview {
			t.Error("booking changed")
		}
	})
}

func TestCancelWithRefund(t *testing.T) {
	e := newMoneyEnv(t, true)
	id, hold := e.seedPaid(t)

	w := e.act(id, "cancel", map[string]any{"refund": true, "reason": "  Customer asked  "})
	wantStatus(t, w, http.StatusOK, "")
	got := decode(t, w)
	if got["status"] != "cancelled" || got["refunded"] != true || got["id"] != id {
		t.Errorf("body = %v", got)
	}
	if _, has := got["refundFailed"]; has && got["refundFailed"] != false {
		t.Errorf("body = %v", got)
	}
	noStripeIDs(t, w.Body.String())
	if rs := e.pay.Refunds(); len(rs) != 1 || rs[0] != (payments.RefundInput{PaymentIntentID: "pi_secret", IdempotencyKey: "refund:" + id + ":0"}) {
		t.Fatalf("refunds = %+v", rs)
	}
	b := e.booking(t, id)
	if b.Status != bookings.StatusCancelled || b.DepositRefundID != "re_fake_pi_secret" || b.DepositRefundedAt == "" || b.DepositRefundFailed {
		t.Errorf("booking = %+v", b)
	}
	if !sameStrings(actions(b), []string{"cancelled", "refunded"}) {
		t.Fatalf("history = %v", actions(b))
	}
	c := b.History[0].Details
	if c.Refund == nil || !*c.Refund || c.Reason != "Customer asked" {
		t.Errorf("cancel details = %+v", c)
	}
	if r := b.History[1].Details.Refunded; r == nil || *r != 2500 {
		t.Errorf("refunded details = %+v", b.History[1].Details)
	}
	if items := scheduleFor(t, e.store, id); len(items) != 0 {
		t.Errorf("schedule = %+v", items)
	}
	if !e.stockFree(t) {
		t.Errorf("stock still held: %v", e.used(t, moneyDrop().AddDays(-1), moneyPick().AddDays(2)))
	}
	if info, _ := e.stock.Get(context.Background(), hold); info.Status != stock.StatusReleased {
		t.Errorf("hold = %+v", info)
	}
	d, body := e.detail(t, id)
	noStripeIDs(t, body)
	if d["status"] != "cancelled" || d["refunded"] != true || d["refundedAt"] == "" || d["refundFailed"] != false || d["depositPaid"] != true {
		t.Errorf("detail = %v", d)
	}
	// The customer's return page learns the deposit is coming back.
	pub := httptest.NewRecorder()
	e.h.ServeHTTP(pub, httptest.NewRequest(http.MethodGet, "/api/bookings/"+id, nil))
	if got := decode(t, pub); got["status"] != "cancelled" || got["refunded"] != true {
		t.Errorf("public = %v", got)
	}
	// The day view no longer lists it.
	if day := e.get("/day?date=" + moneyDrop().String())["stops"].([]any); len(day) != 0 {
		t.Errorf("day = %v", day)
	}
}

func TestCancelKeepingTheDepositMovesNoMoney(t *testing.T) {
	e := newMoneyEnv(t, true)
	id, _ := e.seedPaid(t)
	w := e.act(id, "cancel", map[string]any{"refund": false})
	wantStatus(t, w, http.StatusOK, "")
	if got := decode(t, w); got["refunded"] != false {
		t.Errorf("body = %v", got)
	}
	if len(e.pay.Refunds()) != 0 {
		t.Error("a refund was made")
	}
	b := e.booking(t, id)
	if b.Status != bookings.StatusCancelled || b.DepositRefundID != "" || !sameStrings(actions(b), []string{"cancelled"}) ||
		b.History[0].Details.Refund == nil || *b.History[0].Details.Refund {
		t.Errorf("booking = %+v", b)
	}
	if !e.stockFree(t) || len(scheduleFor(t, e.store, id)) != 0 {
		t.Error("stock or schedule not released")
	}
	pub := httptest.NewRecorder()
	e.h.ServeHTTP(pub, httptest.NewRequest(http.MethodGet, "/api/bookings/"+id, nil))
	if got := decode(t, pub); got["status"] != "cancelled" || got["refunded"] != nil {
		t.Errorf("public = %v", got)
	}
}

func TestCancelWithNothingPaidMovesNoMoney(t *testing.T) {
	for _, st := range []string{bookings.StatusPendingReview, bookings.StatusAwaitingPayment} {
		e := newMoneyEnv(t, true)
		id, _ := e.seedOps(t, moneyDrop(), moneyPick(), st)
		wantStatus(t, e.act(id, "cancel", map[string]any{"refund": true}), http.StatusOK, "")
		if len(e.pay.Refunds()) != 0 || e.booking(t, id).Status != bookings.StatusCancelled || !e.stockFree(t) || len(scheduleFor(t, e.store, id)) != 0 {
			t.Errorf("%s: refunds %v, booking %+v", st, e.pay.Refunds(), e.booking(t, id))
		}
	}
	// Even without payments configured: nothing was paid, so nothing needs Stripe.
	e := newMoneyEnv(t, false)
	id, _ := e.seedOps(t, moneyDrop(), moneyPick(), bookings.StatusPendingReview)
	wantStatus(t, e.act(id, "cancel", map[string]any{"refund": true}), http.StatusOK, "")
}

func TestCancelFromEveryAllowedStatusAndRefusedFromTheRest(t *testing.T) {
	for _, st := range []string{bookings.StatusConfirmed, bookings.StatusPendingReview, bookings.StatusAwaitingPayment, bookings.StatusDelivered} {
		e := newMoneyEnv(t, true)
		id, _ := e.seedOps(t, moneyDrop(), moneyPick(), st)
		wantStatus(t, e.act(id, "cancel", map[string]any{"refund": false}), http.StatusOK, "")
		if got := e.booking(t, id).Status; got != bookings.StatusCancelled {
			t.Errorf("%s: status = %q", st, got)
		}
	}
	for _, st := range []string{bookings.StatusCollected, bookings.StatusDeclined, bookings.StatusExpired, bookings.StatusFailed, bookings.StatusNeedsAttention} {
		e := newMoneyEnv(t, true)
		id, _ := e.seedOps(t, moneyDrop(), moneyPick(), st)
		wantStatus(t, e.act(id, "cancel", map[string]any{"refund": true}), http.StatusConflict, "wrong_status")
		if b := e.booking(t, id); b.Status != st || len(b.History) != 0 {
			t.Errorf("%s: booking = %+v", st, b)
		}
		if e.stockFree(t) {
			t.Errorf("%s: a refused cancel released stock", st)
		}
	}
}

func TestCancelRequestValidation(t *testing.T) {
	e := newMoneyEnv(t, true)
	id, _ := e.seedPaid(t)
	wantStatus(t, e.act(id, "cancel", map[string]any{"reason": "x"}), http.StatusBadRequest, "refund_required")
	wantStatus(t, e.act(id, "cancel", map[string]any{"refund": true, "reason": strings.Repeat("x", 501)}), http.StatusBadRequest, "invalid_reason")
	wantStatus(t, e.act(id, "cancel", map[string]any{"refund": true, "extra": 1}), http.StatusBadRequest, "")
	if e.booking(t, id).Status != bookings.StatusConfirmed || len(e.pay.Refunds()) != 0 {
		t.Error("a bad request changed things")
	}
}

func TestCancelWithRefundNeedsPaymentsBeforeAnyChange(t *testing.T) {
	e := newMoneyEnv(t, false)
	id, _ := e.seedPaid(t)
	wantStatus(t, e.act(id, "cancel", map[string]any{"refund": true}), http.StatusServiceUnavailable, "payments_unavailable")
	if b := e.booking(t, id); b.Status != bookings.StatusConfirmed || len(b.History) != 0 {
		t.Errorf("booking = %+v", b)
	}
	if e.stockFree(t) || len(scheduleFor(t, e.store, id)) != 2 {
		t.Error("stock or schedule changed")
	}
	// Keeping the deposit needs no Stripe.
	wantStatus(t, e.act(id, "cancel", map[string]any{"refund": false}), http.StatusOK, "")
}

func TestUncertainRefundThenRetry(t *testing.T) {
	e := newMoneyEnv(t, true)
	e.pay.RefundErr = &stripe.Error{HTTPStatusCode: 503}
	id, _ := e.seedPaid(t)

	w := e.act(id, "cancel", map[string]any{"refund": true})
	wantStatus(t, w, http.StatusOK, "")
	if got := decode(t, w); got["status"] != "cancelled" || got["refundPending"] != true || got["refunded"] != false {
		t.Errorf("body = %v", got)
	}
	b := e.booking(t, id)
	if b.Status != bookings.StatusCancelled || b.DepositRefundFailed || b.DepositRefundID != "" || !sameStrings(actions(b), []string{"cancelled", "refund_pending"}) {
		t.Fatalf("booking = %+v", b)
	}
	if !e.stockFree(t) || len(scheduleFor(t, e.store, id)) != 0 {
		t.Error("the cancel did not complete around the failed refund")
	}
	if d, _ := e.detail(t, id); d["refundPending"] != true || d["refunded"] != false {
		t.Errorf("detail = %v", d)
	}
	// The receipt must not call an unconfirmed deposit refund refunded.
	gw := httptest.NewRecorder()
	e.h.ServeHTTP(gw, httptest.NewRequest(http.MethodGet, "/api/bookings/"+id, nil))
	if gw.Code != http.StatusOK || decode(t, gw)["status"] != "cancelled" || decode(t, gw)["refunded"] != nil {
		t.Errorf("public booking = %d %s", gw.Code, gw.Body)
	}

	// Still failing: the request stays pending.
	w = e.act(id, "refund", nil)
	wantStatus(t, w, http.StatusOK, "")
	if got := decode(t, w); got["refundPending"] != true || got["refunded"] != false {
		t.Errorf("body = %v", got)
	}
	// Stripe is back.
	e.pay.RefundErr = nil
	w = e.act(id, "refund", nil)
	wantStatus(t, w, http.StatusOK, "")
	if got := decode(t, w); got["refunded"] != true || got["status"] != "cancelled" {
		t.Errorf("body = %v", got)
	}
	b = e.booking(t, id)
	if b.DepositRefundFailed || b.DepositRefundID == "" || b.DepositRefundedAt == "" || b.Status != bookings.StatusCancelled {
		t.Errorf("booking = %+v", b)
	}
	if !sameStrings(actions(b), []string{"cancelled", "refund_pending", "refunded"}) {
		t.Errorf("history = %v", actions(b))
	}
	// The 503 outcomes were ambiguous, so every retry replays the same key.
	for i, r := range e.pay.Refunds() {
		if r.IdempotencyKey != "refund:"+id+":0" || r.PaymentIntentID != "pi_secret" {
			t.Errorf("refund %d = %+v", i, r)
		}
	}
	if e.pay.CreatedRefunds() != 1 {
		t.Errorf("refunds created = %d", e.pay.CreatedRefunds())
	}
	// Nothing left to retry.
	wantStatus(t, e.act(id, "refund", nil), http.StatusConflict, "wrong_status")
	if len(e.pay.Refunds()) != 3 {
		t.Errorf("a refused retry called Stripe: %d calls", len(e.pay.Refunds()))
	}
}

func TestRefundRetryRefusals(t *testing.T) {
	e := newMoneyEnv(t, true)
	paid, _ := e.seedPaid(t)
	wantStatus(t, e.act(paid, "refund", nil), http.StatusConflict, "wrong_status") // not cancelled
	wantStatus(t, e.act(paid, "cancel", map[string]any{"refund": false}), http.StatusOK, "")
	wantStatus(t, e.act(paid, "refund", nil), http.StatusConflict, "wrong_status") // cancelled, but no failed refund

	e2 := newMoneyEnv(t, true)
	e2.pay.RefundErr = errors.New("down")
	id, _ := e2.seedPaid(t)
	wantStatus(t, e2.act(id, "cancel", map[string]any{"refund": true}), http.StatusOK, "")
	e2.h = fixtureRouter(RouterDeps{
		Config:   config.Config{},
		Stock:    e2.flaky,
		Bookings: e2.store,
		Admin:    e2.svc,
		Blocks:   e2.blocks,
	})
	wantStatus(t, e2.act(id, "refund", nil), http.StatusServiceUnavailable, "payments_unavailable")
	if _, pending := depositRefundRequest(e2.booking(t, id)); !pending {
		t.Error("the request was cleared without a refund")
	}
}

func TestRepeatedCancelNeverRefundsTwice(t *testing.T) {
	e := newMoneyEnv(t, true)
	id, _ := e.seedPaid(t)
	body := map[string]any{"refund": true}
	wantStatus(t, e.act(id, "cancel", body), http.StatusOK, "")
	for range 2 {
		w := e.act(id, "cancel", body)
		wantStatus(t, w, http.StatusOK, "")
		if got := decode(t, w); got["status"] != "cancelled" || got["refunded"] != true {
			t.Errorf("body = %v", got)
		}
	}
	if len(e.pay.Refunds()) != 1 || e.pay.CreatedRefunds() != 1 {
		t.Errorf("refund calls = %d, created = %d", len(e.pay.Refunds()), e.pay.CreatedRefunds())
	}
	if b := e.booking(t, id); !sameStrings(actions(b), []string{"cancelled", "refunded"}) {
		t.Errorf("a repeat added history: %v", actions(b))
	}
}

// A release that fails leaves the booking cancelled and refunds nothing yet. The repeat finishes the release, then
// refunds once.
func TestCancelStockReleaseFailureThenRepeat(t *testing.T) {
	e := newMoneyEnv(t, true)
	id, _ := e.seedPaid(t)
	e.flaky.failRelease = true
	body := map[string]any{"refund": true, "reason": "r"}
	wantStatus(t, e.act(id, "cancel", body), http.StatusServiceUnavailable, "hold_unavailable")
	if b := e.booking(t, id); b.Status != bookings.StatusCancelled || len(e.pay.Refunds()) != 0 || len(scheduleFor(t, e.store, id)) != 0 {
		t.Fatalf("booking = %+v, refunds %v", b, e.pay.Refunds())
	}
	if e.stockFree(t) {
		t.Fatal("stock should still be held after the failed release")
	}
	wantStatus(t, e.act(id, "cancel", body), http.StatusOK, "")
	if !e.stockFree(t) || len(e.pay.Refunds()) != 1 || e.booking(t, id).DepositRefundID == "" {
		t.Errorf("repeat: stock free %v, refunds %v", e.stockFree(t), e.pay.Refunds())
	}
	if b := e.booking(t, id); !sameStrings(actions(b), []string{"cancelled", "refunded"}) {
		t.Errorf("history = %v", actions(b))
	}
}

// A repeat with refund=false changes nothing; a repeat with refund=true refunds a recorded deposit once.
func TestRepeatedCancelCanStillRefundARecordedDeposit(t *testing.T) {
	e := newMoneyEnv(t, true)
	id, _ := e.seedPaid(t)
	wantStatus(t, e.act(id, "cancel", map[string]any{"refund": false}), http.StatusOK, "")
	wantStatus(t, e.act(id, "cancel", map[string]any{"refund": false}), http.StatusOK, "")
	if len(e.pay.Refunds()) != 0 {
		t.Fatal("refund=false refunded")
	}
	for range 2 {
		wantStatus(t, e.act(id, "cancel", map[string]any{"refund": true}), http.StatusOK, "")
	}
	if len(e.pay.Refunds()) != 1 || e.booking(t, id).DepositRefundID == "" {
		t.Errorf("refunds = %v", e.pay.Refunds())
	}
}

// The pay link was paid after the owner cancelled: the webhook keeps the PaymentIntent, and repeating the cancel with
// a refund (the first cancel chose one) returns the money.
func TestCancelRepeatRefundsALatePayment(t *testing.T) {
	e := newMoneyEnv(t, true)
	id, _ := e.seedOps(t, moneyDrop(), moneyPick(), bookings.StatusAwaitingPayment)
	body := map[string]any{"refund": true}
	wantStatus(t, e.act(id, "cancel", body), http.StatusOK, "")
	if len(e.pay.Refunds()) != 0 {
		t.Fatal("nothing was paid yet")
	}
	if err := e.store.SetPayment(context.Background(), id, bookings.PaymentFields{DepositPaymentIntentID: "pi_late"}); err != nil {
		t.Fatal(err)
	}
	wantStatus(t, e.act(id, "cancel", body), http.StatusOK, "")
	if rs := e.pay.Refunds(); len(rs) != 1 || rs[0].PaymentIntentID != "pi_late" {
		t.Errorf("refunds = %+v", rs)
	}
}

func TestCancelHoldStoreMissing(t *testing.T) {
	e := newMoneyEnv(t, true)
	id, _ := e.seedPaid(t)
	e.h = fixtureRouter(RouterDeps{Config: config.Config{}, Payments: e.pay, Bookings: e.store, Admin: e.svc})
	wantStatus(t, e.act(id, "cancel", map[string]any{"refund": true}), http.StatusServiceUnavailable, "hold_unavailable")
	if e.booking(t, id).Status != bookings.StatusConfirmed {
		t.Error("booking changed")
	}
}

func TestMoneyActionsDoNotLogStripeIdsOrReasons(t *testing.T) {
	e := newMoneyEnv(t, true)
	e.pay.RefundErr = errors.New("cus_secret pi_secret")
	id, _ := e.seedPaid(t)
	e.act(id, "cancel", map[string]any{"refund": true, "reason": "private reason"})
	log := e.log.String()
	for _, s := range []string{"cus_secret", "pi_secret", "private reason", "pat@example.com", "Pat Doe"} {
		if strings.Contains(log, s) {
			t.Errorf("log contains %q:\n%s", s, log)
		}
	}
}

func TestCancelRefundWithNoDepositOnRecord(t *testing.T) {
	for _, st := range []string{bookings.StatusConfirmed, bookings.StatusDelivered} {
		e := newMoneyEnv(t, true)
		id, _ := e.seedOps(t, moneyDrop(), moneyPick(), st) // no PaymentIntent id stored
		wantStatus(t, e.act(id, "cancel", map[string]any{"refund": true}), http.StatusConflict, "no_deposit_on_record")
		if b := e.booking(t, id); b.Status != st || len(b.History) != 0 || e.stockFree(t) || len(scheduleFor(t, e.store, id)) != 2 {
			t.Errorf("%s: a refused cancel changed things: %+v", st, b)
		}
		// Keeping the deposit is fine.
		wantStatus(t, e.act(id, "cancel", map[string]any{"refund": false}), http.StatusOK, "")
	}
}

func TestApproveAgainMintsAFreshPayLink(t *testing.T) {
	e := newMoneyEnv(t, true)
	e.pay.ChargeErr = payments.ErrCardDeclined
	id, _ := e.seedReview(t, true)
	wantStatus(t, e.act(id, "approve", nil), http.StatusOK, "")
	first := e.pay.Inputs()[0]
	if first.IdempotencyKey != "pay-"+id+"-0" {
		t.Errorf("key = %q", first.IdempotencyKey)
	}
	e.pay.ChargeErr = errors.New("must not charge again")
	w := e.act(id, "approve", nil)
	wantStatus(t, w, http.StatusOK, "")
	if decode(t, w)["status"] != "awaiting_payment" || len(e.pay.Charges()) != 1 {
		t.Errorf("body = %s, charges %v", w.Body, e.pay.Charges())
	}
	ins := e.pay.Inputs()
	if len(ins) != 2 || ins[1].IdempotencyKey != "pay-"+id+"-1" || !ins[1].ExpiresAt.After(first.ExpiresAt.Add(-time.Second)) {
		t.Fatalf("sessions = %+v", ins)
	}
	b := e.booking(t, id)
	if !sameStrings(actions(b), []string{"approved_pay_link", "approved_pay_link"}) || b.Status != bookings.StatusAwaitingPayment {
		t.Errorf("booking = %+v", b)
	}
	if len(e.pay.ExpiredSessions()) != 1 {
		t.Errorf("the old link was not expired: %v", e.pay.ExpiredSessions())
	}
}

// A retry of the same attempt (the booking write failed after Stripe made the session) sends the same parameters.
func TestApprovePayLinkRetrySendsIdenticalParameters(t *testing.T) {
	e := newMoneyEnv(t, true)
	e.pay.ChargeErr = payments.ErrAuthenticationRequired
	id, _ := e.seedReview(t, true)
	fb := &failApply{Store: e.store, fail: true}
	e.h = fixtureRouter(RouterDeps{
		Config:   config.Config{PublicBaseURL: "https://rb.test"},
		Stock:    e.flaky,
		Payments: e.pay,
		Bookings: fb,
		Admin:    e.svc,
		Blocks:   e.blocks,
	})
	wantStatus(t, e.act(id, "approve", nil), http.StatusServiceUnavailable, "booking_unavailable")
	time.Sleep(1100 * time.Millisecond) // a clock-derived expiry would differ now
	fb.fail = false
	wantStatus(t, e.act(id, "approve", nil), http.StatusOK, "")
	ins := e.pay.Inputs()
	if len(ins) != 2 || ins[0] != ins[1] {
		t.Errorf("retry parameters differ: %+v", ins)
	}
}

// failApply fails Apply while fail is true, or loses a race by cancelling the booking first.
type failApply struct {
	bookings.Store
	fail bool
	race bool
	// twin makes the same transition succeed first, as a concurrent identical request would.
	twin bool
}

func (f *failApply) Apply(ctx context.Context, id string, t bookings.Transition) error {
	if f.fail {
		return errors.New("write failed")
	}
	if f.twin && t.Entry.Action != "refund_pending" {
		f.twin = false
		if err := f.Store.Apply(ctx, id, t); err != nil {
			return err
		}
	}
	if f.race {
		f.race = false
		if err := f.Store.Apply(ctx, id, bookings.Transition{From: t.From, To: bookings.StatusCancelled, Entry: bookings.HistoryEntry{Action: "cancelled"}}); err != nil {
			return err
		}
	}
	return f.Store.Apply(ctx, id, t)
}

func TestApproveRaceRefundsTheCharge(t *testing.T) {
	e := newMoneyEnv(t, true)
	id, _ := e.seedReview(t, true)
	fb := &failApply{Store: e.store, race: true}
	e.h = fixtureRouter(RouterDeps{
		Config:   config.Config{PublicBaseURL: "https://rb.test"},
		Stock:    e.flaky,
		Payments: e.pay,
		Bookings: fb,
		Admin:    e.svc,
		Blocks:   e.blocks,
	})
	wantStatus(t, e.act(id, "approve", nil), http.StatusConflict, "wrong_status")
	rs := e.pay.Refunds()
	if len(rs) != 1 || rs[0].IdempotencyKey != "refund:"+id+":approve-race" || rs[0].PaymentIntentID != "pi_fake_"+id {
		t.Fatalf("refunds = %+v", rs)
	}
	b := e.booking(t, id)
	if b.Status != bookings.StatusCancelled || b.DepositPaymentIntentID != "pi_fake_"+id || b.DepositRefundID == "" || b.DepositRefundFailed {
		t.Errorf("booking = %+v", b)
	}
	if lg := e.log.String(); !strings.Contains(lg, "event=payment.refund") || !strings.Contains(lg, "operation=approve_race") || !strings.Contains(lg, "outcome=started") {
		t.Errorf("the race was not logged: %s", lg)
	}

	t.Run("race read error returns 503 without refunding", func(t *testing.T) {
		e2 := newMoneyEnv(t, true)
		id2, _ := e2.seedReview(t, true)
		fb2 := &failApplyWithGetErr{failApply: failApply{Store: e2.store, race: true}, getErr: errors.New("ddb down")}
		e2.h = fixtureRouter(RouterDeps{
			Config:   config.Config{PublicBaseURL: "https://rb.test"},
			Stock:    e2.flaky,
			Payments: e2.pay,
			Bookings: fb2,
			Admin:    e2.svc,
			Blocks:   e2.blocks,
		})
		wantStatus(t, e2.act(id2, "approve", nil), http.StatusServiceUnavailable, "booking_unavailable")
		if len(e2.pay.Refunds()) != 0 {
			t.Errorf("refunds = %+v", e2.pay.Refunds())
		}
	})

	t.Run("race confirmed by different intent refunds our charge", func(t *testing.T) {
		e2 := newMoneyEnv(t, true)
		id2, _ := e2.seedReview(t, true)
		fb2 := &failApplyConfirmOther{Store: e2.store, otherPI: "pi_other"}
		e2.h = fixtureRouter(RouterDeps{
			Config:   config.Config{PublicBaseURL: "https://rb.test"},
			Stock:    e2.flaky,
			Payments: e2.pay,
			Bookings: fb2,
			Admin:    e2.svc,
			Blocks:   e2.blocks,
		})
		wantStatus(t, e2.act(id2, "approve", nil), http.StatusConflict, "wrong_status")
		rs2 := e2.pay.Refunds()
		if len(rs2) != 1 || rs2[0].PaymentIntentID != "pi_fake_"+id2 {
			t.Errorf("refunds = %+v", rs2)
		}
	})

	t.Run("race refund failure flags RefundFailed", func(t *testing.T) {
		e2 := newMoneyEnv(t, true)
		id2, _ := e2.seedReview(t, true)
		fb2 := &failApply{Store: e2.store, race: true}
		e2.pay.RefundErr = &stripe.Error{HTTPStatusCode: 400}
		e2.h = fixtureRouter(RouterDeps{
			Config:   config.Config{PublicBaseURL: "https://rb.test"},
			Stock:    e2.flaky,
			Payments: e2.pay,
			Bookings: fb2,
			Admin:    e2.svc,
			Blocks:   e2.blocks,
		})
		wantStatus(t, e2.act(id2, "approve", nil), http.StatusConflict, "wrong_status")
		b2 := e2.booking(t, id2)
		if b2.DepositPaymentIntentID != "pi_fake_"+id2 || !b2.DepositRefundFailed || b2.DepositRefundID != "" {
			t.Errorf("booking = %+v", b2)
		}
		// The whole incident shares one event: the start line and the failure line.
		lg := e2.log.String()
		if !strings.Contains(lg, "operation=approve_race outcome=started") || !strings.Contains(lg, "event=payment.refund operation=approve_race outcome=failed") {
			t.Errorf("race failure not logged under payment.refund: %s", lg)
		}
	})

	t.Run("transient Apply failure after charge returns 503 and retry confirms once", func(t *testing.T) {
		e2 := newMoneyEnv(t, true)
		id2, _ := e2.seedReview(t, true)
		fb2 := &failApply{Store: e2.store, fail: true}
		e2.h = fixtureRouter(RouterDeps{
			Config:   config.Config{PublicBaseURL: "https://rb.test"},
			Stock:    e2.flaky,
			Payments: e2.pay,
			Bookings: fb2,
			Admin:    e2.svc,
			Blocks:   e2.blocks,
		})
		wantStatus(t, e2.act(id2, "approve", nil), http.StatusServiceUnavailable, "booking_unavailable")
		if len(e2.pay.Refunds()) != 0 {
			t.Fatalf("refunded on transient write failure: %+v", e2.pay.Refunds())
		}
		fb2.fail = false
		wantStatus(t, e2.act(id2, "approve", nil), http.StatusOK, "")
		if e2.pay.CreatedCharges() != 1 || e2.booking(t, id2).Status != bookings.StatusConfirmed {
			t.Errorf("charges=%d booking=%+v", e2.pay.CreatedCharges(), e2.booking(t, id2))
		}
	})
}

type failApplyWithGetErr struct {
	failApply
	getErr error
	calls  int
}

func (f *failApplyWithGetErr) Get(ctx context.Context, id string) (bookings.Booking, error) {
	f.calls++
	if f.calls == 2 && f.getErr != nil {
		return bookings.Booking{}, f.getErr
	}
	return f.Store.Get(ctx, id)
}

type failApplyConfirmOther struct {
	bookings.Store
	otherPI string
	once    bool
}

func (f *failApplyConfirmOther) Apply(ctx context.Context, id string, t bookings.Transition) error {
	if !f.once {
		f.once = true
		if err := f.Store.Apply(ctx, id, bookings.Transition{
			From: t.From, To: bookings.StatusConfirmed, Entry: bookings.HistoryEntry{Action: "approved"},
			Payment: &bookings.PaymentFields{DepositPaymentIntentID: f.otherPI},
		}); err != nil {
			return err
		}
	}
	return f.Store.Apply(ctx, id, t)
}

func TestApproveNotifiesLikeTheWebhook(t *testing.T) {
	e := newMoneyEnv(t, true)
	id, _ := e.seedReview(t, true)
	wantStatus(t, e.act(id, "approve", nil), http.StatusOK, "")
	if pendingConfirmations(t, e.store) != 1 {
		t.Errorf("notifications = %d", pendingConfirmations(t, e.store))
	}
}

func TestCancelAwaitingPaymentExpiresTheLink(t *testing.T) {
	e := newMoneyEnv(t, true)
	e.pay.ChargeErr = payments.ErrCardDeclined
	id, _ := e.seedReview(t, true)
	wantStatus(t, e.act(id, "approve", nil), http.StatusOK, "")
	wantStatus(t, e.act(id, "cancel", map[string]any{"refund": false}), http.StatusOK, "")
	if got := e.pay.ExpiredSessions(); len(got) != 1 || got[0] != "cs_fake_"+id {
		t.Errorf("expired = %v", got)
	}
	// If expiring fails the booking is cancelled anyway, and the failure is logged by kind.
	e2 := newMoneyEnv(t, true)
	e2.pay.ChargeErr = payments.ErrCardDeclined
	e2.pay.ExpireErr = errors.New("cs_secret nope")
	id2, _ := e2.seedReview(t, true)
	wantStatus(t, e2.act(id2, "approve", nil), http.StatusOK, "")
	wantStatus(t, e2.act(id2, "cancel", map[string]any{"refund": false}), http.StatusOK, "")
	if e2.booking(t, id2).Status != bookings.StatusCancelled || !e2.stockFree(t) {
		t.Error("the cancel did not complete")
	}
	if strings.Contains(e2.log.String(), "cs_secret") || !strings.Contains(e2.log.String(), "expire checkout session failed") {
		t.Errorf("log = %s", e2.log)
	}
}

// A double tap shares one charge: the loser must not refund the winner's confirmed deposit.
func TestApproveDoubleTapDoesNotRefund(t *testing.T) {
	e := newMoneyEnv(t, true)
	id, _ := e.seedReview(t, true)
	fb := &failApply{Store: e.store, twin: true}
	e.h = fixtureRouter(RouterDeps{
		Config:   config.Config{PublicBaseURL: "https://rb.test"},
		Stock:    e.flaky,
		Payments: e.pay,
		Bookings: fb,
		Admin:    e.svc,
		Blocks:   e.blocks,
	})
	w := e.act(id, "approve", nil)
	wantStatus(t, w, http.StatusOK, "")
	if got := decode(t, w); got["status"] != "confirmed" || got["charged"] != float64(2500) {
		t.Errorf("body = %v", got)
	}
	b := e.booking(t, id)
	if b.Status != bookings.StatusConfirmed || b.DepositRefundID != "" || b.DepositRefundFailed || e.pay.CreatedCharges() != 1 || len(e.pay.Refunds()) != 0 {
		t.Errorf("booking = %+v, refunds %v", b, e.pay.Refunds())
	}
}

func TestApproveConcurrentDoubleTap(t *testing.T) {
	e := newMoneyEnv(t, true)
	id, _ := e.seedReview(t, true)
	codes := make([]int, 2)
	var wg sync.WaitGroup
	for i := range codes {
		wg.Add(1)
		go func() {
			defer wg.Done()
			codes[i] = e.act(id, "approve", nil).Code
		}()
	}
	wg.Wait()
	for _, c := range codes {
		if c != http.StatusOK && c != http.StatusConflict {
			t.Errorf("codes = %v", codes)
		}
	}
	if codes[0] != http.StatusOK && codes[1] != http.StatusOK {
		t.Errorf("codes = %v, want a winner", codes)
	}
	if b := e.booking(t, id); b.Status != bookings.StatusConfirmed || b.DepositRefundID != "" || e.pay.CreatedCharges() != 1 || len(e.pay.Refunds()) != 0 {
		t.Errorf("booking = %+v, refunds %v", b, e.pay.Refunds())
	}
}

// Only a definite Stripe 4xx moves the refund key on; a timeout keeps it.
func TestRefundKeyMovesOnlyAfterADefiniteRefusal(t *testing.T) {
	e := newMoneyEnv(t, true)
	id, _ := e.seedPaid(t)
	e.pay.RefundErr = &stripe.Error{HTTPStatusCode: 400, Code: stripe.ErrorCodeChargeAlreadyRefunded}
	wantStatus(t, e.act(id, "cancel", map[string]any{"refund": true}), http.StatusOK, "")
	if b := e.booking(t, id); b.DepositRefundAttempt != "1" || !b.DepositRefundFailed {
		t.Fatalf("booking = %+v", b)
	}
	e.pay.RefundErr = context.DeadlineExceeded
	wantStatus(t, e.act(id, "refund", nil), http.StatusOK, "")
	wantStatus(t, e.act(id, "refund", nil), http.StatusOK, "")
	e.pay.RefundErr = nil
	wantStatus(t, e.act(id, "refund", nil), http.StatusOK, "")
	var keys []string
	for _, r := range e.pay.Refunds() {
		keys = append(keys, r.IdempotencyKey)
	}
	want := []string{"refund:" + id + ":0", "refund:" + id + ":1", "refund:" + id + ":1", "refund:" + id + ":1"}
	if !sameStrings(keys, want) {
		t.Errorf("keys = %v, want %v", keys, want)
	}
	if b := e.booking(t, id); b.DepositRefundID == "" || b.DepositRefundFailed {
		t.Errorf("booking = %+v", b)
	}
}

// Two cancels that refund together record "refunded" once.
func TestConcurrentRefundsRecordOnce(t *testing.T) {
	e := newMoneyEnv(t, true)
	id, _ := e.seedPaid(t)
	wantStatus(t, e.act(id, "cancel", map[string]any{"refund": false}), http.StatusOK, "")
	// The twin records its refund first, between this request's read and its write.
	fb := &failApply{Store: e.store, twin: true}
	e.h = fixtureRouter(RouterDeps{
		Config:   config.Config{PublicBaseURL: "https://rb.test"},
		Stock:    e.flaky,
		Payments: e.pay,
		Bookings: fb,
		Admin:    e.svc,
		Blocks:   e.blocks,
	})
	w := e.act(id, "cancel", map[string]any{"refund": true})
	wantStatus(t, w, http.StatusOK, "")
	if decode(t, w)["refunded"] != true {
		t.Errorf("body = %s", w.Body)
	}
	b := e.booking(t, id)
	n := 0
	for _, a := range actions(b) {
		if a == "refunded" {
			n++
		}
	}
	if n != 1 || e.pay.CreatedRefunds() != 1 {
		t.Errorf("history = %v, refunds created %d", actions(b), e.pay.CreatedRefunds())
	}
}

func countAction(b bookings.Booking, action string) int {
	n := 0
	for _, a := range actions(b) {
		if a == action {
			n++
		}
	}
	return n
}

// recordRefundFirst applies a refund_failed write only after a concurrent request has recorded the refund.
type recordRefundFirst struct{ bookings.Store }

func (f recordRefundFirst) Apply(ctx context.Context, id string, t bookings.Transition) error {
	if t.Entry.Action == "refund_failed" {
		no := false
		amount := int64(2500)
		if err := f.Store.Apply(ctx, id, bookings.Transition{
			From: bookings.StatusCancelled, To: bookings.StatusCancelled, OnlyIfNoRefund: true,
			Entry:   nowEntry("refunded", bookings.HistoryDetails{RefundConfirmed: true, Refunded: &amount}),
			Payment: &bookings.PaymentFields{DepositRefundID: "re_twin", DepositRefundedAt: "2026-11-01T10:00:00Z", DepositRefundFailed: &no},
		}); err != nil {
			return err
		}
	}
	return f.Store.Apply(ctx, id, t)
}

// A definite refusal that loses the race to a recorded refund must not flag the booking as failed.
func TestRefundFailureAfterConcurrentRefundReportsRefunded(t *testing.T) {
	for _, via := range []string{"refund", "cancel"} {
		t.Run(via, func(t *testing.T) {
			e := newMoneyEnv(t, true)
			id, _ := e.seedPaid(t)
			e.pay.RefundErr = &stripe.Error{HTTPStatusCode: 400, Code: stripe.ErrorCodeChargeAlreadyRefunded}
			if via == "refund" {
				wantStatus(t, e.act(id, "cancel", map[string]any{"refund": true}), http.StatusOK, "")
			} else {
				wantStatus(t, e.act(id, "cancel", map[string]any{"refund": false}), http.StatusOK, "")
			}
			failedBefore := countAction(e.booking(t, id), "refund_failed") // the setup's own refusal on the refund path
			e.h = fixtureRouter(RouterDeps{
				Config:   config.Config{PublicBaseURL: "https://rb.test"},
				Stock:    e.flaky,
				Payments: e.pay,
				Bookings: recordRefundFirst{e.store},
				Admin:    e.svc,
				Blocks:   e.blocks,
			})
			var w *httptest.ResponseRecorder
			if via == "refund" {
				w = e.act(id, "refund", nil)
			} else {
				w = e.act(id, "cancel", map[string]any{"refund": true})
			}
			wantStatus(t, w, http.StatusOK, "")
			got := decode(t, w)
			if got["refunded"] != true || got["refundFailed"] != nil {
				t.Errorf("body = %s", w.Body)
			}
			b := e.booking(t, id)
			if b.DepositRefundFailed || b.DepositRefundID != "re_twin" {
				t.Errorf("booking = %+v", b)
			}
			if n := countAction(b, "refund_failed"); n != failedBefore {
				t.Errorf("refund_failed entries %d -> %d: %v", failedBefore, n, actions(b))
			}
		})
	}
}

// A stored plan whose expiry is stale gets a fresh expiry under a new key, and its retries repeat that plan.
func TestApprovePayLinkStalePlanGetsANewKey(t *testing.T) {
	e := newMoneyEnv(t, true)
	e.pay.ChargeErr = payments.ErrCardDeclined
	id, _ := e.seedReview(t, true)
	stale := time.Now().Add(-25 * time.Hour).UTC().Format(time.RFC3339) // a retry a day later
	if err := e.store.SetPayment(context.Background(), id, bookings.PaymentFields{PayLinkAttempt: "0", PayLinkExpiresAt: stale}); err != nil {
		t.Fatal(err)
	}
	fb := &failApply{Store: e.store, fail: true}
	e.h = fixtureRouter(RouterDeps{
		Config:   config.Config{PublicBaseURL: "https://rb.test"},
		Stock:    e.flaky,
		Payments: e.pay,
		Bookings: fb,
		Admin:    e.svc,
		Blocks:   e.blocks,
	})
	wantStatus(t, e.act(id, "approve", nil), http.StatusServiceUnavailable, "booking_unavailable")
	fb.fail = false
	wantStatus(t, e.act(id, "approve", nil), http.StatusOK, "")
	ins := e.pay.Inputs()
	if len(ins) != 2 || ins[0] != ins[1] || ins[0].IdempotencyKey != "pay-"+id+"-0-r1" || time.Until(ins[0].ExpiresAt) < 23*time.Hour {
		t.Errorf("sessions = %+v", ins)
	}
	// Planning is pure: a plan under 30 minutes from expiry is stale too, and a good one is reused.
	now := time.Now()
	bk := bookings.Booking{PayLinkAttempt: "0-r2", PayLinkExpiresAt: now.Add(29 * time.Minute).UTC().Format(time.RFC3339)}
	if s, _ := payLinkPlan(bk, now); s != "0-r3" {
		t.Errorf("suffix = %q", s)
	}
	bk.PayLinkExpiresAt = now.Add(2 * time.Hour).UTC().Format(time.RFC3339)
	if s, exp := payLinkPlan(bk, now); s != "0-r2" || exp.Format(time.RFC3339) != bk.PayLinkExpiresAt {
		t.Errorf("plan = %q %v", s, exp)
	}
}

type pendingDepositRefund struct {
	payments.Checkout
	status       string
	lookupErr    error
	createStatus string
	inputs       []payments.RefundInput
}

func (p *pendingDepositRefund) Refund(_ context.Context, in payments.RefundInput) (payments.RefundResult, error) {
	p.inputs = append(p.inputs, in)
	return payments.RefundResult{RefundID: "re_attempt", Status: p.createStatus, AmountCents: in.AmountCents}, nil
}

func (p *pendingDepositRefund) ListRefunds(context.Context, string) ([]payments.RefundResult, error) {
	if p.status == "" {
		return nil, p.lookupErr
	}
	return []payments.RefundResult{{RefundID: "re_attempt", Status: p.status, AmountCents: 1200}}, p.lookupErr
}

func TestDepositRefundOnlyRecordsConfirmedAmount(t *testing.T) {
	for _, outcome := range []string{payments.RefundSucceeded, payments.RefundFailed, "canceled", "create_failed", "create_canceled"} {
		t.Run(outcome, func(t *testing.T) {
			e := newMoneyEnv(t, true)
			id, _ := e.seedPaid(t)
			wantStatus(t, e.act(id, "cancel", map[string]any{"refund": false}), http.StatusOK, "")
			ctx := context.Background()
			pay := &pendingDepositRefund{createStatus: payments.RefundPending}
			createTerminal := strings.HasPrefix(outcome, "create_")
			if createTerminal {
				pay.createStatus = strings.TrimPrefix(outcome, "create_")
			}
			run := func(amount int64, want bool) {
				t.Helper()
				if refunded, ok := refundDeposit(ctx, httptest.NewRecorder(), e.store, pay, e.booking(t, id), amount); refunded != want || !ok {
					t.Fatalf("refunded, ok = %v, %v, want %v, true", refunded, ok, want)
				}
			}
			run(1200, false)
			if !createTerminal {
				for _, status := range []string{"", payments.RefundPending, payments.RefundSucceeded} {
					pay.status = status
					if status == payments.RefundSucceeded {
						pay.lookupErr = errors.New("provider unavailable")
					}
					run(2500, false)
				}
				b := e.booking(t, id)
				if got := refundOutcome(b); b.DepositRefundAttempt != "" || len(pay.inputs) != 1 || got == nil || !got.Pending || got.Failed || got.Cents != 1200 {
					t.Fatalf("inconclusive lookup changed state: attempt %q, inputs %v, outcome %+v", b.DepositRefundAttempt, pay.inputs, got)
				}
				pay.lookupErr, pay.status = nil, outcome
				run(2500, outcome == payments.RefundSucceeded)
			}
			wantCreates := 1
			if outcome != payments.RefundSucceeded {
				b := e.booking(t, id)
				if got := refundOutcome(b); b.DepositRefundAttempt != "1" || len(pay.inputs) != 1 || got == nil || got.Pending || !got.Failed || got.Cents != 1200 {
					t.Fatalf("terminal refund state: attempt %q, inputs %v, outcome %+v", b.DepositRefundAttempt, pay.inputs, got)
				}
				pay.createStatus = payments.RefundSucceeded
				run(2500, true)
				run(2500, true)
				wantCreates = 2
			}
			if got := refundOutcome(e.booking(t, id)); got == nil || got.Failed || got.Pending || got.Cents != 1200 || len(pay.inputs) != wantCreates {
				t.Fatalf("actual refund: %+v, inputs %+v", got, pay.inputs)
			}
			for i, in := range pay.inputs {
				if in.AmountCents != 1200 || in.IdempotencyKey != fmt.Sprintf("refund:%s:%d", id, i) {
					t.Fatalf("attempt %d: %+v", i, in)
				}
			}
		})
	}
}

func TestLateAndApproveRaceRefundWritersWaitForConfirmation(t *testing.T) {
	for _, writer := range []string{"late", "approve-race"} {
		t.Run(writer, func(t *testing.T) {
			e := newMoneyEnv(t, true)
			id, _ := e.seedReview(t, true)
			wantStatus(t, e.act(id, "cancel", map[string]any{"refund": false}), http.StatusOK, "")
			ctx := context.Background()
			pay := &pendingDepositRefund{createStatus: payments.RefundPending}
			b := e.booking(t, id)
			if writer == "late" {
				if err := refundLatePayment(ctx, payments.Event{PaymentIntentID: "pi_late"}, b, pay, e.store); err != nil {
					t.Fatal(err)
				}
			} else {
				refundApproveRace(ctx, e.store, pay, b, "pi_late", time.Now().UTC().Format(time.RFC3339))
			}
			b = e.booking(t, id)
			if got := refundOutcome(b); b.DepositRefundID != "" || b.DepositRefundedAt != "" || got == nil || !got.Pending || got.Failed {
				t.Fatalf("pending refund reported as confirmed or failed: %+v", got)
			}
			pay.status = "canceled"
			if refunded, ok := refundDeposit(ctx, httptest.NewRecorder(), e.store, pay, b, 0); refunded || !ok {
				t.Fatalf("terminal refund reported as confirmed: %v, %v", refunded, ok)
			}
			b = e.booking(t, id)
			if got := refundOutcome(b); b.DepositRefundID != "" || b.DepositRefundAttempt != "1" || got == nil || got.Pending || !got.Failed || len(pay.inputs) != 1 {
				t.Fatalf("terminal refund state: %+v, inputs %+v", got, pay.inputs)
			}
		})
	}
}

func TestUnconfirmedDepositRefundIDDoesNotShowAdminSuccess(t *testing.T) {
	e := newMoneyEnv(t, true)
	id, _ := e.seedPaid(t)
	amount := int64(2500)
	if err := e.store.Apply(context.Background(), id, bookings.Transition{
		From: bookings.StatusConfirmed, To: bookings.StatusCancelled,
		Entry:   nowEntry("refunded_late", bookings.HistoryDetails{Refunded: &amount}),
		Payment: &bookings.PaymentFields{DepositRefundID: "re_unknown", DepositRefundedAt: "2026-11-01T10:00:00Z"},
	}); err != nil {
		t.Fatal(err)
	}
	detail, _ := e.detail(t, id)
	if detail["refunded"] != false || detail["refundedAt"] != nil {
		t.Fatalf("detail reported success: %v", detail)
	}
	response := e.act(id, "cancel", map[string]any{"refund": true})
	wantStatus(t, response, http.StatusOK, "")
	if got := decode(t, response); got["refunded"] != false || len(e.pay.Refunds()) != 0 {
		t.Fatalf("cancel reported success or issued another refund: %v", got)
	}
}
