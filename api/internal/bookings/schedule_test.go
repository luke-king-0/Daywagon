package bookings

import (
	"reflect"
	"sort"
	"testing"

	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"

	"github.com/luke-king-0/Daywagon/api/internal/calendar"
	"github.com/luke-king-0/Daywagon/api/internal/stock"
)

// writes splits transaction items into deleted stop ids and put rows keyed by stop id.
func writes(items []types.TransactWriteItem) (dels []string, puts map[string]map[string]types.AttributeValue) {
	puts = map[string]map[string]types.AttributeValue{}
	for _, it := range items {
		if it.Delete != nil {
			dels = append(dels, strAttr(it.Delete.Key, "stopId"))
		}
		if it.Put != nil {
			puts[strAttr(it.Put.Item, "stopId")] = it.Put.Item
		}
	}
	sort.Strings(dels)
	return dels, puts
}

func confirmed() Booking {
	b := sample()
	b.ID, b.Status = "bk1", StatusConfirmed
	return b
}

func TestStopKeysAndRowShape(t *testing.T) {
	b := confirmed()
	want := []StopKey{
		{ServiceMonth: "2026-12", StopID: "2026-12-05#08:00#dropoff#bk1"},
		{ServiceMonth: "2026-12", StopID: "2026-12-12#13:00#pickup#bk1"},
	}
	if got := StopKeys(Stops(b)); !reflect.DeepEqual(got, want) {
		t.Fatalf("keys = %+v", got)
	}
	_, puts := writes(StopWrites("sched", nil, ScheduleItems(b)))
	row := puts[want[0].StopID]
	for k, v := range map[string]string{
		"serviceMonth": "2026-12", "date": "2026-12-05", "kind": "dropoff", "leg": "dropoff", "windowId": "sat-am",
		"status": "confirmed", "bookingId": "bk1", "startsAt": "2026-12-05T08:00", "endsAt": "2026-12-05T11:00",
	} {
		if got := strAttr(row, k); got != v {
			t.Errorf("%s = %q, want %q", k, got, v)
		}
	}
	if got := strAttr(puts[want[1].StopID], "endsAt"); got != "2026-12-12T16:00" {
		t.Errorf("pickup endsAt = %q", got)
	}
}

func TestStopKeysNewWeekdayAndWeekendWindows(t *testing.T) {
	b := confirmed()
	b.Trip.DropoffDate, b.Trip.DropoffWindow = "2026-12-07", "wkd-1700"
	b.Trip.PickupDate, b.Trip.PickupWindow = "2026-12-12", "wke-1000"
	want := []StopKey{
		{ServiceMonth: "2026-12", StopID: "2026-12-07#17:00#dropoff#bk1"},
		{ServiceMonth: "2026-12", StopID: "2026-12-12#10:00#pickup#bk1"},
	}
	if got := StopKeys(Stops(b)); !reflect.DeepEqual(got, want) {
		t.Fatalf("keys = %+v, want %+v", got, want)
	}
	_, puts := writes(StopWrites("sched", nil, ScheduleItems(b)))
	if got := strAttr(puts[want[0].StopID], "endsAt"); got != "2026-12-07T19:00" {
		t.Errorf("weekday dropoff endsAt = %q", got)
	}
	if got := strAttr(puts[want[1].StopID], "endsAt"); got != "2026-12-12T12:00" {
		t.Errorf("weekend pickup endsAt = %q", got)
	}
}

func TestStopWritesSameDateWindowMove(t *testing.T) {
	old := confirmed()
	next := old
	next.Trip.DropoffWindow = "sat-pm"
	dels, puts := writes(StopWrites("sched", StopKeys(Stops(old)), ScheduleItems(next)))
	if !reflect.DeepEqual(dels, []string{"2026-12-05#08:00#dropoff#bk1"}) {
		t.Fatalf("deletes = %v", dels)
	}
	if _, ok := puts["2026-12-05#13:00#dropoff#bk1"]; !ok || len(puts) != 2 {
		t.Fatalf("puts = %v", puts)
	}
}

func TestStopWritesStatusOnlyRewritesAndLeavingIndexDeletes(t *testing.T) {
	b := confirmed()
	keys := StopKeys(Stops(b))
	b.Status = StatusDelivered
	dels, puts := writes(StopWrites("sched", keys, ScheduleItems(b)))
	if len(dels) != 0 || len(puts) != 2 || strAttr(puts[keys[0].StopID], "status") != StatusDelivered {
		t.Fatalf("dels=%v puts=%v", dels, puts)
	}
	b.Status = StatusCancelled
	dels, puts = writes(StopWrites("sched", keys, ScheduleItems(b)))
	if len(dels) != 2 || len(puts) != 0 {
		t.Fatalf("dels=%v puts=%v", dels, puts)
	}
}

func TestStopsSelfPickupAndSelfReturn(t *testing.T) {
	b := confirmed()
	b.SelfPickup, b.SelfReturn = true, true
	b.Trip.DropoffWindow, b.Trip.PickupWindow = "pickup-sat-am", "sat-am"
	got := StopKeys(Stops(b))
	want := []StopKey{
		{"2026-12", "2026-12-05#09:00#handoff_pickup#bk1"},
		{"2026-12", "2026-12-12#00:00#self_return#bk1"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("keys = %+v", got)
	}
	_, puts := writes(StopWrites("sched", nil, ScheduleItems(b)))
	if h := puts[want[0].StopID]; strAttr(h, "startsAt") != "2026-12-05T09:00" || strAttr(h, "endsAt") != "2026-12-05T10:00" {
		t.Errorf("handoff row = %v", h)
	}
	if r := puts[want[1].StopID]; strAttr(r, "startsAt") != "2026-12-12T00:00" || strAttr(r, "endsAt") != "2026-12-13T00:00" {
		t.Errorf("self return row = %v", r)
	}
}

func TestScheduleMonthEndCrossingBothStores(t *testing.T) {
	for name, mk := range map[string]func() Store{"memory": func() Store { return NewMemory() }, "aws": func() Store { return newPlainAWS(&fakeDDB{}) }} {
		t.Run(name, func(t *testing.T) {
			s := mk()
			id := newBooking(t, s, "a0000000000000000000000000000001", func(b *Booking) {
				b.Trip.DropoffDate, b.Trip.PickupDate = "2026-12-31", "2027-01-31"
			})
			if err := s.SetStatus(ctx, id, StatusPendingPayment, StatusConfirmed); err != nil {
				t.Fatal(err)
			}
			// The final day of the range holds the pickup, so it must be included.
			items, err := s.Schedule(ctx, "2026-12-31", "2027-01-31")
			if err != nil || len(items) != 2 {
				t.Fatalf("items = %+v %v", items, err)
			}
			if items[0].Kind != KindDropoff || items[1].Kind != KindPickup {
				t.Errorf("order = %+v", items)
			}
			if items, _ := s.Schedule(ctx, "2027-01-01", "2027-01-30"); len(items) != 0 {
				t.Errorf("middle range = %+v", items)
			}
		})
	}
}

func TestRescheduleWindowOnlyMoveBothStores(t *testing.T) {
	for name, mk := range map[string]func() (Store, func(string)){
		"memory": func() (Store, func(string)) { return NewMemory(), func(string) {} },
		"aws": func() (Store, func(string)) {
			f := &fakeDDB{}
			a := newPlainAWS(f)
			return a, func(holdID string) { f.items["holds|"+holdID]["status"] = str(stock.StatusConfirmed) }
		},
	} {
		t.Run(name, func(t *testing.T) {
			s, confirmHold := mk()
			holdID := "a0000000000000000000000000000001"
			id := newBooking(t, s, holdID, nil)
			confirmHold(holdID)
			if err := s.SetStatus(ctx, id, StatusPendingPayment, StatusConfirmed); err != nil {
				t.Fatal(err)
			}
			before, _ := s.Get(ctx, id)
			if opened, err := s.FlagHandoffReminder(ctx, before); err != nil || !opened {
				t.Fatalf("flag = %v, %v", opened, err)
			}
			if opened, err := s.FlagHandoffReminder(ctx, before); err != nil || opened {
				t.Fatalf("replay = %v, %v", opened, err)
			}
			if open, err := s.HandoffReminders(ctx); err != nil || len(open) != 1 || open[0].ID != id {
				t.Fatalf("reminders = %v, %v", open, err)
			}
			to := DatesOf(before.Trip)
			to.DropoffWindow = "sat-pm"
			days := calendar.HeldDays(to.DropoffDate, to.PickupDate, 1)
			if err := s.Reschedule(ctx, id, Reschedule{From: DatesOf(before.Trip), To: to, Entry: HistoryEntry{Action: "moved"}, Days: days}); err != nil {
				t.Fatal(err)
			}
			got := scheduleOf(t, s)
			if len(got) != 2 || got[0].WindowID != "sat-pm" || got[0].Kind != KindDropoff {
				t.Fatalf("schedule = %+v", got)
			}
			after, _ := s.Get(ctx, id)
			if opened, err := s.FlagHandoffReminder(ctx, before); err != nil || opened {
				t.Fatalf("stale sweep = %v, %v", opened, err)
			}
			if open, err := s.HandoffReminders(ctx); err != nil || len(open) != 0 {
				t.Fatalf("reminders after move = %v, %v", open, err)
			}
			if opened, err := s.FlagHandoffReminder(ctx, after); err != nil || !opened {
				t.Fatalf("flag for moved outbound stop = %v, %v", opened, err)
			}
			if err := s.SetStatus(ctx, id, StatusConfirmed, StatusDelivered); err != nil {
				t.Fatal(err)
			}
			if open, err := s.HandoffReminders(ctx); err != nil || len(open) != 0 {
				t.Fatalf("reminders after delivery = %v, %v", open, err)
			}
			if after.Revision != before.Revision+1 {
				t.Errorf("revision = %d, want %d", after.Revision, before.Revision+1)
			}
			wantKeys := []StopKey{
				{ServiceMonth: "2026-12", StopID: "2026-12-05#13:00#dropoff#" + id},
				{ServiceMonth: "2026-12", StopID: "2026-12-12#13:00#pickup#" + id},
			}
			if !reflect.DeepEqual(after.StopKeys, wantKeys) {
				t.Errorf("stopKeys = %+v, want %+v", after.StopKeys, wantKeys)
			}
		})
	}
}

// A page that the block filter empties still carries a LastEvaluatedKey, and the stops after it are found.
func TestScheduleFollowsEmptyFilteredPages(t *testing.T) {
	f := &fakeDDB{items: map[string]map[string]types.AttributeValue{}}
	a := newTestAWS(f)
	for _, d := range []string{"2026-12-01", "2026-12-02", "2026-12-03"} {
		f.items["schedule|2026-12|"+d+"#block#day"] = map[string]types.AttributeValue{
			"serviceMonth": str("2026-12"), "stopId": str(d + "#block#day"), "kind": str("block"), "date": str(d),
		}
	}
	ids := confirmedBookings(t, f, 1)
	f.pageSize = 1
	items, err := a.Schedule(ctx, "2026-12-01", "2026-12-31")
	if err != nil || len(items) != 2 || items[0].BookingID != ids[0] {
		t.Fatalf("items = %+v %v", items, err)
	}
	if len(f.qrys) != 5 {
		t.Errorf("queries = %d, want 5 pages of 1", len(f.qrys))
	}
}

func TestStopsFixedMovingReturn(t *testing.T) {
	b := confirmed()
	b.SelfReturn = true
	b.Trip.PickupWindow = "return-1000"
	_, puts := writes(StopWrites("sched", nil, ScheduleItems(b)))
	r := puts["2026-12-12#10:00#self_return#bk1"]
	if strAttr(r, "startsAt") != "2026-12-12T10:00" || strAttr(r, "endsAt") != "2026-12-12T10:30" {
		t.Fatalf("fixed return row = %v", r)
	}
}
