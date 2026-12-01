package payments

import (
	"context"
	"errors"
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
