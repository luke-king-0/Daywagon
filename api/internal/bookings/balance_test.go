package bookings

import (
	"errors"
	"sync"
	"testing"
)

func eachStore(t *testing.T, fn func(t *testing.T, s Store)) {
	t.Helper()
	t.Run("memory", func(t *testing.T) { fn(t, NewMemory()) })
	t.Run("aws", func(t *testing.T) { fn(t, newPlainAWS(&fakeDDB{})) })
}

func confirmedForBalance(t *testing.T, s Store, mut func(*Booking)) string {
	t.Helper()
	id := newBooking(t, s, "0123456789abcdef0123456789abcdef", mut)
	if err := s.SetStatus(ctx, id, StatusPendingPayment, StatusConfirmed); err != nil {
		t.Fatal(err)
	}
	return id
}

func TestBalanceSetOnConfirm(t *testing.T) {
	eachStore(t, func(t *testing.T, s Store) {
		id := confirmedForBalance(t, s, nil)
		b, _ := s.Get(ctx, id)
		if b.BalanceStatus != BalanceDue {
			t.Fatalf("status = %q, want due", b.BalanceStatus)
		}
	})
	eachStore(t, func(t *testing.T, s Store) {
		id := confirmedForBalance(t, s, func(b *Booking) { b.Quote.DepositCents = b.Quote.TotalCents })
		b, _ := s.Get(ctx, id)
		if b.BalanceStatus != BalanceNone {
			t.Fatalf("status = %q, want none", b.BalanceStatus)
		}
		if _, err := s.ClaimBalance(ctx, id, 5); !errors.Is(err, ErrBalanceNotDue) {
			t.Fatalf("claim = %v", err)
		}
	})
}

func TestBalanceClaimOutcomeFlow(t *testing.T) {
	eachStore(t, func(t *testing.T, s Store) {
		id := confirmedForBalance(t, s, nil)
		n, err := s.ClaimBalance(ctx, id, 2)
		if err != nil || n != 1 {
			t.Fatalf("claim = %d, %v", n, err)
		}
		// Still charging: the same attempt comes back.
		if n, err = s.ClaimBalance(ctx, id, 2); err != nil || n != 1 {
			t.Fatalf("reclaim = %d, %v", n, err)
		}
		if err := s.SetBalanceOutcome(ctx, id, 2, BalanceOutcome{Status: BalanceFailed}); !errors.Is(err, ErrWrongStatus) {
			t.Fatalf("wrong attempt = %v", err)
		}
		if err := s.SetBalanceOutcome(ctx, id, 1, BalanceOutcome{Status: BalanceFailed, ErrorKind: "card_declined"}); err != nil {
			t.Fatal(err)
		}
		b, _ := s.Get(ctx, id)
		if b.BalanceStatus != BalanceFailed || b.BalanceErrorKind != "card_declined" || b.BalanceAttempts != 1 {
			t.Fatalf("booking = %+v", b)
		}
		if n, err = s.ClaimBalance(ctx, id, 2); err != nil || n != 2 {
			t.Fatalf("second claim = %d, %v", n, err)
		}
		if err := s.SetBalanceOutcome(ctx, id, 2, BalanceOutcome{Status: BalanceActionRequired, ErrorKind: "authentication_required"}); err != nil {
			t.Fatal(err)
		}
		if _, err = s.ClaimBalance(ctx, id, 2); !errors.Is(err, ErrAttemptsExhausted) {
			t.Fatalf("exhausted = %v", err)
		}
		if n, err = s.ClaimBalance(ctx, id, 0); err != nil || n != 3 {
			t.Fatalf("forced claim = %d, %v", n, err)
		}
		if err := s.SetBalanceOutcome(ctx, id, 3, BalanceOutcome{Status: BalancePaid, PaymentIntentID: "pi_1", PaidAt: "2026-12-05T12:00:00Z"}); err != nil {
			t.Fatal(err)
		}
		b, _ = s.Get(ctx, id)
		if b.BalanceStatus != BalancePaid || b.BalancePaymentIntentID != "pi_1" || b.BalancePaidAt == "" || b.BalanceErrorKind != "" {
			t.Fatalf("paid booking = %+v", b)
		}
		if _, err = s.ClaimBalance(ctx, id, 0); !errors.Is(err, ErrBalanceNotDue) {
			t.Fatalf("claim after paid = %v", err)
		}
	})
}

func TestBalanceClaimRefusesOtherStatuses(t *testing.T) {
	eachStore(t, func(t *testing.T, s Store) {
		id := confirmedForBalance(t, s, nil)
		if err := s.SetStatus(ctx, id, StatusConfirmed, StatusCancelled); err != nil {
			t.Fatal(err)
		}
		if _, err := s.ClaimBalance(ctx, id, 5); !errors.Is(err, ErrWrongStatus) {
			t.Fatalf("cancelled claim = %v", err)
		}
		if _, err := s.ClaimBalance(ctx, "ffffffffffffffffffffffffffffffff", 5); !errors.Is(err, ErrNotFound) {
			t.Fatalf("missing claim = %v", err)
		}
	})
}

func TestBalanceClaimConcurrentOnlyOneIncrements(t *testing.T) {
	eachStore(t, func(t *testing.T, s Store) {
		id := confirmedForBalance(t, s, nil)
		var wg sync.WaitGroup
		got := make([]int, 8)
		var mu sync.Mutex
		for i := range got {
			wg.Add(1)
			go func() {
				defer wg.Done()
				mu.Lock() // the AWS fake is not goroutine safe
				defer mu.Unlock()
				n, err := s.ClaimBalance(ctx, id, 5)
				if err != nil {
					t.Error(err)
				}
				got[i] = n
			}()
		}
		wg.Wait()
		for _, n := range got {
			if n != 1 {
				t.Fatalf("claims = %v, want all attempt 1", got)
			}
		}
	})
}

func TestMarkBalancePaidIdempotent(t *testing.T) {
	eachStore(t, func(t *testing.T, s Store) {
		id := confirmedForBalance(t, s, nil)
		for range 2 {
			if err := s.MarkBalancePaid(ctx, id, "pi_link", "2026-12-05T12:00:00Z"); err != nil {
				t.Fatal(err)
			}
		}
		if err := s.MarkBalancePaid(ctx, id, "pi_other", "later"); err != nil {
			t.Fatal(err)
		}
		b, _ := s.Get(ctx, id)
		if b.BalanceStatus != BalancePaid || b.BalancePaymentIntentID != "pi_link" {
			t.Fatalf("booking = %+v", b)
		}
	})
}

func TestExtrasBothStores(t *testing.T) {
	eachStore(t, func(t *testing.T, s Store) {
		id := confirmedForBalance(t, s, nil)
		for _, e := range []ExtraCharge{
			{ID: "aa", Kind: ExtraLate, AmountCents: 1500, Status: ExtraCharging, Note: "an hour late", CreatedAt: "2026-12-12T10:00:00Z"},
			{ID: "bb", Kind: ExtraDamage, AmountCents: 4000, Status: ExtraCharging, CreatedAt: "2026-12-12T10:01:00Z"},
		} {
			if err := s.AddExtra(ctx, id, e); err != nil {
				t.Fatal(err)
			}
		}
		if err := s.SetExtraOutcome(ctx, id, "bb", ExtraPaid, "pi_x", ""); err != nil {
			t.Fatal(err)
		}
		if err := s.SetExtraOutcome(ctx, id, "aa", ExtraFailed, "", "card_declined"); err != nil {
			t.Fatal(err)
		}
		if err := s.SetExtraOutcome(ctx, id, "aa", ExtraPaid, "pi_y", ""); !errors.Is(err, ErrWrongStatus) {
			t.Fatalf("second outcome = %v", err)
		}
		if err := s.SetExtraOutcome(ctx, id, "zz", ExtraPaid, "pi_y", ""); !errors.Is(err, ErrWrongStatus) {
			t.Fatalf("unknown extra = %v", err)
		}
		b, _ := s.Get(ctx, id)
		if len(b.Extras) != 2 || b.Extras[0].Status != ExtraFailed || b.Extras[0].ErrorKind != "card_declined" || b.Extras[0].Note != "an hour late" ||
			b.Extras[1].Status != ExtraPaid || b.Extras[1].PaymentIntentID != "pi_x" || b.Extras[1].AmountCents != 4000 {
			t.Fatalf("extras = %+v", b.Extras)
		}
		if err := s.AddExtra(ctx, "ffffffffffffffffffffffffffffffff", ExtraCharge{ID: "c"}); !errors.Is(err, ErrNotFound) {
			t.Fatalf("missing booking = %v", err)
		}
	})
}

func TestBalanceRefundIDPayment(t *testing.T) {
	eachStore(t, func(t *testing.T, s Store) {
		id := confirmedForBalance(t, s, nil)
		if err := s.SetPayment(ctx, id, PaymentFields{BalanceRefundID: "re_1"}); err != nil {
			t.Fatal(err)
		}
		b, _ := s.Get(ctx, id)
		if b.BalanceRefundID != "re_1" {
			t.Fatalf("refund id = %q", b.BalanceRefundID)
		}
	})
}
