package bookings

import "testing"

func TestValidSubmissionID(t *testing.T) {
	const valid = "11223344-0000-4000-8000-112233445566"
	if !ValidSubmissionID(valid) {
		t.Fatal("rejected a lowercase UUID v4")
	}
	for _, invalid := range []string{"", valid[:35], valid + "0", "11223344_0000-4000-8000-112233445566",
		"11223344-0000-1000-8000-112233445566", "11223344-0000-4000-7000-112233445566",
		"A1223344-0000-4000-8000-112233445566", "g1223344-0000-4000-8000-112233445566"} {
		if ValidSubmissionID(invalid) {
			t.Errorf("accepted %q", invalid)
		}
	}
}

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
	})
}
