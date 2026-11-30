package stock

import (
	"context"
	"fmt"
	"sort"
	"sync"
	"time"

	"github.com/luke-king-0/ReadyBorrow/api/internal/calendar"
)

type memHold struct {
	status    string
	expiresAt time.Time
	days      []calendar.Date
	need      Need
	trip      Trip
	freed     map[calendar.Date]bool
}

// Memory is an in-memory Store with the same all-or-nothing and conditional semantics as AWS. Used by tests.
type Memory struct {
	mu       sync.Mutex
	limits   map[string]int
	counters map[calendar.Date]map[string]int
	holds    map[string]*memHold
	seq      int
	now      func() time.Time
}

// NewMemory returns an empty store with the given per-type limits.
func NewMemory(limits map[string]int) *Memory {
	return &Memory{
		limits:   limits,
		counters: map[calendar.Date]map[string]int{},
		holds:    map[string]*memHold{},
		now:      time.Now,
	}
}

// Hold implements Store.
func (m *Memory) Hold(_ context.Context, req HoldReq) (string, error) {
	if err := validate(m.limits, req); err != nil {
		return "", err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if overLimit(m.limits, req.Need) {
		return "", ErrSoldOut
	}
	for _, d := range req.Days {
		for t, q := range req.Need {
			if q > 0 && m.counters[d][t]+q > m.limits[t] {
				return "", ErrSoldOut
			}
		}
	}
	for _, d := range req.Days {
		if m.counters[d] == nil {
			m.counters[d] = map[string]int{}
		}
		for t, q := range req.Need {
			if q > 0 {
				m.counters[d][t] += q
			}
		}
	}
	m.seq++
	id := fmt.Sprintf("%032x", m.seq)
	need := Need{}
	for t, q := range req.Need {
		if q > 0 {
			need[t] = q
		}
	}
	m.holds[id] = &memHold{status: StatusPending, expiresAt: req.ExpiresAt, days: append([]calendar.Date(nil), req.Days...), need: need, trip: req.Trip}
	return id, nil
}

// Release implements Store.
func (m *Memory) Release(_ context.Context, id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.release(id)
	return nil
}

func (m *Memory) release(id string) bool {
	h := m.holds[id]
	if h == nil || h.status != StatusPending {
		return false
	}
	for _, d := range h.days {
		for t, q := range h.need {
			m.counters[d][t] -= q
		}
	}
	h.status = StatusReleased
	return true
}

// Confirm implements Store.
func (m *Memory) Confirm(_ context.Context, id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	h := m.holds[id]
	if h == nil {
		return ErrNotPending
	}
	switch h.status {
	case StatusPending:
		if !h.expiresAt.After(m.now()) {
			return ErrNotPending
		}
		h.status = StatusConfirmed
		return nil
	case StatusConfirmed:
		return nil
	}
	return ErrNotPending
}

// Get implements Store.
func (m *Memory) Get(_ context.Context, id string) (Info, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	h := m.holds[id]
	if h == nil {
		return Info{}, ErrNotFound
	}
	need := make(Need, len(h.need))
	for t, q := range h.need {
		need[t] = q
	}
	return Info{Status: h.status, ExpiresAt: h.expiresAt, Days: append([]calendar.Date(nil), h.days...), Need: need, Trip: h.trip, Freed: freedList(h.days, h.freed)}, nil
}

// Extend implements Store.
func (m *Memory) Extend(_ context.Context, id string, until time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	h := m.holds[id]
	if h == nil || h.status != StatusPending || !h.expiresAt.After(m.now()) {
		return ErrNotPending
	}
	h.expiresAt = until
	return nil
}

// Used implements Store.
func (m *Memory) Used(_ context.Context, from, to calendar.Date) (map[calendar.Date]map[string]int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := map[calendar.Date]map[string]int{}
	for d, c := range m.counters {
		if d < from || d > to {
			continue
		}
		cp := make(map[string]int, len(c))
		for t, q := range c {
			cp[t] = q
		}
		out[d] = cp
	}
	return out, nil
}

// Sweep implements Store.
func (m *Memory) Sweep(_ context.Context, now time.Time, limit int) (int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var ids []string
	for id, h := range m.holds {
		if h.status == StatusPending && !h.expiresAt.After(now) {
			ids = append(ids, id)
		}
	}
	sort.Slice(ids, func(i, j int) bool {
		a, b := m.holds[ids[i]], m.holds[ids[j]]
		if !a.expiresAt.Equal(b.expiresAt) {
			return a.expiresAt.Before(b.expiresAt)
		}
		return ids[i] < ids[j]
	})
	if limit > 0 && len(ids) > limit {
		ids = ids[:limit]
	}
	n := 0
	for _, id := range ids {
		if m.release(id) {
			n++
		}
	}
	return n, nil
}

func freedList(days []calendar.Date, freed map[calendar.Date]bool) []calendar.Date {
	var out []calendar.Date
	for _, d := range days {
		if freed[d] {
			out = append(out, d)
		}
	}
	return out
}

// FreeDays implements Store.
func (m *Memory) FreeDays(_ context.Context, id string, days []calendar.Date) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	h := m.holds[id]
	if h == nil {
		return ErrNotFound
	}
	if h.status != StatusConfirmed {
		return ErrNotConfirmed
	}
	m.free(h, days)
	return nil
}

// free subtracts the hold's need on each of its days that is in days and not yet freed.
func (m *Memory) free(h *memHold, days []calendar.Date) {
	if h.freed == nil {
		h.freed = map[calendar.Date]bool{}
	}
	want := map[calendar.Date]bool{}
	for _, d := range days {
		want[d] = true
	}
	for _, d := range h.days {
		if !want[d] || h.freed[d] {
			continue
		}
		for t, q := range h.need {
			m.counters[d][t] -= q
		}
		h.freed[d] = true
	}
}

// ReleaseConfirmed implements Store.
func (m *Memory) ReleaseConfirmed(_ context.Context, id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	h := m.holds[id]
	if h == nil {
		return ErrNotFound
	}
	switch h.status {
	case StatusReleased:
		return nil
	case StatusPending:
		return ErrNotConfirmed
	}
	m.free(h, h.days)
	h.status = StatusReleased
	return nil
}

// Reschedule implements Store.
func (m *Memory) Reschedule(_ context.Context, id string, newDays []calendar.Date, trip Trip) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	h := m.holds[id]
	if h == nil {
		return ErrNotFound
	}
	if h.status != StatusConfirmed {
		return ErrNotConfirmed
	}
	if len(newDays) == 0 {
		return ErrInvalid
	}
	seen := map[calendar.Date]bool{}
	for _, d := range newDays {
		if !d.Valid() || seen[d] {
			return ErrInvalid
		}
		seen[d] = true
	}
	var freed []calendar.Date
	for _, d := range h.days {
		if h.freed[d] {
			freed = append(freed, d)
		}
	}
	all, stillFreed, extra := moveDays(h.days, freed, newDays)
	if len(extra) > MaxFreeDaysPerTx {
		return ErrInvalid
	}
	for _, d := range extra {
		for t, q := range h.need {
			if q > 0 && m.counters[d][t]+q > m.limits[t] {
				return ErrSoldOut
			}
		}
	}
	for _, d := range extra {
		if m.counters[d] == nil {
			m.counters[d] = map[string]int{}
		}
		for t, q := range h.need {
			m.counters[d][t] += q
		}
	}
	h.days = all
	h.trip = trip
	h.freed = map[calendar.Date]bool{}
	for _, d := range stillFreed {
		h.freed[d] = true
	}
	return nil
}
