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

// memIntentStore is a versioned store like the DynamoDB one. beforeSave, when set, runs once before the next save, to
// let a second writer in between another's load and save.
type memIntentStore struct {
	data       map[string][]byte
	versions   map[string]int64
	beforeSave func()
	conflicts  int
}

func newMemIntentStore() *memIntentStore {
	return &memIntentStore{data: map[string][]byte{}, versions: map[string]int64{}}
}

func (m *memIntentStore) LoadDevIntents(_ context.Context, id string) ([]byte, int64, error) {
	return m.data[id], m.versions[id], nil
}

func (m *memIntentStore) SaveDevIntents(_ context.Context, id string, data []byte, version int64) (bool, error) {
	if hook := m.beforeSave; hook != nil {
		m.beforeSave = nil
		hook()
	}
	if m.versions[id] != version {
		m.conflicts++
		return false, nil
	}
	m.data[id] = data
	m.versions[id] = version + 1
	return true, nil
}

// Two instances stand for two Lambda containers that share only the store.
func TestDevFakeIntentsSurviveAcrossInstances(t *testing.T) {
	ctx := context.Background()
	store := newMemIntentStore()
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

// A pay and a cancel that run together must not overwrite each other's record: whichever saves second reloads, sees the
// first one's result and fails on it, as Stripe would.
func TestDevFakeConcurrentPayAndCancelDoNotOverwrite(t *testing.T) {
	ctx := context.Background()
	for _, payFirst := range []bool{true, false} {
		store := newMemIntentStore()
		a, b := NewDevFake(), NewDevFake()
		a.SetStore(store)
		b.SetStore(store)
		pi, err := a.CreateIntent(ctx, IntentInput{BookingID: "bk1", CustomerID: "cus_dev_bk1", AmountCents: 9136,
			Purpose: PurposeBalance, IdempotencyKey: "k1", PaymentMethodID: "pm_dev_x"})
		if err != nil {
			t.Fatal(err)
		}
		var otherErr error
		// The racing transition runs and saves between this one's load and save.
		if payFirst {
			store.beforeSave = func() { _, otherErr = b.CancelIntent(ctx, pi.ID) }
			_, err = a.PayFakeIntent(ctx, pi.ID)
		} else {
			store.beforeSave = func() { _, otherErr = b.PayFakeIntent(ctx, pi.ID) }
			_, err = a.CancelIntent(ctx, pi.ID)
		}
		if otherErr != nil {
			t.Fatalf("payFirst=%v: the transition that saved first failed: %v", payFirst, otherErr)
		}
		if store.conflicts != 1 {
			t.Errorf("payFirst=%v: conflicts = %d, want 1", payFirst, store.conflicts)
		}
		// The loser re-ran against the winner's result.
		final, rerr := NewDevFake().withStore(store).RetrieveIntent(ctx, pi.ID)
		if rerr != nil {
			t.Fatal(rerr)
		}
		want := IntentCanceled
		if !payFirst {
			want = IntentSucceeded
		}
		if final.Status != want {
			t.Errorf("payFirst=%v: final status = %q, want %q (err of the second writer: %v)", payFirst, final.Status, want, err)
		}
	}
}

func (d *DevFake) withStore(s IntentStore) *DevFake { d.SetStore(s); return d }

// Writers that keep losing give up with an error instead of overwriting.
func TestDevFakeIntentsGiveUpAfterRepeatedConflicts(t *testing.T) {
	ctx := context.Background()
	store := newMemIntentStore()
	d := NewDevFake().withStore(store)
	if _, err := d.CreateIntent(ctx, IntentInput{BookingID: "bk1", CustomerID: "cus_dev_bk1", AmountCents: 100, IdempotencyKey: "k1"}); err != nil {
		t.Fatal(err)
	}
	bumping := &alwaysConflict{memIntentStore: store}
	d.SetStore(bumping)
	if _, err := d.CreateIntent(ctx, IntentInput{BookingID: "bk1", CustomerID: "cus_dev_bk1", AmountCents: 100, IdempotencyKey: "k2"}); !errors.Is(err, ErrIntentsConflict) {
		t.Errorf("err = %v, want ErrIntentsConflict", err)
	}
}

type alwaysConflict struct{ *memIntentStore }

func (alwaysConflict) SaveDevIntents(context.Context, string, []byte, int64) (bool, error) {
	return false, nil
}

// On one instance, a cancel that runs between a pay's change and its save must neither see the pay's unsaved change nor
// be undone by it: each operation works on its own snapshot, and the shared state changes only when its write wins.
func TestDevFakeSameInstancePayAndCancelUseOwnSnapshots(t *testing.T) {
	ctx := context.Background()
	store := newMemIntentStore()
	d := NewDevFake().withStore(store)
	pi, err := d.CreateIntent(ctx, IntentInput{BookingID: "bk1", CustomerID: "cus_dev_bk1", AmountCents: 9136,
		Purpose: PurposeBalance, IdempotencyKey: "k1", PaymentMethodID: "pm_dev_x"})
	if err != nil {
		t.Fatal(err)
	}
	var cancelErr error
	var sharedDuring string
	store.beforeSave = func() {
		d.mu.Lock()
		sharedDuring = d.intents[pi.ID].Status
		d.mu.Unlock()
		_, cancelErr = d.CancelIntent(ctx, pi.ID)
	}
	if _, err := d.PayFakeIntent(ctx, pi.ID); err == nil {
		t.Error("the pay of an intent cancelled meanwhile succeeded")
	}
	if cancelErr != nil {
		t.Fatalf("cancel: %v", cancelErr)
	}
	if sharedDuring != IntentNeedsConfirm {
		t.Errorf("shared state during the pay's save = %q, want it untouched (%q)", sharedDuring, IntentNeedsConfirm)
	}
	if got, err := d.RetrieveIntent(ctx, pi.ID); err != nil || got.Status != IntentCanceled {
		t.Errorf("same instance: %+v %v, want canceled", got, err)
	}
	if got, err := NewDevFake().withStore(store).RetrieveIntent(ctx, pi.ID); err != nil || got.Status != IntentCanceled {
		t.Errorf("other instance: %+v %v, want canceled", got, err)
	}
	if store.conflicts != 1 {
		t.Errorf("conflicts = %d, want 1", store.conflicts)
	}
}
