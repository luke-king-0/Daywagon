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
	if got := ids("2026-12-05"); len(got) != 2 || got[0] != "sat-am" || got[1] != "sat-pm" {
		t.Errorf("sat = %v", got)
	}
	if got := ids("2026-12-06"); len(got) != 1 || got[0] != "sun-pm" {
		t.Errorf("sun = %v", got)
	}
	if got := ids("2026-12-07"); len(got) != 0 {
		t.Errorf("mon = %v", got)
	}
	if got := ids("nope"); got != nil {
		t.Errorf("invalid = %v", got)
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
		{"ok sat to sun", now, "2026-12-05", "sat-am", "2026-12-06", "sun-pm", "1w", nil},
		{"ok 1w max 7 days", now, "2026-12-05", "sat-pm", "2026-12-12", "sat-am", "1w", nil},
		{"ok 2w max 14 days", now, "2026-12-05", "sat-am", "2026-12-19", "sat-pm", "2w", nil},
		{"1w over max", now, "2026-12-05", "sat-am", "2026-12-13", "sun-pm", "1w", ErrBadRange},
		{"2w over max", now, "2026-12-05", "sat-am", "2026-12-20", "sun-pm", "2w", ErrBadRange},
		{"same day pickup", now, "2026-12-05", "sat-am", "2026-12-05", "sat-pm", "1w", ErrBadRange},
		{"pickup before drop", now, "2026-12-06", "sun-pm", "2026-12-05", "sat-am", "1w", ErrBadRange},
		{"bad drop date", now, "2026-02-30", "sat-am", "2026-12-06", "sun-pm", "1w", ErrInvalidDate},
		{"bad pick date", now, "2026-12-05", "sat-am", "x", "sun-pm", "1w", ErrInvalidDate},
		{"window wrong weekday", now, "2026-12-06", "sat-am", "2026-12-12", "sat-am", "1w", ErrInvalidWindow},
		{"unknown window", now, "2026-12-05", "mon-am", "2026-12-06", "sun-pm", "1w", ErrInvalidWindow},
		{"pickup window wrong weekday", now, "2026-12-05", "sat-am", "2026-12-06", "sat-pm", "1w", ErrInvalidWindow},
		{"unknown plan", now, "2026-12-05", "sat-am", "2026-12-06", "sun-pm", "3w", ErrInvalidPlan},
		{"too soon", ny(t, 2026, 12, 4, 0, 1), "2026-12-05", "sat-am", "2026-12-06", "sun-pm", "1w", ErrTooSoon},
		{"lead boundary late evening", ny(t, 2026, 12, 4, 23, 59), "2026-12-05", "sat-am", "2026-12-06", "sun-pm", "1w", ErrTooSoon},
		{"lead boundary exactly 2 days", ny(t, 2026, 12, 3, 23, 59), "2026-12-05", "sat-am", "2026-12-06", "sun-pm", "1w", nil},
		{"past drop", now, "2026-11-28", "sat-am", "2026-11-29", "sun-pm", "1w", ErrTooSoon},
		// Today is Wed 2026-12-02; +60 = 2027-01-31 (Sun).
		{"drop on horizon", now, "2027-01-30", "sat-am", "2027-01-31", "sun-pm", "1w", nil},
		{"pickup beyond horizon", now, "2027-01-31", "sun-pm", "2027-02-06", "sat-am", "1w", ErrTooFar},
		{"drop beyond horizon", now, "2027-02-06", "sat-am", "2027-02-07", "sun-pm", "1w", ErrTooFar},
		// DST: spring-forward Sun 2027-03-14, fall-back Sun 2026-11-01.
		{"fall-back week", ny(t, 2026, 10, 28, 12, 0), "2026-10-31", "sat-am", "2026-11-01", "sun-pm", "1w", nil},
		{"fall-back week lead", ny(t, 2026, 10, 31, 12, 0), "2026-11-01", "sun-pm", "2026-11-07", "sat-am", "1w", ErrTooSoon},
		{"spring-forward week", ny(t, 2027, 3, 10, 12, 0), "2027-03-13", "sat-am", "2027-03-14", "sun-pm", "1w", nil},
		{"spring-forward range", ny(t, 2027, 3, 1, 12, 0), "2027-03-13", "sat-am", "2027-03-20", "sat-pm", "1w", nil},
		{"year boundary", ny(t, 2026, 12, 20, 12, 0), "2026-12-26", "sat-am", "2027-01-02", "sat-pm", "1w", nil},
		{"month boundary", ny(t, 2026, 2, 20, 12, 0), "2026-02-28", "sat-am", "2026-03-01", "sun-pm", "1w", nil},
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
	// 2026-12-05 is a Saturday, 2026-12-06 a Sunday.
	if err := ValidateTrip(cfg, now, true, "2026-12-05", "pickup-sat-am", "2026-12-06", "sun-pm", "1w"); err != nil {
		t.Errorf("handoff window: %v", err)
	}
	if err := ValidateTrip(cfg, now, true, "2026-12-05", "sat-am", "2026-12-06", "sun-pm", "1w"); !errors.Is(err, ErrInvalidWindow) {
		t.Errorf("delivery window with selfPickup: %v", err)
	}
	if err := ValidateTrip(cfg, now, false, "2026-12-05", "pickup-sat-am", "2026-12-06", "sun-pm", "1w"); !errors.Is(err, ErrInvalidWindow) {
		t.Errorf("handoff window without selfPickup: %v", err)
	}
	// The return window is never a handoff window.
	if err := ValidateTrip(cfg, now, true, "2026-12-05", "pickup-sat-am", "2026-12-06", "pickup-sun-am", "1w"); !errors.Is(err, ErrInvalidWindow) {
		t.Errorf("handoff window as return: %v", err)
	}
	// Other rules still apply: a Monday has no handoff window.
	if err := ValidateTrip(cfg, now, true, "2026-12-07", "pickup-sat-am", "2026-12-12", "sat-am", "1w"); !errors.Is(err, ErrInvalidWindow) {
		t.Errorf("weekday: %v", err)
	}
	if cfg.Handoff.Enabled {
		t.Error("handoff must be disabled by default")
	}
}
