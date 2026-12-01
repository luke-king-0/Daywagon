package bookings

import (
	"errors"
	"testing"
)

func TestMoneyPinsOneIntentAndChecksCancellation(t *testing.T) {
	eachStore(t, func(t *testing.T, s Store) {
		id := confirmedForBalance(t, s, nil)
		original, err := s.Get(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		first, second := original.Money(), original.Money()
		first.IntentID, first.Status = "pi_first", BalanceCharging
		second.IntentID = "pi_second"
		if err := s.SaveMoney(ctx, original, first); err != nil {
			t.Fatal(err)
		}
		if err := s.SaveMoney(ctx, original, second); !errors.Is(err, ErrMoneyChanged) {
			t.Fatalf("second attachment: %v", err)
		}
		tr := Transition{From: StatusConfirmed, To: StatusCancelled, ExpectedBalanceIntent: &original.BalancePaymentIntentID}
		if err := s.Apply(ctx, id, tr); !errors.Is(err, ErrMoneyChanged) {
			t.Fatalf("cancel with stale intent: %v", err)
		}
		pinned, err := s.Get(ctx, id)
		if err != nil || pinned.BalancePaymentIntentID != first.IntentID {
			t.Fatalf("read pinned intent: %s, %v", pinned.BalancePaymentIntentID, err)
		}
		if err := s.SaveMoney(ctx, pinned, second); err == nil {
			t.Fatal("replaced pinned intent")
		}
		tr.ExpectedBalanceIntent = &pinned.BalancePaymentIntentID
		if err := s.Apply(ctx, id, tr); err != nil {
			t.Fatal(err)
		}
		if err := s.SaveMoney(ctx, pinned, first); !errors.Is(err, ErrMoneyChanged) {
			t.Fatalf("published stale money after cancellation: %v", err)
		}
	})
}

func TestMoneyWritesLegacyBookingWithoutBalanceAttributes(t *testing.T) {
	f := &fakeDDB{}
	s := newPlainAWS(f)
	id := confirmedForBalance(t, s, nil)
	delete(f.items[f.keyOf(s.table, key(id))], "balanceStatus")
	b, err := s.Get(ctx, id)
	if err != nil || b.BalanceStatus != "" {
		t.Fatalf("legacy read: %q, %v", b.BalanceStatus, err)
	}
	first := b.Money()
	first.IntentID, first.Status, first.Attempts = "pi_legacy", BalanceCharging, 1
	if err := s.SaveMoney(ctx, b, first); err != nil {
		t.Fatal(err)
	}
	b, err = s.Get(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	paid := b.Money()
	paid.Status = BalancePaid
	if err := s.SaveMoney(ctx, b, paid); err != nil {
		t.Fatal(err)
	}
}
