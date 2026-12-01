package bookings

import (
	"context"
	"fmt"

	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"

	"github.com/luke-king-0/ReadyBorrow/api/internal/calendar"
	"github.com/luke-king-0/ReadyBorrow/api/internal/pricing"
	"github.com/luke-king-0/ReadyBorrow/api/internal/schedule"
)

// Schedule kinds: what the owner does at a stop. See stock.Trip for the dropoff/pickup naming: KindDropoff is a
// Delivery, KindPickup is the owner collecting the kit (Collection), KindHandoffPickup is the customer collecting
// it at the handoff spot (self pickup), KindHandoffReturn is a timed party self-return appointment at the handoff
// spot, and KindSelfReturn is an untimed moving tote self-return by date.
const (
	KindDropoff       = "dropoff"
	KindHandoffPickup = "handoff_pickup"
	KindPickup        = "pickup"
	KindHandoffReturn = "handoff_return"
	KindSelfReturn    = "self_return"
)

// Schedule legs: whether a stop is the drop-off or pickup half of a booking.
const (
	LegDropoff = "dropoff"
	LegPickup  = "pickup"
)

// ScheduleItem is one stop in the schedule index, stored at serviceMonth and stopId.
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

// SK sorts by date, then local start time, kind, then booking.
func (s ScheduleItem) SK() string {
	start, _ := s.times()
	return string(s.Date) + "#" + start + "#" + s.Kind + "#" + s.BookingID
}

// SchedulePK is the partition for the month of d.
func SchedulePK(d calendar.Date) string {
	if len(d) < 7 {
		return ""
	}
	return string(d)[:7]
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
		if b.Product == pricing.Party {
			pick.Kind = KindHandoffReturn
		} else {
			pick.Kind = KindSelfReturn
		}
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

func (s ScheduleItem) times() (string, string) {
	// Moving self-return selects a date. The form sends a placeholder pickup window.
	if s.Kind == KindSelfReturn {
		return "00:00", "00:00"
	}
	if w, ok := calendar.DefaultConfig().FindWindow(s.WindowID, s.Kind == KindHandoffPickup || s.Kind == KindHandoffReturn); ok {
		return fmt.Sprintf("%02d:%02d", w.StartMinute/60, w.StartMinute%60), fmt.Sprintf("%02d:%02d", w.EndMinute/60, w.EndMinute%60)
	}
	// Unspecified windows occupy the calendar day.
	return "00:00", "00:00"
}

// StopKey is the primary key of a stop row in the schedule table.
type StopKey struct {
	ServiceMonth string `dynamodbav:"serviceMonth" json:"serviceMonth"`
	StopID       string `dynamodbav:"stopId" json:"stopId"`
}

// StopKeys lists the keys a booking's stops occupy, so a later write can delete exactly the ones it leaves.
func StopKeys(stops []ScheduleItem) []StopKey {
	var keys []StopKey
	for _, s := range stops {
		keys = append(keys, StopKey{s.PK(), s.SK()})
	}
	return keys
}
func (k StopKey) attrs() map[string]types.AttributeValue {
	return map[string]types.AttributeValue{"serviceMonth": str(k.ServiceMonth), "stopId": str(k.StopID)}
}

// StopWrites deletes old-only keys and puts each current stop, including status-only changes.
func StopWrites(table string, old []StopKey, next []ScheduleItem) []types.TransactWriteItem {
	fresh := map[StopKey]bool{}
	for _, k := range StopKeys(next) {
		fresh[k] = true
	}
	var out []types.TransactWriteItem
	for _, k := range old {
		if !fresh[k] {
			out = append(out, types.TransactWriteItem{Delete: &types.Delete{TableName: &table, Key: k.attrs()}})
		}
	}
	for _, s := range next {
		start, end := s.times()
		endDate := s.Date
		if end <= start {
			endDate = endDate.AddDays(1)
		}
		row := StopKey{s.PK(), s.SK()}.attrs()
		for k, v := range map[string]string{"date": string(s.Date), "kind": s.Kind, "leg": s.Leg, "windowId": s.WindowID, "startsAt": string(s.Date) + "T" + start, "endsAt": string(endDate) + "T" + end, "status": s.Status, "bookingId": s.BookingID} {
			row[k] = str(v)
		}
		out = append(out, types.TransactWriteItem{Put: &types.Put{TableName: &table, Item: row}})
	}
	return out
}

// Schedule reads the stops dated from..to, through the whole final day, in key order.
func (a *AWS) Schedule(ctx context.Context, from, to calendar.Date) ([]ScheduleItem, error) {
	var out []ScheduleItem
	err := schedule.Read(ctx, a.c, a.scheduleTable, from, to, false, func(it map[string]types.AttributeValue) {
		if s, ok := decodeSchedule(it); ok {
			out = append(out, s)
		}
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}
func decodeSchedule(it map[string]types.AttributeValue) (ScheduleItem, bool) {
	s := func(k string) string {
		v, _ := it[k].(*types.AttributeValueMemberS)
		if v == nil {
			return ""
		}
		return v.Value
	}
	si := ScheduleItem{
		Date: calendar.Date(s("date")), Leg: s("leg"), Kind: s("kind"), WindowID: s("windowId"),
		Status: s("status"), BookingID: s("bookingId"),
	}
	return si, si.Date.Valid() && si.BookingID != "" && si.Kind != ""
}
