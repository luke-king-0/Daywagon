package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stripe/stripe-go/v87"

	"github.com/luke-king-0/Daywagon/api/internal/bookings"
	"github.com/luke-king-0/Daywagon/api/internal/payments"
	"github.com/luke-king-0/Daywagon/api/internal/stock"
)

type webhookEnv struct {
	*bookingEnv
	queue *bookings.Memory
}

func newWebhookEnv() *webhookEnv {
	env := newBookingEnv()
	return &webhookEnv{bookingEnv: env, queue: env.bookings.(*bookings.Memory)}
}

func pendingConfirmations(t *testing.T, store *bookings.Memory) int {
	t.Helper()
	jobs, err := store.DueConfirmations(context.Background(), time.Now().Add(24*time.Hour), 100)
	if err != nil {
		t.Fatal(err)
	}
	return len(jobs)
}

// book makes a booking through the API. dropoff "near" gives payment mode, "far" gives setup mode for review.
func (e *webhookEnv) book(t *testing.T, dropoff string) (bookingID, holdID string) {
	t.Helper()
	holdID, _ = e.hold(t)
	w := e.do(http.MethodPost, "/api/bookings", bookBody(holdID, dropoff, "near", goodContact, ""))
	if w.Code != http.StatusCreated {
		t.Fatalf("book status = %d, body %s", w.Code, w.Body)
	}
	var out bookingResp
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	return out.BookingID, holdID
}

func (e *webhookEnv) hook(body string, hdr ...string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodPost, "/api/stripe/webhook", strings.NewReader(body))
	for i := 0; i+1 < len(hdr); i += 2 {
		r.Header.Set(hdr[i], hdr[i+1])
	}
	NewRouter(RouterDeps{
		Config:   e.cfg,
		Places:   e.places,
		Routes:   e.routes,
		Stock:    e.stock,
		Payments: e.pay,
		Bookings: e.bookings,
	}).ServeHTTP(w, r)
	return w
}

func (e *webhookEnv) event(id, typ, bookingID string) {
	e.pay.ParseEvent = payments.Event{ID: id, Type: typ, BookingID: bookingID, SessionID: "cs_live_1", PaymentStatus: "paid"}
	e.pay.ParseErr = nil
}

// expiredEvent is the expiry of the booking's saved (active) Checkout session.
func (e *webhookEnv) expiredEvent(t *testing.T, evtID, bookingID string) {
	t.Helper()
	e.event(evtID, payments.EventExpired, bookingID)
	e.pay.ParseEvent.SessionID = e.booking(t, bookingID).SessionID
	e.pay.ParseEvent.PaymentStatus = ""
}

func (e *bookingEnv) booking(t *testing.T, id string) bookings.Booking {
	t.Helper()
	b, err := e.bookings.Get(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func (e *webhookEnv) holdStatus(t *testing.T, id string) string {
	t.Helper()
	h, err := e.stock.Get(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return h.Status
}

func TestLegacyBalanceCheckoutEventsLeaveDepositAndBookingAlone(t *testing.T) {
	e := newWebhookEnv()
	id, holdID := e.book(t, "near")
	holdStatus := e.holdStatus(t, holdID)
	for _, typ := range []string{payments.EventCompleted, payments.EventExpired} {
		e.event(typ, typ, id)
		e.pay.ParseEvent.Purpose = payments.PurposeBalance
		e.pay.ParseEvent.Mode = string(payments.ModePayment)
		e.pay.ParseEvent.PaymentIntentID = "pi_legacy_balance"
		wantStatus(t, e.hook("{}"), http.StatusOK, "")
		b := e.booking(t, id)
		if b.Status != bookings.StatusPendingPayment || b.DepositPaymentIntentID != "" || b.BalancePaymentIntentID != "" ||
			e.holdStatus(t, holdID) != holdStatus || len(e.pay.Refunds()) != 0 || pendingConfirmations(t, e.queue) != 0 {
			t.Fatalf("legacy event %q changed the booking, hold or refunds", typ)
		}
	}
}

func TestWebhookCompletedPayment(t *testing.T) {
	e := newWebhookEnv()
	id, holdID := e.book(t, "near")
	// The save at booking time failed, so the webhook fills the session id in.
	if err := e.bookings.SetSession(context.Background(), id, "", ""); err != nil {
		t.Fatal(err)
	}
	e.event("evt_1", payments.EventCompleted, id)
	w := e.hook(`{"raw":"payload"}`, "Stripe-Signature", "t=1,v1=abc")
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d body %s", w.Code, w.Body)
	}
	b := e.booking(t, id)
	if b.Status != bookings.StatusConfirmed || b.SessionID != "cs_live_1" {
		t.Errorf("booking = %+v", b)
	}
	if got := e.holdStatus(t, holdID); got != stock.StatusConfirmed {
		t.Errorf("hold = %q", got)
	}
	if pendingConfirmations(t, e.queue) != 1 {
		t.Errorf("notifications = %d", pendingConfirmations(t, e.queue))
	}
	if e.pay.ParseCalls() != 1 {
		t.Errorf("parse calls = %d", e.pay.ParseCalls())
	}
}

func TestWebhookPassesRawBodyAndSignature(t *testing.T) {
	e := newWebhookEnv()
	e.event("evt_1", "other", "x")
	e.pay.ParseErr = payments.ErrIgnored
	spy := &spyPay{Fake: e.pay}
	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodPost, "/api/stripe/webhook", strings.NewReader(" {\"a\": 1}\n"))
	r.Header.Set("Stripe-Signature", "t=1,v1=sig")
	NewRouter(RouterDeps{Config: e.cfg, Stock: e.stock, Payments: spy, Bookings: e.bookings}).ServeHTTP(w, r)
	if w.Code != http.StatusOK || spy.body != " {\"a\": 1}\n" || spy.sig != "t=1,v1=sig" {
		t.Errorf("status %d body %q sig %q", w.Code, spy.body, spy.sig)
	}
}

type spyPay struct {
	*payments.Fake
	body, sig string
}

func (s *spyPay) Parse(p []byte, sig string) (payments.Event, error) {
	s.body, s.sig = string(p), sig
	return s.Fake.Parse(p, sig)
}

func TestWebhookCompletedSetupMode(t *testing.T) {
	e := newWebhookEnv()
	id, holdID := e.book(t, "far")
	if e.booking(t, id).Mode != bookings.ModeSetup {
		t.Fatal("expected setup mode")
	}
	e.event("evt_1", payments.EventCompleted, id)
	e.pay.ParseEvent.PaymentStatus = "no_payment_required"
	if w := e.hook("{}"); w.Code != http.StatusOK {
		t.Fatalf("status = %d", w.Code)
	}
	b := e.booking(t, id)
	if b.Status != bookings.StatusPendingReview || !b.CardSaved || b.SessionID != "cs_fake_"+id {
		t.Errorf("booking = %+v", b)
	}
	if got := e.holdStatus(t, holdID); got != stock.StatusConfirmed {
		t.Errorf("hold = %q", got)
	}
	// The booking still waits for the owner, so the customer is not told it is confirmed.
	if pendingConfirmations(t, e.queue) != 0 {
		t.Errorf("notifications = %d, want none for a booking in review", pendingConfirmations(t, e.queue))
	}
	// A repeat with a new event id (the retry path) changes nothing.
	e.event("evt_2", payments.EventCompleted, id)
	e.hook("{}")
	if pendingConfirmations(t, e.queue) != 0 {
		t.Errorf("notifications after repeat = %d", pendingConfirmations(t, e.queue))
	}
}

// A payment-mode session confirms only when paid. Setup mode has no payment, so it is not held to this.
func TestWebhookCompletedPaymentStatus(t *testing.T) {
	for _, status := range []string{"unpaid", "no_payment_required", ""} {
		e := newWebhookEnv()
		id, holdID := e.book(t, "near")
		e.event("evt_1", payments.EventCompleted, id)
		e.pay.ParseEvent.PaymentStatus = status
		if w := e.hook("{}"); w.Code != http.StatusOK {
			t.Fatalf("%q: status = %d", status, w.Code)
		}
		if got := e.booking(t, id).Status; got != bookings.StatusPendingPayment {
			t.Errorf("%q: status = %q, want unchanged", status, got)
		}
		if got := e.holdStatus(t, holdID); got != stock.StatusPending {
			t.Errorf("%q: hold = %q, want pending", status, got)
		}
		if pendingConfirmations(t, e.queue) != 0 {
			t.Errorf("%q: notified for an unpaid session", status)
		}
	}
	// The booking is confirmed once a later event says paid.
	e := newWebhookEnv()
	id, _ := e.book(t, "near")
	e.event("evt_1", payments.EventCompleted, id)
	e.pay.ParseEvent.PaymentStatus = "unpaid"
	e.hook("{}")
	e.event("evt_2", payments.EventCompleted, id)
	e.hook("{}")
	if got := e.booking(t, id).Status; got != bookings.StatusConfirmed {
		t.Errorf("status after paid = %q", got)
	}
}

func TestWebhookDuplicateEventIsNoop(t *testing.T) {
	e := newWebhookEnv()
	id, _ := e.book(t, "near")
	e.event("evt_1", payments.EventCompleted, id)
	e.hook("{}")
	// Put the booking back, so a second run would be visible.
	if err := e.bookings.SetStatus(context.Background(), id, bookings.StatusConfirmed, bookings.StatusPendingPayment); err != nil {
		t.Fatal(err)
	}
	if w := e.hook("{}"); w.Code != http.StatusOK {
		t.Fatalf("status = %d", w.Code)
	}
	if got := e.booking(t, id).Status; got != bookings.StatusPendingPayment {
		t.Errorf("duplicate was processed, status = %q", got)
	}
	if pendingConfirmations(t, e.queue) != 1 {
		t.Errorf("notifications = %d", pendingConfirmations(t, e.queue))
	}
}

func TestWebhookProcessingFailureIsNotMarked(t *testing.T) {
	e := newWebhookEnv()
	id, holdID := e.book(t, "near")
	e.event("evt_1", payments.EventCompleted, id)
	fb := &failBookings{Store: e.bookings, getErr: errors.New("ddb down")}
	e.bookings = fb
	if w := e.hook("{}"); w.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d", w.Code)
	}
	if has, _ := fb.HasEvent(context.Background(), "evt_1"); has {
		t.Error("a failed event was marked")
	}
	// Stripe retries: the same event now succeeds, since it was never marked.
	fb.getErr = nil
	if w := e.hook("{}"); w.Code != http.StatusOK {
		t.Fatalf("retry status = %d", w.Code)
	}
	if got := e.booking(t, id).Status; got != bookings.StatusConfirmed {
		t.Errorf("status after retry = %q", got)
	}
	if got := e.holdStatus(t, holdID); got != stock.StatusConfirmed {
		t.Errorf("hold = %q", got)
	}
	if has, _ := fb.HasEvent(context.Background(), "evt_1"); !has {
		t.Error("a handled event was not marked")
	}
}

// A delivery cut off after the hold was confirmed, before the booking was: the retry must finish the job.
func TestWebhookCrashMidProcessingIsReprocessed(t *testing.T) {
	e := newWebhookEnv()
	id, holdID := e.book(t, "near")
	e.event("evt_1", payments.EventCompleted, id)
	fb := &failBookings{Store: e.bookings, setStatusErr: errors.New("lambda killed")}
	e.bookings = fb
	if w := e.hook("{}"); w.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d", w.Code)
	}
	if got := e.holdStatus(t, holdID); got != stock.StatusConfirmed {
		t.Fatalf("hold = %q, want the partial work done", got)
	}
	if got := e.booking(t, id).Status; got != bookings.StatusPendingPayment {
		t.Fatalf("status = %q", got)
	}
	fb.setStatusErr = nil
	if w := e.hook("{}"); w.Code != http.StatusOK {
		t.Fatalf("retry status = %d", w.Code)
	}
	if got := e.booking(t, id).Status; got != bookings.StatusConfirmed {
		t.Errorf("status after retry = %q, want confirmed", got)
	}
	if pendingConfirmations(t, e.queue) != 1 {
		t.Errorf("notifications = %d", pendingConfirmations(t, e.queue))
	}
}

func TestWebhookMarkFailureRetries(t *testing.T) {
	e := newWebhookEnv()
	id, _ := e.book(t, "near")
	e.event("evt_1", payments.EventCompleted, id)
	fb := &failBookings{Store: e.bookings, markEventErr: errBoom}
	e.bookings = fb
	if w := e.hook("{}"); w.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d", w.Code)
	}
	fb.markEventErr = nil
	if w := e.hook("{}"); w.Code != http.StatusOK {
		t.Fatalf("retry status = %d", w.Code)
	}
	if got := e.booking(t, id).Status; got != bookings.StatusConfirmed {
		t.Errorf("status = %q", got)
	}
	if pendingConfirmations(t, e.queue) != 1 {
		t.Errorf("notifications = %d, want the repeat to be a no-op", pendingConfirmations(t, e.queue))
	}
}

func TestWebhookMarkerReadFailure(t *testing.T) {
	e := newWebhookEnv()
	id, _ := e.book(t, "near")
	e.event("evt_1", payments.EventCompleted, id)
	e.bookings = &failBookings{Store: e.bookings, hasEventErr: errBoom}
	if w := e.hook("{}"); w.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d", w.Code)
	}
}

func TestWebhookHoldFailureRetries(t *testing.T) {
	e := newWebhookEnv()
	id, _ := e.book(t, "near")
	e.event("evt_1", payments.EventCompleted, id)
	boom := &failStore{Store: e.stock, confirmErr: errors.New("ddb down")}
	e.stock = boom
	if w := e.hook("{}"); w.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d", w.Code)
	}
	if got := e.booking(t, id).Status; got != bookings.StatusPendingPayment {
		t.Errorf("status = %q", got)
	}
	boom.confirmErr = nil
	if w := e.hook("{}"); w.Code != http.StatusOK {
		t.Fatalf("retry status = %d", w.Code)
	}
	if got := e.booking(t, id).Status; got != bookings.StatusConfirmed {
		t.Errorf("status after retry = %q", got)
	}
}

func TestWebhookSweptHoldNeedsAttention(t *testing.T) {
	e := newWebhookEnv()
	id, holdID := e.book(t, "near")
	if err := e.stock.ReleaseForBooking(context.Background(), holdID, id); err != nil {
		t.Fatal(err)
	}
	e.event("evt_1", payments.EventCompleted, id)
	if w := e.hook("{}"); w.Code != http.StatusOK {
		t.Fatalf("status = %d", w.Code)
	}
	if got := e.booking(t, id).Status; got != bookings.StatusNeedsAttention {
		t.Errorf("status = %q", got)
	}
	if pendingConfirmations(t, e.queue) != 0 {
		t.Errorf("notified for a booking that needs attention")
	}
}

func TestWebhookExpiredUnsweptHoldNeedsAttention(t *testing.T) {
	e := newWebhookEnv()
	id, holdID := e.book(t, "near")
	if err := e.stock.Extend(context.Background(), holdID, time.Now().Add(-time.Minute)); err != nil {
		t.Fatal(err)
	}
	e.event("evt_late", payments.EventCompleted, id)
	if w := e.hook("{}"); w.Code != http.StatusOK {
		t.Fatalf("status = %d", w.Code)
	}
	if b := e.booking(t, id); b.Status != bookings.StatusNeedsAttention {
		t.Errorf("status = %q", b.Status)
	}
	if got := e.holdStatus(t, holdID); got != stock.StatusPending || pendingConfirmations(t, e.queue) != 0 {
		t.Errorf("hold = %q, notifications = %d", got, pendingConfirmations(t, e.queue))
	}
}

func TestWebhookExpired(t *testing.T) {
	for _, dropoff := range []string{"near", "far"} {
		e := newWebhookEnv()
		id, holdID := e.book(t, dropoff)
		e.expiredEvent(t, "evt_1", id)
		if w := e.hook("{}"); w.Code != http.StatusOK {
			t.Fatalf("%s: status = %d", dropoff, w.Code)
		}
		if got := e.booking(t, id).Status; got != bookings.StatusExpired {
			t.Errorf("%s: status = %q", dropoff, got)
		}
		if got := e.holdStatus(t, holdID); got != stock.StatusReleased {
			t.Errorf("%s: hold = %q", dropoff, got)
		}
	}
}

func TestWebhookExpiredAfterConfirmedIsNoop(t *testing.T) {
	e := newWebhookEnv()
	id, holdID := e.book(t, "near")
	e.event("evt_1", payments.EventCompleted, id)
	e.hook("{}")
	e.expiredEvent(t, "evt_2", id)
	if w := e.hook("{}"); w.Code != http.StatusOK {
		t.Fatalf("status = %d", w.Code)
	}
	if got := e.booking(t, id).Status; got != bookings.StatusConfirmed {
		t.Errorf("status = %q", got)
	}
	if got := e.holdStatus(t, holdID); got != stock.StatusConfirmed {
		t.Errorf("hold = %q", got)
	}
}

func TestWebhookRejections(t *testing.T) {
	e := newWebhookEnv()
	id, _ := e.book(t, "near")

	e.pay.ParseErr = payments.ErrInvalidSignature
	if w := e.hook("{}"); w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "invalid_signature") {
		t.Errorf("bad signature: %d %s", w.Code, w.Body)
	}
	e.pay.ParseErr = payments.ErrIgnored
	if w := e.hook("{}"); w.Code != http.StatusOK {
		t.Errorf("ignored: %d", w.Code)
	}
	if got := e.booking(t, id).Status; got != bookings.StatusPendingPayment {
		t.Errorf("status = %q", got)
	}

	// Unknown and malformed booking ids are acknowledged, not retried.
	for i, bid := range []string{"ffffffffffffffffffffffffffffffff", "not-an-id", ""} {
		e.event("evt_u"+string(rune('a'+i)), payments.EventCompleted, bid)
		if w := e.hook("{}"); w.Code != http.StatusOK {
			t.Errorf("unknown booking %q: %d", bid, w.Code)
		}
	}

	big := strings.Repeat("x", maxWebhookBody+1)
	e.event("evt_big", payments.EventCompleted, id)
	if w := e.hook(big); w.Code != http.StatusRequestEntityTooLarge {
		t.Errorf("oversize: %d", w.Code)
	}
	if got := e.booking(t, id).Status; got != bookings.StatusPendingPayment {
		t.Errorf("oversize processed, status = %q", got)
	}
}

func TestWebhookUnavailable(t *testing.T) {
	e := newWebhookEnv()
	for name, h := range map[string]http.Handler{
		"nil payments": NewRouter(RouterDeps{Config: e.cfg, Stock: e.stock, Bookings: e.bookings}),
		"nil bookings": NewRouter(RouterDeps{Config: e.cfg, Stock: e.stock, Payments: e.pay}),
		"nil holds":    NewRouter(RouterDeps{Config: e.cfg, Payments: e.pay, Bookings: e.bookings}),
	} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/api/stripe/webhook", strings.NewReader("{}")))
		if w.Code != http.StatusServiceUnavailable || !strings.Contains(w.Body.String(), "payments_unavailable") {
			t.Errorf("%s: %d %s", name, w.Code, w.Body)
		}
	}
}

func TestWebhookDoesNotLogPersonalData(t *testing.T) {
	buf := requestLogBuffer(t)

	e := newWebhookEnv()
	id, holdID := e.book(t, "near")
	// Use the real no-op notifier, a swept hold, an unknown booking and a failure.
	h := func(rt http.Handler) string {
		w := httptest.NewRecorder()
		rt.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/api/stripe/webhook", strings.NewReader("{}")))
		return w.Header().Get("X-Request-Id")
	}
	_ = e.stock.ReleaseForBooking(context.Background(), holdID, id)
	e.event("evt_1", payments.EventCompleted, id)
	lateRequest := h(NewRouter(RouterDeps{Config: e.cfg, Stock: e.stock, Payments: e.pay, Bookings: e.bookings}))
	e.event("evt_2", payments.EventCompleted, "ffffffffffffffffffffffffffffffff")
	h(NewRouter(RouterDeps{Config: e.cfg, Stock: e.stock, Payments: e.pay, Bookings: e.bookings}))
	e.event("evt_3", payments.EventCompleted, id)
	failRequest := h(NewRouter(RouterDeps{
		Config:   e.cfg,
		Stock:    e.stock,
		Payments: e.pay,
		Bookings: &failBookings{Store: e.bookings, getErr: errors.New("pat@example.com 1 Near St")},
	}))
	// A successful confirmation through the webhook.
	id2, _ := e.book(t, "near")
	e.event("evt_4", payments.EventCompleted, id2)
	confirmedRequest := h(NewRouter(RouterDeps{Config: e.cfg, Stock: e.stock, Payments: e.pay, Bookings: e.bookings}))

	log := buf.String()
	for _, secret := range []string{"pat@example.com", "Pat Doe", "5135550100", "1 Near St", holdID, id, id2, "evt_", "cs_live_1"} {
		if strings.Contains(log, secret) {
			t.Errorf("log leaks %q:\n%s", secret, log)
		}
	}
	for _, kind := range []string{"hold_not_pending", "unknown_booking"} {
		if !strings.Contains(log, kind) {
			t.Errorf("log missing kind %q:\n%s", kind, log)
		}
	}
	records := readRequestLogs(t, buf)
	for _, want := range []struct{ request, event, operation, outcome string }{
		{lateRequest, "stock.hold", "confirm", "hold_not_pending"},
		{failRequest, "payment.webhook", "process", "failed"},
		{confirmedRequest, "booking.transition", "confirm", "confirmed"},
		{confirmedRequest, "payment.webhook", "delivery", "processed"},
	} {
		found := false
		for _, record := range records {
			if record["request_id"] == want.request && record["event"] == want.event &&
				record["operation"] == want.operation && record["outcome"] == want.outcome {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("missing request event %+v", want)
		}
	}

}

// moveTo is a beforeSetStatus hook: another delivery gets there first, once.
func (e *webhookEnv) moveTo(t *testing.T, id, from, to string) func() {
	store := e.bookings // the store as it is now, not the wrapper it is about to go into
	done := false
	return func() {
		if done {
			return
		}
		done = true
		if err := store.SetStatus(context.Background(), id, from, to); err != nil {
			t.Error(err)
		}
	}
}

// Paid for a booking that is no longer waiting, while the hold is still pending: the owner decides.
func TestWebhookCompletedAfterBookingLeftItsStatus(t *testing.T) {
	cases := []struct {
		name, dropoff, to string
	}{
		{"payment expired", "near", bookings.StatusExpired},
		{"payment failed", "near", bookings.StatusFailed},
		{"setup expired", "far", bookings.StatusExpired},
		{"setup failed", "far", bookings.StatusFailed},
	}
	for _, c := range cases {
		e := newWebhookEnv()
		id, holdID := e.book(t, c.dropoff)
		from := e.booking(t, id).Status
		if err := e.bookings.SetStatus(context.Background(), id, from, c.to); err != nil {
			t.Fatal(err)
		}
		e.event("evt_1", payments.EventCompleted, id)
		if w := e.hook("{}"); w.Code != http.StatusOK {
			t.Fatalf("%s: status = %d", c.name, w.Code)
		}
		b := e.booking(t, id)
		if b.Status != bookings.StatusNeedsAttention || b.CardSaved {
			t.Errorf("%s: booking = %+v", c.name, b)
		}
		if pendingConfirmations(t, e.queue) != 0 {
			t.Errorf("%s: notified", c.name)
		}
		// The hold was confirmed before the status check, so the dates stay taken for the owner to sort out.
		if got := e.holdStatus(t, holdID); got != stock.StatusConfirmed {
			t.Errorf("%s: hold = %q", c.name, got)
		}
	}
}

func TestWebhookConcurrentMoveDuringSetStatus(t *testing.T) {
	// The other delivery confirmed it: this one is a no-op and does not notify again.
	e := newWebhookEnv()
	id, _ := e.book(t, "near")
	e.event("evt_1", payments.EventCompleted, id)
	e.bookings = &failBookings{Store: e.bookings, beforeSetStatus: e.moveTo(t, id, bookings.StatusPendingPayment, bookings.StatusConfirmed)}
	if w := e.hook("{}"); w.Code != http.StatusOK {
		t.Fatalf("status = %d", w.Code)
	}
	if got := e.booking(t, id).Status; got != bookings.StatusConfirmed {
		t.Errorf("status = %q", got)
	}
	if pendingConfirmations(t, e.queue) != 0 {
		t.Errorf("notifications = %d, the winning delivery notifies, not this one", pendingConfirmations(t, e.queue))
	}

	// It expired instead: paid after expiry.
	e = newWebhookEnv()
	id, _ = e.book(t, "near")
	e.event("evt_1", payments.EventCompleted, id)
	e.bookings = &failBookings{Store: e.bookings, beforeSetStatus: e.moveTo(t, id, bookings.StatusPendingPayment, bookings.StatusExpired)}
	if w := e.hook("{}"); w.Code != http.StatusOK {
		t.Fatalf("status = %d", w.Code)
	}
	if got := e.booking(t, id).Status; got != bookings.StatusNeedsAttention {
		t.Errorf("status = %q", got)
	}
	if pendingConfirmations(t, e.queue) != 0 {
		t.Errorf("notified for a booking that needs attention")
	}
}

// A setup-mode booking that saved its card is in review: a late expired event must not undo it.
func TestWebhookExpiredAfterCardSavedIsNoop(t *testing.T) {
	e := newWebhookEnv()
	id, holdID := e.book(t, "far")
	e.event("evt_1", payments.EventCompleted, id)
	e.hook("{}")
	e.expiredEvent(t, "evt_2", id)
	if w := e.hook("{}"); w.Code != http.StatusOK {
		t.Fatalf("status = %d", w.Code)
	}
	b := e.booking(t, id)
	if b.Status != bookings.StatusPendingReview || !b.CardSaved {
		t.Errorf("booking = %+v", b)
	}
	if got := e.holdStatus(t, holdID); got != stock.StatusConfirmed {
		t.Errorf("hold = %q", got)
	}
}

func TestWebhookSetSessionFailureRetriesWithoutMarker(t *testing.T) {
	e := newWebhookEnv()
	id, _ := e.book(t, "near")
	if err := e.bookings.SetSession(context.Background(), id, "", ""); err != nil {
		t.Fatal(err)
	}
	e.event("evt_1", payments.EventCompleted, id)
	fb := &failBookings{Store: e.bookings, setSessionErr: errBoom}
	e.bookings = fb
	if w := e.hook("{}"); w.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d", w.Code)
	}
	if has, _ := fb.HasEvent(context.Background(), "evt_1"); has {
		t.Error("a failed event was marked")
	}
	fb.setSessionErr = nil
	if w := e.hook("{}"); w.Code != http.StatusOK {
		t.Fatalf("retry status = %d", w.Code)
	}
	if b := e.booking(t, id); b.Status != bookings.StatusConfirmed || b.SessionID != "cs_live_1" {
		t.Errorf("booking = %+v", b)
	}
}

func TestWebhookExpiredReleaseFailure(t *testing.T) {
	e := newWebhookEnv()
	id, holdID := e.book(t, "near")
	e.expiredEvent(t, "evt_1", id)
	fs := &failStore{Store: e.stock, releaseErr: errBoom}
	e.stock = fs
	if w := e.hook("{}"); w.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d", w.Code)
	}
	if has, _ := e.bookings.HasEvent(context.Background(), "evt_1"); has {
		t.Error("a failed event was marked")
	}
	fs.releaseErr = nil
	if w := e.hook("{}"); w.Code != http.StatusOK {
		t.Fatalf("retry status = %d", w.Code)
	}
	if got := e.holdStatus(t, holdID); got != stock.StatusReleased {
		t.Errorf("hold = %q", got)
	}
	if got := e.booking(t, id).Status; got != bookings.StatusExpired {
		t.Errorf("status = %q", got)
	}
}

// The first booking failed and a second took over the hold. The first one's session expiring must not release the
// hold the second one is paying for.
func TestWebhookExpiredLeavesAnotherBookingsHold(t *testing.T) {
	e := newWebhookEnv()
	e.pay.CreateErr = definiteStripeErr()
	holdID, _ := e.hold(t)
	if w := e.do(http.MethodPost, "/api/bookings", bookBody(holdID, "near", "near", goodContact, "")); w.Code != http.StatusBadGateway {
		t.Fatalf("first booking: %d %s", w.Code, w.Body)
	}
	first := e.pay.Inputs()[0].BookingID
	e.pay.CreateErr = nil
	w := e.do(http.MethodPost, "/api/bookings", bookBody(holdID, "near", "near", goodContact, ""))
	if w.Code != http.StatusCreated {
		t.Fatalf("second booking: %d %s", w.Code, w.Body)
	}
	var second bookingResp
	_ = json.Unmarshal(w.Body.Bytes(), &second)

	e.expiredEvent(t, "evt_1", first)
	if w := e.hook("{}"); w.Code != http.StatusOK {
		t.Fatalf("status = %d", w.Code)
	}
	if got := e.holdStatus(t, holdID); got != stock.StatusPending {
		t.Errorf("hold = %q, the live booking's hold was released", got)
	}
	if got := e.booking(t, first).Status; got != bookings.StatusFailed {
		t.Errorf("first status = %q", got)
	}
	if got := e.booking(t, second.BookingID).Status; got != bookings.StatusPendingPayment {
		t.Errorf("second status = %q", got)
	}

	// Its own session expiring does release it.
	e.expiredEvent(t, "evt_2", second.BookingID)
	e.hook("{}")
	if got := e.holdStatus(t, holdID); got != stock.StatusReleased {
		t.Errorf("hold = %q", got)
	}
}

// A late paid event for the failed predecessor, after a replacement claimed the hold, must change nothing.
func TestWebhookLateCompletionOfPredecessorChangesNothing(t *testing.T) {
	e := newWebhookEnv()
	e.pay.CreateErr = definiteStripeErr()
	holdID, _ := e.hold(t)
	if w := e.do(http.MethodPost, "/api/bookings", bookBody(holdID, "near", "near", goodContact, "")); w.Code != http.StatusBadGateway {
		t.Fatalf("first booking: %d %s", w.Code, w.Body)
	}
	first := e.pay.Inputs()[0].BookingID
	e.pay.CreateErr = nil
	w := e.do(http.MethodPost, "/api/bookings", bookBody(holdID, "near", "near", goodContact, ""))
	if w.Code != http.StatusCreated {
		t.Fatalf("second booking: %d %s", w.Code, w.Body)
	}
	var second bookingResp
	_ = json.Unmarshal(w.Body.Bytes(), &second)

	e.event("evt_late", payments.EventCompleted, first)
	if w := e.hook("{}"); w.Code != http.StatusOK {
		t.Fatalf("status = %d", w.Code)
	}
	if got := e.holdStatus(t, holdID); got != stock.StatusPending {
		t.Errorf("hold = %q, the replacement's hold was confirmed", got)
	}
	if got := e.booking(t, first).Status; got != bookings.StatusFailed {
		t.Errorf("first status = %q", got)
	}
	if got := e.booking(t, second.BookingID).Status; got != bookings.StatusPendingPayment {
		t.Errorf("second status = %q", got)
	}
}

func TestWebhookStoresPaymentIds(t *testing.T) {
	e := newWebhookEnv()
	id, _ := e.book(t, "near")
	e.event("evt_1", payments.EventCompleted, id)
	e.pay.ParseEvent.Mode, e.pay.ParseEvent.PaymentIntentID, e.pay.ParseEvent.CustomerID = "payment", "pi_1", "cus_1"
	if w := e.hook("{}"); w.Code != http.StatusOK {
		t.Fatalf("status = %d", w.Code)
	}
	b := e.booking(t, id)
	if b.Status != bookings.StatusConfirmed || b.DepositPaymentIntentID != "pi_1" || b.StripeCustomerID != "cus_1" || b.DepositPaidAt == "" || b.PaymentMethodID != "pm_fake_pi_1" {
		t.Errorf("booking = %+v", b)
	}
	// A new event for the same session (the retry path) changes nothing and notifies once.
	e.pay.ParseEvent.ID = "evt_2"
	e.hook("{}")
	if pendingConfirmations(t, e.queue) != 1 || e.booking(t, id).DepositPaymentIntentID != "pi_1" {
		t.Errorf("notifications = %d, booking = %+v", pendingConfirmations(t, e.queue), e.booking(t, id))
	}
}

func TestWebhookStoresSetupIds(t *testing.T) {
	e := newWebhookEnv()
	id, _ := e.book(t, "far")
	e.event("evt_1", payments.EventCompleted, id)
	e.pay.ParseEvent.PaymentStatus, e.pay.ParseEvent.Mode = "no_payment_required", "setup"
	e.pay.ParseEvent.CustomerID, e.pay.ParseEvent.SetupIntentID = "cus_1", "seti_1"

	// The payment method read fails: nothing is marked done, so Stripe retries.
	e.pay.SetupPMErr = errors.New("stripe is down")
	if w := e.hook("{}"); w.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d", w.Code)
	}
	if b := e.booking(t, id); b.CardSaved || b.PaymentMethodID != "" {
		t.Fatalf("booking = %+v", b)
	}
	e.pay.SetupPMErr = nil
	if w := e.hook("{}"); w.Code != http.StatusOK {
		t.Fatalf("retry status = %d", w.Code)
	}
	b := e.booking(t, id)
	if !b.CardSaved || b.Status != bookings.StatusPendingReview || b.StripeCustomerID != "cus_1" || b.PaymentMethodID != "pm_fake_seti_1" || b.DepositPaymentIntentID != "" {
		t.Errorf("booking = %+v", b)
	}
	// A duplicate delivery is a no-op.
	if w := e.hook("{}"); w.Code != http.StatusOK {
		t.Fatalf("duplicate status = %d", w.Code)
	}
}

// awaitingBooking is a setup booking whose card was saved and whose owner approved it into a pay link.
func (e *webhookEnv) awaitingBooking(t *testing.T) string {
	t.Helper()
	id, _ := e.book(t, "far")
	e.event("evt_setup", payments.EventCompleted, id)
	e.pay.ParseEvent.PaymentStatus, e.pay.ParseEvent.Mode = "no_payment_required", "setup"
	e.pay.ParseEvent.CustomerID, e.pay.ParseEvent.SetupIntentID = "cus_setup", "seti_1"
	if w := e.hook("{}"); w.Code != http.StatusOK {
		t.Fatalf("setup status = %d", w.Code)
	}
	err := e.bookings.Apply(context.Background(), id, bookings.Transition{
		From: bookings.StatusPendingReview, To: bookings.StatusAwaitingPayment,
		Entry: bookings.HistoryEntry{Action: "approved_pay_link"}, Payment: &bookings.PaymentFields{CheckoutURL: "https://pay.test/x"},
	})
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func TestWebhookConfirmsAnAwaitingPaymentBooking(t *testing.T) {
	e := newWebhookEnv()
	id := e.awaitingBooking(t)

	// A redelivered setup event must not confirm it.
	e.event("evt_setup2", payments.EventCompleted, id)
	e.pay.ParseEvent.PaymentStatus, e.pay.ParseEvent.Mode = "no_payment_required", "setup"
	if w := e.hook("{}"); w.Code != http.StatusOK || e.booking(t, id).Status != bookings.StatusAwaitingPayment {
		t.Fatalf("a setup event moved the booking: %d %+v", w.Code, e.booking(t, id))
	}
	// Neither does an unpaid payment session.
	e.event("evt_unpaid", payments.EventCompleted, id)
	e.pay.ParseEvent.PaymentStatus, e.pay.ParseEvent.Mode = "unpaid", "payment"
	e.hook("{}")
	if e.booking(t, id).Status != bookings.StatusAwaitingPayment || pendingConfirmations(t, e.queue) != 0 {
		t.Fatal("an unpaid session confirmed the booking")
	}

	e.event("evt_paid", payments.EventCompleted, id)
	e.pay.ParseEvent.Mode, e.pay.ParseEvent.PaymentIntentID, e.pay.ParseEvent.CustomerID = "payment", "pi_paid", "cus_pay"
	if w := e.hook("{}"); w.Code != http.StatusOK {
		t.Fatalf("status = %d", w.Code)
	}
	b := e.booking(t, id)
	if b.Status != bookings.StatusConfirmed || b.DepositPaymentIntentID != "pi_paid" || b.StripeCustomerID != "cus_pay" || b.DepositPaidAt == "" || b.PaymentMethodID != "pm_fake_pi_paid" {
		t.Errorf("booking = %+v", b)
	}
	if pendingConfirmations(t, e.queue) != 1 || b.History[len(b.History)-1].Action != "paid" {
		t.Errorf("notifications = %d, history = %+v", pendingConfirmations(t, e.queue), b.History)
	}
	if items := scheduleFor(t, e.bookings, id); len(items) != 2 || items[0].Status != bookings.StatusConfirmed {
		t.Errorf("schedule = %+v", items)
	}
	// Redelivery (same event, then a fresh one): nothing changes and nobody is told twice.
	e.hook("{}")
	e.pay.ParseEvent.ID = "evt_paid2"
	e.hook("{}")
	if pendingConfirmations(t, e.queue) != 1 || len(e.booking(t, id).History) != len(b.History) {
		t.Errorf("notifications = %d, history = %d", pendingConfirmations(t, e.queue), len(e.booking(t, id).History))
	}
}

// A pay link paid after the owner cancelled is refunded automatically, with its own key.
func TestWebhookPaymentAfterCancelIsRefunded(t *testing.T) {
	e := newWebhookEnv()
	id := e.awaitingBooking(t)
	if err := e.bookings.Apply(context.Background(), id, bookings.Transition{
		From: bookings.StatusAwaitingPayment, To: bookings.StatusCancelled, Entry: bookings.HistoryEntry{Action: "cancelled"},
	}); err != nil {
		t.Fatal(err)
	}
	e.event("evt_paid", payments.EventCompleted, id)
	e.pay.ParseEvent.Mode, e.pay.ParseEvent.PaymentIntentID = "payment", "pi_late"

	// The refund fails: flagged, so POST /refund can retry; the delivery is acknowledged.
	e.pay.RefundErr = &stripe.Error{HTTPStatusCode: 400}
	if w := e.hook("{}"); w.Code != http.StatusOK {
		t.Fatalf("status = %d", w.Code)
	}
	b := e.booking(t, id)
	if b.Status != bookings.StatusCancelled || b.DepositPaymentIntentID != "pi_late" || !b.DepositRefundFailed || pendingConfirmations(t, e.queue) != 0 ||
		b.History[len(b.History)-1].Action != "refund_failed" {
		t.Fatalf("booking = %+v", b)
	}
	// A redelivery does not refund again while the flag is set.
	e.pay.RefundErr = nil
	e.pay.ParseEvent.ID = "evt_paid2"
	e.hook("{}")
	if len(e.pay.Refunds()) != 1 {
		t.Fatalf("refunds = %+v", e.pay.Refunds())
	}

	// The non-failing automatic refund path: a late payment is refunded once and redeliveries are no-ops.
	e2 := newWebhookEnv()
	id2 := e2.awaitingBooking(t)
	if err := e2.bookings.Apply(context.Background(), id2, bookings.Transition{
		From: bookings.StatusAwaitingPayment, To: bookings.StatusCancelled, Entry: bookings.HistoryEntry{Action: "cancelled"},
	}); err != nil {
		t.Fatal(err)
	}
	e2.event("evt_paid", payments.EventCompleted, id2)
	e2.pay.ParseEvent.Mode, e2.pay.ParseEvent.PaymentIntentID = "payment", "pi_late"
	if w := e2.hook("{}"); w.Code != http.StatusOK {
		t.Fatalf("status = %d", w.Code)
	}
	b = e2.booking(t, id2)
	rs := e2.pay.Refunds()
	if len(rs) != 1 || rs[0].IdempotencyKey != "refund:"+id2+":late" || rs[0].PaymentIntentID != "pi_late" {
		t.Fatalf("refunds = %+v", rs)
	}
	if b.DepositRefundID == "" || b.DepositRefundedAt == "" || b.DepositRefundFailed || b.DepositPaymentIntentID != "pi_late" || b.History[len(b.History)-1].Action != "refunded_late" || pendingConfirmations(t, e2.queue) != 0 {
		t.Errorf("booking = %+v", b)
	}
	e2.pay.ParseEvent.ID = "evt_paid2"
	e2.hook("{}")
	if len(e2.pay.Refunds()) != 1 {
		t.Error("a redelivery refunded again")
	}
}

// A deposit kept at cancel is not refunded because an old payment event is redelivered.
func TestWebhookRedeliveryAfterCancelKeepsAKeptDeposit(t *testing.T) {
	e := newWebhookEnv()
	id, _ := e.book(t, "near")
	e.event("evt_1", payments.EventCompleted, id)
	e.pay.ParseEvent.Mode, e.pay.ParseEvent.PaymentIntentID = "payment", "pi_1"
	e.hook("{}")
	if err := e.bookings.Apply(context.Background(), id, bookings.Transition{
		From: bookings.StatusConfirmed, To: bookings.StatusCancelled, Entry: bookings.HistoryEntry{Action: "cancelled"},
	}); err != nil {
		t.Fatal(err)
	}
	e.pay.ParseEvent.ID = "evt_2"
	e.hook("{}")
	if len(e.pay.Refunds()) != 0 {
		t.Error("a kept deposit was refunded")
	}

	// Same for a pay-link booking that was paid before cancel with refund=false.
	e2 := newWebhookEnv()
	id2 := e2.awaitingBooking(t)
	e2.event("evt_paid", payments.EventCompleted, id2)
	e2.pay.ParseEvent.Mode, e2.pay.ParseEvent.PaymentIntentID = "payment", "pi_link"
	if w := e2.hook("{}"); w.Code != http.StatusOK {
		t.Fatalf("status = %d", w.Code)
	}
	if err := e2.bookings.Apply(context.Background(), id2, bookings.Transition{
		From: bookings.StatusConfirmed, To: bookings.StatusCancelled, Entry: bookings.HistoryEntry{Action: "cancelled"},
	}); err != nil {
		t.Fatal(err)
	}
	e2.pay.ParseEvent.ID = "evt_paid2"
	e2.hook("{}")
	if len(e2.pay.Refunds()) != 0 {
		t.Error("a kept pay-link deposit was refunded")
	}
}

func TestWebhookPaymentMethodReadFailureRetries(t *testing.T) {
	e := newWebhookEnv()
	id, _ := e.book(t, "near")
	e.event("evt_1", payments.EventCompleted, id)
	e.pay.ParseEvent.Mode, e.pay.ParseEvent.PaymentIntentID = "payment", "pi_1"
	e.pay.IntentPMErr = errors.New("down")
	if w := e.hook("{}"); w.Code != http.StatusInternalServerError || e.booking(t, id).Status != bookings.StatusPendingPayment {
		t.Fatalf("status = %d", w.Code)
	}
	e.pay.IntentPMErr = nil
	if w := e.hook("{}"); w.Code != http.StatusOK || e.booking(t, id).PaymentMethodID != "pm_fake_pi_1" {
		t.Fatalf("retry = %d, %+v", w.Code, e.booking(t, id))
	}
}

// cancelOnApply cancels the booking just before the webhook's write, as the owner could between its read and write.
type cancelOnApply struct {
	bookings.Store
	done bool
}

func (c *cancelOnApply) Apply(ctx context.Context, id string, t bookings.Transition) error {
	if !c.done && t.To == bookings.StatusConfirmed {
		c.done = true
		if err := c.Store.Apply(ctx, id, bookings.Transition{From: t.From, To: bookings.StatusCancelled, Entry: bookings.HistoryEntry{Action: "cancelled"}}); err != nil {
			return err
		}
	}
	return c.Store.Apply(ctx, id, t)
}

func TestWebhookPaidWhileTheOwnerCancelsIsRefunded(t *testing.T) {
	e := newWebhookEnv()
	id := e.awaitingBooking(t)
	e.bookings = &cancelOnApply{Store: e.bookings}
	e.event("evt_paid", payments.EventCompleted, id)
	e.pay.ParseEvent.Mode, e.pay.ParseEvent.PaymentIntentID = "payment", "pi_race"
	if w := e.hook("{}"); w.Code != http.StatusOK {
		t.Fatalf("status = %d", w.Code)
	}
	b := e.booking(t, id)
	rs := e.pay.Refunds()
	if b.Status != bookings.StatusCancelled || b.DepositRefundID == "" || b.DepositPaymentIntentID != "pi_race" || len(rs) != 1 || rs[0].IdempotencyKey != "refund:"+id+":late" || pendingConfirmations(t, e.queue) != 0 {
		t.Errorf("booking = %+v, refunds %v", b, rs)
	}
}

// A second paid session on a booking that already has its deposit is refunded, once.
func TestWebhookSecondPaymentIsRefunded(t *testing.T) {
	e := newWebhookEnv()
	id, _ := e.book(t, "near")
	e.event("evt_1", payments.EventCompleted, id)
	e.pay.ParseEvent.Mode, e.pay.ParseEvent.PaymentIntentID = "payment", "pi_first"
	e.hook("{}")

	e.event("evt_2", payments.EventCompleted, id)
	e.pay.ParseEvent.Mode, e.pay.ParseEvent.PaymentIntentID = "payment", "pi_second"
	if w := e.hook("{}"); w.Code != http.StatusOK {
		t.Fatalf("status = %d", w.Code)
	}
	rs := e.pay.Refunds()
	b := e.booking(t, id)
	if len(rs) != 1 || rs[0].IdempotencyKey != "refund:"+id+":dup:pi_second" || rs[0].PaymentIntentID != "pi_second" {
		t.Fatalf("refunds = %+v", rs)
	}
	last := b.History[len(b.History)-1]
	if b.Status != bookings.StatusConfirmed || b.DepositPaymentIntentID != "pi_first" || b.DepositRefundID != "" || last.Action != "refunded_duplicate" || b.DepositRefundFailed {
		t.Errorf("booking = %+v", b)
	}
	// Redelivery of the second event under a new id refunds nothing more; the first payment's own events are not duplicates.
	e.pay.ParseEvent.ID = "evt_3"
	e.hook("{}")
	e.event("evt_4", payments.EventCompleted, id)
	e.pay.ParseEvent.Mode, e.pay.ParseEvent.PaymentIntentID = "payment", "pi_first"
	e.hook("{}")
	if len(e.pay.Refunds()) != 1 {
		t.Errorf("refunds = %+v", e.pay.Refunds())
	}

	// A refund the API refuses fails the delivery, so Stripe redelivers it. It is no longer flagged on the booking, and
	// the redelivery refunds once.
	e.pay.RefundErr = errors.New("down")
	e.event("evt_5", payments.EventCompleted, id)
	e.pay.ParseEvent.Mode, e.pay.ParseEvent.PaymentIntentID = "payment", "pi_third"
	if w := e.hook("{}"); w.Code != http.StatusInternalServerError {
		t.Fatalf("failed refund status = %d, want 500", w.Code)
	}
	if has, _ := e.bookings.HasEvent(context.Background(), "evt_5"); has {
		t.Error("an event whose refund failed was marked handled")
	}
	if b := e.booking(t, id); b.DepositRefundFailed || b.History[len(b.History)-1].Action != "refunded_duplicate" {
		t.Errorf("booking = %+v", b)
	}
	e.pay.RefundErr = nil
	if w := e.hook("{}"); w.Code != http.StatusOK {
		t.Fatalf("redelivery status = %d", w.Code)
	}
	if w := e.hook("{}"); w.Code != http.StatusOK {
		t.Fatalf("second redelivery status = %d", w.Code)
	}
	var thirds int
	for _, r := range e.pay.Refunds() {
		if r.PaymentIntentID == "pi_third" && r.IdempotencyKey == "refund:"+id+":dup:pi_third" {
			thirds++
		}
	}
	// One failed attempt, one success; the marked event is not processed again.
	if thirds != 2 || e.pay.CreatedRefunds() != 2 {
		t.Errorf("third refunds = %d, created = %d", thirds, e.pay.CreatedRefunds())
	}
}

// A write that stays conflicted after the store's retries must not be acknowledged: Stripe redelivers the event, and the
// event is not marked handled.
func TestWebhookWriteConflictIsRetried(t *testing.T) {
	t.Run("set status", func(t *testing.T) {
		e := newWebhookEnv()
		id, _ := e.book(t, "near")
		e.event("evt_1", payments.EventCompleted, id)
		fb := &failBookings{Store: e.bookings, setStatusErr: bookings.ErrWriteConflict}
		e.bookings = fb
		if w := e.hook("{}"); w.Code < 500 {
			t.Fatalf("status = %d, want a 5xx so Stripe retries", w.Code)
		}
		if has, _ := fb.HasEvent(context.Background(), "evt_1"); has {
			t.Error("a conflicted event was marked")
		}
		fb.setStatusErr = nil
		if w := e.hook("{}"); w.Code != http.StatusOK || e.booking(t, id).Status != bookings.StatusConfirmed {
			t.Fatalf("retry = %d, status %q", w.Code, e.booking(t, id).Status)
		}
	})
	t.Run("apply", func(t *testing.T) {
		e := newWebhookEnv()
		id := e.awaitingBooking(t)
		e.bookings = &applyConflict{Store: e.bookings}
		e.event("evt_paid", payments.EventCompleted, id)
		e.pay.ParseEvent.Mode, e.pay.ParseEvent.PaymentIntentID = "payment", "pi_conflict"
		if w := e.hook("{}"); w.Code < 500 {
			t.Fatalf("status = %d, want a 5xx so Stripe retries", w.Code)
		}
		if got := e.booking(t, id).Status; got != bookings.StatusAwaitingPayment {
			t.Errorf("status = %q", got)
		}
	})
}

type applyConflict struct{ bookings.Store }

func (applyConflict) Apply(context.Context, string, bookings.Transition) error {
	return bookings.ErrWriteConflict
}

// A refund recorded between the failed refund and its failure write must not be flagged as failed.
func TestWebhookLateRefundFailureAfterConcurrentRefund(t *testing.T) {
	e := newWebhookEnv()
	id := e.awaitingBooking(t)
	if err := e.bookings.Apply(context.Background(), id, bookings.Transition{
		From: bookings.StatusAwaitingPayment, To: bookings.StatusCancelled, Entry: bookings.HistoryEntry{Action: "cancelled"},
	}); err != nil {
		t.Fatal(err)
	}
	e.event("evt_paid", payments.EventCompleted, id)
	e.pay.ParseEvent.Mode, e.pay.ParseEvent.PaymentIntentID = "payment", "pi_late"
	e.pay.RefundErr = &stripe.Error{HTTPStatusCode: 400}
	inner := e.bookings
	e.bookings = recordRefundFirst{inner}
	if w := e.hook("{}"); w.Code != http.StatusOK {
		t.Fatalf("status = %d, body %s", w.Code, w.Body)
	}
	b := e.booking(t, id)
	if b.DepositRefundFailed || b.DepositRefundID != "re_twin" || countAction(b, "refund_failed") != 0 {
		t.Errorf("booking = %+v, history %v", b, actions(b))
	}
}

type attachLateDepositFirst struct {
	bookings.Store
	win func() error
}

func (s attachLateDepositFirst) Apply(ctx context.Context, id string, tr bookings.Transition) error {
	if tr.OnlyIfNoDeposit {
		if err := s.win(); err != nil {
			return err
		}
	}
	return s.Store.Apply(ctx, id, tr)
}

func TestSecondLatePaidLinkIsRefundedWhilePrimaryIsPending(t *testing.T) {
	for _, scenario := range []string{"already attached", "wins before helper read", "wins during attach", "confirms during attach"} {
		t.Run(scenario, func(t *testing.T) {
			e := newWebhookEnv()
			ctx := context.Background()
			id := e.awaitingBooking(t)
			if err := e.bookings.Apply(ctx, id, bookings.Transition{
				From: bookings.StatusAwaitingPayment, To: bookings.StatusCancelled, Entry: nowEntry("cancelled", bookings.HistoryDetails{}),
			}); err != nil {
				t.Fatal(err)
			}
			stale := e.booking(t, id)
			primary := payments.Event{Mode: "payment", PaymentStatus: "paid", PaymentIntentID: "pi_primary"}
			second := payments.Event{Mode: "payment", PaymentStatus: "paid", PaymentIntentID: "pi_second"}
			pay := &pendingDepositRefund{createStatus: payments.RefundPending}
			if scenario == "confirms during attach" {
				pay.createStatus = payments.RefundSucceeded
			}
			win := func() error { return completed(ctx, primary, stale, pay, e.bookings, nil) }
			var store bookings.Store = e.bookings
			if scenario == "wins during attach" || scenario == "confirms during attach" {
				store = attachLateDepositFirst{Store: store, win: win}
			} else if err := win(); err != nil {
				t.Fatal(err)
			}
			if scenario == "already attached" {
				stale = e.booking(t, id)
			}
			if err := completed(ctx, second, stale, e.pay, store, nil); err != nil {
				t.Fatal(err)
			}
			current := e.booking(t, id)
			if err := completed(ctx, second, current, e.pay, store, nil); err != nil {
				t.Fatal(err)
			}
			got := e.pay.Refunds()
			if len(got) != 1 || got[0].PaymentIntentID != "pi_second" || got[0].IdempotencyKey != "refund:"+id+":dup:pi_second" ||
				current.DepositPaymentIntentID != "pi_primary" || countAction(current, "refunded_duplicate") != 1 || len(pay.inputs) != 1 {
				t.Fatalf("primary calls %v, second calls %v, history %v", pay.inputs, got, actions(current))
			}
			if outcome := refundOutcome(current); outcome == nil || outcome.Pending != (scenario != "confirms during attach") {
				t.Fatalf("primary outcome: %+v", outcome)
			}
		})
	}
}
