package bookings

import (
	"github.com/luke-king-0/ReadyBorrow/api/internal/calendar"
)

// Schedule kinds: what the owner does at a stop. See stock.Trip for the dropoff/pickup naming: KindDropoff is a
// Delivery, KindPickup is the owner collecting the kit (Collection), and KindHandoffPickup is the customer collecting
// it at the handoff spot (self pickup).
const (
	KindDropoff       = "dropoff"
	KindHandoffPickup = "handoff_pickup"
	KindPickup        = "pickup"
	KindSelfReturn    = "self_return"
)

// Schedule legs: the second part of a schedule item's sort key.
const (
	LegDropoff = "dropoff"
	LegPickup  = "pickup"
)

const schedulePrefix = "SCHEDULE#"

// ScheduleItem is one stop in the schedule index, stored at pk=SCHEDULE#<yyyy-mm>, sk=<yyyy-mm-dd>#<leg>#<bookingId>.
// It carries what a listing needs without reading the booking. Status mirrors the booking's status attribute.
type ScheduleItem struct {
	Date      calendar.Date
	Leg       string
	Kind      string
	WindowID  string
	Status    string
	BookingID string
}

// PK is the month partition.
func (s ScheduleItem) PK() string { return SchedulePK(s.Date) }

// SK sorts by date, then leg, then booking.
func (s ScheduleItem) SK() string { return string(s.Date) + "#" + s.Leg + "#" + s.BookingID }

// SchedulePK is the partition for the month of d.
func SchedulePK(d calendar.Date) string {
	if len(d) < 7 {
		return schedulePrefix
	}
	return schedulePrefix + string(d)[:7]
}

// Indexed reports whether a booking in this status, with or without a saved card, belongs in the schedule index:
// confirmed bookings, setup-mode bookings whose card is saved and that await review, and bookings that need the
// owner's attention, plus delivered, collected and awaiting_payment bookings (the stops stay on the day view; a cancelled booking is out). Pending, expired and failed bookings never appear.
func Indexed(status string, cardSaved bool) bool {
	switch status {
	case StatusConfirmed, StatusNeedsAttention, StatusDelivered, StatusCollected, StatusAwaitingPayment:
		return true
	case StatusPendingReview:
		return cardSaved
	}
	return false
}

// scheduleRelevant is true for statuses a schedule item can carry, so a move to or from one must touch the index.
func scheduleRelevant(status string) bool {
	return Indexed(status, true) || status == StatusPendingReview
}

// Stops returns the booking's two stops with its current status, whether or not it is indexed. A stop with an
// invalid date is left out, since it has no partition.
func Stops(b Booking) []ScheduleItem {
	drop := ScheduleItem{Date: b.Trip.DropoffDate, Leg: LegDropoff, Kind: KindDropoff, WindowID: b.Trip.DropoffWindow, Status: b.Status, BookingID: b.ID}
	if b.SelfPickup {
		drop.Kind = KindHandoffPickup
	}
	pick := ScheduleItem{Date: b.Trip.PickupDate, Leg: LegPickup, Kind: KindPickup, WindowID: b.Trip.PickupWindow, Status: b.Status, BookingID: b.ID}
	if b.SelfReturn {
		pick.Kind = KindSelfReturn
	}
	var out []ScheduleItem
	for _, s := range []ScheduleItem{drop, pick} {
		if s.Date.Valid() {
			out = append(out, s)
		}
	}
	return out
}

// ScheduleItems returns the stops to index for b, or none when its status keeps it out of the index.
func ScheduleItems(b Booking) []ScheduleItem {
	if !Indexed(b.Status, b.CardSaved) {
		return nil
	}
	return Stops(b)
}
