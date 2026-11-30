package payments

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestDevFake(t *testing.T) {
	ctx := context.Background()
	d := NewDevFake()

	sess, err := d.CreateSession(ctx, SessionInput{
		BookingID:  "b123",
		Mode:       ModePayment,
		ExpiresAt:  time.Now().Add(time.Hour),
		SuccessURL: "https://dev.example/?booking=b123&status=success",
		CancelURL:  "https://dev.example/?booking=b123&status=cancel",
	})
	if err != nil || sess.ID != "cs_dev_b123" || sess.URL != "https://dev.example/?booking=b123&status=success" {
		t.Fatalf("CreateSession = %+v, %v", sess, err)
	}

	if _, err := d.Parse([]byte(`{"id":"evt_1"}`), "t=1,v1=bad"); !errors.Is(err, ErrInvalidSignature) {
		t.Fatalf("Parse = %v, want ErrInvalidSignature", err)
	}

	if pm, err := d.SetupPaymentMethod(ctx, "seti_1"); err != nil || pm != "pm_dev_seti_1" {
		t.Errorf("SetupPaymentMethod = %q, %v", pm, err)
	}
	if pm, err := d.IntentPaymentMethod(ctx, "pi_1"); err != nil || pm != "pm_dev_pi_1" {
		t.Errorf("IntentPaymentMethod = %q, %v", pm, err)
	}
	if ch, err := d.ChargeOffSession(ctx, ChargeInput{BookingID: "b123"}); err != nil || ch.PaymentIntentID != "pi_dev_b123" {
		t.Errorf("ChargeOffSession = %+v, %v", ch, err)
	}
	if res, err := d.Refund(ctx, RefundInput{PaymentIntentID: "pi_1"}); err != nil || res.RefundID != "re_dev_pi_1" {
		t.Errorf("Refund = %+v, %v", res, err)
	}
	if err := d.ExpireSession(ctx, "cs_dev_b123"); err != nil {
		t.Errorf("ExpireSession = %v", err)
	}
}
