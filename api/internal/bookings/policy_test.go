package bookings

import (
	"strings"
	"testing"
	"time"

	"github.com/luke-king-0/Daywagon/api/internal/calendar"
)

func nyTime(t *testing.T, s string) time.Time {
	t.Helper()
	tm, err := time.ParseInLocation("2006-01-02 15:04", s, calendar.NewYork())
	if err != nil {
		t.Fatal(err)
	}
	return tm
}

func paidBooking() Booking {
	b := sample() // drop-off Sat 2026-12-05, window sat-am (8:00 AM), deposit $25
	b.DepositPaymentIntentID = "pi_1"
	return b
}

func TestRefundForBoundary(t *testing.T) {
	cal, p := calendar.DefaultConfig(), DefaultCancelPolicy()
	b := paidBooking()
	start := nyTime(t, "2026-12-05 08:00")
	if got, ok := DropoffStart(cal, b); !ok || !got.Equal(start) {
		t.Fatalf("start = %v %v, want %v", got, ok, start)
	}
	cutoff := start.Add(-72 * time.Hour) // Wed 2026-12-02 08:00
	for _, c := range []struct {
		name string
		now  time.Time
		want int64
		why  string
	}{
		{"well before", cutoff.Add(-24 * time.Hour), 2500, RefundFull},
		{"one minute before the cutoff", cutoff.Add(-time.Minute), 2500, RefundFull},
		{"exactly at the cutoff", cutoff, 2500, RefundFull},
		{"one minute inside", cutoff.Add(time.Minute), 0, RefundLate},
		{"after the drop-off", start.Add(time.Hour), 0, RefundLate},
	} {
		if got, why := p.RefundFor(cal, b, c.now); got != c.want || why != c.why {
			t.Errorf("%s: RefundFor = %d %q, want %d %q", c.name, got, why, c.want, c.why)
		}
	}
	if !AtLeastHoursBefore(cal, b, cutoff, 72) || AtLeastHoursBefore(cal, b, cutoff.Add(time.Minute), 72) {
		t.Error("AtLeastHoursBefore disagrees at the boundary")
	}
}

// The cutoff is 72 elapsed hours before the window starts, in New York time, so it moves an hour on the wall clock
// when daylight saving ends in between (Sunday 2026-11-01, 1:00 PM EST).
func TestRefundForAcrossDaylightSavingEnd(t *testing.T) {
	cal, p := calendar.DefaultConfig(), DefaultCancelPolicy()
	b := paidBooking()
	b.Trip.DropoffDate, b.Trip.DropoffWindow = "2026-11-01", "sun-pm"
	cutoff := nyTime(t, "2026-10-29 14:00") // 13:00 EST minus 72h elapsed = 14:00 EDT
	if got, _ := p.RefundFor(cal, b, cutoff); got != 2500 {
		t.Errorf("at the cutoff = %d", got)
	}
	if got, _ := p.RefundFor(cal, b, cutoff.Add(time.Minute)); got != 0 {
		t.Errorf("a minute inside = %d", got)
	}
}

func TestRefundForOtherCases(t *testing.T) {
	cal := calendar.DefaultConfig()
	now := nyTime(t, "2026-11-20 09:00")
	unpaid := sample() // card saved or not, nothing charged
	if got, why := DefaultCancelPolicy().RefundFor(cal, unpaid, now); got != 0 || why != RefundNoDeposit {
		t.Errorf("unpaid = %d %q", got, why)
	}
	// A configured late refund is capped at the deposit.
	late := CancelPolicy{FullRefundHours: 72, LateRefundCents: 1000}
	b := paidBooking()
	if got, why := late.RefundFor(cal, b, nyTime(t, "2026-12-04 08:00")); got != 1000 || why != RefundLate {
		t.Errorf("late partial = %d %q", got, why)
	}
	if got, _ := (CancelPolicy{FullRefundHours: 72, LateRefundCents: 9999}).RefundFor(cal, b, nyTime(t, "2026-12-04 08:00")); got != 2500 {
		t.Errorf("late refund not capped: %d", got)
	}
	// An unknown window counts as inside the cutoff.
	b.Trip.DropoffWindow = "nope"
	if got, why := DefaultCancelPolicy().RefundFor(cal, b, now); got != 0 || why != RefundLate {
		t.Errorf("unknown window = %d %q", got, why)
	}
	// A self-pickup appointment uses the handoff window start (legacy and new).
	sp := paidBooking()
	sp.SelfPickup, sp.Trip.DropoffWindow = true, "pickup-sat-am"
	if got, ok := DropoffStart(cal, sp); !ok || !got.Equal(nyTime(t, "2026-12-05 09:00")) {
		t.Errorf("legacy self-pickup start = %v %v", got, ok)
	}
	sp.Trip.DropoffDate, sp.Trip.DropoffWindow = "2026-12-07", "wkd-1700"
	if got, ok := DropoffStart(cal, sp); !ok || !got.Equal(nyTime(t, "2026-12-07 17:00")) {
		t.Errorf("weekday self-pickup start = %v %v", got, ok)
	}
	sp.SelfPickup, sp.Trip.DropoffDate, sp.Trip.DropoffWindow = false, "2026-12-05", "wke-1000"
	if got, ok := DropoffStart(cal, sp); !ok || !got.Equal(nyTime(t, "2026-12-05 10:00")) {
		t.Errorf("weekend 2h start = %v %v", got, ok)
	}
}

func TestCancelPolicyTextSelfPickup(t *testing.T) {
	want := "Cancel 72+ hours before pick-up for a full $25 refund. Inside 72 hours the deposit is kept."
	if got := DefaultCancelPolicy().Text(2500, true); got != want {
		t.Errorf("text = %q, want %q", got, want)
	}
}

func TestCancelPolicyDeadline(t *testing.T) {
	cal, p := calendar.DefaultConfig(), DefaultCancelPolicy()
	got, ok := p.Deadline(cal, paidBooking())
	if want := nyTime(t, "2026-12-02 08:00"); !ok || !got.Equal(want) {
		t.Errorf("Deadline = %v %v, want %v", got, ok, want)
	}
	b := paidBooking()
	b.Trip.DropoffWindow = "nope"
	if _, ok := p.Deadline(cal, b); ok {
		t.Error("an unknown window has no deadline")
	}
}

func TestCancelPolicyText(t *testing.T) {
	if got, want := DefaultCancelPolicy().Text(2500, false), "Cancel 72+ hours before delivery for a full $25 refund. Inside 72 hours the deposit is kept."; got != want {
		t.Errorf("text = %q", got)
	}
	got := CancelPolicy{FullRefundHours: 48, LateRefundCents: 1250}.Text(2550, false)
	if !strings.Contains(got, "48+ hours") || !strings.Contains(got, "$25.50") || !strings.Contains(got, "$12.50") {
		t.Errorf("text = %q", got)
	}
}

func TestProductRefundSixtyHoursBeforeDropoff(t *testing.T) {
	b := paidBooking()
	cal := calendar.DefaultConfig()
	start, ok := DropoffStart(cal, b)
	if !ok {
		t.Fatal("expected scheduled dropoff")
	}
	now := start.Add(-60 * time.Hour)
	for _, tc := range []struct {
		product string
		want    int64
		reason  string
	}{
		{"moving-kit", 0, RefundLate},
		{"party", b.Quote.DepositCents, RefundFull},
	} {
		b.Product = tc.product
		amount, reason := CancelPolicyFor(b.Product).RefundFor(cal, b, now)
		if amount != tc.want || reason != tc.reason {
			t.Errorf("%s at 60 hours: got %d (%s), want %d (%s)", tc.product, amount, reason, tc.want, tc.reason)
		}
	}
}
