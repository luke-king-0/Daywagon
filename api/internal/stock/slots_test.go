package stock

import (
	"context"
	"errors"
	"fmt"
	"math/rand"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/dynamodb"

	"github.com/luke-king-0/Daywagon/api/internal/calendar"
)

func TestBarrierLastWindowSlot(t *testing.T) {
	for _, tc := range []struct {
		name     string
		cap      int
		prefill  int
		expected int
	}{
		{"cap 1 empty", 1, 0, 1},
		{"cap 2 one taken", 2, 1, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const n = 20
			sku := func(i int) string { return fmt.Sprintf("item-%d", i) }
			limits := Need{Dollies: 1}
			for i := range n {
				limits[sku(i)] = 1
			}
			m := testStock(limits)
			m.SetStopsPerWindow(tc.cap)
			exp := clockBase.Add(time.Hour)
			drop := calendar.Date("2026-12-05")
			pick := calendar.Date("2026-12-07")
			days := calendar.HeldDays(drop, pick, 1)
			for i := range tc.prefill {
				_, err := m.Hold(ctx, HoldReq{
					Days: days, Need: Need{Dollies: 1}, ExpiresAt: exp,
					Trip: Trip{DropoffDate: drop, DropoffWindow: "wke-0800", PickupDate: pick.AddDays(i), PickupWindow: "wkd-1700", Plan: "4d"},
				})
				must(t, err)
			}

			var ready sync.WaitGroup
			ready.Add(n)
			gate := make(chan struct{})
			var firstPass atomic.Int32
			var wins atomic.Int32
			var winner atomic.Value
			m.c = intercept{client: m.db, write: func(c context.Context, in *dynamodb.TransactWriteItemsInput, o ...func(*dynamodb.Options)) (*dynamodb.TransactWriteItemsOutput, error) {
				if firstPass.Add(1) <= n {
					ready.Done()
					<-gate
				}
				return m.db.TransactWriteItems(c, in, o...)
			}}
			var wg sync.WaitGroup
			for i := range n {
				wg.Go(func() {
					// Give each contender a distinct pickup window so all 20 contend on the exact drop-off slot.
					pDate := calendar.Date("2026-12-10").AddDays(i)
					hid, err := m.Hold(ctx, HoldReq{
						Days: calendar.HeldDays(drop, pDate, 1), Need: Need{sku(i): 1}, ExpiresAt: exp,
						Trip: Trip{DropoffDate: drop, DropoffWindow: "wke-0800", PickupDate: pDate, PickupWindow: "wkd-1700", Plan: "2w"},
					})
					switch {
					case err == nil:
						wins.Add(1)
						winner.Store(hid)
					case !errors.Is(err, ErrWindowFull):
						t.Errorf("unexpected error: %v", err)
					}
				})
			}
			ready.Wait()
			close(gate)
			wg.Wait()

			if wins.Load() != 1 {
				t.Fatalf("wins = %d, want 1", wins.Load())
			}
			usage, err := m.WindowUsage(ctx, drop, drop)
			must(t, err)
			if got := usage[Slot{Date: drop, WindowID: "wke-0800"}]; got != tc.expected {
				t.Fatalf("slot count = %d, want %d", got, tc.expected)
			}
			used, _, err := m.Capacity(ctx, limits, drop, drop)
			must(t, err)
			h, err := m.Get(ctx, winner.Load().(string))
			must(t, err)
			for i := range n {
				if used[drop][sku(i)] != h.Need[sku(i)] {
					t.Fatalf("losing SKU %s reserved", sku(i))
				}
			}
			// Releasing the winner returns the slot cleanly.
			must(t, m.Release(ctx, winner.Load().(string)))
			usage, err = m.WindowUsage(ctx, drop, drop)
			must(t, err)
			if got := usage[Slot{Date: drop, WindowID: "wke-0800"}]; got != tc.prefill {
				t.Fatalf("after release slot count = %d, want %d", got, tc.prefill)
			}

		})
	}
}

func TestSelfReturnAndSelfPickupSlotCounting(t *testing.T) {
	m := testStock(Need{Dollies: 10})
	m.SetStopsPerWindow(1)
	exp := clockBase.Add(time.Hour)
	drop := calendar.Date("2026-12-05")
	pick := calendar.Date("2026-12-08")
	days := calendar.HeldDays(drop, pick, 1)

	// Self-return claims the drop-off slot only, NOT the pickup slot.
	h1, err := m.Hold(ctx, HoldReq{
		Days: days, Need: Need{Dollies: 1}, ExpiresAt: exp,
		Trip: Trip{DropoffDate: drop, DropoffWindow: "wke-0800", PickupDate: pick, PickupWindow: "wkd-1700", Plan: "4d", SelfReturn: true},
	})
	must(t, err)
	usage, err := m.WindowUsage(ctx, drop, pick)
	must(t, err)
	if usage[Slot{drop, "wke-0800"}] != 1 || usage[Slot{pick, "wkd-1700"}] != 0 {
		t.Fatalf("self-return usage = %v", usage)
	}

	// Self-pickup handoff DOES claim its appointment slot, and another booking can still use pick's wkd-1700.
	h2, err := m.Hold(ctx, HoldReq{
		Days: days, Need: Need{Dollies: 1}, ExpiresAt: exp,
		Trip: Trip{DropoffDate: drop, DropoffWindow: "wke-1000", PickupDate: pick, PickupWindow: "wkd-1700", Plan: "4d", SelfPickup: true},
	})
	must(t, err)
	// A third booking trying to share the self-pickup handoff window is rejected as full.
	_, err = m.Hold(ctx, HoldReq{
		Days: days, Need: Need{Dollies: 1}, ExpiresAt: exp,
		Trip: Trip{DropoffDate: drop, DropoffWindow: "wke-1000", PickupDate: pick, PickupWindow: "wkd-1900", Plan: "4d", SelfPickup: true},
	})
	if !errors.Is(err, ErrWindowFull) {
		t.Fatalf("duplicate handoff err = %v, want ErrWindowFull", err)
	}
	// A third booking trying to share h2's doorstep collection slot is rejected as full.
	_, err = m.Hold(ctx, HoldReq{
		Days: days, Need: Need{Dollies: 1}, ExpiresAt: exp,
		Trip: Trip{DropoffDate: drop, DropoffWindow: "wke-1200", PickupDate: pick, PickupWindow: "wkd-1700", Plan: "4d"},
	})
	if !errors.Is(err, ErrWindowFull) {
		t.Fatalf("duplicate collection err = %v, want ErrWindowFull", err)
	}
	// The existing collection also excludes a new delivery or handoff at that same time.
	for _, handoff := range []bool{false, true} {
		next := pick.AddDays(1)
		_, err = m.Hold(ctx, HoldReq{Days: calendar.HeldDays(pick, next, 1), Need: Need{Dollies: 1}, ExpiresAt: exp, Trip: Trip{DropoffDate: pick, DropoffWindow: "wkd-1700", PickupDate: next, PickupWindow: "wkd-1900", Plan: "4d", SelfPickup: handoff}})
		if !errors.Is(err, ErrWindowFull) {
			t.Fatalf("handoff %v into an existing collection: %v", handoff, err)
		}
	}
	// Both self-pickup and self-return counts only the handoff appointment.
	h3, err := m.Hold(ctx, HoldReq{
		Days: days, Need: Need{Dollies: 1}, ExpiresAt: exp,
		Trip: Trip{DropoffDate: drop, DropoffWindow: "wke-1400", PickupDate: pick, PickupWindow: "wkd-1700", Plan: "4d", SelfPickup: true, SelfReturn: true},
	})
	must(t, err)
	usage, err = m.WindowUsage(ctx, drop, pick)
	must(t, err)
	if usage[Slot{drop, "wke-1400"}] != 1 || usage[Slot{pick, "wkd-1700"}] != 1 {
		t.Fatalf("both-self usage = %v", usage)
	}

	must(t, m.Release(ctx, h1))
	must(t, m.Release(ctx, h2))
	must(t, m.Release(ctx, h3))
	usage, err = m.WindowUsage(ctx, drop, pick)
	must(t, err)
	if len(usage) != 0 {
		t.Fatalf("after releases usage = %v", usage)
	}
}

func TestRescheduleMovesWindowSlots(t *testing.T) {
	m := testStock(Need{Dollies: 10})
	m.SetStopsPerWindow(1)
	exp := clockBase.Add(time.Hour)
	trip1 := Trip{DropoffDate: "2026-12-05", DropoffWindow: "wke-0800", PickupDate: "2026-12-08", PickupWindow: "wkd-1700", Plan: "4d"}
	hid, err := m.Hold(ctx, HoldReq{Days: calendar.HeldDays(trip1.DropoffDate, trip1.PickupDate, 1), Need: Need{Dollies: 1}, ExpiresAt: exp, Trip: trip1})
	must(t, err)
	owner := id()
	must(t, m.ClaimForBooking(ctx, hid, "", owner, noop))
	must(t, m.ConfirmForBooking(ctx, hid, owner))

	// Another booking occupies Sat wke-1000.
	blockerTrip := Trip{DropoffDate: "2026-12-05", DropoffWindow: "wke-1000", PickupDate: "2026-12-09", PickupWindow: "wkd-1900", Plan: "4d"}
	_, err = m.Hold(ctx, HoldReq{Days: calendar.HeldDays(blockerTrip.DropoffDate, blockerTrip.PickupDate, 1), Need: Need{Dollies: 1}, ExpiresAt: exp, Trip: blockerTrip})
	must(t, err)

	// Moving into the occupied window fails with ErrWindowFull and leaves original slots untouched.
	fullTarget := trip1
	fullTarget.DropoffWindow = "wke-1000"
	if _, err := m.BuildReschedule(ctx, hid, owner, id(), trip1, fullTarget, calendar.HeldDays(fullTarget.DropoffDate, fullTarget.PickupDate, 1)); !errors.Is(err, ErrWindowFull) {
		t.Fatalf("reschedule into full window = %v, want ErrWindowFull", err)
	}
	usage, err := m.WindowUsage(ctx, "2026-12-05", "2026-12-10")
	must(t, err)
	if usage[Slot{"2026-12-05", "wke-0800"}] != 1 || usage[Slot{"2026-12-08", "wkd-1700"}] != 1 {
		t.Fatalf("failed reschedule changed slots: %v", usage)
	}

	// Window-only move on drop-off keeps pickup slot unchanged and frees old drop-off slot.
	trip2 := trip1
	trip2.DropoffWindow = "wke-1200"
	items, err := m.BuildReschedule(ctx, hid, owner, id(), trip1, trip2, calendar.HeldDays(trip2.DropoffDate, trip2.PickupDate, 1))
	must(t, err)
	must(t, m.CommitReschedule(ctx, items, noop))
	usage, err = m.WindowUsage(ctx, "2026-12-05", "2026-12-10")
	must(t, err)
	if usage[Slot{"2026-12-05", "wke-0800"}] != 0 || usage[Slot{"2026-12-05", "wke-1200"}] != 1 || usage[Slot{"2026-12-08", "wkd-1700"}] != 1 {
		t.Fatalf("after window move usage = %v", usage)
	}

	// Move both legs to completely new dates and windows.
	trip3 := Trip{DropoffDate: "2026-12-07", DropoffWindow: "wkd-1700", PickupDate: "2026-12-10", PickupWindow: "wkd-1900", Plan: "4d"}
	items, err = m.BuildReschedule(ctx, hid, owner, id(), trip2, trip3, calendar.HeldDays(trip3.DropoffDate, trip3.PickupDate, 1))
	must(t, err)
	must(t, m.CommitReschedule(ctx, items, noop))
	usage, err = m.WindowUsage(ctx, "2026-12-05", "2026-12-10")
	must(t, err)
	if usage[Slot{"2026-12-05", "wke-1200"}] != 0 || usage[Slot{"2026-12-08", "wkd-1700"}] != 0 ||
		usage[Slot{"2026-12-07", "wkd-1700"}] != 1 || usage[Slot{"2026-12-10", "wkd-1900"}] != 1 {
		t.Fatalf("after full move usage = %v", usage)
	}

	// A new customer can now claim the freed Sat wke-0800 window.
	_, err = m.Hold(ctx, HoldReq{Days: calendar.HeldDays("2026-12-05", "2026-12-08", 1), Need: Need{Dollies: 1}, ExpiresAt: exp, Trip: trip1})
	must(t, err)
}

func TestSeededCrewCapMix(t *testing.T) {
	const capPerWindow = 2
	m := testStock(Need{"a": 20, "b": 20})
	m.SetStopsPerWindow(capPerWindow)
	rng := rand.New(rand.NewSource(19019)) // #nosec G404 -- deterministic test
	now := clockBase
	m.now = func() time.Time { return now }

	baseDay := calendar.Date("2026-12-05")
	windowsFor := func(d calendar.Date) []string {
		if d.Weekday() == time.Saturday || d.Weekday() == time.Sunday {
			return []string{"wke-0800", "wke-1000", "wke-1200"}
		}
		return []string{"wkd-1700", "wkd-1900"}
	}
	randTrip := func(selfPickup, selfReturn bool) (Trip, []calendar.Date) {
		drop := baseDay.AddDays(rng.Intn(6))
		pick := drop.AddDays(1 + rng.Intn(3))
		dw := windowsFor(drop)
		pw := windowsFor(pick)
		tr := Trip{
			DropoffDate:   drop,
			DropoffWindow: dw[rng.Intn(len(dw))],
			PickupDate:    pick,
			PickupWindow:  pw[rng.Intn(len(pw))],
			Plan:          "4d",
			SelfPickup:    selfPickup,
			SelfReturn:    selfReturn,
		}
		return tr, calendar.HeldDays(drop, pick, 1)
	}

	var ids []string
	for step := range 1000 {
		op := rng.Intn(9)
		if len(ids) == 0 {
			op = 0
		}
		var hid string
		if len(ids) > 0 {
			hid = ids[rng.Intn(len(ids))]
		}
		var err error
		switch op {
		case 0, 1, 2: // hold
			tr, days := randTrip(rng.Intn(3) == 0, rng.Intn(3) == 0)
			hid, err = m.Hold(ctx, HoldReq{Days: days, Need: Need{"a": 1, "b": 1}, ExpiresAt: now.Add(15 * time.Minute), Trip: tr})
			if err == nil {
				ids = append(ids, hid)
			}
		case 3: // confirm
			err = m.Confirm(ctx, hid)
		case 4: // release pending
			err = m.Release(ctx, hid)
		case 5: // expire & sweep
			now = now.Add(5 * time.Minute)
			_, err = m.Sweep(ctx, now, 25)
		case 6: // reschedule confirmed
			h, gerr := m.Get(ctx, hid)
			must(t, gerr)
			if h.Status == StatusConfirmed {
				tr, days := randTrip(h.Trip.SelfPickup, h.Trip.SelfReturn)
				err = m.change(ctx, hid, change{status: "move", trip: tr, days: days})
			}
		case 7: // cancel confirmed
			err = m.ReleaseConfirmed(ctx, hid)
		case 8: // shorten confirmed
			h, gerr := m.Get(ctx, hid)
			must(t, gerr)
			if h.Status == StatusConfirmed {
				last := h.Trip.DropoffDate.AddDays(rng.Intn(4))
				err = m.ShortenTo(ctx, hid, last, last)
			}
		}
		if err != nil && !errors.Is(err, ErrSoldOut) && !errors.Is(err, ErrWindowFull) && !errors.Is(err, ErrNotPending) && !errors.Is(err, ErrNotConfirmed) {
			t.Fatalf("step %d op %d: %v", step, op, err)
		}

		// Recompute expected active slot counts across all holds and compare against schedule table + WindowUsage.
		expected := map[Slot]int{}
		for _, id := range ids {
			h, gerr := m.Get(ctx, id)
			must(t, gerr)
			if h.Status == StatusReleased {
				if len(h.Slots) != 0 {
					t.Fatalf("step %d released hold %s still has slots %v", step, id, h.Slots)
				}
				continue
			}
			for s, n := range h.Slots {
				expected[s] += n
			}
		}
		usage, uerr := m.WindowUsage(ctx, baseDay, baseDay.AddDays(12))
		must(t, uerr)
		for s, n := range usage {
			if n < 0 || n > capPerWindow {
				t.Fatalf("step %d slot %v count %d exceeds cap %d", step, s, n, capPerWindow)
			}
			if expected[s] != n {
				t.Fatalf("step %d slot %v usage=%d expected=%d", step, s, n, expected[s])
			}
		}
		for s, n := range expected {
			if n > capPerWindow {
				t.Fatalf("step %d expected slot %v count %d exceeds cap %d", step, s, n, capPerWindow)
			}
			if usage[s] != n {
				t.Fatalf("step %d slot %v missing from usage: got %d want %d", step, s, usage[s], n)
			}
		}
	}
}

func TestWindowUsageCrossMonth(t *testing.T) {
	m := testStock(Need{Dollies: 10})
	exp := clockBase.Add(time.Hour)
	_, err := m.Hold(ctx, HoldReq{
		Days: calendar.HeldDays("2026-12-30", "2027-01-02", 1), Need: Need{Dollies: 1}, ExpiresAt: exp,
		Trip: Trip{DropoffDate: "2026-12-30", DropoffWindow: "wkd-1700", PickupDate: "2027-01-02", PickupWindow: "wke-0800", Plan: "4d"}, //nolint:gosec // test fixture dates, not credentials
	})
	must(t, err)
	usage, err := m.WindowUsage(ctx, "2026-12-28", "2027-01-05")
	must(t, err)
	if usage[Slot{"2026-12-30", "wkd-1700"}] != 1 || usage[Slot{"2027-01-02", "wke-0800"}] != 1 || len(usage) != 2 {
		t.Fatalf("cross-month usage = %v", usage)
	}
}

func TestThirtyLineRescheduleBudgetWithCrewSlots(t *testing.T) {
	limits := Need{}
	need := Need{}
	for i := range 30 {
		sku := fmt.Sprintf("sku-%02d", i) + strings.Repeat("x", 100)
		limits[sku] = 100
		need[sku] = 1
	}
	m := testStock(limits)
	from := Trip{DropoffDate: "2026-12-05", DropoffWindow: "wke-0800", PickupDate: "2026-12-08", PickupWindow: "wkd-1700", Plan: "4d"}
	hid, err := m.Hold(ctx, HoldReq{Days: calendar.HeldDays(from.DropoffDate, from.PickupDate, 1), Need: need, ExpiresAt: clockBase.Add(time.Hour), Trip: from})
	must(t, err)
	owner := id()
	must(t, m.ClaimForBooking(ctx, hid, "", owner, noop))
	must(t, m.ConfirmForBooking(ctx, hid, owner))
	to := Trip{DropoffDate: "2026-12-12", DropoffWindow: "wke-1000", PickupDate: "2026-12-15", PickupWindow: "wkd-1900", Plan: "4d"}
	actions, err := m.BuildReschedule(ctx, hid, owner, id(), from, to, calendar.HeldDays(to.DropoffDate, to.PickupDate, 1))
	must(t, err)
	// 30*3 stock + 1 hold + 4 date-state actions = 95; plus 1 booking + 4 schedule stops = 100 (DynamoDB limit).
	if len(actions) != 95 || len(actions)+5 != 100 {
		t.Fatalf("actions = %d (with booking+stops = %d), want 95 (100 total)", len(actions), len(actions)+5)
	}
	must(t, m.CommitReschedule(ctx, actions, noop))
}

func TestLegacyStopOccupiesOverlappingWindows(t *testing.T) {
	m := testStock(Need{Dollies: 10})
	d := calendar.Date("2026-12-05")
	row := item{"serviceMonth": str("2026-12"), "stopId": str(string(d) + "#08:00#dropoff#old"), "date": str(string(d)), "windowId": str("sat-am"), "bookingId": str("old"), "kind": str("dropoff")}
	m.db.rows[rowKey{tableSchedule, "2026-12", field(row, "stopId")}] = row
	usage, err := m.WindowUsage(ctx, d, d)
	must(t, err)
	if usage[Slot{d, "wke-0800"}] != 1 || usage[Slot{d, "wke-1000"}] != 1 || len(usage) != 2 {
		t.Fatalf("legacy stop usage = %v", usage)
	}
	req := HoldReq{Days: calendar.HeldDays(d, d.AddDays(1), 1), Need: Need{Dollies: 1}, ExpiresAt: clockBase.Add(time.Hour), Trip: Trip{DropoffDate: d, DropoffWindow: "wke-1000", PickupDate: d.AddDays(1), PickupWindow: "wke-1200", Plan: "4d"}}
	if _, err := m.Hold(ctx, req); !errors.Is(err, ErrWindowFull) {
		t.Fatalf("overlapping hold = %v", err)
	}
	req.Trip.DropoffWindow = "wke-1200"
	_, err = m.Hold(ctx, req)
	must(t, err)
}

func TestEarlyCollectionReleasesCrewSlotDuringCleaning(t *testing.T) {
	m := testStock(Need{Dollies: 2})
	drop, collect := calendar.Date("2026-12-05"), calendar.Date("2026-12-07")
	trip := Trip{DropoffDate: drop, DropoffWindow: "wke-0800", PickupDate: collect, PickupWindow: "wkd-1700", Plan: "4d"}
	hid, err := m.Hold(ctx, HoldReq{Days: calendar.HeldDays(drop, collect, 1), Need: Need{Dollies: 1}, ExpiresAt: clockBase.Add(time.Hour), Trip: trip})
	must(t, err)
	must(t, m.Confirm(ctx, hid))
	must(t, m.ShortenTo(ctx, hid, collect, collect.AddDays(-1)))
	usage, err := m.WindowUsage(ctx, drop, collect)
	must(t, err)
	used, _, err := m.Capacity(ctx, Need{Dollies: 1}, collect, collect)
	must(t, err)
	if usage[Slot{collect, trip.PickupWindow}] != 0 || used[collect][Dollies] != 1 {
		t.Fatalf("collection slot or cleaning inventory: %v %v", usage, used)
	}
}

func TestPreparedMoveLosesTargetWindowToDifferentSKU(t *testing.T) {
	m := testStock(Need{BigTotes: 5, Dollies: 5})
	from := Trip{DropoffDate: "2026-12-05", DropoffWindow: "wke-0800", PickupDate: "2026-12-07", PickupWindow: "wkd-1700", Plan: "4d"}
	to := from
	to.DropoffDate = "2026-12-06"
	exp := clockBase.Add(time.Hour)
	hid, err := m.Hold(ctx, HoldReq{Days: calendar.HeldDays(from.DropoffDate, from.PickupDate, 1), Need: Need{BigTotes: 1}, Trip: from, ExpiresAt: exp})
	must(t, err)
	owner := id()
	must(t, m.ClaimForBooking(ctx, hid, "", owner, noop))
	must(t, m.ConfirmForBooking(ctx, hid, owner))
	days := calendar.HeldDays(to.DropoffDate, to.PickupDate, 1)
	actions, err := m.BuildReschedule(ctx, hid, owner, id(), from, to, days)
	must(t, err)
	other := to
	other.SelfReturn = true
	_, err = m.Hold(ctx, HoldReq{Days: days, Need: Need{Dollies: 1}, Trip: other, ExpiresAt: exp})
	must(t, err)
	err = m.CommitReschedule(ctx, actions, func() error { t.Fatal("booking moved despite losing the slot"); return nil })
	if !errors.Is(err, ErrConflict) {
		t.Fatalf("stale transaction = %v", err)
	}
	if _, err = m.BuildReschedule(ctx, hid, owner, id(), from, to, days); !errors.Is(err, ErrWindowFull) {
		t.Fatalf("rebuilt transaction = %v", err)
	}
	h, err := m.Get(ctx, hid)
	must(t, err)
	if h.Trip != from {
		t.Fatalf("partial move: %+v", h.Trip)
	}
}

func TestMovePreWindowSelfReturnIntoOwnOverlappingSlot(t *testing.T) {
	m := testStock(Need{Dollies: 8})
	d := calendar.Date("2026-12-05")
	legacy := Trip{DropoffDate: d, DropoffWindow: "sat-am", PickupDate: d.AddDays(1), PickupWindow: "sun-pm", Plan: "1w"}
	days := calendar.HeldDays(d, legacy.PickupDate, 1)
	// The old writer saved the trip without its self-return flag or crew keys.
	hid, err := m.Hold(ctx, HoldReq{Days: days, Need: Need{Dollies: 1}, ExpiresAt: clockBase.Add(time.Hour)})
	must(t, err)
	owner := id()
	must(t, m.ClaimForBooking(ctx, hid, "", owner, noop))
	must(t, m.ConfirmForBooking(ctx, hid, owner))
	m.db.rows[rowKey{tableHolds, hid, ""}]["trip"] = encodeTrip(legacy)
	legacy.SelfReturn = true
	addStop := func(booking string) rowKey {
		k := rowKey{tableSchedule, "2026-12", string(d) + "#08:00#dropoff#" + booking}
		m.db.rows[k] = item{"serviceMonth": str(k.partition), "stopId": str(k.sort), "date": str(string(d)), "windowId": str("sat-am"), "kind": str("dropoff"), "bookingId": str(booking)}
		return k
	}
	own := addStop(owner)
	other := addStop("other")
	usage, err := m.WindowUsageForBooking(ctx, d, d, owner)
	must(t, err)
	if usage[Slot{d, "wke-1000"}] != 1 {
		t.Fatalf("other legacy booking disappeared: %v", usage)
	}
	to := legacy
	to.DropoffWindow = "wke-1000"
	to.PickupWindow = "wke-1400"
	_, err = m.BuildReschedule(ctx, hid, owner, id(), legacy, to, days)
	if !errors.Is(err, ErrWindowFull) {
		t.Fatalf("overlapping other legacy stop: %v", err)
	}
	delete(m.db.rows, other)
	usage, err = m.WindowUsageForBooking(ctx, d, d, owner)
	must(t, err)
	if len(usage) != 0 {
		t.Fatalf("own legacy stop counted: %v", usage)
	}
	actions, err := m.BuildReschedule(ctx, hid, owner, id(), legacy, to, days)
	must(t, err)
	must(t, m.CommitReschedule(ctx, actions, func() error { delete(m.db.rows, own); return nil }))
	h, err := m.Get(ctx, hid)
	must(t, err)
	if h.Trip != to || len(h.Slots) != 1 || h.Slots[Slot{d, to.DropoffWindow}] != 1 {
		t.Fatalf("migrated trip %+v slots %+v", h.Trip, h.Slots)
	}
}

func TestBeechmontReturnSharesCapacityAndReleasesIt(t *testing.T) {
	m := testStock(Need{Dollies: 20})
	m.SetStopsPerWindow(2)
	returnTrip := Trip{DropoffDate: "2026-12-04", DropoffWindow: "wkd-1900", PickupDate: "2026-12-06", PickupWindow: "return-1000", SelfReturn: true, Plan: "4d"}
	staffed := Trip{DropoffDate: "2026-12-06", DropoffWindow: "wke-1000", PickupDate: "2026-12-08", PickupWindow: "wkd-1900", Plan: "4d"}
	exp := clockBase.Add(time.Hour)
	hold := func(trip Trip) (string, error) {
		return m.Hold(ctx, HoldReq{Trip: trip, Days: calendar.HeldDays(trip.DropoffDate, trip.PickupDate, 1), Need: Need{Dollies: 1}, ExpiresAt: exp})
	}
	full := func(trip Trip) {
		t.Helper()
		if _, err := hold(trip); !errors.Is(err, ErrWindowFull) {
			t.Fatalf("hold %+v = %v, want window full", trip, err)
		}
	}

	staffedID, err := hold(staffed)
	must(t, err)
	full(returnTrip)
	must(t, m.Release(ctx, staffedID))

	returnID, err := hold(returnTrip)
	must(t, err)
	full(staffed)
	party := returnTrip
	party.Plan, party.DropoffWindow = "party-weekend", "wkd-1700"
	full(party)
	adjacent := staffed
	adjacent.DropoffWindow = "wke-0800"
	adjacentID, err := hold(adjacent)
	must(t, err)
	must(t, m.Release(ctx, adjacentID))
	_, err = m.Sweep(ctx, exp.Add(time.Minute), 25)
	must(t, err)
	swept, err := m.Get(ctx, returnID)
	must(t, err)
	if swept.Status != StatusReleased {
		t.Fatalf("expired hold status = %s, want released", swept.Status)
	}

	owner := id()
	returnID, err = hold(returnTrip)
	must(t, err)
	must(t, m.ClaimForBooking(ctx, returnID, "", owner, noop))
	must(t, m.ConfirmForBooking(ctx, returnID, owner))
	moved := returnTrip
	moved.PickupDate, moved.PickupWindow = "2026-12-07", "return-1800"
	items, err := m.BuildReschedule(ctx, returnID, owner, id(), returnTrip, moved, calendar.HeldDays(moved.DropoffDate, moved.PickupDate, 1))
	must(t, err)
	must(t, m.CommitReschedule(ctx, items, noop))
	_, err = hold(staffed)
	must(t, err)
	staffed.DropoffDate, staffed.DropoffWindow = "2026-12-07", "wkd-1700"
	full(staffed)
}

func TestConcurrentBeechmontReturnAndStaffedCollection(t *testing.T) {
	m := testStock(Need{Dollies: 1, BigTotes: 1})
	drop, pick := calendar.Date("2026-12-04"), calendar.Date("2026-12-06")
	start := make(chan struct{})
	type result struct {
		sku string
		id  string
		err error
	}
	results := make(chan result, 2)
	for _, tc := range []struct {
		sku, dropWindow, pickupWindow string
		selfReturn                    bool
	}{
		{Dollies, "wkd-1700", "return-1000", true},
		{BigTotes, "wkd-1900", "wke-1000", false},
	} {
		go func() {
			<-start
			id, err := m.Hold(ctx, HoldReq{Trip: Trip{DropoffDate: drop, DropoffWindow: tc.dropWindow, PickupDate: pick, PickupWindow: tc.pickupWindow, SelfReturn: tc.selfReturn, Plan: "1w"}, Days: calendar.HeldDays(drop, pick, 1), Need: Need{tc.sku: 1}, ExpiresAt: clockBase.Add(time.Hour)})
			results <- result{tc.sku, id, err}
		}()
	}
	close(start)
	winner := ""
	for range 2 {
		got := <-results
		switch {
		case got.err == nil && got.id != "" && winner == "":
			winner = got.sku
		case errors.Is(got.err, ErrWindowFull) && got.id == "":
		default:
			t.Fatalf("unexpected result: %+v (winner %q)", got, winner)
		}
	}
	if winner == "" {
		t.Fatal("no hold won")
	}
	used, err := m.Used(ctx, drop, pick)
	must(t, err)
	for d := drop; d <= pick; d = d.AddDays(1) {
		if used[d][winner] != 1 || used[d][Dollies]+used[d][BigTotes] != 1 {
			t.Fatalf("inventory on %s = %v, want only %s", d, used[d], winner)
		}
	}
}
