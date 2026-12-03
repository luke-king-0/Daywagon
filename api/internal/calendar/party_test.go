package calendar

import (
	"errors"
	"testing"
	"time"
)

func TestValidatePartyTrip(t *testing.T) {
	cfg := DefaultConfig()
	// Tuesday 2026-12-01 10:00 NY
	now := time.Date(2026, 12, 1, 10, 0, 0, 0, cfg.Location)

	// Valid pairs:
	// Fri 2026-12-11: deliver Thu 12-10 evening, collect Sat 12-12
	// Sat 2026-12-12: deliver Fri 12-11 evening or Sat 12-12 morning (wke-0800/wke-1000), collect Sun 12-13 or Mon 12-14
	// Sun 2026-12-13: deliver Sat 12-12 any window or Sun 12-13 morning, collect Mon 12-14
	valid := []struct {
		name                          string
		party, drop, dwin, pick, pwin string
	}{
		{"fri thu-eve to sat", "2026-12-11", "2026-12-10", "wkd-1700", "2026-12-12", "wke-1000"},
		{"sat fri-eve to sun", "2026-12-12", "2026-12-11", "wkd-1900", "2026-12-13", "wke-1400"},
		{"sat morning to mon", "2026-12-12", "2026-12-12", "wke-1000", "2026-12-14", "wkd-1700"},
		{"sun sat-pm to mon", "2026-12-13", "2026-12-12", "wke-1400", "2026-12-14", "wkd-1900"},
		{"sun morning to mon", "2026-12-13", "2026-12-13", "wke-0800", "2026-12-14", "wkd-1700"},
	}
	for _, tc := range valid {
		t.Run("valid/"+tc.name, func(t *testing.T) {
			if err := ValidatePartyTrip(cfg, now, false, Date(tc.party), Date(tc.drop), tc.dwin, Date(tc.pick), tc.pwin, "party-weekend", false); err != nil {
				t.Errorf("unexpected error: %v", err)
			}
			if err := ValidateTrip(cfg, now, false, Date(tc.drop), tc.dwin, Date(tc.pick), tc.pwin, "party-weekend", false); err != nil {
				t.Errorf("ValidateTrip unexpected error: %v", err)
			}
		})
	}

	invalid := []struct {
		name                                string
		party, drop, dwin, pick, pwin, plan string
		want                                error
	}{
		{"missing party date", "", "2026-12-11", "wkd-1700", "2026-12-13", "wke-1400", "party-weekend", ErrInvalidDate},
		{"wrong plan", "2026-12-12", "2026-12-11", "wkd-1700", "2026-12-13", "wke-1400", "1w", ErrInvalidPlan},
		{"thu party disallowed", "2026-12-10", "2026-12-09", "wkd-1700", "2026-12-11", "wkd-1700", "party-weekend", ErrBadRange},
		{"sat afternoon delivery for sat party", "2026-12-12", "2026-12-12", "wke-1200", "2026-12-13", "wke-1400", "party-weekend", ErrBadRange},
		{"fri party evening delivery on fri", "2026-12-11", "2026-12-11", "wkd-1700", "2026-12-12", "wke-1000", "party-weekend", ErrBadRange},
		{"fri party collected sun", "2026-12-11", "2026-12-10", "wkd-1700", "2026-12-13", "wke-1000", "party-weekend", ErrBadRange},
		{"sun party collected tue", "2026-12-13", "2026-12-12", "wke-1400", "2026-12-15", "wkd-1700", "party-weekend", ErrBadRange},
		{"too soon", "2026-12-04", "2026-12-02", "wkd-1700", "2026-12-05", "wke-1000", "party-weekend", ErrTooSoon},
	}
	for _, tc := range invalid {
		t.Run("invalid/"+tc.name, func(t *testing.T) {
			err := ValidatePartyTrip(cfg, now, false, Date(tc.party), Date(tc.drop), tc.dwin, Date(tc.pick), tc.pwin, tc.plan, false)
			if !errors.Is(err, tc.want) {
				t.Errorf("got %v, want %v", err, tc.want)
			}
		})
	}
}

func TestValidatePartySelfPickupUsesHandoffReturnWindows(t *testing.T) {
	cfg := DefaultConfig()
	// Give the handoff spot its own distinct Sunday return window that does not exist on the delivery calendar.
	cfg.Handoff.Windows = []Window{
		{ID: "handoff-fri", Label: "Fri 4–6 pm", StartMinute: 16 * 60, EndMinute: 18 * 60, Weekday: time.Friday},
		{ID: "handoff-sun", Label: "Sun 11 am–1 pm", StartMinute: 11 * 60, EndMinute: 13 * 60, Weekday: time.Sunday},
	}
	now := time.Date(2026, 12, 1, 10, 0, 0, 0, cfg.Location)

	// Handoff return window is accepted for self-pickup party trips.
	if err := ValidatePartyTrip(cfg, now, true, "2026-12-12", "2026-12-11", "handoff-fri", "2026-12-13", "handoff-sun", "party-weekend", false); err != nil {
		t.Fatalf("ValidatePartyTrip handoff return: %v", err)
	}
	if err := ValidateTrip(cfg, now, true, "2026-12-11", "handoff-fri", "2026-12-13", "handoff-sun", "party-weekend", false); err != nil {
		t.Fatalf("ValidateTrip handoff return: %v", err)
	}

	// Delivery-only Sunday window (wke-1400) is rejected when the handoff calendar differs.
	if err := ValidatePartyTrip(cfg, now, true, "2026-12-12", "2026-12-11", "handoff-fri", "2026-12-13", "wke-1400", "party-weekend", false); !errors.Is(err, ErrInvalidWindow) {
		t.Fatalf("ValidatePartyTrip delivery-only return = %v, want ErrInvalidWindow", err)
	}
	if err := ValidateTrip(cfg, now, true, "2026-12-11", "handoff-fri", "2026-12-13", "wke-1400", "party-weekend", false); !errors.Is(err, ErrInvalidWindow) {
		t.Fatalf("ValidateTrip delivery-only return = %v, want ErrInvalidWindow", err)
	}
}

func TestFixedReturnWindowsForMovingAndParty(t *testing.T) {
	cfg := DefaultConfig()
	now := time.Date(2026, 12, 1, 10, 0, 0, 0, cfg.Location)
	for _, tc := range []struct {
		date                    Date
		valid, swapped, staffed string
	}{
		{"2026-12-13", "return-1000", "return-1800", "wke-1000"},
		{"2026-12-14", "return-1800", "return-1000", "wkd-1700"},
	} {
		for _, window := range []string{tc.valid, tc.swapped, tc.staffed, "pickup-sun-am"} {
			var want error
			if window != tc.valid {
				want = ErrInvalidWindow
			}
			if err := ValidateTrip(cfg, now, false, "2026-12-11", "wkd-1900", tc.date, window, "1w", true); !errors.Is(err, want) {
				t.Errorf("moving %s %s: got %v, want %v", tc.date, window, err, want)
			}
			if err := ValidatePartyTrip(cfg, now, false, "2026-12-12", "2026-12-11", "wkd-1900", tc.date, window, "party-weekend", true); !errors.Is(err, want) {
				t.Errorf("party %s %s: got %v, want %v", tc.date, window, err, want)
			}
		}
	}
}
