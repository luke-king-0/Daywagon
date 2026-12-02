package bookings

import (
	"fmt"
	"time"

	"github.com/luke-king-0/Daywagon/api/internal/calendar"
	"github.com/luke-king-0/Daywagon/api/internal/pricing"
)

// Refund reasons returned by RefundFor.
const (
	RefundFull      = "full_refund"
	RefundLate      = "late_cancel"
	RefundNoDeposit = "no_deposit_paid"
)

const (
	// MaxReschedules is how many times a customer may move a booking's dates.
	MaxReschedules = 2
)

// CancelPolicy is the customer cancel and reschedule cutoff. The default is roadmap D8: the full deposit back at 72
// or more hours before the drop-off window starts, the deposit kept inside 72 hours. The founder's final choice
// changes only these numbers and the text.
type CancelPolicy struct {
	// FullRefundHours is how many hours before the drop-off window starts a cancel still gets the full deposit. A
	// reschedule uses the same cutoff, measured from the booking's CURRENT drop-off (not the first one).
	FullRefundHours int
	// LateRefundCents is what comes back inside that window (zero keeps the whole deposit).
	LateRefundCents int64
}

// DefaultCancelPolicy is D8 (72 hours for moving totes).
func DefaultCancelPolicy() CancelPolicy { return CancelPolicy{FullRefundHours: 72, LateRefundCents: 0} }

// PartyCancelPolicy is the looser 48-hour weather/cancel/reschedule window for party rentals.
func PartyCancelPolicy() CancelPolicy { return CancelPolicy{FullRefundHours: 48, LateRefundCents: 0} }

// CancelPolicyFor returns the active cancellation rule for the booked product.
func CancelPolicyFor(product string) CancelPolicy {
	if product == pricing.Party {
		return PartyCancelPolicy()
	}
	return DefaultCancelPolicy()
}

// DropoffStart is when the booking's drop-off (or self-pickup appointment) window starts, in New York time. ok is
// false when the date or window is unknown.
func DropoffStart(cal calendar.Config, b Booking) (time.Time, bool) {
	d := b.Trip.DropoffDate
	if !d.Valid() {
		return time.Time{}, false
	}
	w, ok := cal.FindWindow(b.Trip.DropoffWindow, b.SelfPickup)
	if !ok {
		return time.Time{}, false
	}
	loc := cal.Location
	if loc == nil {
		loc = calendar.NewYork()
	}
	t, err := time.ParseInLocation("2006-01-02", string(d), loc)
	if err != nil {
		return time.Time{}, false
	}
	y, m, day := t.Date()
	return time.Date(y, m, day, w.StartMinute/60, w.StartMinute%60, 0, 0, loc), true
}

// AtLeastHoursBefore reports whether now is at least hours before the booking's drop-off window starts. An unknown
// window counts as inside the cutoff.
func AtLeastHoursBefore(cal calendar.Config, b Booking, now time.Time, hours int) bool {
	start, ok := DropoffStart(cal, b)
	return ok && start.Sub(now) >= time.Duration(hours)*time.Hour
}

// RefundFor is what a customer cancel would refund right now, in cents, and why. Only a paid deposit can come back:
// a booking in review whose card is saved but not charged refunds nothing.
func (p CancelPolicy) RefundFor(cal calendar.Config, b Booking, now time.Time) (int64, string) {
	if b.DepositPaymentIntentID == "" || b.Quote.DepositCents <= 0 {
		return 0, RefundNoDeposit
	}
	if AtLeastHoursBefore(cal, b, now, p.FullRefundHours) {
		return b.Quote.DepositCents, RefundFull
	}
	return min(p.LateRefundCents, b.Quote.DepositCents), RefundLate
}

// Deadline is the last moment a cancel or date change is free: FullRefundHours before the drop-off window starts. ok
// is false when the date or window is unknown.
func (p CancelPolicy) Deadline(cal calendar.Config, b Booking) (time.Time, bool) {
	start, ok := DropoffStart(cal, b)
	if !ok {
		return time.Time{}, false
	}
	return start.Add(-time.Duration(p.FullRefundHours) * time.Hour), true
}

// Text is the plain policy sentence shown to the customer. The clock runs from the first stop, which is a pick-up
// for a self-pickup booking and a delivery otherwise.
func (p CancelPolicy) Text(depositCents int64, selfPickup bool) string {
	stop := "delivery"
	if selfPickup {
		stop = "pick-up"
	}
	s := fmt.Sprintf("Cancel %d+ hours before %s for a full %s refund.", p.FullRefundHours, stop, Dollars(depositCents))
	if p.LateRefundCents > 0 {
		return s + fmt.Sprintf(" Inside %d hours, %s of the deposit is refunded.", p.FullRefundHours, Dollars(p.LateRefundCents))
	}
	return s + fmt.Sprintf(" Inside %d hours the deposit is kept.", p.FullRefundHours)
}

// Dollars formats cents as "$25" or "$25.50".
func Dollars(cents int64) string {
	if cents%100 == 0 {
		return fmt.Sprintf("$%d", cents/100)
	}
	return fmt.Sprintf("$%d.%02d", cents/100, cents%100)
}
