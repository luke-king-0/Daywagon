package stock

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"

	"github.com/luke-king-0/ReadyBorrow/api/internal/calendar"
	"github.com/luke-king-0/ReadyBorrow/api/internal/schedule"
)

// Slot identifies one arrival window on a calendar date.
type Slot struct {
	Date     calendar.Date
	WindowID string
}

// Key formats s as "<date>#<windowId>".
func (s Slot) Key() string { return string(s.Date) + "#" + s.WindowID }

// Valid reports whether s has a valid date and a non-empty window ID.
func (s Slot) Valid() bool { return s.Date.Valid() && s.WindowID != "" }

func parseSlotKey(k string) (Slot, bool) {
	d, w, ok := strings.Cut(k, "#")
	if !ok {
		return Slot{}, false
	}
	s := Slot{Date: calendar.Date(d), WindowID: w}
	return s, s.Valid()
}

// TripSlots returns the window slots occupied by a trip's owner stops. Drop-off (doorstep delivery or self-pickup
// handoff appointment) counts as one stop; doorstep collection counts as one stop; self-return needs no owner trip
// and does not count. A zero Trip claims no slots.
func TripSlots(t Trip) map[Slot]int {
	out := map[Slot]int{}
	if t.DropoffDate.Valid() && t.DropoffWindow != "" {
		out[Slot{Date: t.DropoffDate, WindowID: t.DropoffWindow}]++
	}
	if !t.SelfReturn && t.PickupDate.Valid() && t.PickupWindow != "" {
		out[Slot{Date: t.PickupDate, WindowID: t.PickupWindow}]++
	}
	return out
}

func slotKey(s Slot) item {
	return item{"serviceMonth": str(string(s.Date)[:7]), "stopId": str("slot#" + s.Key())}
}

func slotRow(s Slot, count int) item {
	row := slotKey(s)
	row["kind"] = str("slot")
	row["date"] = str(string(s.Date))
	row["windowId"] = str(s.WindowID)
	row["count"] = numInt(count)
	return row
}

func slotKeyMap(slots map[Slot]int) types.AttributeValue {
	m := item{}
	for s, n := range slots {
		if n > 0 && s.Valid() {
			m[s.Key()] = numInt(n)
		}
	}
	return object(m)
}

func decodeSlotKeys(av types.AttributeValue) (map[Slot]int, error) {
	out := map[Slot]int{}
	m := asMap(av)
	if m == nil {
		return out, nil
	}
	for k := range m {
		s, ok := parseSlotKey(k)
		if !ok {
			return nil, errors.New("stock: malformed hold slot key")
		}
		n, err := intAttr(m, k)
		if err != nil || n <= 0 {
			return nil, errors.New("stock: invalid hold slot count")
		}
		out[s] = n
	}
	return out, nil
}

// StopsPerWindow returns the configured crew cap (default 1).
func (a *AWS) StopsPerWindow() int {
	if a.stopsPerWindow > 0 {
		return a.stopsPerWindow
	}
	if n := calendar.DefaultConfig().StopsPerWindow; n > 0 {
		return n
	}
	return 1
}

// SetStopsPerWindow sets the per-window crew cap. Values <= 0 reset to the calendar default.
func (a *AWS) SetStopsPerWindow(n int) {
	if n <= 0 {
		n = calendar.DefaultConfig().StopsPerWindow
	}
	a.stopsPerWindow = n
}

// slotWrites builds conditional TransactWriteItems in the schedule table for the net delta between oldSlots and
// nextSlots. Adding a stop fails with ErrWindowFull when the window is at capacity; concurrent races cancel on the
// item condition (attribute_not_exists or #count = :seen) and retry from fresh strong reads.
func (a *AWS) slotWrites(ctx context.Context, oldSlots, nextSlots map[Slot]int, bookingID string) (writes, error) {
	deltas := map[Slot]int{}
	for s, n := range nextSlots {
		if n > 0 {
			deltas[s] += n
		}
	}
	for s, n := range oldSlots {
		if n > 0 {
			deltas[s] -= n
		}
	}
	var changed []Slot
	for s, d := range deltas {
		if d != 0 {
			if !s.Valid() {
				return nil, ErrInvalid
			}
			changed = append(changed, s)
		}
	}
	if len(changed) == 0 {
		return nil, nil
	}
	if a.schedule == "" {
		return nil, ErrInvalid
	}
	slices.SortFunc(changed, func(x, y Slot) int { return strings.Compare(x.Key(), y.Key()) })
	limit := a.StopsPerWindow()
	legacy := map[Slot]int{}
	if err := a.legacyUsage(ctx, changed[0].Date, changed[len(changed)-1].Date, bookingID, legacy); err != nil {
		return nil, err
	}
	var items writes
	for _, s := range changed {
		delta := deltas[s]
		row, err := a.read(ctx, a.schedule, slotKey(s))
		if err != nil {
			return nil, err
		}
		seen := 0
		exists := row != nil
		if exists {
			seen, err = intAttr(row, "count")
			if err != nil || seen < 0 {
				return nil, errors.New("stock: malformed slot row")
			}
		}
		next := seen + delta
		if delta > 0 && next+legacy[s] > limit {
			return nil, ErrWindowFull
		}
		if next < 0 {
			// A concurrent transition already moved or released this hold's slot; re-read the hold and retry.
			return nil, ErrConflict
		}
		switch {
		case !exists:
			items = append(items, create(a.schedule, "stopId", slotRow(s, next)))
		case next == 0:
			items = append(items, types.TransactWriteItem{Delete: &types.Delete{
				TableName:                 &a.schedule,
				Key:                       slotKey(s),
				ConditionExpression:       ptr("#count = :seen"),
				ExpressionAttributeNames:  map[string]string{"#count": "count"},
				ExpressionAttributeValues: item{":seen": numInt(seen)},
			}})
		default:
			items = append(items, update(a.schedule, slotKey(s), item{"count": numInt(next)}, nil, "#count = :seen", item{":seen": numInt(seen)}))
		}
	}
	return items, nil
}

// Retired windows have no slot counter. Count existing stops against each overlapping
// active window until those bookings have finished or moved onto the new schedule.
func (a *AWS) legacyUsage(ctx context.Context, from, to calendar.Date, omitBooking string, usage map[Slot]int) error {
	cal := calendar.DefaultConfig()
	return schedule.Read(ctx, a.c, a.schedule, from, to, false, func(row item) {
		id := field(row, "bookingId")
		if id == "" || id == omitBooking || field(row, "kind") == "self_return" {
			return
		}
		date := calendar.Date(field(row, "date"))
		for _, old := range calendar.LegacyWindows {
			if old.ID != field(row, "windowId") {
				continue
			}
			for _, w := range cal.WindowsOn(date) {
				if w.StartMinute < old.EndMinute && old.StartMinute < w.EndMinute {
					usage[Slot{date, w.ID}]++
				}
			}
		}
	})
}

// WindowUsage returns the active stop count per (date, window) in from..to inclusive from the schedule table.
func (a *AWS) WindowUsage(ctx context.Context, from, to calendar.Date) (map[Slot]int, error) {
	if !from.Valid() || !to.Valid() || to < from {
		return nil, ErrInvalid
	}
	out := map[Slot]int{}
	if a.schedule == "" {
		return out, nil
	}
	first, _ := time.Parse("2006-01", string(from)[:7])
	last, _ := time.Parse("2006-01", string(to)[:7])
	lo := "slot#" + string(from) + "#"
	hi := "slot#" + string(to) + "$"
	for month := first; !month.After(last); month = month.AddDate(0, 1, 0) {
		q := &dynamodb.QueryInput{
			TableName:              &a.schedule,
			ConsistentRead:         ptr(true),
			KeyConditionExpression: ptr("serviceMonth = :month AND stopId BETWEEN :lo AND :hi"),
			ExpressionAttributeValues: item{
				":month": str(month.Format("2006-01")),
				":lo":    str(lo),
				":hi":    str(hi),
			},
		}
		for {
			res, err := a.c.Query(ctx, q)
			if err != nil {
				return nil, err
			}
			for _, row := range res.Items {
				d := calendar.Date(field(row, "date"))
				w := field(row, "windowId")
				n, err := intAttr(row, "count")
				if err != nil || n <= 0 || !d.Valid() || w == "" {
					continue
				}
				if d >= from && d <= to {
					out[Slot{Date: d, WindowID: w}] = n
				}
			}
			if len(res.LastEvaluatedKey) == 0 {
				break
			}
			q.ExclusiveStartKey = res.LastEvaluatedKey
		}
	}
	return out, a.legacyUsage(ctx, from, to, "", out)
}

func filterSlotsThrough(slots map[Slot]int, last calendar.Date) map[Slot]int {
	if len(slots) == 0 {
		return map[Slot]int{}
	}
	out := make(map[Slot]int, len(slots))
	for s, n := range slots {
		if s.Date <= last && n > 0 {
			out[s] = n
		}
	}
	return out
}

func cloneSlots(slots map[Slot]int) map[Slot]int {
	if len(slots) == 0 {
		return map[Slot]int{}
	}
	return maps.Clone(slots)
}
