package calendar

import (
	"errors"
	"testing"
	"time"
)

func ny(t *testing.T, y int, m time.Month, d, h, mi int) time.Time {
	t.Helper()
	loc, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	return time.Date(y, m, d, h, mi, 0, 0, loc)
}

func TestParseDate(t *testing.T) {
	for _, s := range []string{"2026-12-05", "2028-02-29"} {
		if d, err := ParseDate(s); err != nil || d.String() != s {
			t.Errorf("ParseDate(%q) = %q, %v", s, d, err)
		}
	}
	for _, s := range []string{"", "2026-13-01", "2026-02-30", "2027-02-29", "12/05/2026", "2026-1-5", "2026-12-05T00:00:00Z"} {
		if _, err := ParseDate(s); !errors.Is(err, ErrInvalidDate) {
			t.Errorf("ParseDate(%q) err = %v", s, err)
		}
	}
}

func TestAddDaysBoundaries(t *testing.T) {
	cases := []struct {
		d    Date
		n    int
		want Date
	}{
		{"2026-01-31", 1, "2026-02-01"},
		{"2026-12-31", 1, "2027-01-01"},
		{"2028-02-28", 1, "2028-02-29"},
		{"2027-02-28", 1, "2027-03-01"},
		{"2026-03-07", 1, "2026-03-08"}, // US spring-forward day
		{"2026-10-31", 1, "2026-11-01"}, // US fall-back day
		{"2026-03-01", -1, "2026-02-28"},
	}
	for _, c := range cases {
		if got := c.d.AddDays(c.n); got != c.want {
			t.Errorf("%s+%d = %s, want %s", c.d, c.n, got, c.want)
		}
	}
}

func TestDaysUntilAcrossDST(t *testing.T) {
	if got := Date("2026-03-07").DaysUntil("2026-03-09"); got != 2 {
		t.Errorf("spring = %d", got)
	}
	if got := Date("2026-10-31").DaysUntil("2026-11-02"); got != 2 {
		t.Errorf("fall = %d", got)
	}
	if got := Date("2026-12-30").DaysUntil("2027-01-02"); got != 3 {
		t.Errorf("year = %d", got)
	}
}

func TestToday(t *testing.T) {
	cfg := DefaultConfig()
	cases := []struct {
		name string
		now  time.Time
		want Date
	}{
		{"evening ET is next day UTC", time.Date(2026, 12, 1, 3, 0, 0, 0, time.UTC), "2026-11-30"},
		{"just after local midnight", ny(t, 2026, 12, 1, 0, 1), "2026-12-01"},
		{"just before local midnight", ny(t, 2026, 12, 1, 23, 59), "2026-12-01"},
		{"new year", time.Date(2027, 1, 1, 4, 59, 0, 0, time.UTC), "2026-12-31"},
	}
	for _, c := range cases {
		if got := cfg.Today(c.now); got != c.want {
			t.Errorf("%s: %s, want %s", c.name, got, c.want)
		}
	}
}

func TestWindowsOn(t *testing.T) {
	cfg := DefaultConfig()
	ids := func(d Date) []string {
		var out []string
		for _, w := range cfg.WindowsOn(d) {
			out = append(out, w.ID)
		}
		return out
	}
	wantWke := []string{"wke-0800", "wke-1000", "wke-1200", "wke-1400", "wke-1600"}
	wantWkd := []string{"wkd-1700", "wkd-1900"}
	for _, satSun := range []Date{"2026-12-05", "2026-12-06"} {
		got := ids(satSun)
		if len(got) != len(wantWke) {
			t.Fatalf("%s = %v, want %v", satSun, got, wantWke)
		}
		for i := range wantWke {
			if got[i] != wantWke[i] {
				t.Errorf("%s[%d] = %q, want %q", satSun, i, got[i], wantWke[i])
			}
		}
	}
	// Mon 2026-12-07 through Fri 2026-12-11.
	for i := range 5 {
		d := Date("2026-12-07").AddDays(i)
		got := ids(d)
		if len(got) != len(wantWkd) || got[0] != wantWkd[0] || got[1] != wantWkd[1] {
			t.Errorf("%s = %v, want %v", d, got, wantWkd)
		}
	}
	if got := ids("nope"); got != nil {
		t.Errorf("invalid = %v", got)
	}
	if cfg.StopsPerWindow != 1 {
		t.Errorf("StopsPerWindow = %d, want 1", cfg.StopsPerWindow)
	}
	// Legacy window lookup works for display/policy without making legacy IDs bookable.
	for _, legacy := range []string{"sat-am", "sat-pm", "sun-pm", "pickup-sat-am", "pickup-sun-am"} {
		if w, ok := cfg.FindWindow(legacy, false); !ok || w.Label == "" || w.StartMinute <= 0 {
			t.Errorf("FindWindow(%q) = %+v %v", legacy, w, ok)
		}
	}
	if _, ok := cfg.FindWindow("unknown-window", false); ok {
		t.Error("FindWindow matched unknown window")
	}
}

func TestHeldDays(t *testing.T) {
	cases := []struct {
		drop, pick Date
		buffer     int
		want       []Date
	}{
		{"2026-12-05", "2026-12-06", 1, []Date{"2026-12-05", "2026-12-06", "2026-12-07"}},
		{"2026-12-26", "2027-01-02", 1, []Date{"2026-12-26", "2026-12-27", "2026-12-28", "2026-12-29", "2026-12-30", "2026-12-31", "2027-01-01", "2027-01-02", "2027-01-03"}},
		{"2026-02-28", "2026-03-01", 0, []Date{"2026-02-28", "2026-03-01"}},
		{"2026-10-31", "2026-11-01", 1, []Date{"2026-10-31", "2026-11-01", "2026-11-02"}},
	}
	for _, c := range cases {
		got := HeldDays(c.drop, c.pick, c.buffer)
		if len(got) != len(c.want) {
			t.Errorf("%s..%s: %v", c.drop, c.pick, got)
			continue
		}
		for i := range got {
			if got[i] != c.want[i] {
				t.Errorf("%s..%s[%d] = %s, want %s", c.drop, c.pick, i, got[i], c.want[i])
			}
		}
	}
	// 2w max: 14 days out plus the buffer is 15 days.
	if n := len(HeldDays("2026-12-05", "2026-12-19", 1)); n != 16 {
		t.Errorf("2w max days = %d", n)
	}
}

func TestValidateBooking(t *testing.T) {
	cfg := DefaultConfig()
	// Wed 2026-12-02 noon ET. Today+2 = Fri 12-04, so the first Saturday (12-05) is allowed.
	now := ny(t, 2026, 12, 2, 12, 0)
	cases := []struct {
		name  string
		now   time.Time
		drop  Date
		dropW string
		pick  Date
		pickW string
		plan  string
		want  error
	}{
		{"ok sat to sun", now, "2026-12-05", "wke-0800", "2026-12-06", "wke-1400", "1w", nil},
		{"ok weekday to weekday 4d", now, "2026-12-07", "wkd-1700", "2026-12-11", "wkd-1900", "4d", nil},
		{"ok 4d max 4 days", now, "2026-12-05", "wke-0800", "2026-12-09", "wkd-1700", "4d", nil},
		{"4d over max", now, "2026-12-05", "wke-0800", "2026-12-10", "wkd-1700", "4d", ErrBadRange},
		{"ok 1w max 7 days", now, "2026-12-05", "wke-1200", "2026-12-12", "wke-0800", "1w", nil},
		{"ok 2w max 14 days", now, "2026-12-05", "wke-0800", "2026-12-19", "wke-1600", "2w", nil},
		{"1w over max", now, "2026-12-05", "wke-0800", "2026-12-13", "wke-1400", "1w", ErrBadRange},
		{"2w over max", now, "2026-12-05", "wke-0800", "2026-12-20", "wke-1400", "2w", ErrBadRange},
		{"same day pickup", now, "2026-12-05", "wke-0800", "2026-12-05", "wke-1200", "1w", ErrBadRange},
		{"pickup before drop", now, "2026-12-06", "wke-1400", "2026-12-05", "wke-0800", "1w", ErrBadRange},
		{"bad drop date", now, "2026-02-30", "wke-0800", "2026-12-06", "wke-1400", "1w", ErrInvalidDate},
		{"bad pick date", now, "2026-12-05", "wke-0800", "x", "wke-1400", "1w", ErrInvalidDate},
		{"weekday window on weekend", now, "2026-12-06", "wkd-1700", "2026-12-12", "wke-0800", "1w", ErrInvalidWindow},
		{"weekend window on weekday", now, "2026-12-07", "wke-0800", "2026-12-12", "wke-0800", "1w", ErrInvalidWindow},
		{"legacy window rejected for new booking", now, "2026-12-05", "sat-am", "2026-12-06", "sun-pm", "1w", ErrInvalidWindow},
		{"unknown window", now, "2026-12-05", "mon-am", "2026-12-06", "wke-1400", "1w", ErrInvalidWindow},
		{"pickup window wrong day class", now, "2026-12-05", "wke-0800", "2026-12-07", "wke-1200", "1w", ErrInvalidWindow},
		{"unknown plan", now, "2026-12-05", "wke-0800", "2026-12-06", "wke-1400", "3w", ErrInvalidPlan},
		{"too soon", ny(t, 2026, 12, 4, 0, 1), "2026-12-05", "wke-0800", "2026-12-06", "wke-1400", "1w", ErrTooSoon},
		{"lead boundary late evening", ny(t, 2026, 12, 4, 23, 59), "2026-12-05", "wke-0800", "2026-12-06", "wke-1400", "1w", ErrTooSoon},
		{"lead boundary exactly 2 days", ny(t, 2026, 12, 3, 23, 59), "2026-12-05", "wke-0800", "2026-12-06", "wke-1400", "1w", nil},
		{"past drop", now, "2026-11-28", "wke-0800", "2026-11-29", "wke-1400", "1w", ErrTooSoon},
		// Today is Wed 2026-12-02; +60 = 2027-01-31 (Sun).
		{"drop on horizon", now, "2027-01-30", "wke-0800", "2027-01-31", "wke-1400", "1w", nil},
		{"pickup beyond horizon", now, "2027-01-31", "wke-1400", "2027-02-06", "wke-0800", "1w", ErrTooFar},
		{"drop beyond horizon", now, "2027-02-06", "wke-0800", "2027-02-07", "wke-1400", "1w", ErrTooFar},
		// DST: spring-forward Sun 2027-03-14, fall-back Sun 2026-11-01.
		{"fall-back week", ny(t, 2026, 10, 28, 12, 0), "2026-10-31", "wke-0800", "2026-11-01", "wke-1400", "1w", nil},
		{"fall-back week lead", ny(t, 2026, 10, 31, 12, 0), "2026-11-01", "wke-1400", "2026-11-07", "wke-0800", "1w", ErrTooSoon},
		{"spring-forward week", ny(t, 2027, 3, 10, 12, 0), "2027-03-13", "wke-0800", "2027-03-14", "wke-1400", "1w", nil},
		{"spring-forward range", ny(t, 2027, 3, 1, 12, 0), "2027-03-13", "wke-0800", "2027-03-20", "wke-1200", "1w", nil},
		{"year boundary", ny(t, 2026, 12, 20, 12, 0), "2026-12-26", "wke-0800", "2027-01-02", "wke-1200", "1w", nil},
		{"month boundary", ny(t, 2026, 2, 20, 12, 0), "2026-02-28", "wke-0800", "2026-03-01", "wke-1400", "1w", nil},
	}
	for _, c := range cases {
		err := ValidateBooking(cfg, c.now, c.drop, c.dropW, c.pick, c.pickW, c.plan)
		if !errors.Is(err, c.want) {
			t.Errorf("%s: err = %v, want %v", c.name, err, c.want)
		}
	}
}

func TestValidateTripSelfPickupWindows(t *testing.T) {
	cfg := DefaultConfig()
	now := ny(t, 2026, time.November, 29, 12, 0)
	// Self-pickup handoff appointments share the 2-hour windows on both weekends and weekdays.
	if err := ValidateTrip(cfg, now, true, "2026-12-05", "wke-0800", "2026-12-06", "wke-1400", "1w", false); err != nil {
		t.Errorf("weekend handoff window: %v", err)
	}
	if err := ValidateTrip(cfg, now, true, "2026-12-07", "wkd-1700", "2026-12-10", "wkd-1900", "4d", false); err != nil {
		t.Errorf("weekday handoff window: %v", err)
	}
	// Legacy handoff IDs are rejected for new bookings.
	if err := ValidateTrip(cfg, now, true, "2026-12-05", "pickup-sat-am", "2026-12-06", "wke-1400", "1w", false); !errors.Is(err, ErrInvalidWindow) {
		t.Errorf("legacy handoff window: %v", err)
	}
	// Weekday window is invalid on a weekend even for self-pickup.
	if err := ValidateTrip(cfg, now, true, "2026-12-05", "wkd-1700", "2026-12-06", "wke-1400", "1w", false); !errors.Is(err, ErrInvalidWindow) {
		t.Errorf("weekday window on sat selfPickup: %v", err)
	}
	if cfg.Handoff.Enabled {
		t.Error("handoff must be disabled by default")
	}
}
