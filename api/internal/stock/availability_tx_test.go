package stock

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"

	"github.com/luke-king-0/Daywagon/api/internal/calendar"
	"github.com/luke-king-0/Daywagon/api/internal/schedule"
)

func writeBlock(m *Memory, d calendar.Date, window string) {
	m.db.mu.Lock()
	defer m.db.mu.Unlock()
	key := schedule.AvailabilityKey(d)
	rk := memKey(tableSchedule, key)
	if row := m.db.rows[rk]; row != nil {
		key = row
	}
	attr := "fullDay"
	if window != "" {
		attr = schedule.WindowBlockAttribute(window)
	}
	key[attr] = &types.AttributeValueMemberBOOL{Value: true}
	m.db.rows[rk] = key
}

func TestHoldBlocksWrittenAfterAvailabilityRead(t *testing.T) {
	for _, tc := range []struct {
		name, win, pickup   string
		selfReturn, blocked bool
	}{
		{"whole day including self-return", "", "wkd-1700", true, true},
		{"owner pickup window", "wkd-1700", "wkd-1700", false, true},
		{"self-return ignores pickup window block", "wkd-1700", "wkd-1700", true, false},
		{"fixed return overlaps staffed block", "wkd-1700", "return-1800", true, true},
		{"different window", "wkd-1900", "wkd-1700", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := testStock(Need{Dollies: 10})
			tr := Trip{DropoffDate: "2026-12-05", DropoffWindow: "wke-0800", PickupDate: "2026-12-08", PickupWindow: tc.pickup, SelfReturn: tc.selfReturn}
			sends := 0
			m.c = intercept{client: m.db, write: func(c context.Context, in *dynamodb.TransactWriteItemsInput, o ...func(*dynamodb.Options)) (*dynamodb.TransactWriteItemsOutput, error) {
				sends++
				if sends == 1 {
					writeBlock(m, tr.PickupDate, tc.win)
				}
				return m.db.TransactWriteItems(c, in, o...)
			}}
			req := HoldReq{Trip: tr, Days: calendar.HeldDays(tr.DropoffDate, tr.PickupDate, 1), Need: Need{Dollies: 1}, ExpiresAt: clockBase.Add(time.Hour)}
			got, err := m.Hold(ctx, req)
			if !tc.blocked {
				must(t, err)
				return
			}
			if got != "" || !errors.Is(err, ErrDateBlocked) || sends != 1 {
				t.Fatalf("Hold = %q, %v; sent %d transactions", got, err, sends)
			}
			used, err := m.Used(ctx, tr.DropoffDate, tr.PickupDate)
			must(t, err)
			usage, err := m.WindowUsage(ctx, tr.DropoffDate, tr.PickupDate)
			must(t, err)
			if len(used) != 0 || len(usage) != 0 {
				t.Fatalf("failed hold leaked capacity: stock %v, slots %v", used, usage)
			}
		})
	}
}

func TestRescheduleRefusesRaceWithBlockOnUnchangedLeg(t *testing.T) {
	m := testStock(Need{Dollies: 10})
	tr := Trip{DropoffDate: "2026-12-05", DropoffWindow: "wke-0800", PickupDate: "2026-12-08", PickupWindow: "wkd-1700"}
	days := calendar.HeldDays(tr.DropoffDate, tr.PickupDate, 1)
	hid, err := m.Hold(ctx, HoldReq{Trip: tr, Days: days, Need: Need{Dollies: 1}, ExpiresAt: clockBase.Add(time.Hour)})
	must(t, err)
	const owner = "booking"
	must(t, m.ClaimForBooking(ctx, hid, "", owner, noop))
	must(t, m.ConfirmForBooking(ctx, hid, owner))
	next := tr
	next.DropoffWindow = "wke-1000"
	items, err := m.BuildReschedule(ctx, hid, owner, "first", tr, next, days)
	must(t, err)
	writeBlock(m, tr.PickupDate, tr.PickupWindow)
	if err := m.CommitReschedule(ctx, items, func() error {
		t.Fatal("booking mutated despite late block")
		return nil
	}); !errors.Is(err, ErrConflict) {
		t.Fatalf("CommitReschedule = %v", err)
	}
	if _, err := m.BuildReschedule(ctx, hid, owner, "retry", tr, next, days); !errors.Is(err, ErrDateBlocked) {
		t.Fatalf("rebuilt reschedule = %v", err)
	}
	h, err := m.Get(ctx, hid)
	must(t, err)
	if h.Trip != tr || h.Slots[Slot{tr.DropoffDate, tr.DropoffWindow}] != 1 {
		t.Fatalf("hold changed: %+v", h)
	}
	// Blocks do not prevent existing bookings from releasing their capacity.
	must(t, m.ReleaseConfirmedForBooking(ctx, hid, owner))
}

func legacyHold(t *testing.T, m *Memory, tr Trip, alreadyConfirmed bool) string {
	t.Helper()
	hid, err := m.Hold(ctx, HoldReq{Days: calendar.HeldDays(tr.DropoffDate, tr.PickupDate, 1), Need: Need{Dollies: 1}, ExpiresAt: clockBase.Add(time.Hour)})
	must(t, err)
	must(t, m.ClaimForBooking(ctx, hid, "", "old-booking", noop))
	if alreadyConfirmed {
		must(t, m.ConfirmForBooking(ctx, hid, "old-booking"))
	}
	row := m.db.rows[memKey(tableHolds, holdKey(hid))]
	// The old schema did not store slot keys or the checkout's self-return choice.
	tr.SelfReturn = false
	row["trip"] = encodeTrip(tr)
	delete(row, "slotKeys")
	return hid
}

func TestLegacyCheckoutLosesToNewHoldOnOverlappingWindow(t *testing.T) {
	for _, confirmed := range []bool{false, true} {
		m := testStock(Need{Dollies: 10})
		tr := Trip{DropoffDate: "2026-12-05", DropoffWindow: "sat-am", PickupDate: "2026-12-12", PickupWindow: "sat-pm"}
		old := legacyHold(t, m, tr, confirmed)
		active := tr
		active.DropoffWindow, active.PickupWindow = "wke-1000", "wke-1600"
		newHold, err := m.Hold(ctx, HoldReq{Trip: active, Days: calendar.HeldDays(tr.DropoffDate, tr.PickupDate, 1), Need: Need{Dollies: 1}, ExpiresAt: clockBase.Add(time.Hour)})
		must(t, err)
		for range 2 {
			if err := m.ConfirmForBooking(ctx, old, "old-booking", tr); !errors.Is(err, ErrLegacyUnavailable) {
				t.Fatalf("pre-cutover status confirmed=%v: confirmation = %v", confirmed, err)
			}
		}
		h, err := m.Get(ctx, old)
		must(t, err)
		if h.Status != StatusReleased || !h.LegacyRejected || len(h.Slots) != 0 {
			t.Fatalf("legacy hold was not fenced out: %+v", h)
		}
		must(t, m.ClaimForBooking(ctx, newHold, "", "new-booking", noop))
		must(t, m.ConfirmForBooking(ctx, newHold, "new-booking", active))
	}
}

func TestLegacySelfReturnClaimsOverlapsWithoutCountingIndexTwice(t *testing.T) {
	m := testStock(Need{Dollies: 10})
	tr := Trip{DropoffDate: "2026-12-05", DropoffWindow: "sat-am", PickupDate: "2026-12-12", PickupWindow: "sat-pm", SelfReturn: true}
	old := legacyHold(t, m, tr, false)
	must(t, m.ConfirmForBooking(ctx, old, "old-booking", tr))
	must(t, m.ConfirmForBooking(ctx, old, "old-booking", tr))
	h, err := m.Get(ctx, old)
	must(t, err)
	if !h.Trip.SelfReturn || !h.LegacySlotClaim || len(h.Slots) != 2 {
		t.Fatalf("legacy self-return hold = %+v", h)
	}
	indexedStop := item{"serviceMonth": str("2026-12"), "stopId": str("2026-12-05#08:00#dropoff#old-booking"), "bookingId": str("old-booking"), "kind": str("dropoff"), "date": str(tr.DropoffDate.String()), "windowId": str(tr.DropoffWindow)}
	m.db.rows[memKey(tableSchedule, indexedStop)] = indexedStop
	usage, err := m.WindowUsage(ctx, tr.DropoffDate, tr.PickupDate)
	must(t, err)
	if len(usage) != 2 || usage[Slot{tr.DropoffDate, "wke-0800"}] != 1 || usage[Slot{tr.DropoffDate, "wke-1000"}] != 1 {
		t.Fatalf("migrated hold and indexed stop were not deduplicated: %v", usage)
	}
	tr.DropoffWindow, tr.PickupWindow = "wke-1000", "wke-1400"
	if _, err := m.Hold(ctx, HoldReq{Trip: tr, Days: h.Days, Need: Need{Dollies: 1}, ExpiresAt: clockBase.Add(time.Hour)}); !errors.Is(err, ErrWindowFull) {
		t.Fatalf("migrated checkout did not protect the overlap: %v", err)
	}
}

func TestMalformedWindowCounterFailsAvailability(t *testing.T) {
	m := testStock(Need{})
	d := calendar.Date("2026-12-05")
	row := schedule.AvailabilityKey(d)
	row["crewDate"] = str(d.String())
	row["slotCounts"] = object(item{"wke-0800": numInt(-1)})
	m.db.rows[memKey(tableSchedule, row)] = row
	if got, err := m.WindowUsage(ctx, d, d); err == nil || got != nil {
		t.Fatalf("malformed usage = %v, %v", got, err)
	}
}

func TestLegacyCheckoutExpiresDuringConfirmation(t *testing.T) {
	m := testStock(Need{Dollies: 10})
	trip := Trip{DropoffDate: "2026-12-05", DropoffWindow: "sat-am", PickupDate: "2026-12-12", PickupWindow: "sat-pm"}
	hid := legacyHold(t, m, trip, false)
	// buildChange observes a live hold, but no transaction may be sent once it expires.
	clockCalls := 0
	m.now = func() time.Time {
		clockCalls++
		if clockCalls <= 2 { // Build's check and allocation cutoff.
			return clockBase
		}
		return clockBase.Add(time.Hour)
	}
	if err := m.ConfirmForBooking(ctx, hid, "old-booking", trip); !errors.Is(err, ErrLegacyUnavailable) {
		t.Fatalf("expired legacy confirmation = %v", err)
	}
	h, err := m.Get(ctx, hid)
	must(t, err)
	if h.Status != StatusReleased || !h.LegacyRejected {
		t.Fatalf("expired legacy hold was not fenced: %+v", h)
	}
}

func TestReleaseDoesNotReadLegacyStops(t *testing.T) {
	m := testStock(Need{Dollies: 10})
	tr := Trip{DropoffDate: "2026-12-05", DropoffWindow: "wke-0800", PickupDate: "2026-12-08", PickupWindow: "wkd-1700"}
	hid, err := m.Hold(ctx, HoldReq{Trip: tr, Days: calendar.HeldDays(tr.DropoffDate, tr.PickupDate, 1), Need: Need{Dollies: 1}, ExpiresAt: clockBase.Add(time.Hour)})
	must(t, err)
	m.c = intercept{client: m.db, query: func(context.Context, *dynamodb.QueryInput, ...func(*dynamodb.Options)) (*dynamodb.QueryOutput, error) {
		return nil, errors.New("release should not read legacy stops")
	}}
	must(t, m.Release(ctx, hid))
}
