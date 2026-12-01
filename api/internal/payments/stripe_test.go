package payments

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/stripe/stripe-go/v87"
	"github.com/stripe/stripe-go/v87/webhook"
)

//nolint:gosec // fake test values
const (
	testSecretKey     = "sk_test_fake_key"
	testWebhookSecret = "whsec_fake_secret"
)

// capture serves a canned Checkout session and records the request.
type capture struct {
	method, path, auth, idem string
	form                     url.Values
	status                   int
}

func newStripeServer(t *testing.T, c *capture) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			t.Errorf("ParseForm: %v", err)
		}
		c.method, c.path, c.auth, c.idem, c.form = r.Method, r.URL.Path, r.Header.Get("Authorization"), r.Header.Get("Idempotency-Key"), r.PostForm
		w.Header().Set("Content-Type", "application/json")
		if c.status != 0 {
			w.WriteHeader(c.status)
			_, _ = fmt.Fprint(w, `{"error":{"type":"invalid_request_error","message":"nope"}}`)
			return
		}
		_, _ = fmt.Fprint(w, `{"id":"cs_test_123","object":"checkout.session","url":"https://checkout.stripe.test/c/pay/cs_test_123"}`)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func baseInput(mode Mode) SessionInput {
	return SessionInput{
		BookingID: "b0b1", Mode: mode, AmountCents: 2500, Email: "a@example.com",
		ExpiresAt:  time.Unix(1_900_000_000, 0),
		SuccessURL: "https://rb.test/?booking=b0b1&status=success", CancelURL: "https://rb.test/?booking=b0b1&status=cancel",
	}
}

func TestCreateSessionPaymentMode(t *testing.T) {
	var c capture
	srv := newStripeServer(t, &c)
	s := NewStripe(testSecretKey, testWebhookSecret, WithBaseURL(srv.URL))

	got, err := s.CreateSession(context.Background(), baseInput(ModePayment))
	if err != nil {
		t.Fatal(err)
	}
	if got.ID != "cs_test_123" || got.URL != "https://checkout.stripe.test/c/pay/cs_test_123" {
		t.Fatalf("session = %+v", got)
	}
	if c.method != http.MethodPost || c.path != "/v1/checkout/sessions" {
		t.Fatalf("request = %s %s", c.method, c.path)
	}
	if c.auth != "Bearer "+testSecretKey {
		t.Fatalf("auth header = %q", c.auth)
	}
	if c.idem != "checkout-b0b1" {
		t.Fatalf("idempotency key = %q", c.idem)
	}
	want := map[string]string{
		"mode":                                   "payment",
		"customer_creation":                      "always",
		"payment_method_types[0]":                "card",
		"customer_email":                         "a@example.com",
		"expires_at":                             "1900000000",
		"success_url":                            "https://rb.test/?booking=b0b1&status=success",
		"cancel_url":                             "https://rb.test/?booking=b0b1&status=cancel",
		"metadata[bookingId]":                    "b0b1",
		"metadata[purpose]":                      "deposit",
		"client_reference_id":                    "b0b1",
		"line_items[0][quantity]":                "1",
		"line_items[0][price_data][currency]":    "usd",
		"line_items[0][price_data][unit_amount]": "2500",
		"line_items[0][price_data][product_data][name]": "ReadyBorrow deposit",
		"payment_intent_data[setup_future_usage]":       "off_session",
		"payment_intent_data[metadata][bookingId]":      "b0b1",
	}
	for k, v := range want {
		if c.form.Get(k) != v {
			t.Errorf("form[%s] = %q, want %q", k, c.form.Get(k), v)
		}
	}
	if c.form.Has("line_items[1][quantity]") {
		t.Error("want exactly one line item")
	}
}

func TestCreateSessionSetupMode(t *testing.T) {
	var c capture
	srv := newStripeServer(t, &c)
	s := NewStripe(testSecretKey, testWebhookSecret, WithBaseURL(srv.URL))

	if _, err := s.CreateSession(context.Background(), baseInput(ModeSetup)); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"mode":                                   "setup",
		"currency":                               "usd",
		"metadata[bookingId]":                    "b0b1",
		"setup_intent_data[metadata][bookingId]": "b0b1",
		"expires_at":                             "1900000000",
	}
	for k, v := range want {
		if c.form.Get(k) != v {
			t.Errorf("form[%s] = %q, want %q", k, c.form.Get(k), v)
		}
	}
	for k := range c.form {
		if strings.HasPrefix(k, "line_items") || strings.HasPrefix(k, "payment_intent_data") || strings.HasPrefix(k, "payment_method_types") {
			t.Errorf("setup mode must not send %s", k)
		}
	}
}

func TestCreateSessionErrors(t *testing.T) {
	var c capture
	srv := newStripeServer(t, &c)
	s := NewStripe(testSecretKey, testWebhookSecret, WithBaseURL(srv.URL))

	c.status = http.StatusBadRequest
	_, err := s.CreateSession(context.Background(), baseInput(ModePayment))
	if err == nil {
		t.Fatal("want error on API failure")
	}
	if strings.Contains(err.Error(), testSecretKey) {
		t.Fatalf("error leaks secret: %v", err)
	}

	zero := baseInput(ModePayment)
	zero.AmountCents = 0
	if _, err := s.CreateSession(context.Background(), zero); err == nil {
		t.Error("want error for zero amount")
	}
	bad := baseInput("subscription")
	if _, err := s.CreateSession(context.Background(), bad); err == nil {
		t.Error("want error for unknown mode")
	}
}

func eventJSON(typ, id, session string, meta string) []byte {
	return eventWithStatus(typ, id, session, meta, "paid")
}

func eventWithStatus(typ, id, session, meta, paymentStatus string) []byte {
	return []byte(fmt.Sprintf(`{"id":%q,"object":"event","api_version":"2020-08-27","type":%q,`+
		`"data":{"object":{"id":%q,"object":"checkout.session","payment_status":%q,"metadata":%s}}}`, id, typ, session, paymentStatus, meta))
}

func sign(payload []byte, ts time.Time) string {
	return webhook.GenerateTestSignedPayload(&webhook.UnsignedPayload{Payload: payload, Secret: testWebhookSecret, Timestamp: ts}).Header
}

func TestParse(t *testing.T) {
	s := NewStripe(testSecretKey, testWebhookSecret)
	now := time.Now()
	cases := []struct {
		name    string
		payload []byte
		want    Event
		wantErr error
	}{
		{"completed", eventJSON(EventCompleted, "evt_1", "cs_1", `{"bookingId":"b1"}`),
			Event{ID: "evt_1", Type: EventCompleted, BookingID: "b1", SessionID: "cs_1", PaymentStatus: "paid"}, nil},
		{"completed unpaid", eventWithStatus(EventCompleted, "evt_5", "cs_5", `{"bookingId":"b5"}`, "unpaid"),
			Event{ID: "evt_5", Type: EventCompleted, BookingID: "b5", SessionID: "cs_5", PaymentStatus: "unpaid"}, nil},
		{"completed setup", eventWithStatus(EventCompleted, "evt_6", "cs_6", `{"bookingId":"b6"}`, "no_payment_required"),
			Event{ID: "evt_6", Type: EventCompleted, BookingID: "b6", SessionID: "cs_6", PaymentStatus: "no_payment_required"}, nil},
		{"expired", eventJSON(EventExpired, "evt_2", "cs_2", `{"bookingId":"b2"}`),
			Event{ID: "evt_2", Type: EventExpired, BookingID: "b2", SessionID: "cs_2", PaymentStatus: "paid"}, nil},
		{"balance purpose", eventJSON(EventCompleted, "evt_7", "cs_7", `{"bookingId":"b7","purpose":"balance"}`),
			Event{ID: "evt_7", Type: EventCompleted, BookingID: "b7", SessionID: "cs_7", PaymentStatus: "paid", Purpose: PurposeBalance}, nil},
		{"other type", eventJSON("payment_intent.succeeded", "evt_3", "pi_3", `{"bookingId":"b3"}`), Event{}, ErrIgnored},
		{"no booking metadata", eventJSON(EventCompleted, "evt_4", "cs_4", `{}`), Event{}, ErrIgnored},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := s.Parse(tc.payload, sign(tc.payload, now))
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("err = %v, want %v", err, tc.wantErr)
			}
			if got != tc.want {
				t.Fatalf("event = %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestParseSignature(t *testing.T) {
	s := NewStripe(testSecretKey, testWebhookSecret)
	payload := eventJSON(EventCompleted, "evt_1", "cs_1", `{"bookingId":"b1"}`)
	now := time.Now()

	wrongSecret := webhook.GenerateTestSignedPayload(&webhook.UnsignedPayload{Payload: payload, Secret: "whsec_other", Timestamp: now}).Header
	tampered := append([]byte(nil), payload...)
	tampered[len(tampered)-3] = 'X'

	for name, tc := range map[string]struct {
		payload []byte
		header  string
	}{
		"expired timestamp": {payload, sign(payload, now.Add(-time.Hour))},
		"wrong secret":      {payload, wrongSecret},
		"tampered body":     {tampered, sign(payload, now)},
		"missing header":    {payload, ""},
		"garbage header":    {payload, "nonsense"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := s.Parse(tc.payload, tc.header)
			if !errors.Is(err, ErrInvalidSignature) {
				t.Fatalf("err = %v, want ErrInvalidSignature", err)
			}
			if strings.Contains(err.Error(), testWebhookSecret) {
				t.Fatalf("error leaks secret: %v", err)
			}
		})
	}
}

func TestParseIgnoresAPIVersionMismatch(t *testing.T) {
	// eventJSON uses api_version 2020-08-27, which differs from the SDK's. It must still parse.
	s := NewStripe(testSecretKey, testWebhookSecret)
	payload := eventJSON(EventCompleted, "evt_1", "cs_1", `{"bookingId":"b1"}`)
	if _, err := s.Parse(payload, sign(payload, time.Now())); err != nil {
		t.Fatal(err)
	}
}

func TestFake(t *testing.T) {
	f := &Fake{ParseEvent: Event{ID: "e", BookingID: "b"}}
	sess, err := f.CreateSession(context.Background(), SessionInput{BookingID: "b"})
	if err != nil || sess.ID == "" || sess.URL == "" {
		t.Fatalf("session = %+v, err = %v", sess, err)
	}
	if got := f.Inputs(); len(got) != 1 || got[0].BookingID != "b" {
		t.Fatalf("inputs = %+v", got)
	}
	if ev, err := f.Parse([]byte("x"), "sig"); err != nil || ev.ID != "e" || f.ParseCalls() != 1 {
		t.Fatalf("parse = %+v, %v", ev, err)
	}
	f.CreateErr = errors.New("boom")
	if _, err := f.CreateSession(context.Background(), SessionInput{}); err == nil {
		t.Fatal("want CreateErr")
	}
}

func TestRetrieveSession(t *testing.T) {
	var c capture
	srv := newStripeServer(t, &c)
	s := NewStripe(testSecretKey, testWebhookSecret, WithBaseURL(srv.URL))
	got, err := s.RetrieveSession(context.Background(), "cs_test_123")
	if err != nil {
		t.Fatal(err)
	}
	if c.method != http.MethodGet || c.path != "/v1/checkout/sessions/cs_test_123" || got.ID != "cs_test_123" || got.URL == "" {
		t.Errorf("request %s %s, got %+v", c.method, c.path, got)
	}
	c.status = http.StatusNotFound
	if _, err := s.RetrieveSession(context.Background(), "cs_gone"); err == nil {
		t.Error("a missing session did not fail")
	}
}

func TestServerError(t *testing.T) {
	if !ServerError(fmt.Errorf("wrap: %w", &stripe.Error{HTTPStatusCode: 500})) || ServerError(&stripe.Error{HTTPStatusCode: 400}) || ServerError(errors.New("timeout")) {
		t.Error("ServerError misclassifies")
	}
}

// ListSessions asks for sessions created since the bound, follows every page, and reads the booking from
// client_reference_id, or from the bookingId metadata of a session made before the reference was sent.
func TestListSessionsPagesAndMapsBookings(t *testing.T) {
	var queries []url.Values
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		queries = append(queries, r.URL.Query())
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Query().Get("starting_after") == "" {
			_, _ = fmt.Fprint(w, `{"object":"list","has_more":true,"url":"/v1/checkout/sessions","data":[
				{"id":"cs_1","object":"checkout.session","status":"open","url":"https://c.test/1","client_reference_id":"b1","mode":"payment","created":1900000100}]}`)
			return
		}
		_, _ = fmt.Fprint(w, `{"object":"list","has_more":false,"url":"/v1/checkout/sessions","data":[
			{"id":"cs_2","object":"checkout.session","status":"complete","payment_status":"paid","payment_intent":"pi_2","metadata":{"bookingId":"b2"},"mode":"payment","created":1900000200}]}`)
	}))
	t.Cleanup(srv.Close)
	s := NewStripe(testSecretKey, testWebhookSecret, WithBaseURL(srv.URL))

	got, err := s.ListSessions(context.Background(), time.Unix(1_900_000_000, 0))
	if err != nil {
		t.Fatal(err)
	}
	if len(queries) != 2 || queries[0].Get("created[gte]") != "1900000000" || queries[1].Get("starting_after") != "cs_1" {
		t.Fatalf("queries = %v", queries)
	}
	if len(got) != 2 || got[0].ID != "cs_1" || got[0].BookingID != "b1" || got[0].Status != SessionOpen || got[0].URL != "https://c.test/1" ||
		got[1].BookingID != "b2" || got[1].Status != SessionComplete || got[1].PaymentIntentID != "pi_2" || got[1].Created.Unix() != 1900000200 {
		t.Fatalf("sessions = %+v", got)
	}

	// A failed page is an error, never a short list.
	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusInternalServerError) }))
	t.Cleanup(bad.Close)
	s = NewStripe(testSecretKey, testWebhookSecret, WithBaseURL(bad.URL))
	if got, err := s.ListSessions(context.Background(), time.Now()); err == nil || got != nil {
		t.Errorf("ListSessions on a 500 = %v, %v", got, err)
	}
}

// The fake models a create whose reply is lost: the session exists, ListSessions shows it, and a rotated key makes a
// different session.
func TestFakeLostCreateReplyIsListed(t *testing.T) {
	f := &Fake{LoseCreateReply: true}
	ctx := context.Background()
	start := time.Now().Add(-time.Minute)
	if _, err := f.CreateSession(ctx, SessionInput{BookingID: "b1", Mode: ModePayment}); err == nil {
		t.Fatal("want the lost reply")
	}
	got, err := f.ListSessions(ctx, start)
	if err != nil || len(got) != 1 || got[0].BookingID != "b1" || got[0].Status != SessionOpen {
		t.Fatalf("listed = %+v, %v", got, err)
	}
	f.LoseCreateReply = false
	again, err := f.CreateSession(ctx, SessionInput{BookingID: "b1", Mode: ModePayment})
	if err != nil || again.ID != got[0].ID {
		t.Fatalf("same key = %+v, %v; want the session already made", again, err)
	}
	other, _ := f.CreateSession(ctx, SessionInput{BookingID: "b1", Mode: ModePayment, IdempotencyKey: "checkout-b1-2"})
	if other.ID == again.ID || len(f.OpenSessions("b1")) != 2 {
		t.Fatalf("rotated key = %+v, open %v", other, f.OpenSessions("b1"))
	}
	if err := f.ExpireSession(ctx, again.ID); err != nil || len(f.OpenSessions("b1")) != 1 {
		t.Fatalf("expire: %v, open %v", err, f.OpenSessions("b1"))
	}
	f.ListErr = errors.New("down")
	if _, err := f.ListSessions(ctx, start); err == nil {
		t.Error("ListErr not returned")
	}
}
