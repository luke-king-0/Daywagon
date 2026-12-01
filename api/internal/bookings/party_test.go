package bookings

import (
	"reflect"
	"testing"
	"time"

	"github.com/luke-king-0/ReadyBorrow/api/internal/calendar"
	"github.com/luke-king-0/ReadyBorrow/api/internal/pricing"
	"github.com/luke-king-0/ReadyBorrow/api/internal/stock"
)

func TestPartyBookingItemDecodeAndStops(t *testing.T) {
	b := sample()
	b.Product = pricing.Party
	b.Items = map[string]int{"chairs": 24, "tables6": 4, "coolers": 1}
	b.AddOns = pricing.AddOns{}
	b.Trip = stock.Trip{
		PartyDate:     "2026-12-12",
		DropoffDate:   "2026-12-11",
		DropoffWindow: "wkd-1700",
		PickupDate:    "2026-12-13",
		PickupWindow:  "wke-1400",
		Plan:          pricing.PartyPlan,
	}
	b.Pickup = &Address{PlaceID: b.Dropoff.PlaceID, Label: b.Dropoff.Label, Lat: b.Dropoff.Lat, Lng: b.Dropoff.Lng}

	item, err := bookingItem("aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", b, time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatalf("bookingItem: %v", err)
	}
	got, err := decode(item)
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	if got.Product != pricing.Party || !reflect.DeepEqual(got.Items, b.Items) || got.Trip.PartyDate != "2026-12-12" {
		t.Errorf("decoded party booking = %+v", got)
	}

	b.ID = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	b.Status = StatusConfirmed
	stops := ScheduleItems(b)
	if len(stops) != 2 || stops[0].Kind != KindDropoff || stops[1].Kind != KindPickup {
		t.Errorf("party stops = %+v", stops)
	}
	if keys := StopKeys(stops); len(keys) != 2 {
		t.Errorf("stop keys = %+v", keys)
	}
}

func TestPartyCancelPolicy48Hours(t *testing.T) {
	cal := calendar.DefaultConfig()
	p := PartyCancelPolicy()
	if p.FullRefundHours != 48 {
		t.Fatalf("FullRefundHours = %d, want 48", p.FullRefundHours)
	}
	b := sample()
	b.Product = pricing.Party
	b.DepositPaymentIntentID = "pi_1"
	b.Trip = stock.Trip{PartyDate: "2026-12-12", DropoffDate: "2026-12-11", DropoffWindow: "wkd-1700", PickupDate: "2026-12-13", PickupWindow: "wke-1400", Plan: pricing.PartyPlan}
	if got, reason := p.RefundFor(cal, b, nyTime(t, "2026-12-09 17:00")); got != 2500 || reason != RefundFull {
		t.Errorf("at 48h: %d %s", got, reason)
	}
	if got, reason := p.RefundFor(cal, b, nyTime(t, "2026-12-09 17:01")); got != 0 || reason != RefundLate {
		t.Errorf("inside 48h: %d %s", got, reason)
	}
}

func TestPartySelfReturnScheduleUsesHandoffReturnWithTimes(t *testing.T) {
	b := sample()
	b.ID = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	b.Status = StatusConfirmed
	b.Product = pricing.Party
	b.Items = map[string]int{"chairs": 24, "tables6": 4}
	b.SelfPickup, b.SelfReturn = true, true
	b.Trip = stock.Trip{
		PartyDate:     "2026-12-12",
		DropoffDate:   "2026-12-11",
		DropoffWindow: "wkd-1700",
		PickupDate:    "2026-12-13",
		PickupWindow:  "wke-1400",
		Plan:          pricing.PartyPlan,
		SelfPickup:    true,
		SelfReturn:    true,
	}
	stops := ScheduleItems(b)
	if len(stops) != 2 || stops[0].Kind != KindHandoffPickup || stops[1].Kind != KindHandoffReturn {
		t.Fatalf("party self-pickup stops = %+v", stops)
	}
	if got, want := stops[1].SK(), "2026-12-13#14:00#handoff_return#bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"; got != want {
		t.Fatalf("return SK = %q, want %q", got, want)
	}
	writes := StopWrites("sched", nil, stops)
	if len(writes) != 2 {
		t.Fatalf("writes = %d, want 2", len(writes))
	}
	ret := writes[1].Put.Item
	if got := strAttr(ret, "startsAt"); got != "2026-12-13T14:00" {
		t.Errorf("startsAt = %q, want 2026-12-13T14:00", got)
	}
	if got := strAttr(ret, "endsAt"); got != "2026-12-13T16:00" {
		t.Errorf("endsAt = %q, want 2026-12-13T16:00", got)
	}
}
