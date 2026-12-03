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

const otherSubmissionID = "0a1b2c3d-4e5f-4a6b-8c7d-9e0f1a2b3c4d"

const otherContact = `{"name":"Sam Roe","phone":"(513) 555-0199","email":"sam@example.com"}`

func replayBody(holdID, contact, submissionID string) string {
	return strings.Replace(bookBody(holdID, "near", "near", contact, ""), testSubmissionID, submissionID, 1)
}

// payAndConfirm completes the booking through the webhook, as Stripe does after the customer pays.
func payAndConfirm(t *testing.T, e *webhookEnv, bookingID string) {
	t.Helper()
	e.event("evt_paid_"+bookingID, payments.EventCompleted, bookingID)
	if w := e.hook("{}"); w.Code != http.StatusOK {
		t.Fatalf("webhook status = %d %s", w.Code, w.Body)
	}
	if got := e.booking(t, bookingID).Status; got != bookings.StatusConfirmed {
		t.Fatalf("booking status = %q, want confirmed", got)
	}
}

func decodeBookingResp(t *testing.T, w *httptest.ResponseRecorder) bookingResp {
	t.Helper()
	var out bookingResp
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatalf("body %s: %v", w.Body, err)
	}
	return out
}

// Finding 1: a different customer on a confirmed hold never gets the booking id or its manage link.
func TestBookingReplayDifferentCustomerOnConfirmedHold(t *testing.T) {
	e := newWebhookEnv()
	id, holdID := e.book(t, "near")
	payAndConfirm(t, e, id)

	cases := map[string]string{
		"other contact":              replayBody(holdID, otherContact, testSubmissionID),
		"other submission":           replayBody(holdID, goodContact, otherSubmissionID),
		"other contact + submission": replayBody(holdID, otherContact, otherSubmissionID),
		"other dropoff":              strings.Replace(replayBody(holdID, goodContact, testSubmissionID), `"dropoff":{"placeId":"near"}`, `"dropoff":{"placeId":"far"}`, 1),
		"other notes":                bookBody(holdID, "near", "near", goodContact, `,"notes":"leave at the side door"`),
	}
	for name, body := range cases {
		w := e.do(http.MethodPost, "/api/bookings", body)
		if w.Code != http.StatusConflict || errCode(t, w) != "hold_in_use" {
			t.Errorf("%s: %d %s", name, w.Code, w.Body)
		}
		if strings.Contains(w.Body.String(), id) || strings.Contains(w.Body.String(), "manage") || strings.Contains(w.Body.String(), "checkout") {
			t.Errorf("%s: answer leaks the booking: %s", name, w.Body)
		}
	}
	if len(e.pay.Inputs()) != 1 {
		t.Errorf("sessions = %d, want 1", len(e.pay.Inputs()))
	}
}

// A checkout created under earlier prices keeps its saved terms and original session on retry.
func TestBookingReplayAfterTermsChange(t *testing.T) {
	e := newBookingEnv()
	holdID, _ := e.hold(t)
	body := bookBodyWithFields(holdID, "near", "near", goodContact, `,"agreedTerms":true,"termsVersion":"2026-12-02.preview.1"`)
	var req bookingRequest
	if err := json.Unmarshal([]byte(body), &req); err != nil {
		t.Fatal(err)
	}
	contact, ok := validContact(req.Contact, "")
	if !ok {
		t.Fatal("invalid fixture contact")
	}
	ctx := context.Background()
	id, err := e.bookings.Create(ctx, bookings.Booking{HoldID: holdID, Status: bookings.StatusPendingPayment,
		SubmissionID: req.SubmissionID, Fingerprint: req.fingerprint(contact, req.Plan), TermsVersion: req.TermsVersion}, "")
	if err != nil {
		t.Fatal(err)
	}
	const oldURL = "https://checkout.example.test/original"
	if err = e.bookings.SetSession(ctx, id, "", oldURL); err != nil {
		t.Fatal(err)
	}
	w := e.do(http.MethodPost, "/api/bookings", body)
	wantStatus(t, w, http.StatusOK, "")
	got := decodeBookingResp(t, w)
	if got.BookingID != id || got.CheckoutURL != oldURL || len(e.pay.Inputs()) != 0 {
		t.Fatalf("replay used a new checkout: %+v", got)
	}
}

// The same customer's contact, written differently (case, spaces, phone format), is the same request.
func TestBookingReplayNormalizesTheContact(t *testing.T) {
	e := newWebhookEnv()
	id, holdID := e.book(t, "near")
	payAndConfirm(t, e, id)
	same := `{"name":"  Pat Doe ","phone":"513-555-0100","email":" PAT@Example.com "}`
	w := e.do(http.MethodPost, "/api/bookings", replayBody(holdID, same, testSubmissionID))
	if got := decodeBookingResp(t, w); w.Code != http.StatusOK || got.BookingID != id {
		t.Errorf("%d %s", w.Code, w.Body)
	}
}

// Finding 3: a confirmed booking's replay returns the app's confirmation page, whether or not a Checkout URL was saved.
func TestBookingReplayOfConfirmedBookingReturnsConfirmationURL(t *testing.T) {
	for _, saveURL := range []bool{true, false} {
		e := newWebhookEnv()
		if !saveURL {
			e.bookings = &failBookings{Store: e.bookings, setSessionURLErr: errBoom}
		}
		id, holdID := e.book(t, "near")
		payAndConfirm(t, e, id)
		w := e.do(http.MethodPost, "/api/bookings", replayBody(holdID, goodContact, testSubmissionID))
		got := decodeBookingResp(t, w)
		want := confirmationURL(e.cfg.PublicBaseURL, e.booking(t, id), "success")
		if w.Code != http.StatusOK || got.BookingID != id || got.CheckoutURL != want {
			t.Errorf("saveURL=%v: %d %s, want url %s", saveURL, w.Code, w.Body, want)
		}
		if len(e.pay.Inputs()) != 1 {
			t.Errorf("saveURL=%v: sessions = %d", saveURL, len(e.pay.Inputs()))
		}
	}
}

// A review booking whose card was saved is complete too, on a hold the webhook already confirmed.
func TestBookingReplayOfCardSavedBookingReturnsConfirmationURL(t *testing.T) {
	e := newWebhookEnv()
	id, holdID := e.book(t, "far")
	ctx := context.Background()
	if err := e.bookings.MarkCardSaved(ctx, id); err != nil {
		t.Fatal(err)
	}
	if err := e.stock.ConfirmForBooking(ctx, holdID, id); err != nil {
		t.Fatal(err)
	}
	body := strings.Replace(replayBody(holdID, goodContact, testSubmissionID), `"placeId":"near"},"pickup"`, `"placeId":"far"},"pickup"`, 1)
	w := e.do(http.MethodPost, "/api/bookings", body)
	got := decodeBookingResp(t, w)
	if want := confirmationURL(e.cfg.PublicBaseURL, e.booking(t, id), "success"); w.Code != http.StatusOK || got.CheckoutURL != want {
		t.Errorf("%d %s, want url %s", w.Code, w.Body, want)
	}
	// Still pending review with the hold live: also the confirmation page.
	e2 := newWebhookEnv()
	id2, hold2 := e2.book(t, "far")
	if err := e2.bookings.MarkCardSaved(ctx, id2); err != nil {
		t.Fatal(err)
	}
	body2 := strings.Replace(replayBody(hold2, goodContact, testSubmissionID), `"placeId":"near"},"pickup"`, `"placeId":"far"},"pickup"`, 1)
	w = e2.do(http.MethodPost, "/api/bookings", body2)
	if got := decodeBookingResp(t, w); w.Code != http.StatusOK || !strings.Contains(got.CheckoutURL, "status=success") || strings.Contains(got.CheckoutURL, "checkout.example.test") {
		t.Errorf("live hold: %d %s", w.Code, w.Body)
	}
}

// Finding 3: a paid booking whose hold the webhook confirmed, but whose booking row the webhook has not caught up with,
// is sent to the confirmation page, not an expired hold.
func TestBookingReplayPendingBookingOnConfirmedHold(t *testing.T) {
	e := newWebhookEnv()
	id, holdID := e.book(t, "near")
	if err := e.stock.ConfirmForBooking(context.Background(), holdID, id); err != nil {
		t.Fatal(err)
	}
	w := e.do(http.MethodPost, "/api/bookings", replayBody(holdID, goodContact, testSubmissionID))
	if got := decodeBookingResp(t, w); w.Code != http.StatusOK || got.CheckoutURL != confirmationURL(e.cfg.PublicBaseURL, e.booking(t, id), "success") {
		t.Errorf("%d %s", w.Code, w.Body)
	}
}

// Finding 2: Stripe makes the session but the answer is lost. The booking stays pending, and the retry gets the same
// booking and the same session, not a second one.
func TestBookingLostStripeReplyIsRecoveredByTheRetry(t *testing.T) {
	e := newWebhookEnv()
	e.pay.LoseCreateReply = true
	holdID, _ := e.hold(t)
	body := bookBody(holdID, "near", "near", goodContact, "")
	w := e.do(http.MethodPost, "/api/bookings", body)
	if w.Code != http.StatusBadGateway || errCode(t, w) != "payments_unavailable" {
		t.Fatalf("first: %d %s", w.Code, w.Body)
	}
	first := e.pay.Inputs()
	if len(first) != 1 {
		t.Fatalf("sessions after first = %d", len(first))
	}
	id := first[0].BookingID
	if got := e.booking(t, id).Status; got != bookings.StatusPendingPayment {
		t.Fatalf("booking after an ambiguous error = %q, want pending_payment", got)
	}
	// Another attempt on the hold gets nothing while that booking is pending.
	if w := e.do(http.MethodPost, "/api/bookings", replayBody(holdID, goodContact, otherSubmissionID)); w.Code != http.StatusConflict || errCode(t, w) != "hold_in_use" {
		t.Errorf("other attempt: %d %s", w.Code, w.Body)
	}
	if got := len(e.pay.Inputs()); got != 1 {
		t.Fatalf("another attempt reached Stripe: %d calls", got)
	}

	e.pay.LoseCreateReply = false
	w = e.do(http.MethodPost, "/api/bookings", body)
	got := decodeBookingResp(t, w)
	if w.Code != http.StatusOK || got.BookingID != id || got.CheckoutURL != "https://checkout.example.test/cs_fake_"+id {
		t.Fatalf("retry: %d %s", w.Code, w.Body)
	}
	if owner, _ := e.bookings.HoldOwner(context.Background(), holdID); owner != id {
		t.Errorf("owner = %q, want %q", owner, id)
	}
	if n := e.pay.SessionsCreated(); n != 1 {
		t.Errorf("sessions created = %d, want 1", n)
	}
	// The retry listed the booking's sessions, found the one whose reply was lost, and adopted it. It created nothing.
	ins := e.pay.Inputs()
	if len(ins) != 1 || ins[0].BookingID != id || len(e.pay.OpenSessions(id)) != 1 {
		t.Errorf("retry created another session: %+v, open %v", ins, e.pay.OpenSessions(id))
	}
	b := e.booking(t, id)
	if b.CheckoutURL != got.CheckoutURL || b.SessionID != "cs_fake_"+id {
		t.Errorf("session not saved: %+v", b)
	}
	// The retried answer is sent again as before.
	if w := e.do(http.MethodPost, "/api/bookings", body); w.Code != http.StatusOK || decodeBookingResp(t, w) != got {
		t.Errorf("third: %d %s", w.Code, w.Body)
	}
}

// A 5xx or a network error is as ambiguous as a timeout. Only a 4xx refusal fails the booking.
func TestBookingStripeErrorClassification(t *testing.T) {
	cases := []struct {
		name   string
		err    error
		status string
	}{
		{"5xx", &stripe.Error{HTTPStatusCode: http.StatusBadGateway}, bookings.StatusPendingPayment},
		{"rate limit", &stripe.Error{HTTPStatusCode: http.StatusTooManyRequests}, bookings.StatusPendingPayment},
		{"in-progress conflict", &stripe.Error{HTTPStatusCode: http.StatusConflict}, bookings.StatusPendingPayment},
		{"refused", &stripe.Error{HTTPStatusCode: http.StatusBadRequest}, bookings.StatusFailed},
	}
	for _, tt := range cases {
		e := newWebhookEnv()
		e.pay.CreateErr = tt.err
		holdID, _ := e.hold(t)
		if w := e.do(http.MethodPost, "/api/bookings", bookBody(holdID, "near", "near", goodContact, "")); w.Code != http.StatusBadGateway {
			t.Fatalf("%s: %d %s", tt.name, w.Code, w.Body)
		}
		if got := e.booking(t, e.pay.Inputs()[0].BookingID).Status; got != tt.status {
			t.Errorf("%s: status = %q, want %q", tt.name, got, tt.status)
		}
	}
}

// A hold with a failed booking still gives way to a new attempt (a definite refusal), but never to a pending one.
func TestBookingReplacementOnlyAfterDefiniteFailure(t *testing.T) {
	e := newWebhookEnv()
	e.pay.CreateErr = definiteStripeErr()
	holdID, _ := e.hold(t)
	if w := e.do(http.MethodPost, "/api/bookings", bookBody(holdID, "near", "near", goodContact, "")); w.Code != http.StatusBadGateway {
		t.Fatalf("first: %d %s", w.Code, w.Body)
	}
	e.pay.CreateErr = nil
	w := e.do(http.MethodPost, "/api/bookings", replayBody(holdID, otherContact, otherSubmissionID))
	if w.Code != http.StatusCreated {
		t.Fatalf("replacement: %d %s", w.Code, w.Body)
	}
}

func TestBookingSubmissionIDRequired(t *testing.T) {
	e := newBookingEnv()
	holdID, _ := e.hold(t)
	for _, bad := range []string{"", "not-a-uuid", "5F0C1D7E-3B1A-4C8E-9A41-2D6F0B7C9E11", "5f0c1d7e-3b1a-1c8e-9a41-2d6f0b7c9e11"} {
		w := e.do(http.MethodPost, "/api/bookings", strings.Replace(bookBody(holdID, "near", "near", goodContact, ""), testSubmissionID, bad, 1))
		if w.Code != http.StatusBadRequest || errCode(t, w) != "invalid_submission" {
			t.Errorf("%q: %d %s", bad, w.Code, w.Body)
		}
	}
	if _, err := e.stock.Get(context.Background(), holdID); err != nil {
		t.Fatal(err)
	}
	_ = stock.StatusPending
}

// extendHookStore runs first in place of the first Extend call, then passes every later call through.
type extendHookStore struct {
	stock.Store
	calls int
	first func() error
}

func (h *extendHookStore) Extend(ctx context.Context, id string, until time.Time) error {
	h.calls++
	if h.calls == 1 {
		return h.first()
	}
	return h.Store.Extend(ctx, id, until)
}

// Blocking: the retry runs between the original request's booking save and its hold extension, extends the hold and
// opens the session, and then the original's extension fails. The original must not mark the booking failed, or a
// third request would replace it and open a second payable session on the same hold.
func TestBookingConcurrentRetryNeverLeavesTwoSessions(t *testing.T) {
	e := newWebhookEnv()
	holdID, _ := e.hold(t)
	body := bookBody(holdID, "near", "near", goodContact, "")
	var retry *httptest.ResponseRecorder
	e.stock = &extendHookStore{Store: e.stock, first: func() error {
		retry = e.do(http.MethodPost, "/api/bookings", body)
		return errors.New("ddb down")
	}}

	w := e.do(http.MethodPost, "/api/bookings", body)
	if w.Code != http.StatusServiceUnavailable || errCode(t, w) != "hold_unavailable" {
		t.Fatalf("original: %d %s", w.Code, w.Body)
	}
	got := decodeBookingResp(t, retry)
	if retry.Code != http.StatusOK || got.CheckoutURL == "" {
		t.Fatalf("retry: %d %s", retry.Code, retry.Body)
	}
	id := got.BookingID
	if st := e.booking(t, id).Status; st != bookings.StatusPendingPayment {
		t.Fatalf("booking after the original's failed extension = %q, want pending_payment", st)
	}

	// A third request, from the same attempt or another, gets the one session or nothing, never a second.
	again := e.do(http.MethodPost, "/api/bookings", body)
	if a := decodeBookingResp(t, again); again.Code != http.StatusOK || a != got {
		t.Errorf("third request: %d %s, want %+v", again.Code, again.Body, got)
	}
	other := e.do(http.MethodPost, "/api/bookings", replayBody(holdID, otherContact, otherSubmissionID))
	if other.Code != http.StatusConflict || errCode(t, other) != "hold_in_use" {
		t.Errorf("other attempt: %d %s", other.Code, other.Body)
	}
	if owner, _ := e.bookings.HoldOwner(context.Background(), holdID); owner != id {
		t.Errorf("owner = %q, want %q", owner, id)
	}
	if n := e.pay.SessionsCreated(); n != 1 {
		t.Errorf("sessions created = %d, want 1", n)
	}
}

// A paid session whose hold another booking has taken over is refunded automatically, once, and logged at ERROR.
func TestWebhookRefundsPaymentOfSupersededBooking(t *testing.T) {
	e := newWebhookEnv()
	buf := requestLogBuffer(t)
	oldID, holdID := e.book(t, "near")
	ctx := context.Background()
	if err := e.bookings.SetStatus(ctx, oldID, bookings.StatusPendingPayment, bookings.StatusFailed); err != nil {
		t.Fatal(err)
	}
	w := e.do(http.MethodPost, "/api/bookings", replayBody(holdID, otherContact, otherSubmissionID))
	newID := decodeBookingResp(t, w).BookingID
	if w.Code != http.StatusCreated || newID == oldID {
		t.Fatalf("replacement: %d %s", w.Code, w.Body)
	}

	e.event("evt_old_paid", payments.EventCompleted, oldID)
	e.pay.ParseEvent.Mode = string(payments.ModePayment)
	e.pay.ParseEvent.PaymentIntentID = "pi_old"
	hook := e.hook("{}")
	if hook.Code != http.StatusOK {
		t.Fatalf("webhook: %d %s", hook.Code, hook.Body)
	}
	refunds := e.pay.Refunds()
	if len(refunds) != 1 || refunds[0].PaymentIntentID != "pi_old" || refunds[0].IdempotencyKey != "refund:"+oldID+":superseded" {
		t.Fatalf("refunds = %+v", refunds)
	}
	if !hasAction(e.booking(t, oldID), "refunded_superseded") {
		t.Errorf("no history note: %+v", e.booking(t, oldID).History)
	}
	if !hasOpLogMsg(readRequestLogs(t, buf), hook.Header().Get("X-Request-Id"), "payment.webhook", "refund", "superseded_refunded", "ERROR", "") {
		t.Errorf("no ERROR superseded_refunded log")
	}
	// The new owner is untouched, and a redelivery replays the same refund.
	if st := e.booking(t, newID).Status; st != bookings.StatusPendingPayment {
		t.Errorf("new booking = %q", st)
	}
	e.event("evt_old_paid_again", payments.EventCompleted, oldID)
	e.pay.ParseEvent.Mode, e.pay.ParseEvent.PaymentIntentID = string(payments.ModePayment), "pi_old"
	if w := e.hook("{}"); w.Code != http.StatusOK {
		t.Fatalf("redelivery: %d", w.Code)
	}
	if n := e.pay.CreatedRefunds(); n != 1 {
		t.Errorf("refunds created = %d, want 1", n)
	}
}

// A failed refund fails the delivery so Stripe retries it.
func TestWebhookSupersededRefundFailureRetries(t *testing.T) {
	e := newWebhookEnv()
	oldID, holdID := e.book(t, "near")
	ctx := context.Background()
	if err := e.bookings.SetStatus(ctx, oldID, bookings.StatusPendingPayment, bookings.StatusFailed); err != nil {
		t.Fatal(err)
	}
	if w := e.do(http.MethodPost, "/api/bookings", replayBody(holdID, otherContact, otherSubmissionID)); w.Code != http.StatusCreated {
		t.Fatalf("replacement: %d %s", w.Code, w.Body)
	}
	e.event("evt_old_paid", payments.EventCompleted, oldID)
	e.pay.ParseEvent.Mode, e.pay.ParseEvent.PaymentIntentID = string(payments.ModePayment), "pi_old"
	e.pay.RefundErr = errBoom
	if w := e.hook("{}"); w.Code < 500 {
		t.Fatalf("webhook with a failed refund: %d", w.Code)
	}
	e.pay.RefundErr = nil
	if w := e.hook("{}"); w.Code != http.StatusOK || e.pay.CreatedRefunds() != 1 {
		t.Fatalf("retry: %d, refunds %d", w.Code, e.pay.CreatedRefunds())
	}
}

// Stripe caches a 5xx under the idempotency key, so an unchanged retry moves to the next key and gets its session.
func TestBookingRetryEscapesACachedStripeServerError(t *testing.T) {
	e := newWebhookEnv()
	e.pay.CreateErrDefaultKey = &stripe.Error{HTTPStatusCode: http.StatusInternalServerError}
	holdID, _ := e.hold(t)
	body := bookBody(holdID, "near", "near", goodContact, "")
	if w := e.do(http.MethodPost, "/api/bookings", body); w.Code != http.StatusBadGateway {
		t.Fatalf("first: %d %s", w.Code, w.Body)
	}
	id := e.pay.Inputs()[0].BookingID
	w := e.do(http.MethodPost, "/api/bookings", body)
	got := decodeBookingResp(t, w)
	if w.Code != http.StatusOK || got.BookingID != id || got.CheckoutURL == "" {
		t.Fatalf("retry: %d %s", w.Code, w.Body)
	}
	if last := e.pay.Inputs()[len(e.pay.Inputs())-1]; last.IdempotencyKey != "checkout-"+id+"-2" {
		t.Errorf("retry key = %q", last.IdempotencyKey)
	}
	// Once saved, the next retry reads the session instead of creating one.
	n := len(e.pay.Inputs())
	if w := e.do(http.MethodPost, "/api/bookings", body); w.Code != http.StatusOK || decodeBookingResp(t, w) != got || len(e.pay.Inputs()) != n {
		t.Errorf("third: %d %s", w.Code, w.Body)
	}
}

// A stored Checkout URL is returned only while Stripe says the session is open.
func TestBookingStoredCheckoutURLFollowsTheRealSession(t *testing.T) {
	t.Run("complete before the webhook", func(t *testing.T) {
		e := newWebhookEnv()
		id, holdID := e.book(t, "near")
		e.pay.SetSessionStatus("cs_fake_"+id, payments.SessionComplete)
		w := e.do(http.MethodPost, "/api/bookings", replayBody(holdID, goodContact, testSubmissionID))
		got := decodeBookingResp(t, w)
		if want := confirmationURL(e.cfg.PublicBaseURL, e.booking(t, id), "success"); w.Code != http.StatusOK || got.CheckoutURL != want {
			t.Errorf("%d %s, want %s", w.Code, w.Body, want)
		}
	})
	t.Run("open", func(t *testing.T) {
		e := newWebhookEnv()
		id, holdID := e.book(t, "near")
		w := e.do(http.MethodPost, "/api/bookings", replayBody(holdID, goodContact, testSubmissionID))
		got := decodeBookingResp(t, w)
		if w.Code != http.StatusOK || got.CheckoutURL != "https://checkout.example.test/cs_fake_"+id || len(e.pay.RetrievedSessions()) != 1 {
			t.Errorf("%d %s", w.Code, w.Body)
		}
	})
	t.Run("open holds other attempts off", func(t *testing.T) {
		e := newWebhookEnv()
		_, holdID := e.book(t, "near")
		w := e.do(http.MethodPost, "/api/bookings", replayBody(holdID, otherContact, otherSubmissionID))
		if w.Code != http.StatusConflict || errCode(t, w) != "hold_in_use" {
			t.Errorf("%d %s", w.Code, w.Body)
		}
	})
	t.Run("expired allows a new attempt", func(t *testing.T) {
		e := newWebhookEnv()
		id, holdID := e.book(t, "near")
		e.pay.SetSessionStatus("cs_fake_"+id, payments.SessionExpired)
		// Another attempt (changed details) is held off while the session is open, and takes the hold once it expired.
		w := e.do(http.MethodPost, "/api/bookings", replayBody(holdID, otherContact, otherSubmissionID))
		if w.Code != http.StatusCreated || decodeBookingResp(t, w).BookingID == id {
			t.Fatalf("other attempt after expiry: %d %s", w.Code, w.Body)
		}
		if st := e.booking(t, id).Status; st != bookings.StatusFailed {
			t.Errorf("old booking = %q, want failed", st)
		}
	})
	t.Run("expired, same attempt", func(t *testing.T) {
		e := newWebhookEnv()
		id, holdID := e.book(t, "near")
		e.pay.SetSessionStatus("cs_fake_"+id, payments.SessionExpired)
		w := e.do(http.MethodPost, "/api/bookings", replayBody(holdID, goodContact, testSubmissionID))
		got := decodeBookingResp(t, w)
		if w.Code != http.StatusCreated || got.BookingID == id {
			t.Fatalf("same attempt after expiry: %d %s", w.Code, w.Body)
		}
		if st := e.booking(t, id).Status; st != bookings.StatusFailed {
			t.Errorf("old booking = %q, want failed", st)
		}
	})
	t.Run("read failure", func(t *testing.T) {
		e := newWebhookEnv()
		_, holdID := e.book(t, "near")
		e.pay.RetrieveErr = errBoom
		w := e.do(http.MethodPost, "/api/bookings", replayBody(holdID, goodContact, testSubmissionID))
		if w.Code != http.StatusBadGateway || strings.Contains(w.Body.String(), "checkout.example.test") {
			t.Errorf("%d %s", w.Code, w.Body)
		}
	})
}

// The held dates are what is hashed, so spelling them out or leaving them off is the same request.
func TestBookingFingerprintIgnoresHowDatesAreSpelled(t *testing.T) {
	e := newWebhookEnv()
	id, holdID := e.book(t, "near")
	payAndConfirm(t, e, id)
	h, err := e.stock.Get(context.Background(), holdID)
	if err != nil {
		t.Fatal(err)
	}
	fields := `,"dropoffDate":"` + h.Trip.DropoffDate.String() + `","dropoffWindow":"` + h.Trip.DropoffWindow +
		`","pickupDate":"` + h.Trip.PickupDate.String() + `","pickupWindow":"` + h.Trip.PickupWindow + `"`
	w := e.do(http.MethodPost, "/api/bookings", bookBody(holdID, "near", "near", goodContact, fields))
	if got := decodeBookingResp(t, w); w.Code != http.StatusOK || got.BookingID != id {
		t.Errorf("%d %s", w.Code, w.Body)
	}
}
