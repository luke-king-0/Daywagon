package payments

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestIntentIdempotencyExpiresButSuccessAndCancellationAreFinal(t *testing.T) {
	ctx := context.Background()
	f := &Fake{}
	input := IntentInput{BookingID: "booking", CustomerID: "cus", PaymentMethodID: "pm", Purpose: PurposeBalance,
		AmountCents: 100, IdempotencyKey: "create"}
	pi, err := f.CreateIntent(ctx, input)
	if err != nil || pi.Status != IntentNeedsConfirm {
		t.Fatalf("create: %s, %v", pi.Status, err)
	}
	f.QueueIntentOutcomes(FakeLostResponse)
	confirm := ConfirmIntentInput{IntentID: pi.ID, PaymentMethodID: "pm", IdempotencyKey: "confirm"}
	for range 2 {
		if _, err := f.ConfirmIntent(ctx, confirm); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("confirm: %v", err)
		}
	}
	f.Advance(24 * time.Hour)
	other, err := f.CreateIntent(ctx, input)
	if err != nil || other.ID == pi.ID {
		t.Fatalf("expired create key: %v", err)
	}
	if _, err := f.ConfirmIntent(ctx, confirm); err == nil {
		t.Fatal("confirm accepted after success")
	}
	if success, err := f.RetrieveIntent(ctx, pi.ID); err != nil || success.ReceivedCents != 100 {
		t.Fatalf("received: %d, %v", success.ReceivedCents, err)
	}
	if _, err := f.CancelIntent(ctx, other.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.PayFakeIntent(ctx, other.ID); err == nil {
		t.Fatal("on-session confirm accepted after cancellation")
	}
}

func TestStripeIntentWireLifecycle(t *testing.T) {
	const pi = `{"id":"pi_example","object":"payment_intent","customer":"cus_example","amount":7400,"currency":"usd","client_secret":"pi_example_secret_example","metadata":{"bookingId":"b","purpose":"balance"}`
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			t.Error(err)
		}
		check := func(key, want string) {
			t.Helper()
			if got := r.Form.Get(key); got != want {
				t.Errorf("%s %s %s = %q, want %q", r.Method, r.URL.Path, key, got, want)
			}
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.Method + " " + r.URL.Path {
		case "POST /v1/payment_intents":
			if r.Form.Get("metadata[purpose]") == "extra" {
				check("metadata[bookingId]", "b")
				check("metadata[submissionId]", "sub")
				check("metadata[booking_id]", "")
				check("metadata[submission_id]", "")
				_, _ = fmt.Fprint(w, `{"id":"pi_extra","status":"requires_confirmation","metadata":{"bookingId":"b","purpose":"extra","submissionId":"sub"}}`)
				return
			}
			for key, want := range map[string]string{
				"confirm": "false", "confirmation_method": "automatic", "capture_method": "automatic",
				"amount": "7400", "currency": "usd", "customer": "cus_example", "payment_method": "pm_saved",
				"payment_method_types[0]": "card", "metadata[bookingId]": "b", "metadata[purpose]": "balance",
			} {
				check(key, want)
			}
			if r.Header.Get("Idempotency-Key") != "balance-pi:b:0" {
				t.Error("wrong create key")
			}
			_, _ = fmt.Fprint(w, pi+`,"status":"requires_confirmation"}`)
		case "POST /v1/payment_intents/pi_example/confirm":
			check("off_session", "true")
			check("payment_method", "pm_saved")
			if r.Header.Get("Idempotency-Key") != "balance-confirm:pi_example:1" {
				t.Error("wrong confirm key")
			}
			_, _ = fmt.Fprint(w, pi+`,"status":"succeeded","amount_received":7400}`)
		case "GET /v1/payment_intents":
			check("customer", "cus_example")
			if r.Form.Get("starting_after") == "" {
				_, _ = fmt.Fprint(w, `{"object":"list","has_more":true,"data":[`+pi+`,"status":"requires_confirmation"}]}`)
			} else {
				check("starting_after", "pi_example")
				_, _ = fmt.Fprint(w, `{"object":"list","has_more":false,"data":[]}`)
			}
		case "GET /v1/payment_intents/pi_example":
			_, _ = fmt.Fprint(w, pi+`,"status":"requires_payment_method","last_payment_error":{"code":"authentication_required"}}`)
		case "POST /v1/payment_intents/pi_example/cancel":
			_, _ = fmt.Fprint(w, pi+`,"status":"canceled"}`)
		case "GET /v1/refunds":
			check("payment_intent", "pi_example")
			_, _ = fmt.Fprint(w, `{"object":"list","has_more":false,"data":[{"id":"re_1","amount":7400,"status":"succeeded"}]}`)
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()
	ctx := context.Background()
	stripe := NewStripe(testSecretKey, testWebhookSecret, WithBaseURL(server.URL))
	created, err := stripe.CreateIntent(ctx, IntentInput{
		BookingID: "b", CustomerID: "cus_example", PaymentMethodID: "pm_saved", AmountCents: 7400,
		IdempotencyKey: "balance-pi:b:0", Purpose: PurposeBalance,
	})
	if err != nil || created.Status != IntentNeedsConfirm || created.Purpose != PurposeBalance || created.ClientSecret == "" {
		t.Fatalf("create = %s, %v", created.Status, err)
	}
	intents, err := stripe.ListIntents(ctx, "cus_example")
	if err != nil || len(intents) != 1 || intents[0].ID != created.ID || intents[0].BookingID != "b" || intents[0].Purpose != PurposeBalance {
		t.Fatalf("list = %d, %v", len(intents), err)
	}
	extra, err := stripe.CreateIntent(ctx, IntentInput{
		BookingID: "b", CustomerID: "cus_example", PaymentMethodID: "pm_saved", AmountCents: 500,
		IdempotencyKey: "extra-pi:b:sub", Purpose: PurposeExtra, SubmissionID: "sub",
	})
	if err != nil || extra.BookingID != "b" || extra.Purpose != PurposeExtra || extra.SubmissionID != "sub" {
		t.Fatalf("extra metadata = %s %s %s, %v", extra.BookingID, extra.Purpose, extra.SubmissionID, err)
	}
	got, err := stripe.RetrieveIntent(ctx, created.ID)
	if err != nil || got.Status != IntentNeedsMethod || got.ErrorKind != "authentication_required" {
		t.Fatalf("retrieve = %s, %s, %v", got.Status, got.ErrorKind, err)
	}
	got, err = stripe.ConfirmIntent(ctx, ConfirmIntentInput{
		IntentID: created.ID, PaymentMethodID: "pm_saved", IdempotencyKey: "balance-confirm:pi_example:1",
	})
	if err != nil || got.Status != IntentSucceeded || got.ReceivedCents != 7400 {
		t.Fatalf("confirm = %s, %d, %v", got.Status, got.ReceivedCents, err)
	}
	got, err = stripe.CancelIntent(ctx, created.ID)
	if err != nil || got.Status != IntentCanceled {
		t.Fatalf("cancel = %s, %v", got.Status, err)
	}
	refunds, err := stripe.ListRefunds(ctx, created.ID)
	if err != nil || len(refunds) != 1 || refunds[0].AmountCents != 7400 || refunds[0].Status != RefundSucceeded {
		t.Fatalf("refunds = %v, %v", refunds, err)
	}
}

func TestStripeParsesMoneyWebhookTypes(t *testing.T) {
	stripe := NewStripe(testSecretKey, testWebhookSecret)
	for _, eventType := range []string{EventIntentSucceeded, EventIntentFailed, EventIntentCanceled} {
		payload := []byte(fmt.Sprintf(`{"id":"evt","object":"event","type":%q,"data":{"object":{"id":"pi_extra","metadata":{"bookingId":"b","purpose":"extra","submissionId":"sub"}}}}`, eventType))
		got, err := stripe.Parse(payload, sign(payload, time.Now()))
		if err != nil || got.Type != eventType || got.BookingID != "b" || got.Purpose != PurposeExtra ||
			got.SubmissionID != "sub" || got.PaymentIntentID != "pi_extra" {
			t.Fatalf("event = %+v, %v", got, err)
		}
	}
}

func TestStripeReadsPreviouslyWrittenIntentMetadata(t *testing.T) {
	booking, submission := intentMetadata(map[string]string{"booking_id": "b", "submission_id": "sub"})
	if booking != "b" || submission != "sub" {
		t.Fatalf("previous metadata = %q %q", booking, submission)
	}
}
