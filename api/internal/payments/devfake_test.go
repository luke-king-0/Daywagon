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

type memIntentStore struct{ data map[string][]byte }

func (m *memIntentStore) LoadDevIntents(_ context.Context, id string) ([]byte, error) {
	return m.data[id], nil
}

func (m *memIntentStore) SaveDevIntents(_ context.Context, id string, data []byte) error {
	m.data[id] = data
	return nil
}

// Two instances stand for two Lambda containers that share only the store.
func TestDevFakeIntentsSurviveAcrossInstances(t *testing.T) {
	ctx := context.Background()
	store := &memIntentStore{data: map[string][]byte{}}
	a, b := NewDevFake(), NewDevFake()
	a.SetStore(store)
	b.SetStore(store)

	pi, err := a.CreateIntent(ctx, IntentInput{BookingID: "bk1", CustomerID: "cus_dev_bk1", AmountCents: 9136,
		Purpose: PurposeBalance, IdempotencyKey: "k1", PaymentMethodID: "pm_dev_x"})
	if err != nil {
		t.Fatal(err)
	}
	got, err := b.RetrieveIntent(ctx, pi.ID)
	if err != nil || got.AmountCents != 9136 || got.Status != IntentNeedsConfirm {
		t.Fatalf("other instance Retrieve = %+v, %v", got, err)
	}
	if list, err := b.ListIntents(ctx, "cus_dev_bk1"); err != nil || len(list) != 1 || list[0].ID != pi.ID {
		t.Fatalf("other instance List = %+v, %v", list, err)
	}
	// Off-session confirm needs authentication on the fake; the customer then pays on a third instance.
	if _, err := b.ConfirmIntent(ctx, ConfirmIntentInput{IntentID: pi.ID, PaymentMethodID: "pm_dev_x", IdempotencyKey: "c1"}); !errors.Is(err, ErrAuthenticationRequired) {
		t.Fatalf("ConfirmIntent err = %v, want ErrAuthenticationRequired", err)
	}
	c := NewDevFake()
	c.SetStore(store)
	paid, err := c.PayFakeIntent(ctx, pi.ID)
	if err != nil || paid.Status != IntentSucceeded || paid.ReceivedCents != 9136 {
		t.Fatalf("PayFakeIntent = %+v, %v", paid, err)
	}
	if got, err := a.RetrieveIntent(ctx, pi.ID); err != nil || got.Status != IntentSucceeded {
		t.Fatalf("first instance after pay = %+v, %v", got, err)
	}
	// A new intent for the same booking on another instance never reuses the first one's id.
	next, err := c.CreateIntent(ctx, IntentInput{BookingID: "bk1", CustomerID: "cus_dev_bk1", AmountCents: 500, IdempotencyKey: "k2"})
	if err != nil || next.ID == pi.ID {
		t.Fatalf("second intent = %+v, %v", next, err)
	}
	// Without a store an instance still only sees its own intents.
	if _, err := NewDevFake().RetrieveIntent(ctx, pi.ID); err == nil {
		t.Error("an instance with no store found another instance's intent")
	}
}
