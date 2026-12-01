package bookings

import (
	"errors"
	"testing"
)

func TestApplyRejectsStaleRevisionAndMoneyVersion(t *testing.T) {
	eachStore(t, func(t *testing.T, s Store) {
		id := confirmedForBalance(t, s, nil)
		b, err := s.Get(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.SaveMoney(ctx, b, b.Money()); err != nil {
			t.Fatal(err)
		}
		tr := Transition{From: StatusConfirmed, To: StatusDelivered, ExpectedMoneyVersion: &b.MoneyVersion}
		if err := s.Apply(ctx, id, tr); !errors.Is(err, ErrMoneyChanged) {
			t.Fatalf("stale money version: %v", err)
		}
		stale := b.Revision - 1
		tr.ExpectedMoneyVersion, tr.ExpectedRevision = nil, &stale
		if err := s.Apply(ctx, id, tr); !errors.Is(err, ErrTripChanged) {
			t.Fatalf("stale revision: %v", err)
		}
		if fresh, err := s.Get(ctx, id); err != nil || fresh.Status != StatusConfirmed || len(fresh.History) != 0 {
			t.Fatalf("stale transition was applied: %s, %v", fresh.Status, err)
		}
	})
}

func TestCancellationClearsQueueAndFailsAnUnpinnedExtra(t *testing.T) {
	eachStore(t, func(t *testing.T, s Store) {
		id := confirmedForBalance(t, s, nil)
		ids, err := s.PendingMoney(ctx, 1)
		if err != nil || len(ids) != 1 || ids[0] != id {
			t.Fatalf("due balance missing from queue: %v, %v", ids, err)
		}
		b, err := s.Get(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		money := b.Money()
		money.Extras = []ExtraCharge{{ID: "extra", Status: ExtraCharging}}
		if err := s.SaveMoney(ctx, b, money); err != nil {
			t.Fatal(err)
		}
		version := b.MoneyVersion + 1
		tr := Transition{From: StatusConfirmed, To: StatusCancelled, ExpectedMoneyVersion: &version}
		if err := s.Apply(ctx, id, tr); err != nil {
			t.Fatal(err)
		}
		cancelled, err := s.Get(ctx, id)
		if err != nil || cancelled.Status != StatusCancelled || len(cancelled.Extras) != 1 ||
			cancelled.Extras[0].Status != ExtraFailed || cancelled.Extras[0].ErrorKind != "canceled" {
			t.Fatalf("cancelled snapshot: %s, %+v, %v", cancelled.Status, cancelled.Extras, err)
		}
		if ids, err := s.PendingMoney(ctx, 1); err != nil || len(ids) != 0 {
			t.Fatalf("cancelled booking still queued: %v, %v", ids, err)
		}
	})
}

func TestRetiringABalancePinAdvancesGenerationOnBothStores(t *testing.T) {
	eachStore(t, func(t *testing.T, s Store) {
		id := confirmedForBalance(t, s, nil)
		b, err := s.Get(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		m := b.Money()
		m.IntentID, m.Attempts, m.LastAttemptDate = "pi_canceled", 1, "2026-12-05"
		if err := s.SaveMoney(ctx, b, m); err != nil {
			t.Fatal(err)
		}
		b, err = s.Get(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		m = b.Money()
		m.IntentID = ""
		if err := s.SaveMoney(ctx, b, m); err == nil {
			t.Fatal("removed pin without advancing generation")
		}
		m.IntentGeneration++
		if err := s.SaveMoney(ctx, b, m); err != nil {
			t.Fatal(err)
		}
		b, err = s.Get(ctx, id)
		if err != nil || b.BalanceIntentGeneration != 1 || b.BalancePaymentIntentID != "" || b.BalanceLastAttemptDate != "2026-12-05" {
			t.Fatalf("retired pin: %s, generation %d, date %s, %v", b.BalancePaymentIntentID, b.BalanceIntentGeneration, b.BalanceLastAttemptDate, err)
		}
		m = b.Money()
		m.IntentID = "pi_replacement"
		if err := s.SaveMoney(ctx, b, m); err != nil {
			t.Fatal(err)
		}
	})
}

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
		if err != nil || len(queued) != 2 || queued[0] != old || queued[1] != fresh {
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
