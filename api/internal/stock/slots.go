package stock

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strings"

	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"

	"github.com/luke-king-0/Daywagon/api/internal/calendar"
	"github.com/luke-king-0/Daywagon/api/internal/pricing"
	"github.com/luke-king-0/Daywagon/api/internal/schedule"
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

// ReturnNeedsWindow reports whether collection or handoff return requires an owner appointment.
func ReturnNeedsWindow(plan string, selfReturn bool) bool {
	return !selfReturn || plan == pricing.PartyPlan
}

// TripSlots returns the slots occupied by a trip, including fixed Beechmont returns.
// Old moving self-returns with a placeholder window did not claim a slot.
// A zero Trip claims no slots.
func TripSlots(t Trip) map[Slot]int {
	out := map[Slot]int{}
	if t.DropoffDate.Valid() && t.DropoffWindow != "" {
		out[Slot{Date: t.DropoffDate, WindowID: t.DropoffWindow}]++
	}
	if (ReturnNeedsWindow(t.Plan, t.SelfReturn) || calendar.IsReturnWindow(t.PickupWindow)) && t.PickupDate.Valid() && t.PickupWindow != "" {
		out[Slot{Date: t.PickupDate, WindowID: t.PickupWindow}]++
	}
	return out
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
		if av != nil {
			return nil, errors.New("stock: malformed hold slots")
		}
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

// tripBlockWindows checks both stops, including staffed windows overlapped by a fixed return.
func tripBlockWindows(t Trip) map[calendar.Date][]string {
	out := map[calendar.Date][]string{}
	if t.DropoffDate.Valid() {
		out[t.DropoffDate] = nil
		if t.DropoffWindow != "" {
			out[t.DropoffDate] = []string{t.DropoffWindow}
		}
	}
	if t.PickupDate.Valid() {
		if _, ok := out[t.PickupDate]; !ok {
			out[t.PickupDate] = nil
		}
		if (ReturnNeedsWindow(t.Plan, t.SelfReturn) || calendar.IsReturnWindow(t.PickupWindow)) && t.PickupWindow != "" && !slices.Contains(out[t.PickupDate], t.PickupWindow) {
			out[t.PickupDate] = append(out[t.PickupDate], calendar.ReturnBlockWindows(t.PickupDate, t.PickupWindow)...)
		}
	}
	return out
}

// TripOpenChecks fences the whole-day and applicable window blocks in a booking claim.
func TripOpenChecks(table string, t Trip) []types.TransactWriteItem {
	if table == "" {
		return nil
	}
	byDay := tripBlockWindows(t)
	var out writes
	for _, day := range slices.Sorted(maps.Keys(byDay)) {
		out = append(out, schedule.OpenCheck(table, day, byDay[day]))
	}
	return out
}

// slotWrites folds all count changes and open-window conditions into one write
// per touched date, so hold/booking/stop changes fit with 30 stock lines. Only
// additions need to query the legacy stop index. Reads of the date rows come
// first, so a concurrent legacy migration always invalidates a stale update.
func (a *AWS) slotWrites(ctx context.Context, oldSlots, nextSlots map[Slot]int, check Trip, bookingID string, wasLegacy, isLegacy bool) (writes, error) {
	open := tripBlockWindows(check)
	deltas := map[calendar.Date]map[string]int{}
	apply := func(slots map[Slot]int, sign int) error {
		for s, n := range slots {
			if !s.Valid() || n <= 0 {
				return ErrInvalid
			}
			if deltas[s.Date] == nil {
				deltas[s.Date] = map[string]int{}
			}
			deltas[s.Date][s.WindowID] += sign * n
		}
		return nil
	}
	if err := apply(oldSlots, -1); err != nil {
		return nil, err
	}
	if err := apply(nextSlots, 1); err != nil {
		return nil, err
	}
	for day := range open {
		if deltas[day] == nil {
			deltas[day] = map[string]int{}
		}
	}
	type dayState struct {
		day         calendar.Date
		row         item
		delta       map[string]int
		legacyOwner bool
		changed     bool
	}
	var states []dayState
	var firstAdd, lastAdd calendar.Date
	covered := map[calendar.Date]item{}
	for _, day := range slices.Sorted(maps.Keys(deltas)) {
		delta := deltas[day]
		oldOwner, nextOwner := false, false
		for s := range oldSlots {
			oldOwner = oldOwner || (s.Date == day && wasLegacy)
		}
		for s := range nextSlots {
			nextOwner = nextOwner || (s.Date == day && isLegacy)
		}
		changed := oldOwner != nextOwner
		for _, n := range delta {
			changed = changed || n != 0
			if n > 0 {
				if firstAdd == "" {
					firstAdd = day
				}
				lastAdd = day
			}
		}
		windows, checkDay := open[day]
		if !changed && !checkDay {
			continue
		}
		if a.schedule == "" {
			return nil, ErrInvalid
		}
		row, err := a.read(ctx, a.schedule, schedule.AvailabilityKey(day))
		if err != nil {
			return nil, err
		}
		if checkDay && schedule.IsBlocked(row, windows) {
			return nil, ErrDateBlocked
		}
		covered[day] = asMap(row["legacyOwners"])
		states = append(states, dayState{day, row, delta, nextOwner, changed})
	}
	legacy := map[Slot]int{}
	if firstAdd != "" {
		if err := schedule.Read(ctx, a.c, a.schedule, firstAdd, lastAdd, false, func(row item) {
			addLegacyUsage(row, bookingID, covered, legacy)
		}); err != nil {
			return nil, err
		}
	}
	var items writes
	for _, st := range states {
		windows, checkDay := open[st.day]
		if !st.changed {
			items = append(items, schedule.OpenCheck(a.schedule, st.day, windows))
			continue
		}
		counts, err := decodeCounts(st.row)
		if err != nil {
			return nil, err
		}
		for win, n := range st.delta {
			next := counts[win] + n
			if next < 0 {
				return nil, ErrConflict
			}
			counts[win] = next
		}
		usage := make(map[Slot]int)
		for win, n := range counts {
			usage[Slot{st.day, win}] = n
		}
		for s, n := range legacy {
			if s.Date == st.day {
				usage[s] += n
			}
		}
		for win, n := range st.delta {
			if n > 0 {
				slot := Slot{st.day, win}
				usage[slot]--
				if WindowFull(usage, slot, a.StopsPerWindow()) {
					return nil, ErrWindowFull
				}
				usage[slot]++
			}
		}
		owners := maps.Clone(covered[st.day])
		if owners == nil {
			owners = item{}
		}
		if st.legacyOwner {
			owners[bookingID] = str(bookingID)
		} else {
			delete(owners, bookingID)
		}
		version := st.row["slotVersion"]
		cond := "attribute_not_exists(slotVersion)"
		vals := item{}
		if version != nil {
			cond = "slotVersion = :seen"
			vals[":seen"] = version
		}
		counters := item{}
		for win, n := range counts {
			if n > 0 {
				counters[win] = numInt(n)
			}
		}
		u := update(a.schedule, schedule.AvailabilityKey(st.day), item{
			"crewDate": str(string(st.day)), "slotCounts": object(counters), "slotVersion": str(id()), "legacyOwners": object(owners),
		}, nil, cond, vals)
		if checkDay {
			*u.Update.ConditionExpression += " AND " + schedule.OpenCondition(windows, u.Update.ExpressionAttributeNames)
		}
		items = append(items, u)
	}
	return items, nil
}

// WindowFull applies the daily return limit and the shared crew overlap in both directions.
func WindowFull(usage map[Slot]int, s Slot, staffedLimit int) bool {
	ret := calendar.ReturnWindow(s.Date)
	if s.WindowID == ret.ID {
		if usage[s] >= 1 {
			return true
		}
		for _, id := range calendar.ReturnBlockWindows(s.Date, s.WindowID)[1:] {
			if usage[Slot{s.Date, id}] > 0 {
				return true
			}
		}
		return false
	}
	if usage[s] >= staffedLimit {
		return true
	}
	if usage[Slot{s.Date, ret.ID}] <= 0 {
		return false
	}
	win, ok := calendar.DefaultConfig().FindWindow(s.WindowID, false)
	return ok && win.Overlaps(ret)
}

func decodeCounts(row item) (map[string]int, error) {
	out := map[string]int{}
	counts := asMap(row["slotCounts"])
	if (row["slotCounts"] != nil || row["slotVersion"] != nil) && counts == nil {
		return nil, errors.New("stock: malformed slot counts")
	}
	for w := range counts {
		n, err := intAttr(counts, w)
		if err != nil || n <= 0 || w == "" {
			return nil, errors.New("stock: malformed slot count")
		}
		out[w] = n
	}
	return out, nil
}

func retiredWindow(id string) (calendar.Window, bool) {
	for _, old := range calendar.LegacyWindows {
		if old.ID == id {
			return old, true
		}
	}
	return calendar.Window{}, false
}

func retiredTrip(t Trip) bool {
	_, drop := retiredWindow(t.DropoffWindow)
	_, pick := retiredWindow(t.PickupWindow)
	return drop || (!t.SelfReturn && pick)
}

func windowOverlap(s Slot, single bool) map[Slot]int {
	old, ok := retiredWindow(s.WindowID)
	if !ok {
		if single {
			return map[Slot]int{s: 1}
		}
		return nil
	}
	out := map[Slot]int{}
	for _, w := range calendar.DefaultConfig().WindowsOn(s.Date) {
		if w.Overlaps(old) {
			out[Slot{s.Date, w.ID}]++
		}
	}
	return out
}

// LegacyCheckout reports whether a trip with service stops has no capacity claim from the window system.
func (h Info) LegacyCheckout() bool {
	return !h.HasSlotKeys && len(h.Slots) == 0 && h.Trip.DropoffDate.Valid() && h.Trip.DropoffWindow != ""
}

func legacyCheckoutSlots(t Trip) map[Slot]int {
	out := map[Slot]int{}
	for s, count := range TripSlots(t) {
		for overlapping, n := range windowOverlap(s, true) {
			out[overlapping] += count * n
		}
	}
	return out
}

func addLegacyUsage(row item, omitBooking string, covered map[calendar.Date]item, usage map[Slot]int) {
	id := field(row, "bookingId")
	d := calendar.Date(field(row, "date"))
	if id == "" || id == omitBooking || !d.Valid() || covered[d][id] != nil || field(row, "status") == "collected" || field(row, "kind") == "self_return" {
		return
	}
	for s, n := range windowOverlap(Slot{d, field(row, "windowId")}, false) {
		usage[s] += n
	}
}

// WindowUsage returns the active stop count per (date, window) in from..to inclusive.
func (a *AWS) WindowUsage(ctx context.Context, from, to calendar.Date) (map[Slot]int, error) {
	return a.WindowUsageForBooking(ctx, from, to, "")
}

// WindowUsageForBooking omits the moving booking's legacy schedule rows.
func (a *AWS) WindowUsageForBooking(ctx context.Context, from, to calendar.Date, bookingID string) (map[Slot]int, error) {
	if !from.Valid() || !to.Valid() || to < from {
		return nil, ErrInvalid
	}
	out := map[Slot]int{}
	if a.schedule == "" {
		return out, nil
	}
	covered := map[calendar.Date]item{}
	var legacyRows []item
	var decodeErr error
	err := schedule.ReadAll(ctx, a.c, a.schedule, from, to, func(row item) {
		if row["slotCounts"] != nil || row["slotVersion"] != nil {
			d := calendar.Date(field(row, "crewDate"))
			counts, err := decodeCounts(row)
			if err != nil || !d.Valid() || d < from || d > to || field(row, "stopId") != field(schedule.AvailabilityKey(d), "stopId") {
				decodeErr = errors.New("stock: malformed crew availability row")
				return
			}
			for w, n := range counts {
				out[Slot{d, w}] = n
			}
			covered[d] = asMap(row["legacyOwners"])
		} else if field(row, "bookingId") != "" {
			legacyRows = append(legacyRows, row)
		}
	})
	if err := errors.Join(err, decodeErr); err != nil {
		return nil, err
	}
	for _, row := range legacyRows {
		addLegacyUsage(row, bookingID, covered, out)
	}
	return out, nil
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
