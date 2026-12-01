package stock

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/luke-king-0/ReadyBorrow/api/internal/calendar"
	"github.com/luke-king-0/ReadyBorrow/api/internal/pricing"
)

var ctx = context.Background()

func TestNeedFor(t *testing.T) {
	cfg, pc := DefaultConfig(), pricing.DefaultConfig()
	if got := NeedFor(cfg, pc, pricing.AddOns{}); got[BigTotes] != 20 || got[SmallTotes] != 5 || got[Dollies] != 1 {
		t.Errorf("kit = %v", got)
	}
	got := NeedFor(cfg, pc, pricing.AddOns{BigTotePacks: 2, SmallTotePacks: 1, DollyPacks: 1})
	if got[BigTotes] != 30 || got[SmallTotes] != 10 || got[Dollies] != 2 {
		t.Errorf("with packs = %v", got)
	}
}

func TestAvailability(t *testing.T) {
	limits := DefaultConfig().Limits
	used := map[calendar.Date]map[string]int{
		"2026-12-05": {BigTotes: 10, SmallTotes: 5, Dollies: 1},
		"2026-12-06": {BigTotes: 11},
		"2026-12-07": {Dollies: 2},
	}
	need := Need{BigTotes: 20, SmallTotes: 5, Dollies: 1}
	got := Availability(used, limits, need, []calendar.Date{"2026-12-05", "2026-12-06", "2026-12-07", "2026-12-08"})
	want := map[calendar.Date]bool{"2026-12-05": true, "2026-12-06": false, "2026-12-07": false, "2026-12-08": true}
	for d, w := range want {
		if got[d] != w {
			t.Errorf("%s = %v, want %v", d, got[d], w)
		}
	}
	// Types with no need never block.
	if !Availability(used, limits, Need{BigTotes: 1}, []calendar.Date{"2026-12-07"})["2026-12-07"] {
		t.Error("dolly-full day should fit a tote-only need")
	}
}

func TestAvailabilityRejectsUnknownSKUAndOverLimitDays(t *testing.T) {
	limits := map[string]int{BigTotes: 5}
	days := []calendar.Date{"2026-12-05", "2026-12-06"}
	for d, ok := range Availability(nil, limits, Need{"unknown": 1}, days) {
		if ok {
			t.Errorf("%s: unknown SKU fit", d)
		}
	}
	used := map[calendar.Date]map[string]int{"2026-12-06": {BigTotes: 7}}
	got := Availability(used, limits, Need{BigTotes: 1}, days)
	if !got["2026-12-05"] || got["2026-12-06"] {
		t.Errorf("over-limit day: %v", got)
	}
}

var days3 = []calendar.Date{"2026-12-05", "2026-12-06", "2026-12-07"}

func req(need Need, exp time.Time) HoldReq { return HoldReq{Days: days3, Need: need, ExpiresAt: exp} }

func TestMemoryHoldReleaseConfirm(t *testing.T) {
	m := NewMemory(DefaultConfig().Limits)
	exp := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	m.now = func() time.Time { return exp.Add(-time.Minute) }
	kit := Need{BigTotes: 20, SmallTotes: 5, Dollies: 1}

	id, err := m.Hold(ctx, req(kit, exp))
	if err != nil {
		t.Fatal(err)
	}
	used, _ := m.Used(ctx, "2026-12-05", "2026-12-07")
	if len(used) != 3 || used["2026-12-06"][BigTotes] != 20 || used["2026-12-06"][Dollies] != 1 {
		t.Fatalf("used = %v", used)
	}
	// 20 + 20 big totes exceeds 30, and no counter may change.
	if _, err := m.Hold(ctx, req(kit, exp)); !errors.Is(err, ErrSoldOut) {
		t.Fatalf("second hold err = %v", err)
	}
	used, _ = m.Used(ctx, "2026-12-05", "2026-12-07")
	if used["2026-12-05"][SmallTotes] != 5 {
		t.Fatalf("partial effect: %v", used)
	}
	// A hold that fits on only some days is all or nothing.
	if _, err := m.Hold(ctx, HoldReq{Days: []calendar.Date{"2026-12-07", "2026-12-08"}, Need: Need{BigTotes: 11}, ExpiresAt: exp}); !errors.Is(err, ErrSoldOut) {
		t.Fatalf("partial hold err = %v", err)
	}
	if used, _ = m.Used(ctx, "2026-12-08", "2026-12-08"); len(used) != 0 {
		t.Fatalf("day 08 touched: %v", used)
	}

	for range 2 {
		if err := m.Release(ctx, id); err != nil {
			t.Fatal(err)
		}
	}
	used, _ = m.Used(ctx, "2026-12-05", "2026-12-07")
	if used["2026-12-05"][BigTotes] != 0 {
		t.Fatalf("after release: %v", used)
	}
	if err := m.Confirm(ctx, id); !errors.Is(err, ErrNotPending) {
		t.Fatalf("confirm released = %v", err)
	}

	id2, err := m.Hold(ctx, req(kit, exp))
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := m.Confirm(ctx, id2); err != nil {
			t.Fatal(err)
		}
	}
	// A confirmed hold is kept: release is a no-op.
	if err := m.Release(ctx, id2); err != nil {
		t.Fatal(err)
	}
	used, _ = m.Used(ctx, "2026-12-05", "2026-12-05")
	if used["2026-12-05"][BigTotes] != 20 {
		t.Fatalf("confirmed hold released: %v", used)
	}
	if err := m.Release(ctx, "missing"); err != nil {
		t.Errorf("release unknown = %v", err)
	}
	if err := m.Confirm(ctx, "missing"); !errors.Is(err, ErrNotPending) {
		t.Errorf("confirm unknown = %v", err)
	}
}

func TestMemoryOverLimitAndInvalid(t *testing.T) {
	m := NewMemory(DefaultConfig().Limits)
	exp := time.Now().Add(time.Hour)
	if _, err := m.Hold(ctx, req(Need{Dollies: 3}, exp)); !errors.Is(err, ErrSoldOut) {
		t.Errorf("over limit = %v", err)
	}
	bad := []HoldReq{
		{Need: Need{Dollies: 1}},
		{Days: days3},
		{Days: []calendar.Date{"2026-12-05", "2026-12-07"}, Need: Need{Dollies: 1}},
		{Days: []calendar.Date{"2026-12-05", "2026-12-05"}, Need: Need{Dollies: 1}},
		{Days: []calendar.Date{"2026-02-30"}, Need: Need{Dollies: 1}},
		{Days: days3, Need: Need{Dollies: -1}},
	}
	for i, r := range bad {
		if _, err := m.Hold(ctx, r); !errors.Is(err, ErrInvalid) {
			t.Errorf("bad[%d] = %v", i, err)
		}
	}
}

func TestMemorySweep(t *testing.T) {
	m := NewMemory(map[string]int{Dollies: 10})
	t0 := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	m.now = func() time.Time { return t0.Add(-time.Minute) }
	var ids []string
	for i := range 3 {
		id, err := m.Hold(ctx, HoldReq{Days: days3, Need: Need{Dollies: 1}, ExpiresAt: t0.Add(time.Duration(i) * time.Minute)})
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	if n, _ := m.Sweep(ctx, t0.Add(-time.Second), 25); n != 0 {
		t.Fatalf("early sweep released %d", n)
	}
	// Expiry exactly at now counts; limit caps the batch.
	if n, _ := m.Sweep(ctx, t0.Add(time.Minute), 1); n != 1 {
		t.Fatalf("limited sweep released %d", n)
	}
	if n, _ := m.Sweep(ctx, t0.Add(time.Minute), 25); n != 1 {
		t.Fatalf("second sweep released %d", n)
	}
	if n, _ := m.Sweep(ctx, t0.Add(time.Hour), 25); n != 1 {
		t.Fatalf("last sweep released %d", n)
	}
	if err := m.Confirm(ctx, ids[0]); !errors.Is(err, ErrNotPending) {
		t.Errorf("confirm swept = %v", err)
	}
	if used, _ := m.Used(ctx, "2026-12-05", "2026-12-07"); used["2026-12-05"][Dollies] != 0 {
		t.Errorf("used after sweep = %v", used)
	}
	// Confirmed holds are never swept.
	id, _ := m.Hold(ctx, HoldReq{Days: days3, Need: Need{Dollies: 1}, ExpiresAt: t0})
	if err := m.Confirm(ctx, id); err != nil {
		t.Fatal(err)
	}
	if n, _ := m.Sweep(ctx, t0.Add(time.Hour), 25); n != 0 {
		t.Errorf("swept confirmed hold")
	}
}

func TestMemoryConcurrentLastUnit(t *testing.T) {
	m := NewMemory(map[string]int{Dollies: 1})
	exp := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	m.now = func() time.Time { return exp.Add(-time.Hour) }
	const workers = 20
	var wins atomic.Int32
	var winner atomic.Value
	var wg sync.WaitGroup
	start := make(chan struct{})
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			id, err := m.Hold(ctx, HoldReq{Days: days3, Need: Need{Dollies: 1}, ExpiresAt: exp})
			switch {
			case err == nil:
				wins.Add(1)
				winner.Store(id)
			case !errors.Is(err, ErrSoldOut):
				t.Errorf("unexpected error: %v", err)
			}
		}()
	}
	close(start)
	wg.Wait()
	if wins.Load() != 1 {
		t.Fatalf("winners = %d, want 1", wins.Load())
	}
	used, _ := m.Used(ctx, "2026-12-05", "2026-12-07")
	for _, d := range days3 {
		if used[d][Dollies] != 1 {
			t.Errorf("%s held = %d, want 1", d, used[d][Dollies])
		}
	}
	if err := m.Release(ctx, winner.Load().(string)); err != nil {
		t.Fatal(err)
	}
	used, _ = m.Used(ctx, "2026-12-05", "2026-12-07")
	for _, d := range days3 {
		if used[d][Dollies] != 0 {
			t.Errorf("%s held after release = %d", d, used[d][Dollies])
		}
	}
}

func TestMemoryGetRecordsTrip(t *testing.T) {
	m := NewMemory(DefaultConfig().Limits)
	exp := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	trip := Trip{DropoffDate: "2026-12-05", DropoffWindow: "sat-am", PickupDate: "2026-12-12", PickupWindow: "sat-pm", Plan: "1w"}
	m.now = func() time.Time { return exp.Add(-time.Hour) }
	r := req(Need{BigTotes: 20, Dollies: 1}, exp)
	r.Trip = trip
	id, err := m.Hold(ctx, r)
	if err != nil {
		t.Fatal(err)
	}
	got, err := m.Get(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != StatusPending || !got.ExpiresAt.Equal(exp) || got.Trip != trip || got.Need[BigTotes] != 20 || len(got.Days) != 3 {
		t.Errorf("info = %+v", got)
	}
	if _, err := m.Get(ctx, "missing"); !errors.Is(err, ErrNotFound) {
		t.Errorf("unknown = %v", err)
	}
}

func TestMemoryExtend(t *testing.T) {
	m := NewMemory(map[string]int{Dollies: 10})
	t0 := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	m.now = func() time.Time { return t0.Add(-time.Minute) }
	id, _ := m.Hold(ctx, HoldReq{Days: days3, Need: Need{Dollies: 1}, ExpiresAt: t0})
	if err := m.Extend(ctx, id, t0.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	got, _ := m.Get(ctx, id)
	if !got.ExpiresAt.Equal(t0.Add(time.Hour)) {
		t.Fatalf("expiresAt = %v", got.ExpiresAt)
	}
	// The sweep uses the new expiry.
	if n, _ := m.Sweep(ctx, t0.Add(time.Minute), 25); n != 0 {
		t.Fatalf("swept an extended hold: %d", n)
	}
	if n, _ := m.Sweep(ctx, t0.Add(time.Hour), 25); n != 1 {
		t.Fatalf("swept %d after new expiry, want 1", n)
	}
	if err := m.Extend(ctx, id, t0.Add(2*time.Hour)); !errors.Is(err, ErrNotPending) {
		t.Errorf("extend released = %v", err)
	}
	if err := m.Extend(ctx, "missing", t0); !errors.Is(err, ErrNotPending) {
		t.Errorf("extend unknown = %v", err)
	}
	id2, _ := m.Hold(ctx, HoldReq{Days: days3, Need: Need{Dollies: 1}, ExpiresAt: t0})
	if err := m.Confirm(ctx, id2); err != nil {
		t.Fatal(err)
	}
	if err := m.Extend(ctx, id2, t0.Add(time.Hour)); !errors.Is(err, ErrNotPending) {
		t.Errorf("extend confirmed = %v", err)
	}
}

func TestMemoryPendingHoldCannotConfirmOrExtendAtDeadline(t *testing.T) {
	m := NewMemory(map[string]int{Dollies: 1})
	now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	m.now = func() time.Time { return now }
	id, err := m.Hold(ctx, req(Need{Dollies: 1}, now.Add(time.Minute)))
	if err != nil {
		t.Fatal(err)
	}
	now = now.Add(time.Minute)
	if err := m.Confirm(ctx, id); !errors.Is(err, ErrNotPending) {
		t.Fatalf("confirm at deadline = %v", err)
	}
	if err := m.Extend(ctx, id, now.Add(time.Hour)); !errors.Is(err, ErrNotPending) {
		t.Fatalf("extend at deadline = %v", err)
	}
	if n, err := m.Sweep(ctx, now, 25); n != 1 || err != nil {
		t.Fatalf("release at deadline = %d, %v", n, err)
	}
	if n, err := m.Sweep(ctx, now, 25); n != 0 || err != nil {
		t.Fatalf("repeat release = %d, %v", n, err)
	}
}
