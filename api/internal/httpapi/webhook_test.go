package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/luke-king-0/ReadyBorrow/api/internal/bookings"
	"github.com/luke-king-0/ReadyBorrow/api/internal/payments"
	"github.com/luke-king-0/ReadyBorrow/api/internal/stock"
)

type recordingNotifier struct{ n int }

func (r *recordingNotifier) BookingConfirmed(context.Context, bookings.Booking) { r.n++ }

type webhookEnv struct {
	*bookingEnv
	notify *recordingNotifier
}

func newWebhookEnv() *webhookEnv {
	return &webhookEnv{bookingEnv: newBookingEnv(), notify: &recordingNotifier{}}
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
	NewRouter(e.cfg, e.places, e.routes, nil, nil, e.stock, e.pay, e.bookings, e.notify).ServeHTTP(w, r)
	return w
}

func (e *webhookEnv) event(id, typ, bookingID string) {
	e.pay.ParseEvent = payments.Event{ID: id, Type: typ, BookingID: bookingID, SessionID: "cs_live_1"}
	e.pay.ParseErr = nil
}

func (e *webhookEnv) booking(t *testing.T, id string) bookings.Booking {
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

func TestWebhookCompletedPayment(t *testing.T) {
	e := newWebhookEnv()
	id, holdID := e.book(t, "near")
	// The save at booking time failed, so the webhook fills the session id in.
	if err := e.bookings.SetSession(context.Background(), id, ""); err != nil {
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
	if e.notify.n != 1 {
		t.Errorf("notifications = %d", e.notify.n)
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
	NewRouter(e.cfg, nil, nil, nil, nil, e.stock, spy, e.bookings, nil).ServeHTTP(w, r)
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
	// A repeat with a new event id (the retry path) does not notify twice.
	e.event("evt_2", payments.EventCompleted, id)
	e.hook("{}")
	if e.notify.n != 1 {
		t.Errorf("notifications = %d", e.notify.n)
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
	if e.notify.n != 1 {
		t.Errorf("notifications = %d", e.notify.n)
	}
}

// failingBookings fails Get, so processing fails after the marker was written.
type failingBookings struct {
	bookings.Store
	getErr error
}

func (f *failingBookings) Get(ctx context.Context, id string) (bookings.Booking, error) {
	if f.getErr != nil {
		return bookings.Booking{}, f.getErr
	}
	return f.Store.Get(ctx, id)
}

func TestWebhookProcessingFailureRemovesMarker(t *testing.T) {
	e := newWebhookEnv()
	id, holdID := e.book(t, "near")
	e.event("evt_1", payments.EventCompleted, id)
	fb := &failingBookings{Store: e.bookings, getErr: errors.New("ddb down")}
	e.bookings = fb
	if w := e.hook("{}"); w.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d", w.Code)
	}
	// Stripe retries: the same event now succeeds, which proves the marker is gone.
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
}

func TestWebhookHoldFailureRetries(t *testing.T) {
	e := newWebhookEnv()
	id, _ := e.book(t, "near")
	e.event("evt_1", payments.EventCompleted, id)
	boom := &failingStock{Store: e.stock, err: errors.New("ddb down")}
	e.stock = boom
	if w := e.hook("{}"); w.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d", w.Code)
	}
	if got := e.booking(t, id).Status; got != bookings.StatusPendingPayment {
		t.Errorf("status = %q", got)
	}
	boom.err = nil
	if w := e.hook("{}"); w.Code != http.StatusOK {
		t.Fatalf("retry status = %d", w.Code)
	}
	if got := e.booking(t, id).Status; got != bookings.StatusConfirmed {
		t.Errorf("status after retry = %q", got)
	}
}

type failingStock struct {
	stock.Store
	err error
}

func (f *failingStock) Confirm(ctx context.Context, id string) error {
	if f.err != nil {
		return f.err
	}
	return f.Store.Confirm(ctx, id)
}

func TestWebhookSweptHoldNeedsAttention(t *testing.T) {
	e := newWebhookEnv()
	id, holdID := e.book(t, "near")
	if err := e.stock.Release(context.Background(), holdID); err != nil {
		t.Fatal(err)
	}
	e.event("evt_1", payments.EventCompleted, id)
	if w := e.hook("{}"); w.Code != http.StatusOK {
		t.Fatalf("status = %d", w.Code)
	}
	if got := e.booking(t, id).Status; got != bookings.StatusNeedsAttention {
		t.Errorf("status = %q", got)
	}
	if e.notify.n != 0 {
		t.Errorf("notified for a booking that needs attention")
	}
}

func TestWebhookExpired(t *testing.T) {
	for _, dropoff := range []string{"near", "far"} {
		e := newWebhookEnv()
		id, holdID := e.book(t, dropoff)
		e.event("evt_1", payments.EventExpired, id)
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
	e.event("evt_2", payments.EventExpired, id)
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
		"nil payments": NewRouter(e.cfg, nil, nil, nil, nil, e.stock, nil, e.bookings, nil),
		"nil bookings": NewRouter(e.cfg, nil, nil, nil, nil, e.stock, e.pay, nil, nil),
		"nil holds":    NewRouter(e.cfg, nil, nil, nil, nil, nil, e.pay, e.bookings, nil),
	} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/api/stripe/webhook", strings.NewReader("{}")))
		if w.Code != http.StatusServiceUnavailable || !strings.Contains(w.Body.String(), "payments_unavailable") {
			t.Errorf("%s: %d %s", name, w.Code, w.Body)
		}
	}
}

func TestWebhookDoesNotLogPersonalData(t *testing.T) {
	var buf bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	defer slog.SetDefault(old)

	e := newWebhookEnv()
	id, holdID := e.book(t, "near")
	e.notify = nil
	// Use the real no-op notifier, a swept hold, an unknown booking and a failure.
	h := func(rt http.Handler) {
		rt.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/api/stripe/webhook", strings.NewReader("{}")))
	}
	_ = e.stock.Release(context.Background(), holdID)
	e.event("evt_1", payments.EventCompleted, id)
	h(NewRouter(e.cfg, nil, nil, nil, nil, e.stock, e.pay, e.bookings, nil))
	e.event("evt_2", payments.EventCompleted, "ffffffffffffffffffffffffffffffff")
	h(NewRouter(e.cfg, nil, nil, nil, nil, e.stock, e.pay, e.bookings, nil))
	e.event("evt_3", payments.EventCompleted, id)
	h(NewRouter(e.cfg, nil, nil, nil, nil, e.stock, e.pay, &failingBookings{Store: e.bookings, getErr: errors.New("pat@example.com 1 Near St")}, nil))
	// A confirmed booking through the default notifier.
	id2, _ := e.book(t, "near")
	e.event("evt_4", payments.EventCompleted, id2)
	h(NewRouter(e.cfg, nil, nil, nil, nil, e.stock, e.pay, e.bookings, nil))

	log := buf.String()
	for _, secret := range []string{"pat@example.com", "Pat Doe", "5135550100", "1 Near St", holdID, id, id2, "evt_", "cs_live_1"} {
		if strings.Contains(log, secret) {
			t.Errorf("log leaks %q:\n%s", secret, log)
		}
	}
	for _, kind := range []string{"booking_confirmed", "hold_not_pending", "unknown_booking"} {
		if !strings.Contains(log, kind) {
			t.Errorf("log missing kind %q:\n%s", kind, log)
		}
	}
}
