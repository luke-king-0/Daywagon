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
)

type moneyReq struct {
	method, path, auth, idem string
	form                     url.Values
}

// newMoneyServer answers every request with the canned status and body, and records the last request.
func newMoneyServer(t *testing.T, got *moneyReq, status int, body string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		*got = moneyReq{r.Method, r.URL.Path, r.Header.Get("Authorization"), r.Header.Get("Idempotency-Key"), r.PostForm}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = fmt.Fprint(w, body)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func chargeInput() ChargeInput {
	return ChargeInput{BookingID: "b0b1", CustomerID: "cus_1", PaymentMethodID: "pm_1", AmountCents: 2500, IdempotencyKey: "approve:b0b1"}
}

func TestChargeOffSessionRequestShape(t *testing.T) {
	var got moneyReq
	srv := newMoneyServer(t, &got, 200, `{"id":"pi_123","object":"payment_intent","status":"succeeded"}`)
	s := NewStripe(testSecretKey, testWebhookSecret, WithBaseURL(srv.URL))

	c, err := s.ChargeOffSession(context.Background(), chargeInput())
	if err != nil || c.PaymentIntentID != "pi_123" {
		t.Fatalf("charge = %+v, %v", c, err)
	}
	if got.method != http.MethodPost || got.path != "/v1/payment_intents" || got.auth != "Bearer "+testSecretKey {
		t.Fatalf("request = %+v", got)
	}
	if got.idem != "approve:b0b1" {
		t.Errorf("idempotency key = %q", got.idem)
	}
	want := map[string]string{
		"amount": "2500", "currency": "usd", "customer": "cus_1", "payment_method": "pm_1",
		"confirm": "true", "off_session": "true", "payment_method_types[0]": "card", "metadata[bookingId]": "b0b1",
	}
	for k, v := range want {
		if got.form.Get(k) != v {
			t.Errorf("form[%s] = %q, want %q", k, got.form.Get(k), v)
		}
	}
}

func TestChargeOffSessionValidatesInput(t *testing.T) {
	s := NewStripe(testSecretKey, testWebhookSecret, WithBaseURL("http://127.0.0.1:1"))
	for name, mut := range map[string]func(*ChargeInput){
		"amount": func(c *ChargeInput) { c.AmountCents = 0 }, "customer": func(c *ChargeInput) { c.CustomerID = "" },
		"method": func(c *ChargeInput) { c.PaymentMethodID = "" }, "key": func(c *ChargeInput) { c.IdempotencyKey = "" },
	} {
		in := chargeInput()
		mut(&in)
		if _, err := s.ChargeOffSession(context.Background(), in); err == nil {
			t.Errorf("%s: want an error", name)
		}
	}
}

func TestChargeOffSessionErrorMapping(t *testing.T) {
	cardErr := func(code string) string {
		return fmt.Sprintf(`{"error":{"type":"card_error","code":%q,"message":"x"}}`, code)
	}
	cases := []struct {
		name   string
		status int
		body   string
		is     error
		not    error
	}{
		{"authentication_required", 402, cardErr("authentication_required"), ErrAuthenticationRequired, ErrCardDeclined},
		{"card_declined", 402, cardErr("card_declined"), ErrCardDeclined, ErrAuthenticationRequired},
		{"expired_card", 402, cardErr("expired_card"), ErrCardDeclined, ErrAuthenticationRequired},
		{"incorrect_cvc", 402, cardErr("incorrect_cvc"), ErrCardDeclined, ErrAuthenticationRequired},
		{"card error without a code", 402, `{"error":{"type":"card_error","message":"x"}}`, ErrCardDeclined, ErrAuthenticationRequired},
		{"requires_action status", 200, `{"id":"pi_1","object":"payment_intent","status":"requires_action"}`, ErrAuthenticationRequired, ErrCardDeclined},
		{"requires_payment_method status", 200, `{"id":"pi_1","object":"payment_intent","status":"requires_payment_method"}`, ErrCardDeclined, ErrAuthenticationRequired},
		{"api error", 500, `{"error":{"type":"api_error","message":"x"}}`, nil, ErrCardDeclined},
		{"bad request", 400, `{"error":{"type":"invalid_request_error","code":"resource_missing","message":"x"}}`, nil, ErrCardDeclined},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var got moneyReq
			srv := newMoneyServer(t, &got, tc.status, tc.body)
			s := NewStripe(testSecretKey, testWebhookSecret, WithBaseURL(srv.URL))
			_, err := s.ChargeOffSession(context.Background(), chargeInput())
			if err == nil {
				t.Fatal("want an error")
			}
			if tc.is != nil && !errors.Is(err, tc.is) {
				t.Errorf("err = %v, want Is %v", err, tc.is)
			}
			if errors.Is(err, tc.not) {
				t.Errorf("err = %v must not be %v", err, tc.not)
			}
			if tc.is == nil && (errors.Is(err, ErrAuthenticationRequired) || errors.Is(err, ErrCardDeclined)) {
				t.Errorf("a non-card error was mapped to a typed error: %v", err)
			}
			if strings.Contains(err.Error(), testSecretKey) {
				t.Errorf("error leaks the key: %v", err)
			}
		})
	}
}

func TestRefundRequestShape(t *testing.T) {
	var got moneyReq
	srv := newMoneyServer(t, &got, 200, `{"id":"re_123","object":"refund","status":"succeeded"}`)
	s := NewStripe(testSecretKey, testWebhookSecret, WithBaseURL(srv.URL))

	r, err := s.Refund(context.Background(), RefundInput{PaymentIntentID: "pi_1", IdempotencyKey: "refund:b0b1"})
	if err != nil || r.RefundID != "re_123" {
		t.Fatalf("refund = %+v, %v", r, err)
	}
	if got.method != http.MethodPost || got.path != "/v1/refunds" || got.idem != "refund:b0b1" || got.auth != "Bearer "+testSecretKey {
		t.Fatalf("request = %+v", got)
	}
	if got.form.Get("payment_intent") != "pi_1" || got.form.Has("amount") {
		t.Errorf("form = %v, want the whole payment", got.form)
	}
	if _, err := s.Refund(context.Background(), RefundInput{PaymentIntentID: "pi_1", AmountCents: 500, IdempotencyKey: "k"}); err != nil {
		t.Fatal(err)
	}
	if got.form.Get("amount") != "500" {
		t.Errorf("amount = %q", got.form.Get("amount"))
	}
	if _, err := s.Refund(context.Background(), RefundInput{PaymentIntentID: "pi_1"}); err == nil {
		t.Error("want an error without a key")
	}
	if _, err := s.Refund(context.Background(), RefundInput{IdempotencyKey: "k"}); err == nil {
		t.Error("want an error without a payment intent")
	}
}

func TestRefundError(t *testing.T) {
	var got moneyReq
	srv := newMoneyServer(t, &got, 400, `{"error":{"type":"invalid_request_error","code":"charge_already_refunded","message":"x"}}`)
	s := NewStripe(testSecretKey, testWebhookSecret, WithBaseURL(srv.URL))
	if _, err := s.Refund(context.Background(), RefundInput{PaymentIntentID: "pi_1", IdempotencyKey: "k"}); err == nil {
		t.Fatal("want an error")
	}
}

func TestSetupPaymentMethod(t *testing.T) {
	var got moneyReq
	srv := newMoneyServer(t, &got, 200, `{"id":"seti_1","object":"setup_intent","payment_method":"pm_9","status":"succeeded"}`)
	s := NewStripe(testSecretKey, testWebhookSecret, WithBaseURL(srv.URL))
	pm, err := s.SetupPaymentMethod(context.Background(), "seti_1")
	if err != nil || pm != "pm_9" {
		t.Fatalf("pm = %q, %v", pm, err)
	}
	if got.method != http.MethodGet || got.path != "/v1/setup_intents/seti_1" {
		t.Errorf("request = %+v", got)
	}

	srv2 := newMoneyServer(t, &got, 200, `{"id":"seti_1","object":"setup_intent","status":"requires_payment_method"}`)
	s2 := NewStripe(testSecretKey, testWebhookSecret, WithBaseURL(srv2.URL))
	if _, err := s2.SetupPaymentMethod(context.Background(), "seti_1"); err == nil {
		t.Error("want an error when the setup intent has no payment method")
	}
	srv3 := newMoneyServer(t, &got, 404, `{"error":{"type":"invalid_request_error","message":"x"}}`)
	s3 := NewStripe(testSecretKey, testWebhookSecret, WithBaseURL(srv3.URL))
	if _, err := s3.SetupPaymentMethod(context.Background(), "seti_1"); err == nil {
		t.Error("want an error on a Stripe failure")
	}
}

func TestCreateSessionIdempotencyKeyOverrideAndSetupCustomer(t *testing.T) {
	var c capture
	srv := newStripeServer(t, &c)
	s := NewStripe(testSecretKey, testWebhookSecret, WithBaseURL(srv.URL))

	in := baseInput(ModePayment)
	in.IdempotencyKey = "pay-b0b1"
	if _, err := s.CreateSession(context.Background(), in); err != nil {
		t.Fatal(err)
	}
	if c.idem != "pay-b0b1" {
		t.Errorf("idempotency key = %q", c.idem)
	}
	if _, err := s.CreateSession(context.Background(), baseInput(ModeSetup)); err != nil {
		t.Fatal(err)
	}
	if c.idem != "checkout-b0b1" || c.form.Get("customer_creation") != "always" {
		t.Errorf("setup request: key %q, customer_creation %q", c.idem, c.form.Get("customer_creation"))
	}
}

func TestParseExposesStripeIds(t *testing.T) {
	s := NewStripe(testSecretKey, testWebhookSecret)
	mk := func(obj string) []byte {
		return []byte(`{"id":"evt_1","object":"event","api_version":"2020-08-27","type":"checkout.session.completed","data":{"object":` + obj + `}}`)
	}
	pay := mk(`{"id":"cs_1","object":"checkout.session","mode":"payment","payment_status":"paid","payment_intent":"pi_1","customer":"cus_1","setup_intent":null,"metadata":{"bookingId":"b1"}}`)
	got, err := s.Parse(pay, sign(pay, time.Now()))
	want := Event{ID: "evt_1", Type: EventCompleted, BookingID: "b1", SessionID: "cs_1", PaymentStatus: "paid", Mode: "payment", PaymentIntentID: "pi_1", CustomerID: "cus_1"}
	if err != nil || got != want {
		t.Fatalf("payment event = %+v, %v", got, err)
	}
	setup := mk(`{"id":"cs_2","object":"checkout.session","mode":"setup","payment_status":"no_payment_required","payment_intent":null,"customer":"cus_2","setup_intent":"seti_2","metadata":{"bookingId":"b2"}}`)
	got, err = s.Parse(setup, sign(setup, time.Now()))
	want = Event{ID: "evt_1", Type: EventCompleted, BookingID: "b2", SessionID: "cs_2", PaymentStatus: "no_payment_required", Mode: "setup", CustomerID: "cus_2", SetupIntentID: "seti_2"}
	if err != nil || got != want {
		t.Fatalf("setup event = %+v, %v", got, err)
	}
}

func TestFakeMoney(t *testing.T) {
	f := &Fake{}
	ctx := context.Background()
	c1, err := f.ChargeOffSession(ctx, chargeInput())
	if err != nil || c1.PaymentIntentID != "pi_fake_b0b1" {
		t.Fatalf("charge = %+v, %v", c1, err)
	}
	f.ChargeErr = ErrCardDeclined
	if c2, err := f.ChargeOffSession(ctx, chargeInput()); err != nil || c2 != c1 {
		t.Errorf("a repeated key must replay the first success: %+v, %v", c2, err)
	}
	other := chargeInput()
	other.IdempotencyKey = "k2"
	if _, err := f.ChargeOffSession(ctx, other); !errors.Is(err, ErrCardDeclined) {
		t.Errorf("err = %v", err)
	}
	if len(f.Charges()) != 3 {
		t.Errorf("charges = %d", len(f.Charges()))
	}

	f.RefundErr = errors.New("boom")
	if _, err := f.Refund(ctx, RefundInput{PaymentIntentID: "pi_1", IdempotencyKey: "r"}); err == nil {
		t.Fatal("want RefundErr")
	}
	f.RefundErr = nil
	r1, err := f.Refund(ctx, RefundInput{PaymentIntentID: "pi_1", IdempotencyKey: "r"})
	if err != nil || r1.RefundID != "re_fake_pi_1" {
		t.Fatalf("refund = %+v, %v", r1, err)
	}
	if r2, _ := f.Refund(ctx, RefundInput{PaymentIntentID: "pi_1", IdempotencyKey: "r"}); r2 != r1 || f.CreatedRefunds() != 1 || len(f.Refunds()) != 3 {
		t.Errorf("replay = %+v, created %d", r2, f.CreatedRefunds())
	}
	pm, err := f.SetupPaymentMethod(ctx, "seti_1")
	if err != nil || pm != "pm_fake_seti_1" {
		t.Errorf("pm = %q, %v", pm, err)
	}
	f.SetupPMErr = errors.New("boom")
	if _, err := f.SetupPaymentMethod(ctx, "seti_1"); err == nil {
		t.Error("want SetupPMErr")
	}
}

func TestIntentPaymentMethodAndExpireSession(t *testing.T) {
	var got moneyReq
	srv := newMoneyServer(t, &got, 200, `{"id":"pi_1","object":"payment_intent","payment_method":"pm_7","status":"succeeded"}`)
	s := NewStripe(testSecretKey, testWebhookSecret, WithBaseURL(srv.URL))
	pm, err := s.IntentPaymentMethod(context.Background(), "pi_1")
	if err != nil || pm != "pm_7" || got.method != http.MethodGet || got.path != "/v1/payment_intents/pi_1" {
		t.Fatalf("pm = %q, %v, request %+v", pm, err, got)
	}
	srv2 := newMoneyServer(t, &got, 200, `{"id":"pi_1","object":"payment_intent","status":"succeeded"}`)
	if _, err := NewStripe(testSecretKey, testWebhookSecret, WithBaseURL(srv2.URL)).IntentPaymentMethod(context.Background(), "pi_1"); err == nil {
		t.Error("want an error without a payment method")
	}

	srv3 := newMoneyServer(t, &got, 200, `{"id":"cs_1","object":"checkout.session","status":"expired"}`)
	if err := NewStripe(testSecretKey, testWebhookSecret, WithBaseURL(srv3.URL)).ExpireSession(context.Background(), "cs_1"); err != nil {
		t.Fatal(err)
	}
	if got.method != http.MethodPost || got.path != "/v1/checkout/sessions/cs_1/expire" {
		t.Errorf("request = %+v", got)
	}
	srv4 := newMoneyServer(t, &got, 400, `{"error":{"type":"invalid_request_error","message":"x"}}`)
	if err := NewStripe(testSecretKey, testWebhookSecret, WithBaseURL(srv4.URL)).ExpireSession(context.Background(), "cs_1"); err == nil {
		t.Error("want an error")
	}
}

func TestDefiniteFailure(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		want bool
	}{
		{"400", fmt.Errorf("wrap: %w", &stripe.Error{HTTPStatusCode: 400}), true},
		{"402", &stripe.Error{HTTPStatusCode: 402}, true},
		{"409", &stripe.Error{HTTPStatusCode: http.StatusConflict}, false},
		{"429", &stripe.Error{HTTPStatusCode: http.StatusTooManyRequests}, false},
		{"500", &stripe.Error{HTTPStatusCode: 500}, false},
		{"503", &stripe.Error{HTTPStatusCode: 503}, false},
		{"deadline", context.DeadlineExceeded, false},
		{"plain", errors.New("boom"), false},
	} {
		if got := DefiniteFailure(tc.err); got != tc.want {
			t.Errorf("%s: DefiniteFailure = %v, want %v", tc.name, got, tc.want)
		}
	}
}
