package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/luke-king-0/ReadyBorrow/api/internal/admin"
	"github.com/luke-king-0/ReadyBorrow/api/internal/blocks"
	"github.com/luke-king-0/ReadyBorrow/api/internal/bookings"
	"github.com/luke-king-0/ReadyBorrow/api/internal/calendar"
	"github.com/luke-king-0/ReadyBorrow/api/internal/config"
	"github.com/luke-king-0/ReadyBorrow/api/internal/stock"
)

func nextMonday(minDays int) calendar.Date {
	d := today().AddDays(minDays)
	for d.Weekday() != time.Monday {
		d = d.AddDays(1)
	}
	return d
}

func bigStockMem() *stock.Memory {
	return stock.NewMemory(map[string]int{
		stock.BigTotes:   200,
		stock.SmallTotes: 200,
		stock.Dollies:    20,
	})
}

func TestCrewCapFullWindowVsSoldOutInAPI(t *testing.T) {
	st := bigStockMem()
	mon := nextMonday(3)
	tue := mon.AddDays(1)

	postHold := func(store stock.Store, drop calendar.Date, dropWin string, pick calendar.Date, pickWin string, extra string) *httptest.ResponseRecorder {
		body := `{"dropoffDate":"` + drop.String() + `","dropoffWindow":"` + dropWin +
			`","pickupDate":"` + pick.String() + `","pickupWindow":"` + pickWin +
			`","plan":"1w","addOns":{"bigTotes":0,"smallTotes":0,"dollies":0}` + extra + `}`
		return serve(store, http.MethodPost, "/api/holds", body)
	}

	// First hold takes Monday 5–7 pm dropoff and Tuesday 5–7 pm pickup.
	wantStatus(t, postHold(st, mon, "wkd-1700", tue, "wkd-1700", ""), http.StatusCreated, "")

	// A second hold competing for the exact same dropoff window fails with 409 window_full (stock is plentiful).
	wantStatus(t, postHold(st, mon, "wkd-1700", tue, "wkd-1900", ""), http.StatusConflict, "window_full")
	// Competing for the pickup window also fails with 409 window_full.
	wantStatus(t, postHold(st, mon, "wkd-1900", tue, "wkd-1700", ""), http.StatusConflict, "window_full")
	// Self-return does not claim a pickup window slot, so a trip dropping Monday 7–9 pm with selfReturn succeeds even though Tuesday 5–7 pm is full.
	wantStatus(t, postHold(st, mon, "wkd-1900", tue, "wkd-1700", `,"selfReturn":true`), http.StatusCreated, "")

	// Availability: Monday now has both windows full (available:false, full:true, fits:true),
	// Tuesday has wkd-1700 full and wkd-1900 open.
	out := getAvail(t, st, "from="+mon.String()+"&to="+tue.String())
	if len(out.Days) != 2 {
		t.Fatalf("days = %d, want 2", len(out.Days))
	}
	dMon, dTue := out.Days[0], out.Days[1]
	if dMon.Available || !dMon.Full || !dMon.Fits || dMon.Blocked {
		t.Errorf("monday = %+v, want available=false full=true fits=true blocked=false", dMon)
	}
	for _, win := range dMon.Windows {
		if win.Available || win.Reason != "full" {
			t.Errorf("monday window %+v, want available=false reason=full", win)
		}
	}
	if !dTue.Available || dTue.Full || !dTue.Fits {
		t.Errorf("tuesday = %+v, want available=true full=false fits=true", dTue)
	}
	if dTue.Windows[0].Available || dTue.Windows[0].Reason != "full" || !dTue.Windows[1].Available || dTue.Windows[1].Reason != "" {
		t.Errorf("tuesday windows = %+v", dTue.Windows)
	}

	// Contrast with stock sold out: with single-kit limits, one hold exhausts stock while wkd-1900 still has a free crew slot.
	tight := newMem()
	wantStatus(t, postHold(tight, mon, "wkd-1700", tue, "wkd-1700", ""), http.StatusCreated, "")
	tightAvail := getAvail(t, tight, "from="+mon.String()+"&to="+mon.String())
	if tightAvail.Days[0].Fits || tightAvail.Days[0].Full || tightAvail.Days[0].Available {
		t.Errorf("sold-out monday = %+v, want fits=false full=false available=false", tightAvail.Days[0])
	}
}

func TestRescheduleWindowFullAndFreesOldSlot(t *testing.T) {
	e := newActEnv(t, true)
	e.stock = bigStockMem()
	e.flaky.Store = e.stock
	e.store = bookings.NewMemoryWithStock(e.stock)
	e.h = NewRouter(config.Config{PublicBaseURL: "https://rent.example.test"}, nil, nil, nil, nil, e.flaky, e.pay, e.store, nil, nil, nil,
		WithManageLimiter(admin.NewMemory()), WithBlocks(e.blocks))

	s := nextSaturday(10)
	id1, _ := e.seedTrip(bookings.StatusConfirmed, s, s.AddDays(7), "wke-0800", true)
	// Seed a second booking holding s+14 wke-0800 and s+21 wke-1400.
	_, _ = e.seedTrip(bookings.StatusConfirmed, s.AddDays(14), s.AddDays(21), "wke-0800", true)

	// Moving booking 1 into booking 2's full window fails with 409 window_full.
	wantStatus(t, e.reschedule(id1, s.AddDays(14), "wke-0800", s.AddDays(21), "wke-1600"), http.StatusConflict, "window_full")
	if b := e.booking(id1); b.Trip.DropoffDate != s {
		t.Fatalf("booking moved on window_full: %+v", b.Trip)
	}

	// Moving booking 1 to an open window succeeds and releases its old (s, wke-0800) slot.
	wantStatus(t, e.reschedule(id1, s.AddDays(14), "wke-1000", s.AddDays(21), "wke-1600"), http.StatusOK, "")
	usage, err := e.stock.WindowUsage(context.Background(), s, s.AddDays(21))
	if err != nil {
		t.Fatal(err)
	}
	if usage[stock.Slot{Date: s, WindowID: "wke-0800"}] != 0 {
		t.Errorf("old dropoff slot still occupied: %v", usage)
	}
	if usage[stock.Slot{Date: s.AddDays(14), WindowID: "wke-1000"}] != 1 {
		t.Errorf("new dropoff slot not claimed: %v", usage)
	}
}

func TestSingleWindowBlocksLifecycleAndEnforcement(t *testing.T) {
	e := newOpsEnv(t)
	e.stock = bigStockMem()
	e.flaky.Store = e.stock
	e.store = bookings.NewMemoryWithStock(e.stock)
	e.h = NewRouter(config.Config{}, nil, nil, nil, nil, e.flaky, nil, e.store, nil, nil, nil, WithAdmin(e.svc), WithBlocks(e.blocks))

	mon := nextMonday(5)
	tue := mon.AddDays(1)
	trip := stock.Trip{DropoffDate: mon, DropoffWindow: "wkd-1700", PickupDate: tue, PickupWindow: "wkd-1700", Plan: "1w"}
	hid, err := e.stock.Hold(context.Background(), stock.HoldReq{Days: calendar.HeldDays(mon, tue, 1), Need: opsNeed(), ExpiresAt: time.Now().Add(time.Hour), Trip: trip})
	if err != nil {
		t.Fatal(err)
	}
	b1 := e.seed(hid, bookings.StatusConfirmed, func(b *bookings.Booking) {
		b.Trip = trip
		b.AddOns = opsAddOns
	})
	if err := e.stock.ConfirmForBooking(context.Background(), hid, b1); err != nil {
		t.Fatal(err)
	}

	adminDo := func(method, path string, body any) *httptest.ResponseRecorder {
		return e.do(adminReq{method: method, path: path, body: body, cookie: e.cookie})
	}

	// Invalid window for Monday (a weekend window) is rejected with 400 invalid_window.
	wantStatus(t, adminDo(http.MethodPost, "/blocks", map[string]string{
		"date": mon.String(), "windowId": "wke-0800", "reason": "wrong day",
	}), http.StatusBadRequest, "invalid_window")

	// Block only Monday 5–7 pm (wkd-1700).
	w := adminDo(http.MethodPost, "/blocks", map[string]string{
		"date": mon.String(), "windowId": "wkd-1700", "reason": "Dentist",
	})
	wantStatus(t, w, http.StatusCreated, "")
	var added struct {
		Block         blocks.Block `json:"block"`
		ExistingStops []stopJSON   `json:"existingStops"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &added); err != nil {
		t.Fatal(err)
	}
	if added.Block.WindowID != "wkd-1700" || added.Block.WindowLabel != "5–7 pm" || added.Block.Reason != "Dentist" {
		t.Errorf("block = %+v", added.Block)
	}
	if len(added.ExistingStops) != 1 || added.ExistingStops[0].BookingID != b1 {
		t.Errorf("existingStops = %+v", added.ExistingStops)
	}

	// Block Monday 7–9 pm has zero existing stops in that window.
	w2 := adminDo(http.MethodPost, "/blocks", map[string]string{
		"date": mon.String(), "windowId": "wkd-1900", "reason": "Dinner",
	})
	wantStatus(t, w2, http.StatusCreated, "")
	var added2 struct {
		ExistingStops []stopJSON `json:"existingStops"`
	}
	_ = json.Unmarshal(w2.Body.Bytes(), &added2)
	if len(added2.ExistingStops) != 0 {
		t.Errorf("wkd-1900 existingStops = %+v, want 0", added2.ExistingStops)
	}

	// GET /api/admin/blocks lists both with windowLabel.
	lw := adminDo(http.MethodGet, "/blocks?from="+mon.String()+"&to="+mon.String(), nil)
	wantStatus(t, lw, http.StatusOK, "")
	var listResp struct {
		Blocks []blocks.Block `json:"blocks"`
	}
	_ = json.Unmarshal(lw.Body.Bytes(), &listResp)
	if len(listResp.Blocks) != 2 || listResp.Blocks[0].WindowLabel == "" || listResp.Blocks[1].WindowLabel == "" {
		t.Errorf("list = %+v", listResp.Blocks)
	}

	// DELETE ?window=wkd-1900 removes only wkd-1900; wkd-1700 stays blocked.
	wantStatus(t, adminDo(http.MethodDelete, "/blocks/"+mon.String()+"?window=wkd-1900", nil), http.StatusNoContent, "")

	// Availability shows wkd-1700 blocked and wkd-1900 open.
	aw := httptest.NewRecorder()
	e.h.ServeHTTP(aw, httptest.NewRequest(http.MethodGet, "/api/availability?from="+mon.String()+"&to="+mon.String(), nil))
	wantStatus(t, aw, http.StatusOK, "")
	var av availResp
	_ = json.Unmarshal(aw.Body.Bytes(), &av)
	if !av.Days[0].Available || av.Days[0].Blocked {
		t.Errorf("day = %+v, want available=true blocked=false", av.Days[0])
	}
	if av.Days[0].Windows[0].Available || av.Days[0].Windows[0].Reason != "blocked" || !av.Days[0].Windows[1].Available {
		t.Errorf("windows = %+v", av.Days[0].Windows)
	}

	// POST /api/holds into blocked wkd-1700 fails with 409 date_blocked; wkd-1900 succeeds.
	postHold := func(win string) *httptest.ResponseRecorder {
		body := `{"dropoffDate":"` + mon.String() + `","dropoffWindow":"` + win +
			`","pickupDate":"` + tue.String() + `","pickupWindow":"wkd-1900","plan":"1w","addOns":{"bigTotes":0,"smallTotes":0,"dollies":0}}`
		req := httptest.NewRequest(http.MethodPost, "/api/holds", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		rw := httptest.NewRecorder()
		e.h.ServeHTTP(rw, req)
		return rw
	}
	wantStatus(t, postHold("wkd-1700"), http.StatusConflict, "date_blocked")
	wantStatus(t, postHold("wkd-1900"), http.StatusCreated, "")

	// Admin day endpoint includes configured windows for Monday.
	dw := adminDo(http.MethodGet, "/day?date="+mon.String(), nil)
	wantStatus(t, dw, http.StatusOK, "")
	var dayOut struct {
		Windows []windowJSON `json:"windows"`
	}
	_ = json.Unmarshal(dw.Body.Bytes(), &dayOut)
	if len(dayOut.Windows) != 2 || dayOut.Windows[0].ID != "wkd-1700" || dayOut.Windows[1].ID != "wkd-1900" {
		t.Errorf("admin day windows = %+v", dayOut.Windows)
	}
}

func TestFourDayPlanEndToEnd(t *testing.T) {
	// Quote prices 4d at $109 base ($139 - $30).
	q := quoteRes(t, postQuoteWith(newFakeRoutes(), nil, `{"plan":"4d","dropoff":{"lat":39.036,"lng":-84.23},"pickup":{"lat":39.036,"lng":-84.23}}`))
	if q.SubtotalCents != 10900 {
		t.Fatalf("4d quote subtotal = %d, want 10900", q.SubtotalCents)
	}

	e := newBookingEnv()
	mon := nextMonday(3)
	// 5 days exceeds the 4-day plan max span.
	badHold := `{"dropoffDate":"` + mon.String() + `","dropoffWindow":"wkd-1700","pickupDate":"` + mon.AddDays(5).String() +
		`","pickupWindow":"wke-0800","plan":"4d","addOns":{"bigTotes":0,"smallTotes":0,"dollies":0}}`
	wantStatus(t, e.do(http.MethodPost, "/api/holds", badHold), http.StatusBadRequest, "invalid_range")

	// 4 days (Mon -> Fri) succeeds.
	goodHold := `{"dropoffDate":"` + mon.String() + `","dropoffWindow":"wkd-1700","pickupDate":"` + mon.AddDays(4).String() +
		`","pickupWindow":"wkd-1900","plan":"4d","addOns":{"bigTotes":0,"smallTotes":0,"dollies":0}}`
	hw := e.do(http.MethodPost, "/api/holds", goodHold)
	wantStatus(t, hw, http.StatusCreated, "")
	var h struct {
		HoldID string `json:"holdId"`
	}
	_ = json.Unmarshal(hw.Body.Bytes(), &h)

	// Booking with 4d stores the $109 subtotal and plan "4d".
	bBody := strings.Replace(bookBody(h.HoldID, "near", "near", goodContact, ""), `"plan":"1w"`, `"plan":"4d"`, 1)
	bw := e.do(http.MethodPost, "/api/bookings", bBody)
	wantStatus(t, bw, http.StatusCreated, "")
	var bout bookingResp
	_ = json.Unmarshal(bw.Body.Bytes(), &bout)
	b, err := e.bookings.Get(context.Background(), bout.BookingID)
	if err != nil {
		t.Fatal(err)
	}
	if b.Trip.Plan != "4d" || b.Quote.SubtotalCents != 10900 {
		t.Errorf("booking = %+v / quote = %+v", b.Trip, b.Quote)
	}
}

func TestLegacyWindowIDsStillDisplayWithoutCrashing(t *testing.T) {
	e := newDayEnv(t)
	sat := nextSaturday(10)
	id := e.seed("h_legacy", bookings.StatusConfirmed, func(b *bookings.Booking) {
		b.Trip = stock.Trip{
			DropoffDate: sat, DropoffWindow: "sat-am",
			PickupDate: sat.AddDays(1), PickupWindow: "sun-pm",
			Plan: "1w",
		}
	})

	// Public booking view resolves legacy labels cleanly.
	gw := httptest.NewRecorder()
	e.h.ServeHTTP(gw, httptest.NewRequest(http.MethodGet, "/api/bookings/"+id, nil))
	wantStatus(t, gw, http.StatusOK, "")
	var pub map[string]any
	_ = json.Unmarshal(gw.Body.Bytes(), &pub)
	if pub["dropoffWindowLabel"] != "Sat 8–11 AM" || pub["pickupWindowLabel"] != "Sun 1–4 PM" {
		t.Errorf("public booking = %v", pub)
	}

	// Admin day view lists and labels the legacy stop without crashing.
	dw := e.do(adminReq{method: http.MethodGet, path: "/day?date=" + sat.String(), cookie: e.cookie})
	wantStatus(t, dw, http.StatusOK, "")
	var dayOut struct {
		Stops []stopJSON `json:"stops"`
	}
	_ = json.Unmarshal(dw.Body.Bytes(), &dayOut)
	if len(dayOut.Stops) != 1 || dayOut.Stops[0].WindowLabel != "Sat 8–11 AM" {
		t.Errorf("admin day stops = %+v", dayOut.Stops)
	}

	// Admin booking detail resolves legacy labels too.
	abw := e.do(adminReq{method: http.MethodGet, path: "/bookings/" + id, cookie: e.cookie})
	wantStatus(t, abw, http.StatusOK, "")
	var detail map[string]any
	_ = json.Unmarshal(abw.Body.Bytes(), &detail)
	if detail["dropoffWindowLabel"] != "Sat 8–11 AM" || detail["pickupWindowLabel"] != "Sun 1–4 PM" {
		t.Errorf("admin booking = %v", detail)
	}
}
