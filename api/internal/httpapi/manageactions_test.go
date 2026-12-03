package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/luke-king-0/Daywagon/api/internal/blocks"
	"github.com/luke-king-0/Daywagon/api/internal/bookings"
	"github.com/luke-king-0/Daywagon/api/internal/calendar"
	"github.com/luke-king-0/Daywagon/api/internal/config"
	"github.com/luke-king-0/Daywagon/api/internal/payments"
	"github.com/luke-king-0/Daywagon/api/internal/stock"
)

// actEnv is the manage router over memory stores with a fake payments client, a flaky stock and captured logs.
type actEnv struct {
	*manageEnv
	stock  *stock.Memory
	flaky  *flakyStock
	blocks *blocks.Memory
	pay    *payments.Fake
	log    *bytes.Buffer
}

func newActEnv(t *testing.T, withPay bool) *actEnv {
	t.Helper()
	m := newMem()
	store := bookings.NewMemoryWithStock(m)
	e := &actEnv{
		manageEnv: &manageEnv{t: t, store: store}, stock: m, flaky: &flakyStock{Store: m},
		blocks: blocks.NewMemory(), pay: &payments.Fake{}, log: &bytes.Buffer{},
	}
	var pay payments.Checkout
	if withPay {
		pay = e.pay
	}
	e.h = fixtureRouter(RouterDeps{
		Config:   config.Config{PublicBaseURL: "https://rent.example.test"},
		Stock:    e.flaky,
		Payments: pay,
		Bookings: store,
		Blocks:   e.blocks,
	})
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(e.log, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(old) })
	return e
}

// seedTrip confirms a hold over drop..pick and the cleaning buffer, using win for delivery and wke-1400 for collection.
func (e *actEnv) seedTrip(status string, drop, pick calendar.Date, win string, paid bool) (id, holdID string) {
	e.t.Helper()
	ctx := context.Background()
	trip := stock.Trip{DropoffDate: drop, DropoffWindow: win, PickupDate: pick, PickupWindow: "wke-1400", Plan: "1w"}
	hid, err := e.stock.Hold(ctx, stock.HoldReq{Days: calendar.HeldDays(drop, pick, 1), Need: opsNeed(), ExpiresAt: time.Now().Add(time.Hour), Trip: trip})
	if err != nil {
		e.t.Fatal(err)
	}
	id = e.seed(status, 30, func(b *bookings.Booking) {
		b.HoldID = hid
		b.Trip = trip
		b.AddOns = opsAddOns
	})
	if err := e.stock.ConfirmForBooking(ctx, hid, id); err != nil {
		e.t.Fatal(err)
	}
	if paid {
		e.paid(id)
	}
	return id, hid
}

func (e *actEnv) post(token, action string, body any) *httptest.ResponseRecorder {
	e.t.Helper()
	raw, _ := json.Marshal(body)
	r := httptest.NewRequest(http.MethodPost, "/api/manage/"+token+"/"+action, bytes.NewReader(raw))
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	e.h.ServeHTTP(w, r)
	if w.Header().Get("Cache-Control") != "no-store" {
		e.t.Errorf("%s cache-control = %q", action, w.Header().Get("Cache-Control"))
	}
	return w
}

func (e *actEnv) reschedule(id string, drop calendar.Date, dropWin string, pick calendar.Date, pickWin string) *httptest.ResponseRecorder {
	e.t.Helper()
	return e.post(e.token(id), "reschedule", map[string]string{
		"dropoffDate": drop.String(), "dropoffWindow": dropWin, "pickupDate": pick.String(), "pickupWindow": pickWin,
	})
}

func (e *actEnv) booking(id string) bookings.Booking {
	e.t.Helper()
	b, err := e.store.Get(context.Background(), id)
	if err != nil {
		e.t.Fatal(err)
	}
	return b
}

// heldDays reports, for each day from..to, whether the booking's whole need is held on it. A day that is neither fully
// held nor entirely free (a partial or double count) fails the test, which is what makes the counters exact.
func (e *actEnv) heldDays(from, to calendar.Date) map[calendar.Date]bool {
	e.t.Helper()
	used, err := e.stock.Used(context.Background(), from, to)
	if err != nil {
		e.t.Fatal(err)
	}
	need := opsNeed()
	out := map[calendar.Date]bool{}
	for d := from; d <= to; d = d.AddDays(1) {
		held, free := true, true
		for _, ty := range stock.Types {
			n := used[d][ty]
			if n != need[ty] {
				held = false
			}
			if n != 0 {
				free = false
			}
		}
		if !held && !free {
			e.t.Fatalf("day %s counters = %v, want need %v or zero", d, used[d], need)
		}
		out[d] = held
	}
	return out
}

func (e *actEnv) expectHeld(from, to calendar.Date, held ...calendar.Date) {
	e.t.Helper()
	want := map[calendar.Date]bool{}
	for _, d := range held {
		want[d] = true
	}
	for d, got := range e.heldDays(from, to) {
		if got != want[d] {
			e.t.Errorf("day %s held = %v, want %v", d, got, want[d])
		}
	}
}

func (e *actEnv) actionsOf(id string) []string {
	var out []string
	for _, h := range e.booking(id).History {
		out = append(out, h.Action)
	}
	return out
}

func TestRescheduleMovesTheStock(t *testing.T) {
	s := nextSaturday(10)
	for _, c := range []struct {
		name       string
		drop, pick calendar.Date
		dropWin    string
		pickWin    string
	}{
		{"all days shared", s.AddDays(7), s.AddDays(8), "wke-0800", "wke-1600"},
		{"partial overlap", s.AddDays(7), s.AddDays(14), "wke-0800", "wke-1400"},
		{"no overlap", s.AddDays(14), s.AddDays(21), "wke-1400", "wke-1400"},
		{"same days, other windows", s, s.AddDays(7), "wke-1400", "wke-0800"},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := newActEnv(t, true)
			id, hold := e.seedTrip(bookings.StatusConfirmed, s, s.AddDays(7), "wke-0800", true)
			w := e.reschedule(id, c.drop, c.dropWin, c.pick, c.pickWin)
			wantStatus(t, w, http.StatusOK, "")
			got := decode(t, w)
			if got["dropoffDate"] != c.drop.String() || got["pickupDate"] != c.pick.String() || got["reschedulesUsed"] != float64(1) || got["reschedulesLeft"] != float64(1) {
				t.Errorf("view = %v", got)
			}
			// Exactly the new trip's days (plus the buffer day) are held, once each, and the old ones are free.
			e.expectHeld(s.AddDays(-1), s.AddDays(30), calendar.HeldDays(c.drop, c.pick, 1)...)
			info, err := e.stock.Get(context.Background(), hold)
			if err != nil || info.Trip.DropoffDate != c.drop || info.Trip.PickupWindow != c.pickWin || info.Status != stock.StatusConfirmed {
				t.Errorf("hold = %+v, %v", info, err)
			}
			b := e.booking(id)
			if b.Trip.DropoffDate != c.drop || b.Trip.DropoffWindow != c.dropWin || b.Trip.PickupDate != c.pick || b.Trip.PickupWindow != c.pickWin || b.Trip.Plan != "1w" {
				t.Errorf("trip = %+v", b.Trip)
			}
			// History records old to new.
			h := b.History[len(b.History)-1]
			if h.Action != "rescheduled_by_customer" || h.Details.From == nil || h.Details.To == nil ||
				h.Details.From.DropoffDate != s || h.Details.From.PickupWindow != "wke-1400" || h.Details.To.DropoffDate != c.drop || h.Details.To.PickupWindow != c.pickWin {
				t.Errorf("history = %+v", h)
			}
			// The schedule index follows: the new stops are there and the old ones are gone.
			items, _ := e.store.Schedule(context.Background(), s, s.AddDays(40))
			var seen []string
			for _, it := range items {
				if it.BookingID == id {
					seen = append(seen, it.Date.String()+it.Leg+it.WindowID+it.Status)
				}
			}
			want := []string{c.drop.String() + "dropoff" + c.dropWin + "confirmed", c.pick.String() + "pickup" + c.pickWin + "confirmed"}
			if len(seen) != 2 || !strings.Contains(strings.Join(seen, "|"), want[0]) || !strings.Contains(strings.Join(seen, "|"), want[1]) {
				t.Errorf("schedule = %v, want %v", seen, want)
			}
			// The token works until 30 days after the NEW pickup date, not the old one.
			tok := e.token(id)
			pickT, _ := time.ParseInLocation("2006-01-02", c.pick.String(), calendar.NewYork())
			t.Cleanup(func() { manageNow = time.Now })
			manageNow = func() time.Time { return pickT.AddDate(0, 0, 30).Add(23*time.Hour + 59*time.Minute) }
			wantStatus(t, e.get(tok), http.StatusOK, "")
			manageNow = func() time.Time { return pickT.AddDate(0, 0, 31) }
			wantStatus(t, e.get(tok), http.StatusUnauthorized, "verification_required")
		})
	}
}

func TestRescheduleExtendsTokenPastTheOldExpiry(t *testing.T) {
	e := newActEnv(t, true)
	s := nextSaturday(10)
	id, _ := e.seedTrip(bookings.StatusConfirmed, s, s.AddDays(7), "wke-0800", true)
	tok := e.token(id)
	wantStatus(t, e.reschedule(id, s.AddDays(14), "wke-0800", s.AddDays(21), "wke-1400"), http.StatusOK, "")
	oldPick, _ := time.ParseInLocation("2006-01-02", s.AddDays(7).String(), calendar.NewYork())
	t.Cleanup(func() { manageNow = time.Now })
	manageNow = func() time.Time { return oldPick.AddDate(0, 0, 40) }
	wantStatus(t, e.get(tok), http.StatusOK, "")
}

func TestRescheduleIsIdempotentOnTheTarget(t *testing.T) {
	e := newActEnv(t, true)
	s := nextSaturday(10)
	id, _ := e.seedTrip(bookings.StatusConfirmed, s, s.AddDays(7), "wke-0800", true)
	for i := range 3 {
		w := e.reschedule(id, s.AddDays(14), "wke-0800", s.AddDays(21), "wke-1400")
		wantStatus(t, w, http.StatusOK, "")
		if got := decode(t, w); got["reschedulesUsed"] != float64(1) || got["dropoffDate"] != s.AddDays(14).String() {
			t.Errorf("repeat %d view = %v", i, got)
		}
	}
	if a := e.actionsOf(id); len(a) != 1 || a[0] != "rescheduled_by_customer" {
		t.Errorf("history = %v", a)
	}
	e.expectHeld(s.AddDays(-1), s.AddDays(30), calendar.HeldDays(s.AddDays(14), s.AddDays(21), 1)...)
	// Posting today's dates when nothing was moved is not a move.
	e2 := newActEnv(t, true)
	id2, _ := e2.seedTrip(bookings.StatusConfirmed, s, s.AddDays(7), "wke-0800", true)
	wantStatus(t, e2.reschedule(id2, s, "wke-0800", s.AddDays(7), "wke-1400"), http.StatusBadRequest, "no_change")
}

func TestRescheduleLimitIsTwoChanges(t *testing.T) {
	e := newActEnv(t, true)
	s := nextSaturday(10)
	id, _ := e.seedTrip(bookings.StatusConfirmed, s, s.AddDays(7), "wke-0800", true)
	wantStatus(t, e.reschedule(id, s.AddDays(7), "wke-0800", s.AddDays(14), "wke-1400"), http.StatusOK, "")
	wantStatus(t, e.reschedule(id, s.AddDays(14), "wke-0800", s.AddDays(21), "wke-1400"), http.StatusOK, "")
	w := e.reschedule(id, s.AddDays(21), "wke-0800", s.AddDays(28), "wke-1400")
	wantStatus(t, w, http.StatusConflict, "too_many_changes")
	if v := e.view(id); v["canReschedule"] != false || v["reschedulesUsed"] != float64(2) || v["reschedulesLeft"] != float64(0) {
		t.Errorf("view = %v", v)
	}
	e.expectHeld(s.AddDays(-1), s.AddDays(40), calendar.HeldDays(s.AddDays(14), s.AddDays(21), 1)...)
	// The second change's own repeat still answers 200: the target is idempotent even at the limit.
	wantStatus(t, e.reschedule(id, s.AddDays(14), "wke-0800", s.AddDays(21), "wke-1400"), http.StatusOK, "")
	if len(e.actionsOf(id)) != 2 {
		t.Errorf("history = %v", e.actionsOf(id))
	}
}

func TestRescheduleWrongStatus(t *testing.T) {
	s := nextSaturday(10)
	for _, st := range []string{bookings.StatusPendingReview, bookings.StatusDelivered, bookings.StatusCancelled} {
		t.Run(st, func(t *testing.T) {
			e := newActEnv(t, true)
			id, _ := e.seedTrip(bookings.StatusConfirmed, s, s.AddDays(7), "wke-0800", true)
			if st != bookings.StatusConfirmed {
				if err := e.store.Apply(context.Background(), id, bookings.Transition{From: bookings.StatusConfirmed, To: st}); err != nil {
					t.Fatal(err)
				}
			}
			wantStatus(t, e.reschedule(id, s.AddDays(14), "wke-0800", s.AddDays(21), "wke-1400"), http.StatusConflict, "wrong_status")
		})
	}
	// awaiting_payment can move, and keeps its status.
	e := newActEnv(t, true)
	id, _ := e.seedTrip(bookings.StatusConfirmed, s, s.AddDays(7), "wke-0800", false)
	if err := e.store.Apply(context.Background(), id, bookings.Transition{From: bookings.StatusConfirmed, To: bookings.StatusAwaitingPayment}); err != nil {
		t.Fatal(err)
	}
	wantStatus(t, e.reschedule(id, s.AddDays(14), "wke-0800", s.AddDays(21), "wke-1400"), http.StatusOK, "")
	if b := e.booking(id); b.Status != bookings.StatusAwaitingPayment {
		t.Errorf("status = %s", b.Status)
	}
	items, _ := e.store.Schedule(context.Background(), s.AddDays(14), s.AddDays(21))
	if len(items) != 2 || items[0].Status != bookings.StatusAwaitingPayment {
		t.Errorf("schedule = %+v", items)
	}
}

// edgeCalendar adds a drop-off window on the New York day of start whose window starts at start (truncated to the
// minute), so a test can put "now" an exact distance before the drop-off.
func edgeCalendar(t *testing.T, start time.Time) (calendar.Date, string) {
	t.Helper()
	loc := calendar.NewYork()
	start = start.In(loc).Truncate(time.Minute)
	d := calendar.Date(start.Format("2006-01-02"))
	orig := defaultCalendar
	defaultCalendar = func() calendar.Config {
		c := calendar.DefaultConfig()
		c.Windows = append(c.Windows, calendar.Window{Weekday: start.Weekday(), ID: "edge", Label: "Edge", StartMinute: start.Hour()*60 + start.Minute()})
		return c
	}
	t.Cleanup(func() { defaultCalendar = orig })
	return d, "edge"
}

func TestRescheduleAndCancelCutoffIs72HoursPlusOrMinusAMinute(t *testing.T) {
	s := nextSaturday(10)
	for _, c := range []struct {
		name  string
		delta time.Duration
		ok    bool
	}{
		{"72h and 90s ahead", 72*time.Hour + 90*time.Second, true},
		{"72h less 90s ahead", 72*time.Hour - 90*time.Second, false},
	} {
		t.Run(c.name+" reschedule", func(t *testing.T) {
			e := newActEnv(t, true)
			d, win := edgeCalendar(t, time.Now().Add(c.delta))
			id, _ := e.seedTrip(bookings.StatusConfirmed, d, d.AddDays(7), win, true)
			w := e.reschedule(id, s, "wke-0800", s.AddDays(7), "wke-1400")
			if c.ok {
				wantStatus(t, w, http.StatusOK, "")
			} else {
				wantStatus(t, w, http.StatusConflict, "too_late")
				if len(e.actionsOf(id)) != 0 {
					t.Error("a refused reschedule wrote history")
				}
			}
			if v := e.view(id); v["canReschedule"] != false && !c.ok {
				t.Errorf("view = %v", v)
			}
		})
		t.Run(c.name+" cancel", func(t *testing.T) {
			e := newActEnv(t, true)
			d, win := edgeCalendar(t, time.Now().Add(c.delta))
			id, _ := e.seedTrip(bookings.StatusConfirmed, d, d.AddDays(7), win, true)
			w := e.post(e.token(id), "cancel", map[string]bool{"confirm": true})
			wantStatus(t, w, http.StatusOK, "")
			got := decode(t, w)
			want := float64(0)
			if c.ok {
				want = 2500
			}
			if got["refundCents"] != want {
				t.Errorf("refundCents = %v, want %v", got["refundCents"], want)
			}
		})
	}
}

func TestRescheduleBlockedSoldOutAndInvalidTrips(t *testing.T) {
	s := nextSaturday(10)
	e := newActEnv(t, true)
	id, _ := e.seedTrip(bookings.StatusConfirmed, s, s.AddDays(7), "wke-0800", true)
	tok := e.token(id)
	unchanged := func(t *testing.T) {
		t.Helper()
		e.expectHeld(s.AddDays(-1), s.AddDays(60), calendar.HeldDays(s, s.AddDays(7), 1)...)
		if b := e.booking(id); b.Trip.DropoffDate != s || len(b.History) != 0 {
			t.Fatalf("booking changed: %+v", b)
		}
	}

	// A blocked drop-off or pickup day.
	if _, err := e.blocks.Put(context.Background(), blocks.Block{Date: s.AddDays(21), Reason: "x"}); err != nil {
		t.Fatal(err)
	}
	wantStatus(t, e.reschedule(id, s.AddDays(21), "wke-0800", s.AddDays(28), "wke-1400"), http.StatusConflict, "date_blocked")
	wantStatus(t, e.reschedule(id, s.AddDays(14), "wke-0800", s.AddDays(21), "wke-1400"), http.StatusConflict, "date_blocked")
	unchanged(t)

	// Sold out on one of the new days: another booking holds the same stock on S+14.
	other, err := e.stock.Hold(context.Background(), stock.HoldReq{Days: []calendar.Date{s.AddDays(14)}, Need: opsNeed(), ExpiresAt: time.Now().Add(time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	wantStatus(t, e.reschedule(id, s.AddDays(14), "wke-0800", s.AddDays(15), "wke-1600"), http.StatusConflict, "sold_out")
	if err := e.stock.Release(context.Background(), other); err != nil {
		t.Fatal(err)
	}
	unchanged(t)

	// Invalid trips use the hold codes; nothing changes.
	for _, c := range []struct {
		code                  string
		drop, dwin, pick, pwi string
	}{
		{"invalid_date", "nope", "wke-0800", s.AddDays(7).String(), "wke-1400"},
		{"invalid_window", s.AddDays(14).String(), "wkd-1700", s.AddDays(21).String(), "wke-1400"},
		{"invalid_window", s.AddDays(14).String(), "pickup-sat-am", s.AddDays(21).String(), "wke-1400"},
		{"too_far", nextSaturday(80).String(), "wke-0800", nextSaturday(80).AddDays(7).String(), "wke-1400"},
		{"invalid_range", s.AddDays(14).String(), "wke-0800", s.AddDays(14).String(), "wke-1400"},
		{"invalid_range", s.AddDays(14).String(), "wke-0800", s.AddDays(35).String(), "wke-1400"},
	} {
		w := e.post(tok, "reschedule", map[string]string{"dropoffDate": c.drop, "dropoffWindow": c.dwin, "pickupDate": c.pick, "pickupWindow": c.pwi})
		wantStatus(t, w, http.StatusBadRequest, c.code)
	}
	unchanged(t)

	// Malformed bodies and wrong content types.
	r := httptest.NewRequest(http.MethodPost, "/api/manage/"+tok+"/reschedule", strings.NewReader(`{"dropoffDate":"x","extra":1}`))
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	e.h.ServeHTTP(w, r)
	wantStatus(t, w, http.StatusBadRequest, "invalid_json")
	r = httptest.NewRequest(http.MethodPost, "/api/manage/"+tok+"/reschedule", strings.NewReader(`{}`))
	w = httptest.NewRecorder()
	e.h.ServeHTTP(w, r)
	wantStatus(t, w, http.StatusUnsupportedMediaType, "unsupported_media_type")
	unchanged(t)

	// Unknown tokens look like the view's 404.
	wantStatus(t, e.post(strings.Repeat("A", 43), "reschedule", map[string]string{}), http.StatusUnauthorized, "verification_required")
	wantStatus(t, e.post(strings.Repeat("A", 43), "cancel", map[string]bool{"confirm": true}), http.StatusUnauthorized, "verification_required")
}

func TestRescheduleLeadTime(t *testing.T) {
	orig := defaultCalendar
	defaultCalendar = func() calendar.Config {
		c := calendar.DefaultConfig()
		c.LeadDays = 40
		return c
	}
	t.Cleanup(func() { defaultCalendar = orig })
	e := newActEnv(t, true)
	s := nextSaturday(10)
	id, _ := e.seedTrip(bookings.StatusConfirmed, s, s.AddDays(7), "wke-0800", true)
	wantStatus(t, e.reschedule(id, s.AddDays(14), "wke-0800", s.AddDays(21), "wke-1400"), http.StatusBadRequest, "too_soon")
}

func TestRescheduleSelfPickupUsesHandoffWindows(t *testing.T) {
	confirmedCalendar(t)
	s := nextSaturday(10)
	e := newActEnv(t, true)
	router := func(enabled bool) http.Handler {
		return fixtureRouter(RouterDeps{
			Config:   config.Config{SelfPickupEnabled: enabled},
			Stock:    e.flaky,
			Payments: e.pay,
			Bookings: e.store,
			Blocks:   e.blocks,
		})
	}
	e.h = router(true)
	// The hold stores the trip the reschedule is conditioned on.
	trip := stock.Trip{DropoffDate: s, DropoffWindow: "wke-0800", PickupDate: s.AddDays(7), PickupWindow: "wke-1400", Plan: "1w", SelfPickup: true}
	hid, err := e.stock.Hold(context.Background(), stock.HoldReq{Days: calendar.HeldDays(s, s.AddDays(7), 1), Need: opsNeed(), ExpiresAt: time.Now().Add(time.Hour), Trip: trip})
	if err != nil {
		t.Fatal(err)
	}
	id := e.seed(bookings.StatusConfirmed, 30, func(b *bookings.Booking) {
		b.HoldID, b.AddOns = hid, opsAddOns
		b.SelfPickup, b.Dropoff = true, bookings.Address{}
		b.Handoff = &bookings.Handoff{Label: "Porch", Address: "9 Hub Rd", Instructions: "Ring"}
		b.Trip = trip
	})
	if err := e.stock.ConfirmForBooking(context.Background(), hid, id); err != nil {
		t.Fatal(err)
	}
	// A weekday window or legacy window is rejected on Saturday; a weekend handoff window is accepted.
	wantStatus(t, e.reschedule(id, s.AddDays(14), "wkd-1700", s.AddDays(21), "wke-1400"), http.StatusBadRequest, "invalid_window")
	wantStatus(t, e.reschedule(id, s.AddDays(14), "pickup-sat-am", s.AddDays(21), "wke-1400"), http.StatusBadRequest, "invalid_window")
	// With the handoff off, a hold is refused the same way.
	e.h = router(false)
	wantStatus(t, e.reschedule(id, s.AddDays(14), "wke-0800", s.AddDays(21), "wke-1400"), http.StatusBadRequest, "self_pickup_unavailable")
	e.h = router(true)
	w := e.reschedule(id, s.AddDays(14), "wke-0800", s.AddDays(21), "wke-1400")
	wantStatus(t, w, http.StatusOK, "")
	if got := decode(t, w); got["selfPickup"] != true || got["dropoffWindowLabel"] != "8–10 am" || got["pickupDate"] != s.AddDays(21).String() {
		t.Errorf("view = %v", got)
	}
	items, _ := e.store.Schedule(context.Background(), s.AddDays(14), s.AddDays(14))
	if len(items) != 1 || items[0].Kind != bookings.KindHandoffPickup {
		t.Errorf("schedule = %+v", items)
	}
	if b := e.booking(id); !b.SelfPickup || b.Trip.DropoffWindow != "wke-0800" {
		t.Errorf("booking = %+v", b)
	}
	e.expectHeld(s.AddDays(-1), s.AddDays(40), calendar.HeldDays(s.AddDays(14), s.AddDays(21), 1)...)
}

func TestRescheduleReplacesRangeAndRepeatKeepsSingleHistoryEntry(t *testing.T) {
	e := newActEnv(t, true)
	s := nextSaturday(10)
	id, _ := e.seedTrip(bookings.StatusConfirmed, s, s.AddDays(7), "wke-0800", true)
	tok := e.token(id)
	wantStatus(t, e.reschedule(id, s.AddDays(14), "wke-0800", s.AddDays(21), "wke-1400"), http.StatusOK, "")
	e.expectHeld(s.AddDays(-1), s.AddDays(30), calendar.HeldDays(s.AddDays(14), s.AddDays(21), 1)...)
	wantStatus(t, e.reschedule(id, s.AddDays(14), "wke-0800", s.AddDays(21), "wke-1400"), http.StatusOK, "")
	e.expectHeld(s.AddDays(-1), s.AddDays(30), calendar.HeldDays(s.AddDays(14), s.AddDays(21), 1)...)
	if len(e.actionsOf(id)) != 1 {
		t.Errorf("history = %v", e.actionsOf(id))
	}
	if strings.Contains(e.log.String(), tok) {
		t.Error("the log has the manage token")
	}
}

func TestCancelAfterRescheduleFreesNewRange(t *testing.T) {
	e := newActEnv(t, true)
	s := nextSaturday(10)
	id, _ := e.seedTrip(bookings.StatusConfirmed, s, s.AddDays(7), "wke-0800", true)
	wantStatus(t, e.reschedule(id, s.AddDays(14), "wke-0800", s.AddDays(21), "wke-1400"), http.StatusOK, "")
	wantStatus(t, e.post(e.token(id), "cancel", map[string]bool{"confirm": true}), http.StatusOK, "")
	e.expectHeld(s.AddDays(-1), s.AddDays(30))
}

func TestRescheduleStockOutageChangesNothing(t *testing.T) {
	e := newActEnv(t, true)
	s := nextSaturday(10)
	id, _ := e.seedTrip(bookings.StatusConfirmed, s, s.AddDays(7), "wke-0800", true)
	e.h = fixtureRouter(RouterDeps{Config: config.Config{}, Payments: e.pay, Bookings: e.store})
	wantStatus(t, e.reschedule(id, s.AddDays(14), "wke-0800", s.AddDays(21), "wke-1400"), http.StatusServiceUnavailable, "hold_unavailable")
	if len(e.actionsOf(id)) != 0 {
		t.Error("history changed")
	}
}

func TestRescheduleResponseHasNoPII(t *testing.T) {
	e := newActEnv(t, true)
	s := nextSaturday(10)
	id, hold := e.seedTrip(bookings.StatusConfirmed, s, s.AddDays(7), "wke-0800", true)
	w := e.reschedule(id, s.AddDays(14), "wke-0800", s.AddDays(21), "wke-1400")
	wantStatus(t, w, http.StatusOK, "")
	b := e.booking(id)
	for _, leak := range []string{"pat@example.com", "5135550100", "Doe", "Gate code", "pi_secret", "cus_secret", "pm_secret", "cs_secret", "39.03", "-84.22", "history", b.ManageTokenHash, hold, id, e.token(id)} {
		if strings.Contains(w.Body.String(), leak) || strings.Contains(e.log.String(), leak) {
			t.Errorf("response or log leaks %q", leak)
		}
	}
}

// --- cancel ---

func TestCancelFullRefundAtLeast72HoursOut(t *testing.T) {
	e := newActEnv(t, true)
	s := nextSaturday(10)
	id, _ := e.seedTrip(bookings.StatusConfirmed, s, s.AddDays(7), "wke-0800", true)
	tok := e.token(id)
	w := e.post(tok, "cancel", map[string]bool{"confirm": true})
	wantStatus(t, w, http.StatusOK, "")
	got := decode(t, w)
	if got["status"] != "cancelled" || got["refundCents"] != float64(2500) || got["message"] != "Your $25 deposit is being refunded to your card (5–10 business days)." {
		t.Errorf("response = %v", got)
	}
	if _, ok := got["refundFailed"]; ok {
		t.Error("refundFailed set")
	}
	b := e.booking(id)
	if b.Status != bookings.StatusCancelled || b.DepositRefundID == "" || b.DepositRefundFailed {
		t.Errorf("booking = %+v", b)
	}
	if rs := e.pay.Refunds(); len(rs) != 1 || rs[0].PaymentIntentID != "pi_secret" || rs[0].AmountCents != 0 || rs[0].IdempotencyKey != "refund:"+id+":0" {
		t.Errorf("refunds = %+v", rs)
	}
	e.expectHeld(s.AddDays(-1), s.AddDays(30))
	if items, _ := e.store.Schedule(context.Background(), s, s.AddDays(10)); len(items) != 0 {
		t.Errorf("schedule = %+v", items)
	}
	h := b.History[0]
	if h.Action != "cancelled_by_customer" || h.Details.RefundCents == nil || *h.Details.RefundCents != 2500 || h.Details.Reason != "full_refund" {
		t.Errorf("history = %+v", b.History)
	}
	if a := e.actionsOf(id); len(a) != 2 || a[1] != "refunded" {
		t.Errorf("history = %v", a)
	}
	// The view still opens on the cancelled booking, with nothing left to do.
	if v := e.view(id); v["status"] != "cancelled" || v["canCancel"] != false || v["canReschedule"] != false {
		t.Errorf("view = %v", v)
	}
	// A reschedule on it is refused.
	wantStatus(t, e.reschedule(id, s.AddDays(14), "wke-0800", s.AddDays(21), "wke-1400"), http.StatusConflict, "wrong_status")
}

func TestCancelRepeatRefundsOnce(t *testing.T) {
	e := newActEnv(t, true)
	s := nextSaturday(10)
	id, _ := e.seedTrip(bookings.StatusConfirmed, s, s.AddDays(7), "wke-0800", true)
	tok := e.token(id)
	first := decode(t, e.post(tok, "cancel", map[string]bool{"confirm": true}))
	for range 2 {
		w := e.post(tok, "cancel", map[string]bool{"confirm": true})
		wantStatus(t, w, http.StatusOK, "")
		again := decode(t, w)
		if again["refundCents"] != first["refundCents"] || again["message"] != first["message"] || again["status"] != "cancelled" {
			t.Errorf("repeat = %v, first = %v", again, first)
		}
	}
	if e.pay.CreatedRefunds() != 1 || len(e.pay.Refunds()) != 1 {
		t.Errorf("refunds = %v", e.pay.Refunds())
	}
	if n := len(e.actionsOf(id)); n != 2 {
		t.Errorf("history = %v", e.actionsOf(id))
	}
}

// staleFirstGet answers the first Get with a snapshot, as a request that read the booking just before a parallel
// cancel finished.
type staleFirstGet struct {
	bookings.Store
	snap *bookings.Booking
}

func (s *staleFirstGet) Get(ctx context.Context, id string) (bookings.Booking, error) {
	if s.snap != nil {
		b := *s.snap
		s.snap = nil
		return b, nil
	}
	return s.Store.Get(ctx, id)
}

// A cancel that lost the race to a parallel cancel of the same booking succeeds like the winner, with no second
// refund and no second stock release effect.
func TestCancelLosingARaceStillSucceeds(t *testing.T) {
	e := newActEnv(t, true)
	s := nextSaturday(10)
	id, _ := e.seedTrip(bookings.StatusConfirmed, s, s.AddDays(7), "wke-0800", true)
	tok := e.token(id)
	before, err := e.store.Get(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	winner := decode(t, e.post(tok, "cancel", map[string]bool{"confirm": true}))
	if winner["status"] != "cancelled" {
		t.Fatalf("winner = %v", winner)
	}
	e.h = fixtureRouter(RouterDeps{
		Config:   config.Config{PublicBaseURL: "https://rent.example.test"},
		Stock:    e.flaky,
		Payments: e.pay,
		Bookings: &staleFirstGet{Store: e.store, snap: &before},
		Blocks:   e.blocks,
	})
	w := e.post(tok, "cancel", map[string]bool{"confirm": true})
	wantStatus(t, w, http.StatusOK, "")
	loser := decode(t, w)
	if loser["refundCents"] != winner["refundCents"] || loser["message"] != winner["message"] || loser["status"] != "cancelled" {
		t.Errorf("loser = %v, winner = %v", loser, winner)
	}
	if e.pay.CreatedRefunds() != 1 {
		t.Errorf("refunds = %v", e.pay.Refunds())
	}
	if n := len(e.actionsOf(id)); n != 2 {
		t.Errorf("history = %v", e.actionsOf(id))
	}
}

func TestCancelInsideTheWindowKeepsTheDeposit(t *testing.T) {
	e := newActEnv(t, true)
	id, _ := e.seedTrip(bookings.StatusConfirmed, today().AddDays(1), today().AddDays(8), "wke-0800", true)
	w := e.post(e.token(id), "cancel", map[string]bool{"confirm": true})
	wantStatus(t, w, http.StatusOK, "")
	got := decode(t, w)
	if got["refundCents"] != float64(0) || got["message"] != "Your booking is cancelled. The $25 deposit is kept per our 72-hour policy." {
		t.Errorf("response = %v", got)
	}
	if len(e.pay.Refunds()) != 0 {
		t.Error("a refund was made")
	}
	if b := e.booking(id); b.Status != bookings.StatusCancelled || b.History[0].Details.Reason != "late_cancel" {
		t.Errorf("booking = %+v", b)
	}
	// A repeat says the same and still moves no money.
	again := decode(t, e.post(e.token(id), "cancel", map[string]bool{"confirm": true}))
	if again["message"] != got["message"] || len(e.pay.Refunds()) != 0 {
		t.Errorf("repeat = %v", again)
	}
}

func TestCancelPendingReviewChargesNothing(t *testing.T) {
	e := newActEnv(t, false) // no payments needed: nothing to refund
	s := nextSaturday(10)
	id, _ := e.seedTrip(bookings.StatusPendingReview, s, s.AddDays(7), "wke-0800", false)
	w := e.post(e.token(id), "cancel", map[string]bool{"confirm": true})
	wantStatus(t, w, http.StatusOK, "")
	got := decode(t, w)
	if got["refundCents"] != float64(0) || got["message"] != "Your booking is cancelled. Nothing was charged." {
		t.Errorf("response = %v", got)
	}
	if b := e.booking(id); b.Status != bookings.StatusCancelled || b.History[0].Details.Reason != "no_deposit_paid" {
		t.Errorf("booking = %+v", b)
	}
	e.expectHeld(s.AddDays(-1), s.AddDays(30))
}

func TestCancelAwaitingPaymentExpiresThePayLink(t *testing.T) {
	e := newActEnv(t, true)
	s := nextSaturday(10)
	id, _ := e.seedTrip(bookings.StatusConfirmed, s, s.AddDays(7), "wke-0800", false)
	if err := e.store.Apply(context.Background(), id, bookings.Transition{
		From: bookings.StatusConfirmed, To: bookings.StatusAwaitingPayment, Payment: &bookings.PaymentFields{PaySessionID: "cs_pay_1"},
	}); err != nil {
		t.Fatal(err)
	}
	w := e.post(e.token(id), "cancel", map[string]bool{"confirm": true})
	wantStatus(t, w, http.StatusOK, "")
	if got := decode(t, w); got["refundCents"] != float64(0) || got["message"] != "Your booking is cancelled. Nothing was charged." {
		t.Errorf("response = %v", got)
	}
	if ex := e.pay.ExpiredSessions(); len(ex) != 1 || ex[0] != "cs_pay_1" {
		t.Errorf("expired = %v", ex)
	}
	e.expectHeld(s.AddDays(-1), s.AddDays(30))
}

func TestCancelNeedsConfirmAndAStatus(t *testing.T) {
	e := newActEnv(t, true)
	s := nextSaturday(10)
	id, _ := e.seedTrip(bookings.StatusConfirmed, s, s.AddDays(7), "wke-0800", true)
	tok := e.token(id)
	for _, body := range []any{map[string]bool{"confirm": false}, map[string]bool{}} {
		wantStatus(t, e.post(tok, "cancel", body), http.StatusBadRequest, "confirm_required")
	}
	if e.booking(id).Status != bookings.StatusConfirmed {
		t.Fatal("booking changed")
	}
	if err := e.store.Apply(context.Background(), id, bookings.Transition{From: bookings.StatusConfirmed, To: bookings.StatusDelivered}); err != nil {
		t.Fatal(err)
	}
	wantStatus(t, e.post(tok, "cancel", map[string]bool{"confirm": true}), http.StatusConflict, "wrong_status")
	if len(e.pay.Refunds()) != 0 {
		t.Error("refunded a delivered booking")
	}
}

func TestCancelNeedsPaymentsWhenARefundIsDue(t *testing.T) {
	e := newActEnv(t, false)
	s := nextSaturday(10)
	id, _ := e.seedTrip(bookings.StatusConfirmed, s, s.AddDays(7), "wke-0800", true)
	wantStatus(t, e.post(e.token(id), "cancel", map[string]bool{"confirm": true}), http.StatusServiceUnavailable, "payments_unavailable")
	if b := e.booking(id); b.Status != bookings.StatusConfirmed || len(b.History) != 0 {
		t.Errorf("booking changed: %+v", b)
	}
	e.expectHeld(s.AddDays(-1), s.AddDays(30), calendar.HeldDays(s, s.AddDays(7), 1)...)
	// Inside the window no refund is due, so payments are not needed.
	late, _ := e.seedTrip(bookings.StatusConfirmed, today().AddDays(1), today().AddDays(8), "wke-0800", true)
	wantStatus(t, e.post(e.token(late), "cancel", map[string]bool{"confirm": true}), http.StatusOK, "")
}

func TestCancelWorksWithDevFakePayments(t *testing.T) {
	e := newActEnv(t, true)
	e.h = fixtureRouter(RouterDeps{
		Config:   config.Config{},
		Stock:    e.flaky,
		Payments: &payments.DevFake{},
		Bookings: e.store,
	})
	s := nextSaturday(10)
	id, _ := e.seedTrip(bookings.StatusConfirmed, s, s.AddDays(7), "wke-0800", true)
	w := e.post(e.token(id), "cancel", map[string]bool{"confirm": true})
	wantStatus(t, w, http.StatusOK, "")
	if b := e.booking(id); b.DepositRefundID == "" || b.Status != bookings.StatusCancelled {
		t.Errorf("booking = %+v", b)
	}
}

func TestCustomerCancelLostRefundResponseStaysPending(t *testing.T) {
	originalPolicy := cancelPolicyFor
	cancelPolicyFor = func(bookings.Booking) bookings.CancelPolicy {
		return bookings.CancelPolicy{FullRefundHours: 10000, LateRefundCents: 1000}
	}
	t.Cleanup(func() { cancelPolicyFor = originalPolicy })
	e := newActEnv(t, true)
	e.pay.LoseNextRefundResponse()
	s := nextSaturday(10)
	id, _ := e.seedTrip(bookings.StatusConfirmed, s, s.AddDays(7), "wke-0800", true)
	tok := e.token(id)
	w := e.post(tok, "cancel", map[string]bool{"confirm": true})
	wantStatus(t, w, http.StatusOK, "")
	got := decode(t, w)
	if got["refundPending"] != true || got["refundFailed"] != nil || got["status"] != "cancelled" || got["refundCents"] != float64(1000) ||
		!strings.Contains(got["message"].(string), "Your deposit refund is pending.") {
		t.Errorf("response = %v", got)
	}
	if b := e.booking(id); b.DepositRefundFailed || b.DepositRefundID != "" || b.Status != bookings.StatusCancelled {
		t.Errorf("booking = %+v", b)
	}
	for _, leak := range []string{"pi_secret", "cus_secret", tok, "pat@example.com", "Pat Doe"} {
		if strings.Contains(e.log.String(), leak) || strings.Contains(w.Body.String(), leak) {
			t.Errorf("leaks %q", leak)
		}
	}
	// The stock is back even though confirmation was lost, and a repeat once Stripe works finishes the refund once.
	e.expectHeld(s.AddDays(-1), s.AddDays(30))
	again := decode(t, e.post(tok, "cancel", map[string]bool{"confirm": true}))
	if again["refundFailed"] == true || again["message"] != "Your booking is cancelled. $10 of your $25 deposit is being refunded to your card (5–10 business days)." {
		t.Errorf("repeat = %v", again)
	}
	if b := e.booking(id); b.DepositRefundID == "" || b.DepositRefundFailed {
		t.Errorf("booking = %+v", b)
	}
	if e.pay.CreatedRefunds() != 1 {
		t.Errorf("refunds = %d", e.pay.CreatedRefunds())
	}
	refunds := e.pay.Refunds()
	if len(refunds) != 2 || refunds[0] != refunds[1] || refunds[0].AmountCents != 1000 {
		t.Fatalf("retry did not replay the same refund: %v", refunds)
	}
}

func TestCustomerCancelStockReleaseFailureThenRepeat(t *testing.T) {
	e := newActEnv(t, true)
	s := nextSaturday(10)
	id, _ := e.seedTrip(bookings.StatusConfirmed, s, s.AddDays(7), "wke-0800", true)
	tok := e.token(id)
	e.flaky.failRelease = true
	wantStatus(t, e.post(tok, "cancel", map[string]bool{"confirm": true}), http.StatusServiceUnavailable, "hold_unavailable")
	if len(e.pay.Refunds()) != 0 || e.booking(id).Status != bookings.StatusCancelled {
		t.Fatal("expected a cancelled booking and no refund yet")
	}
	wantStatus(t, e.post(tok, "cancel", map[string]bool{"confirm": true}), http.StatusOK, "")
	e.expectHeld(s.AddDays(-1), s.AddDays(30))
	if e.pay.CreatedRefunds() != 1 {
		t.Errorf("refunds = %d", e.pay.CreatedRefunds())
	}
}

func TestCancelOfAnAdminCancelledBookingRepeatsItsOutcome(t *testing.T) {
	e := newActEnv(t, true)
	s := nextSaturday(10)
	id, _ := e.seedTrip(bookings.StatusConfirmed, s, s.AddDays(7), "wke-0800", true)
	if err := e.store.Apply(context.Background(), id, bookings.Transition{
		From: bookings.StatusConfirmed, To: bookings.StatusCancelled, Payment: &bookings.PaymentFields{DepositRefundID: "re_1"},
	}); err != nil {
		t.Fatal(err)
	}
	w := e.post(e.token(id), "cancel", map[string]bool{"confirm": true})
	wantStatus(t, w, http.StatusOK, "")
	if got := decode(t, w); got["refundCents"] != float64(2500) || got["refundPending"] != true || len(e.pay.Refunds()) != 0 {
		t.Errorf("response = %v, refunds %v", got, e.pay.Refunds())
	}
}

// raceStore lets another reschedule (the winner) commit, stock and booking both, just before the loser's booking write.
type raceStore struct {
	bookings.Store
	stock  stock.Store
	winner func() // runs once, before the first Reschedule call
}

func (r *raceStore) Reschedule(ctx context.Context, id string, rs bookings.Reschedule) error {
	if w := r.winner; w != nil {
		r.winner = nil
		w()
	}
	return r.Store.Reschedule(ctx, id, rs)
}

func TestRescheduleLosingTheBookingRaceLeavesTheStockExact(t *testing.T) {
	s := nextSaturday(10)
	oldDrop, oldPick := s, s.AddDays(7)
	winDrop, winPick := s.AddDays(14), s.AddDays(21)  // the winner's target
	loseDrop, losePick := s.AddDays(7), s.AddDays(14) // the loser's target overlaps both
	for _, status := range []string{"trip changed", "cancelled"} {
		t.Run(status, func(t *testing.T) {
			e := newActEnv(t, true)
			id, hold := e.seedTrip(bookings.StatusConfirmed, oldDrop, oldPick, "wke-0800", true)
			rs := &raceStore{Store: e.store, stock: e.stock}
			rs.winner = func() {
				ctx := context.Background()
				if status == "cancelled" {
					if err := e.store.Apply(ctx, id, bookings.Transition{From: bookings.StatusConfirmed, To: bookings.StatusCancelled}); err != nil {
						t.Error(err)
					}
					return
				}
				from := bookings.DatesOf(e.booking(id).Trip)
				to := bookings.TripDates{DropoffDate: winDrop, DropoffWindow: "wke-0800", PickupDate: winPick, PickupWindow: "wke-1400"}
				if err := e.store.Reschedule(ctx, id, bookings.Reschedule{
					From: from, To: to, Entry: nowEntry(actionRescheduledByCustomer, bookings.HistoryDetails{From: &from, To: &to}),
					Days: calendar.HeldDays(winDrop, winPick, 1),
				}); err != nil {
					t.Error(err)
				}
			}
			e.h = fixtureRouter(RouterDeps{
				Config:   config.Config{},
				Stock:    e.flaky,
				Payments: e.pay,
				Bookings: rs,
				Blocks:   e.blocks,
			})
			w := e.reschedule(id, loseDrop, "wke-0800", losePick, "wke-1400")
			if status == "cancelled" {
				wantStatus(t, w, http.StatusConflict, "wrong_status")
				if err := e.stock.ReleaseConfirmedForBooking(context.Background(), hold, id); err != nil {
					t.Fatal(err)
				}
				e.expectHeld(s.AddDays(-1), s.AddDays(40))
				return
			}
			wantStatus(t, w, http.StatusConflict, "trip_changed")
			// Exactly the winner's days are held, and the hold's trip is the booking's.
			e.expectHeld(s.AddDays(-1), s.AddDays(40), calendar.HeldDays(winDrop, winPick, 1)...)
			b := e.booking(id)
			info, _ := e.stock.Get(context.Background(), hold)
			if b.Trip.DropoffDate != winDrop || info.Trip != b.Trip {
				t.Errorf("booking trip %+v, hold trip %+v", b.Trip, info.Trip)
			}
			if a := e.actionsOf(id); len(a) != 1 {
				t.Errorf("history = %v", a)
			}
		})
	}
}

func TestRescheduleWithAMissingOrUnconfirmedHold(t *testing.T) {
	s := nextSaturday(10)
	e := newActEnv(t, true)
	// The reschedule store returns ErrNotFound to simulate a hold disappearing after booking creation.
	id, _ := e.seedTrip(bookings.StatusConfirmed, s, s.AddDays(7), "wke-0800", true)
	eMissing := fixtureRouter(RouterDeps{
		Config:   config.Config{PublicBaseURL: "https://rent.example.test"},
		Stock:    e.flaky,
		Payments: e.pay,
		Bookings: &rescheduleBookingErr{Store: e.store, err: stock.ErrNotFound},
		Blocks:   e.blocks,
	})
	raw, _ := json.Marshal(map[string]string{
		"dropoffDate": s.AddDays(14).String(), "dropoffWindow": "wke-0800", "pickupDate": s.AddDays(21).String(), "pickupWindow": "wke-1400",
	})
	req := httptest.NewRequest(http.MethodPost, "/api/manage/"+e.token(id)+"/reschedule", bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	eMissing.ServeHTTP(w, req)
	wantStatus(t, w, http.StatusServiceUnavailable, "hold_unavailable")
	// A hold that is still pending (not confirmed): the booking is not in a state to move.
	// Its days sit apart from the first booking's, so the two holds never compete for stock.
	s2 := s.AddDays(14)
	trip := stock.Trip{DropoffDate: s2, DropoffWindow: "wke-0800", PickupDate: s2.AddDays(7), PickupWindow: "wke-1400", Plan: "1w"}
	hid, err := e.stock.Hold(context.Background(), stock.HoldReq{Days: calendar.HeldDays(s2, s2.AddDays(7), 1), Need: opsNeed(), ExpiresAt: time.Now().Add(time.Hour), Trip: trip})
	if err != nil {
		t.Fatal(err)
	}
	id2 := e.seed(bookings.StatusConfirmed, 30, func(b *bookings.Booking) {
		b.HoldID = hid
		b.Trip = trip
	})
	wantStatus(t, e.reschedule(id2, s2.AddDays(7), "wke-0800", s2.AddDays(14), "wke-1400"), http.StatusConflict, "wrong_status")
	for i, want := range map[string]calendar.Date{id: s, id2: s2} {
		if len(e.actionsOf(i)) != 0 || e.booking(i).Trip.DropoffDate != want {
			t.Error("booking changed")
		}
	}
}

func TestRepeatCancelMessages(t *testing.T) {
	s := nextSaturday(10)
	cancel := func(e *actEnv, id string) map[string]any {
		return decode(t, e.post(e.token(id), "cancel", map[string]bool{"confirm": true}))
	}
	// An owner cancel that kept the paid deposit is not the customer's policy outcome.
	e := newActEnv(t, true)
	id, _ := e.seedTrip(bookings.StatusConfirmed, s, s.AddDays(7), "wke-0800", true)
	if err := e.store.Apply(context.Background(), id, bookings.Transition{From: bookings.StatusConfirmed, To: bookings.StatusCancelled, Entry: bookings.HistoryEntry{Action: "cancelled"}}); err != nil {
		t.Fatal(err)
	}
	if got := cancel(e, id); got["message"] != "Your booking is cancelled." || got["refundCents"] != float64(0) {
		t.Errorf("owner kept = %v", got)
	}
	// An owner partial refund is reported with the same confirmed amount on GET and repeat POST.
	id2, _ := e.seedTrip(bookings.StatusConfirmed, s.AddDays(14), s.AddDays(21), "wke-0800", true)
	cents := int64(1200)
	if err := e.store.Apply(context.Background(), id2, bookings.Transition{
		From: bookings.StatusConfirmed, To: bookings.StatusCancelled,
		Entry:   nowEntry("refunded", bookings.HistoryDetails{Refunded: &cents, RefundConfirmed: true}),
		Payment: &bookings.PaymentFields{DepositRefundID: "re_1"},
	}); err != nil {
		t.Fatal(err)
	}
	if got := cancel(e, id2); got["refundCents"] != float64(cents) || got["message"] != "Your booking is cancelled. $12 of your $25 deposit is being refunded to your card (5–10 business days)." {
		t.Errorf("owner refunded = %v", got)
	}
	if got := e.view(id2)["refund"].(map[string]any)["cents"]; got != float64(cents) {
		t.Errorf("owner refunded GET cents = %v", got)
	}
	// An owner cancel whose refund failed: the failed wording.
	id3, _ := e.seedTrip(bookings.StatusConfirmed, s.AddDays(28), s.AddDays(35), "wke-0800", true)
	yes := true
	if err := e.store.Apply(context.Background(), id3, bookings.Transition{From: bookings.StatusConfirmed, To: bookings.StatusCancelled, Payment: &bookings.PaymentFields{DepositRefundFailed: &yes}}); err != nil {
		t.Fatal(err)
	}
	if got := cancel(e, id3); got["refundFailed"] != true || !strings.Contains(got["message"].(string), "couldn't send your refund") {
		t.Errorf("owner failed = %v", got)
	}
}

func TestRepeatCancelReportsPendingDepositAfterLatePolicyOverride(t *testing.T) {
	e := newActEnv(t, true)
	s := nextSaturday(10)
	id, _ := e.seedTrip(bookings.StatusConfirmed, s, s.AddDays(7), "wke-0800", true)
	ctx := context.Background()
	zero, amount := int64(0), int64(2500)
	if err := e.store.Apply(ctx, id, bookings.Transition{
		From: bookings.StatusConfirmed, To: bookings.StatusCancelled,
		Entry: nowEntry(actionCancelledByCustomer, bookings.HistoryDetails{RefundCents: &zero}),
	}); err != nil {
		t.Fatal(err)
	}
	if err := e.store.Apply(ctx, id, bookings.Transition{
		From: bookings.StatusCancelled, To: bookings.StatusCancelled,
		Entry: nowEntry("refund_pending", bookings.HistoryDetails{RefundCents: &amount, PendingRefundID: "re_pending"}),
	}); err != nil {
		t.Fatal(err)
	}
	got := decode(t, e.post(e.token(id), "cancel", map[string]bool{"confirm": true}))
	if got["refundPending"] != true || got["refundFailed"] != nil || got["refundCents"] != float64(amount) ||
		got["message"] != "Your booking is cancelled. Your deposit refund is pending." {
		t.Fatalf("repeat cancellation = %v", got)
	}
	refund := e.view(id)["refund"].(map[string]any)
	if refund["pending"] != true || refund["kept"] != false || refund["failed"] != false {
		t.Fatalf("manage refund = %v", refund)
	}
}

func TestPartialAmount(t *testing.T) {
	for _, c := range []struct{ amount, deposit, want int64 }{
		{0, 2500, 0}, {-5, 2500, 0}, {1000, 2500, 1000}, {2499, 2500, 2499}, {2500, 2500, 0}, {3000, 2500, 0}, {1000, 0, 0},
	} {
		if got := partialAmount(c.amount, c.deposit); got != c.want {
			t.Errorf("partialAmount(%d, %d) = %d, want %d", c.amount, c.deposit, got, c.want)
		}
	}
}

func TestCancelPartialRefundUnderAnotherPolicy(t *testing.T) {
	orig := cancelPolicyFor
	cancelPolicyFor = func(bookings.Booking) bookings.CancelPolicy {
		return bookings.CancelPolicy{FullRefundHours: 72, LateRefundCents: 1000}
	}
	t.Cleanup(func() { cancelPolicyFor = orig })
	e := newActEnv(t, true)
	id, _ := e.seedTrip(bookings.StatusConfirmed, today().AddDays(1), today().AddDays(8), "wke-0800", true)
	tok := e.token(id)
	if v := e.view(id); v["cancelRefundCents"] != float64(1000) || v["cancelFreeHours"] != float64(72) {
		t.Errorf("view = %v", v)
	}
	w := e.post(tok, "cancel", map[string]bool{"confirm": true})
	wantStatus(t, w, http.StatusOK, "")
	got := decode(t, w)
	if got["refundCents"] != float64(1000) || got["message"] != "Your booking is cancelled. $10 of your $25 deposit is being refunded to your card (5–10 business days)." {
		t.Errorf("response = %v", got)
	}
	if rs := e.pay.Refunds(); len(rs) != 1 || rs[0].AmountCents != 1000 || rs[0].IdempotencyKey != "refund:"+id+":0" {
		t.Errorf("refunds = %+v", rs)
	}
	b := e.booking(id)
	if h := b.History[0]; h.Details.RefundCents == nil || *h.Details.RefundCents != 1000 || h.Details.Reason != "late_cancel" {
		t.Errorf("cancel entry = %+v", h)
	}
	if h := b.History[1]; h.Action != "refunded" || h.Details.Refunded == nil || *h.Details.Refunded != 1000 {
		t.Errorf("refund entry = %+v", h)
	}
	// A repeat says the same and refunds nothing more.
	again := decode(t, e.post(tok, "cancel", map[string]bool{"confirm": true}))
	if again["message"] != got["message"] || e.pay.CreatedRefunds() != 1 {
		t.Errorf("repeat = %v, refunds %d", again, e.pay.CreatedRefunds())
	}
}

func TestBookingStatusIsNeverCached(t *testing.T) {
	e := newManageEnv(t)
	id := e.seed(bookings.StatusConfirmed, 30, nil)
	for name, path := range map[string]string{"found": "/api/bookings/" + id, "unknown": "/api/bookings/" + strings.Repeat("a", 32), "invalid": "/api/bookings/nope"} {
		w := httptest.NewRecorder()
		e.h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
		if w.Header().Get("Cache-Control") != "no-store" {
			t.Errorf("%s: cache-control = %q (status %d)", name, w.Header().Get("Cache-Control"), w.Code)
		}
	}
}

// A receipt must keep raw management credentials private even immediately after payment.
func TestReceiptHidesManagePathAfterThePayLinkIsPaid(t *testing.T) {
	e := newManageEnv(t)
	t0 := time.Now().Add(-5 * time.Hour)
	e.store.SetNow(func() time.Time { return t0 })
	id := e.seed(bookings.StatusAwaitingPayment, 30, nil)
	publicPath := func() string {
		w := httptest.NewRecorder()
		e.h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/bookings/"+id, nil))
		wantStatus(t, w, http.StatusOK, "")
		p, _ := decode(t, w)["managePath"].(string)
		return p
	}
	e.store.SetNow(time.Now)
	if publicPath() != "" {
		t.Fatal("managePath shown 5 hours after approval")
	}
	if err := e.store.Apply(context.Background(), id, bookings.Transition{From: bookings.StatusAwaitingPayment, To: bookings.StatusConfirmed}); err != nil {
		t.Fatal(err)
	}
	if publicPath() != "" {
		t.Error("managePath disclosed after payment")
	}
}
