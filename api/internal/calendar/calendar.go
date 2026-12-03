// Package calendar holds the booking calendar rules: windows, lead time, horizon, plan length and the day set a
// booking holds. The rules are pure and the caller passes the clock; the only I/O is loading the America/New_York
// zone once.
package calendar

import (
	"errors"
	"log/slog"
	"strings"
	"sync"
	"time"
)

// Validation errors; callers map them to API error codes.
var (
	ErrInvalidDate   = errors.New("invalid date")
	ErrInvalidWindow = errors.New("window not offered on that day")
	ErrTooSoon       = errors.New("date is before the lead time")
	ErrTooFar        = errors.New("date is beyond the booking horizon")
	ErrBadRange      = errors.New("pickup must be after drop-off and within the plan length")
	ErrInvalidPlan   = errors.New("invalid plan")
)

const dateLayout = "2006-01-02"

// Date is a civil calendar date, "yyyy-mm-dd". Strings of this form sort in date order.
type Date string

// ParseDate accepts only a real yyyy-mm-dd date.
func ParseDate(s string) (Date, error) {
	t, err := time.Parse(dateLayout, s)
	if err != nil {
		return "", ErrInvalidDate
	}
	return Date(t.Format(dateLayout)), nil
}

func (d Date) time() (time.Time, error) {
	t, err := time.Parse(dateLayout, string(d))
	if err != nil || t.Format(dateLayout) != string(d) {
		return time.Time{}, ErrInvalidDate
	}
	return t, nil
}

// String returns yyyy-mm-dd.
func (d Date) String() string { return string(d) }

// Valid reports whether d is a real yyyy-mm-dd date.
func (d Date) Valid() bool {
	_, err := d.time()
	return err == nil
}

// AddDays moves by n calendar days. It works on dates, not instants, so DST never shifts the result.
// An invalid date is returned unchanged.
func (d Date) AddDays(n int) Date {
	t, err := d.time()
	if err != nil {
		return d
	}
	return Date(t.AddDate(0, 0, n).Format(dateLayout))
}

// Weekday returns the day of the week of a valid date.
func (d Date) Weekday() time.Weekday {
	t, _ := d.time()
	return t.Weekday()
}

// DaysUntil returns to minus d in whole days.
func (d Date) DaysUntil(to Date) int {
	a, _ := d.time()
	b, _ := to.time()
	return int(b.Sub(a) / (24 * time.Hour))
}

// Window is a fixed delivery or pickup slot on one weekday.
type Window struct {
	Weekday time.Weekday
	ID      string
	Label   string
	// StartMinute is the window's start as minutes after local midnight. It orders a day's stops; zero (unset)
	// sorts first.
	StartMinute int
	EndMinute   int
}

// Overlaps reports whether the two local time intervals share any time.
func (w Window) Overlaps(other Window) bool {
	return w.StartMinute < other.EndMinute && other.StartMinute < w.EndMinute
}

// Handoff is the spot where a self-pickup customer collects the kit, with its own appointment windows. Label,
// Address and Instructions are customer-facing text. PROPOSED placeholders until the founder confirms them.
type Handoff struct {
	// Enabled gates self-pickup holds and bookings. DefaultConfig leaves it false; the API turns it on from
	// SELF_PICKUP_ENABLED.
	Enabled      bool
	Label        string
	Address      string
	Instructions string
	Windows      []Window
}

// placeholderMarker flags handoff text the founder has not confirmed yet.
const placeholderMarker = "[FOUNDER TO CONFIRM]"

// HasPlaceholders reports whether the label, address or instructions still carry the placeholder marker.
func (h Handoff) HasPlaceholders() bool {
	return strings.Contains(h.Label, placeholderMarker) || strings.Contains(h.Address, placeholderMarker) ||
		strings.Contains(h.Instructions, placeholderMarker)
}

// Config holds every calendar rule.
type Config struct {
	Windows     []Window
	Handoff     Handoff
	LeadDays    int
	HorizonDays int
	BufferDays  int
	// StopsPerWindow is the most owner stops (deliveries, collections and handoff appointments) allowed in any
	// single (date, window) across all bookings. Default is 1.
	StopsPerWindow int
	// PlanMaxDays maps plan code to the most days between drop-off and pickup.
	PlanMaxDays map[string]int
	MinDays     int
	Location    *time.Location
}

// LegacyWindows keeps the retired launch window IDs so existing bookings still display their labels, sort in the
// admin day view, compute 72-hour cancel/reschedule deadlines and delete their schedule rows cleanly. New holds and
// reschedules validate against Config.Windows / Config.Handoff.Windows only.
var LegacyWindows = []Window{
	{Weekday: time.Saturday, ID: "sat-am", Label: "Sat 8–11 AM", StartMinute: 480, EndMinute: 660},
	{Weekday: time.Saturday, ID: "sat-pm", Label: "Sat 1–4 PM", StartMinute: 780, EndMinute: 960},
	{Weekday: time.Sunday, ID: "sun-pm", Label: "Sun 1–4 PM", StartMinute: 780, EndMinute: 960},
	{Weekday: time.Saturday, ID: "pickup-sat-am", Label: "Sat 9–10 AM", StartMinute: 540, EndMinute: 600},
	{Weekday: time.Sunday, ID: "pickup-sun-am", Label: "Sun 9–10 AM", StartMinute: 540, EndMinute: 600},
}

var returnWeekday = Window{ID: "return-1800", Label: "6–6:30 pm", StartMinute: 18 * 60, EndMinute: 18*60 + 30}
var returnWeekend = Window{ID: "return-1000", Label: "10–10:30 am", StartMinute: 10 * 60, EndMinute: 10*60 + 30}

// ReturnWindow is the fixed Beechmont appointment for the local business date.
func ReturnWindow(d Date) Window {
	if d.Weekday() == time.Saturday || d.Weekday() == time.Sunday {
		return returnWeekend
	}
	return returnWeekday
}

// IsReturnWindow reports whether id identifies a fixed Beechmont return.
func IsReturnWindow(id string) bool {
	return id == returnWeekday.ID || id == returnWeekend.ID
}

// ReturnBlockWindows includes the appointment and any staffed windows that block it.
func ReturnBlockWindows(d Date, id string) []string {
	ids := []string{id}
	ret := ReturnWindow(d)
	if id == ret.ID {
		for _, w := range DefaultConfig().WindowsOn(d) {
			if ret.Overlaps(w) {
				ids = append(ids, w.ID)
			}
		}
	}
	return ids
}

func defaultWindows() []Window {
	var out []Window
	for _, wd := range []time.Weekday{time.Monday, time.Tuesday, time.Wednesday, time.Thursday, time.Friday} {
		out = append(out,
			Window{Weekday: wd, ID: "wkd-1700", Label: "5–7 pm", StartMinute: 17 * 60, EndMinute: 19 * 60},
			Window{Weekday: wd, ID: "wkd-1900", Label: "7–9 pm", StartMinute: 19 * 60, EndMinute: 21 * 60},
		)
	}
	for _, wd := range []time.Weekday{time.Saturday, time.Sunday} {
		out = append(out,
			Window{Weekday: wd, ID: "wke-0800", Label: "8–10 am", StartMinute: 8 * 60, EndMinute: 10 * 60},
			Window{Weekday: wd, ID: "wke-1000", Label: "10 am–12 pm", StartMinute: 10 * 60, EndMinute: 12 * 60},
			Window{Weekday: wd, ID: "wke-1200", Label: "12–2 pm", StartMinute: 12 * 60, EndMinute: 14 * 60},
			Window{Weekday: wd, ID: "wke-1400", Label: "2–4 pm", StartMinute: 14 * 60, EndMinute: 16 * 60},
			Window{Weekday: wd, ID: "wke-1600", Label: "4–6 pm", StartMinute: 16 * 60, EndMinute: 18 * 60},
		)
	}
	return out
}

// DefaultConfig returns the launch rules: Mon–Fri evening and Sat–Sun 2-hour arrival windows for delivery,
// collection and self-pickup handoff appointments, 1 stop per window, 2-day lead time, 60-day horizon, 1-day
// cleaning buffer and 4d / 1w / 2w plans.
func DefaultConfig() Config {
	ws := defaultWindows()
	return Config{
		Windows: ws,
		// Scheduled customer pickup and return location.
		Handoff: Handoff{
			Label:        "Extra Space Storage on Beechmont Ave",
			Address:      "7890 Beechmont Ave, Cincinnati, OH 45255",
			Instructions: "Meet Daywagon at your car.",
			Windows:      defaultWindows(),
		},
		LeadDays:       2,
		HorizonDays:    60,
		BufferDays:     1,
		StopsPerWindow: 1,
		PlanMaxDays:    map[string]int{"4d": 4, "1w": 7, "2w": 14},
		MinDays:        1,
		Location:       NewYork(),
	}
}

// NewYork returns America/New_York, loaded once. If the load fails it warns once and returns UTC rather than fail
// every request.
var NewYork = sync.OnceValue(func() *time.Location {
	loc, err := time.LoadLocation("America/New_York")
	if err != nil {
		slog.Warn("America/New_York not loaded, using UTC for calendar dates", "event", "startup.timezone_unavailable")
		return time.UTC
	}
	return loc
})

// Today returns now's calendar date in the configured zone.
func (c Config) Today(now time.Time) Date {
	loc := c.Location
	if loc == nil {
		loc = time.UTC
	}
	return Date(now.In(loc).Format(dateLayout))
}

// WindowsOn lists the delivery windows offered on d, in config order, used for both delivery and collection (see
// DropoffWindowsOn for the handoff variant). An invalid date has none.
func (c Config) WindowsOn(d Date) []Window {
	if !d.Valid() {
		return nil
	}
	wd := d.Weekday()
	var out []Window
	for _, w := range c.Windows {
		if w.Weekday == wd {
			out = append(out, w)
		}
	}
	return out
}

// HandoffWindowsOn lists the handoff appointment windows on d, in config order. An invalid date has none.
func (c Config) HandoffWindowsOn(d Date) []Window {
	if !d.Valid() {
		return nil
	}
	wd := d.Weekday()
	var out []Window
	for _, w := range c.Handoff.Windows {
		if w.Weekday == wd {
			out = append(out, w)
		}
	}
	return out
}

// DropoffWindows lists every window a booking's drop-off or appointment can carry, for label lookups.
func (c Config) DropoffWindows(selfPickup bool) []Window {
	if selfPickup {
		return c.Handoff.Windows
	}
	return c.Windows
}

// DropoffWindowsOn lists the windows a drop-off (or self-pickup appointment) can use on d.
func (c Config) DropoffWindowsOn(d Date, selfPickup bool) []Window {
	if selfPickup {
		return c.HandoffWindowsOn(d)
	}
	return c.WindowsOn(d)
}

// FindWindow looks up a window by ID across active windows, handoff windows and LegacyWindows, for display,
// sorting and policy calculations on both current and historical bookings. It never admits legacy IDs to booking
// validation.
func (c Config) FindWindow(id string, selfPickup bool) (Window, bool) {
	if IsReturnWindow(id) {
		return LookupWindow(id, []Window{returnWeekday, returnWeekend})
	}
	return LookupWindow(id, c.DropoffWindows(selfPickup), c.Windows, c.Handoff.Windows, LegacyWindows)
}

// LookupWindow finds an ID in the supplied schedules, in priority order.
func LookupWindow(id string, lists ...[]Window) (Window, bool) {
	for _, ws := range lists {
		for _, w := range ws {
			if w.ID == id {
				return w, true
			}
		}
	}
	return Window{}, false
}

func validReturnWindow(d Date, id string, staffed []Window, selfReturn bool) bool {
	if selfReturn {
		return id == ReturnWindow(d).ID
	}
	return hasWindow(staffed, id)
}

func hasWindow(ws []Window, id string) bool {
	for _, w := range ws {
		if w.ID == id {
			return true
		}
	}
	return false
}

// ValidateBooking checks both dates and windows against the rules and the plan length. Checks run in order:
// dates, windows, plan, lead time, horizon, range.
func ValidateBooking(cfg Config, now time.Time, dropDate Date, dropWin string, pickDate Date, pickWin string, plan string) error {
	return ValidateTrip(cfg, now, false, dropDate, dropWin, pickDate, pickWin, plan, false)
}

// partyPairValid reports whether dropDate/dropWin and pickDate form an allowed pair around a Fri/Sat/Sun partyDate:
// delivery the day before or the morning of the party (window ending by noon), and collection the day after (or
// Monday for a Saturday party).
func partyPairValid(cfg Config, selfPickup bool, partyDate, dropDate Date, dropWin string, pickDate Date) bool {
	weekday := partyDate.Weekday()
	if weekday != time.Friday && weekday != time.Saturday && weekday != time.Sunday {
		return false
	}
	if dropDate != partyDate && dropDate != partyDate.AddDays(-1) {
		return false
	}
	if pickDate != partyDate.AddDays(1) && (weekday != time.Saturday || pickDate != partyDate.AddDays(2)) {
		return false
	}
	for _, w := range cfg.DropoffWindowsOn(dropDate, selfPickup) {
		if w.ID == dropWin && (partyDate != dropDate || w.EndMinute <= 720) {
			return true
		}
	}
	return false
}

// InferPartyDate returns the first Fri/Sat/Sun event date consistent with dropDate/dropWin and pickDate, or "" if none.
func InferPartyDate(cfg Config, selfPickup bool, dropDate Date, dropWin string, pickDate Date) Date {
	for _, event := range []Date{dropDate, dropDate.AddDays(1)} {
		if partyPairValid(cfg, selfPickup, event, dropDate, dropWin, pickDate) {
			return event
		}
	}
	return ""
}

// ValidatePartyTrip checks a party booking's event date, delivery and collection dates and windows.
func ValidatePartyTrip(cfg Config, now time.Time, selfPickup bool, partyDate, dropDate Date, dropWin string, pickDate Date, pickWin string, plan string, selfReturn bool) error {
	if !partyDate.Valid() || !dropDate.Valid() || !pickDate.Valid() {
		return ErrInvalidDate
	}
	if !hasWindow(cfg.DropoffWindowsOn(dropDate, selfPickup), dropWin) || !validReturnWindow(pickDate, pickWin, cfg.DropoffWindowsOn(pickDate, selfPickup), selfReturn) {
		return ErrInvalidWindow
	}
	if plan != "party-weekend" {
		return ErrInvalidPlan
	}
	today := cfg.Today(now)
	if today.DaysUntil(dropDate) < cfg.LeadDays {
		return ErrTooSoon
	}
	if today.DaysUntil(dropDate) > cfg.HorizonDays || today.DaysUntil(pickDate) > cfg.HorizonDays {
		return ErrTooFar
	}
	if !partyPairValid(cfg, selfPickup, partyDate, dropDate, dropWin, pickDate) {
		return ErrBadRange
	}
	return nil
}

// ValidateTrip is ValidateBooking, except that with selfPickup the first window must be one of the handoff
// appointment windows instead of a delivery window. New self-returns use the fixed Beechmont appointment.
func ValidateTrip(cfg Config, now time.Time, selfPickup bool, dropDate Date, dropWin string, pickDate Date, pickWin string, plan string, selfReturn bool) error {
	if !dropDate.Valid() || !pickDate.Valid() {
		return ErrInvalidDate
	}
	pickWindows := cfg.WindowsOn(pickDate)
	if plan == "party-weekend" {
		pickWindows = cfg.DropoffWindowsOn(pickDate, selfPickup)
	}
	if !hasWindow(cfg.DropoffWindowsOn(dropDate, selfPickup), dropWin) || !validReturnWindow(pickDate, pickWin, pickWindows, selfReturn) {
		return ErrInvalidWindow
	}
	maxDays, ok := cfg.PlanMaxDays[plan]
	if plan == "party-weekend" {
		maxDays, ok = 3, true
	}
	if !ok {
		return ErrInvalidPlan
	}
	today := cfg.Today(now)
	if today.DaysUntil(dropDate) < cfg.LeadDays {
		return ErrTooSoon
	}
	if today.DaysUntil(dropDate) > cfg.HorizonDays || today.DaysUntil(pickDate) > cfg.HorizonDays {
		return ErrTooFar
	}
	span := dropDate.DaysUntil(pickDate)
	if plan == "party-weekend" {
		for _, event := range []Date{dropDate, dropDate.AddDays(1)} {
			if partyPairValid(cfg, selfPickup, event, dropDate, dropWin, pickDate) {
				return nil
			}
		}
		return ErrBadRange
	}
	if span < cfg.MinDays || span > maxDays {
		return ErrBadRange
	}
	return nil
}

// HeldDays returns every date from drop through pick+buffer, inclusive.
func HeldDays(drop, pick Date, buffer int) []Date {
	end := pick.AddDays(buffer)
	var out []Date
	for d := drop; d <= end && len(out) < 400; d = d.AddDays(1) {
		out = append(out, d)
	}
	return out
}
