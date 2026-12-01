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
	row := f.items[f.keyOf(s.table, key(id))]
	delete(row, "balanceStatus")
	delete(row, "revision")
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

func TestPendingMoneyPrioritizesOldestCheckAndKeepsCancelledRefunds(t *testing.T) {
	eachStore(t, func(t *testing.T, s Store) {
		old := confirmedForBalance(t, s, nil)
		fresh := newBooking(t, s, "11111111111111111111111111111111", nil)
		if err := s.SetStatus(ctx, fresh, StatusPendingPayment, StatusConfirmed); err != nil {
			t.Fatal(err)
		}
		for id, checked := range map[string]string{old: "2026-12-10", fresh: "2026-12-11"} {
			b, err := s.Get(ctx, id)
			if err != nil {
				t.Fatal(err)
			}
			m := b.Money()
			m.Status, m.IntentID, m.CheckedAt = BalanceCharging, "pi_"+id, checked
			if err := s.SaveMoney(ctx, b, m); err != nil {
				t.Fatal(err)
			}
		}
		tr := Transition{From: StatusConfirmed, To: StatusCancelled, Payment: &PaymentFields{BalanceRefundStatus: BalanceRefundOwed}}
		if err := s.Apply(ctx, old, tr); err != nil {
			t.Fatal(err)
		}
		queued, err := s.PendingMoney(ctx, 1)
		if err != nil || len(queued) != 1 || queued[0] != old {
			t.Fatalf("oldest queued booking = %v, %v", queued, err)
		}
		b, err := s.Get(ctx, old)
		if err != nil {
			t.Fatal(err)
		}
		m := b.Money()
		m.Status, m.RefundStatus = BalancePaid, BalanceRefundDone
		if err := s.SaveMoney(ctx, b, m); err != nil {
			t.Fatal(err)
		}
		queued, err = s.PendingMoney(ctx, 2)
		if err != nil || len(queued) != 1 || queued[0] != fresh {
			t.Fatalf("queued after refund = %v, %v", queued, err)
		}
	})
}
