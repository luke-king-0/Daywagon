package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/luke-king-0/Daywagon/api/internal/blocks"
	"github.com/luke-king-0/Daywagon/api/internal/bookings"
	"github.com/luke-king-0/Daywagon/api/internal/calendar"
	"github.com/luke-king-0/Daywagon/api/internal/config"
	"github.com/luke-king-0/Daywagon/api/internal/stock"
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
	// The fixed return overlaps Tuesday's staffed collection, but Monday's does not.
	wantStatus(t, postHold(st, mon, "wkd-1900", tue, "return-1800", `,"selfReturn":true`), http.StatusConflict, "window_full")
	wantStatus(t, postHold(st, mon, "wkd-1900", tue.AddDays(1), "return-1800", `,"selfReturn":true`), http.StatusCreated, "")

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

	wed := getAvail(t, st, "from="+tue.AddDays(1).String()+"&to="+tue.AddDays(1).String()).Days[0]
	if len(dTue.ReturnWindows) != 1 || dTue.ReturnWindows[0].ID != "return-1800" || dTue.ReturnWindows[0].Available || dTue.ReturnWindows[0].Reason != "full" {
		t.Fatalf("staffed collection did not fill return: %+v", dTue.ReturnWindows)
	}
	if wed.Windows[0].ID != "wkd-1700" || wed.Windows[0].Available || wed.Windows[0].Reason != "full" || wed.Windows[1].ID != "wkd-1900" || !wed.Windows[1].Available {
		t.Fatalf("return did not fill only the overlapping window: %+v", wed.Windows)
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
	e.h = fixtureRouter(RouterDeps{
		Config:   config.Config{PublicBaseURL: "https://rent.example.test"},
		Stock:    e.flaky,
		Payments: e.pay,
		Bookings: e.store,
		Blocks:   e.blocks,
	})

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
	e.h = fixtureRouter(RouterDeps{
		Config:   config.Config{},
		Stock:    e.flaky,
		Bookings: e.store,
		Admin:    e.svc,
		Blocks:   e.blocks,
	})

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

	for _, query := range []string{"?window=%ZZ", "?window=day", "?window=", "?window=wkd-1700&window=wkd-1900"} {
		wantStatus(t, adminDo(http.MethodDelete, "/blocks/"+mon.String()+query, nil), http.StatusBadRequest, "invalid_window")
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
	if err := json.Unmarshal(w2.Body.Bytes(), &added2); err != nil {
		t.Fatalf("decode response: %v: %s", err, w2.Body.String())
	}
	if len(added2.ExistingStops) != 0 {
		t.Errorf("wkd-1900 existingStops = %+v, want 0", added2.ExistingStops)
	}

	// GET /api/admin/blocks lists both with windowLabel.
	lw := adminDo(http.MethodGet, "/blocks?from="+mon.String()+"&to="+mon.String(), nil)
	wantStatus(t, lw, http.StatusOK, "")
	var listResp struct {
		Blocks []blocks.Block `json:"blocks"`
	}
	if err := json.Unmarshal(lw.Body.Bytes(), &listResp); err != nil {
		t.Fatalf("decode response: %v: %s", err, lw.Body.String())
	}
	if len(listResp.Blocks) != 2 || listResp.Blocks[0].WindowLabel == "" || listResp.Blocks[1].WindowLabel == "" {
		t.Errorf("list = %+v", listResp.Blocks)
	}

	// Individual window blocks close staffed trips while the date still fits a self-return.
	awBoth := httptest.NewRecorder()
	e.h.ServeHTTP(awBoth, httptest.NewRequest(http.MethodGet, "/api/availability?from="+mon.String()+"&to="+mon.String(), nil))
	var both availResp
	if err := json.Unmarshal(awBoth.Body.Bytes(), &both); err != nil || len(both.Days) != 1 {
		t.Fatalf("all window blocks: %s", awBoth.Body.String())
	}
	if d := both.Days[0]; !d.Blocked || d.Full || !d.PickupFits {
		t.Fatalf("individually blocked windows: %+v", d)
	}
	// DELETE ?window=wkd-1900 removes only wkd-1900; wkd-1700 stays blocked.
	wantStatus(t, adminDo(http.MethodDelete, "/blocks/"+mon.String()+"?window=wkd-1900", nil), http.StatusNoContent, "")

	// Availability shows wkd-1700 blocked and wkd-1900 open.
	aw := httptest.NewRecorder()
	e.h.ServeHTTP(aw, httptest.NewRequest(http.MethodGet, "/api/availability?from="+mon.String()+"&to="+mon.String(), nil))
	wantStatus(t, aw, http.StatusOK, "")
	var av availResp
	if err := json.Unmarshal(aw.Body.Bytes(), &av); err != nil {
		t.Fatalf("decode response: %v: %s", err, aw.Body.String())
	}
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
	if err := json.Unmarshal(dw.Body.Bytes(), &dayOut); err != nil {
		t.Fatalf("decode response: %v: %s", err, dw.Body.String())
	}
	if len(dayOut.Windows) != 2 || dayOut.Windows[0].ID != "wkd-1700" || dayOut.Windows[1].ID != "wkd-1900" {
		t.Errorf("admin day windows = %+v", dayOut.Windows)
	}
}

func TestFourDayPlanEndToEnd(t *testing.T) {
	// Quote prices 4d at $55 plus $27 for two local visits.
	q := quoteRes(t, postQuoteWith(newFakeRoutes(), nil, `{"plan":"4d","dropoff":{"lat":39.036,"lng":-84.23},"pickup":{"lat":39.036,"lng":-84.23}}`))
	if q.SubtotalCents != 8200 {
		t.Fatalf("4d quote subtotal = %d, want 8200", q.SubtotalCents)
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
	if err := json.Unmarshal(hw.Body.Bytes(), &h); err != nil {
		t.Fatalf("decode response: %v: %s", err, hw.Body.String())
	}

	// Booking with 4d stores the $109 subtotal and plan "4d".
	bBody := strings.Replace(bookBody(h.HoldID, "near", "near", goodContact, ""), `"plan":"1w"`, `"plan":"4d"`, 1)
	bw := e.do(http.MethodPost, "/api/bookings", bBody)
	wantStatus(t, bw, http.StatusCreated, "")
	var bout bookingResp
	if err := json.Unmarshal(bw.Body.Bytes(), &bout); err != nil {
		t.Fatalf("decode response: %v: %s", err, bw.Body.String())
	}
	b, err := e.bookings.Get(context.Background(), bout.BookingID)
	if err != nil {
		t.Fatal(err)
	}
	if b.Trip.Plan != "4d" || b.Quote.SubtotalCents != 8200 {
		t.Errorf("booking = %+v / quote = %+v", b.Trip, b.Quote)
	}
}

func TestLegacyWindowDisplaysAndWarnsOnOverlappingBlocks(t *testing.T) {
	e := newOpsEnv(t)
	sat := nextSaturday(10)
	hid, err := e.stock.Hold(context.Background(), stock.HoldReq{Days: calendar.HeldDays(sat, sat.AddDays(1), 1), Need: opsNeed(), ExpiresAt: time.Now().Add(time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	id := e.seed(hid, bookings.StatusConfirmed, func(b *bookings.Booking) {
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
	if err := json.Unmarshal(gw.Body.Bytes(), &pub); err != nil {
		t.Fatalf("decode response: %v: %s", err, gw.Body.String())
	}
	if pub["dropoffWindowLabel"] != "Sat 8–11 AM" || pub["pickupWindowLabel"] != "Sun 1–4 PM" {
		t.Errorf("public booking = %v", pub)
	}

	// Admin day view lists and labels the legacy stop without crashing.
	dw := e.do(adminReq{method: http.MethodGet, path: "/day?date=" + sat.String(), cookie: e.cookie})
	wantStatus(t, dw, http.StatusOK, "")
	var dayOut struct {
		Stops []stopJSON `json:"stops"`
	}
	if err := json.Unmarshal(dw.Body.Bytes(), &dayOut); err != nil {
		t.Fatalf("decode response: %v: %s", err, dw.Body.String())
	}
	if len(dayOut.Stops) != 1 || dayOut.Stops[0].WindowLabel != "Sat 8–11 AM" {
		t.Errorf("admin day stops = %+v", dayOut.Stops)
	}

	for _, window := range []string{"wke-0800", "wke-1000", "wke-1200"} {
		response := e.do(adminReq{method: http.MethodPost, path: "/blocks", cookie: e.cookie,
			body: map[string]string{"date": sat.String(), "windowId": window, "reason": "Owner unavailable"}})
		wantStatus(t, response, http.StatusCreated, "")
		var warning struct {
			ExistingStops []stopJSON `json:"existingStops"`
		}
		if err := json.Unmarshal(response.Body.Bytes(), &warning); err != nil {
			t.Fatal(err)
		}
		if window == "wke-1200" {
			if len(warning.ExistingStops) != 0 {
				t.Errorf("noon block reported a morning stop: %+v", warning.ExistingStops)
			}
		} else if len(warning.ExistingStops) != 1 || warning.ExistingStops[0].BookingID != id {
			t.Errorf("%s block should report the overlapping legacy stop, got %+v", window, warning.ExistingStops)
		}
	}

	// Admin booking detail resolves legacy labels too.
	abw := e.do(adminReq{method: http.MethodGet, path: "/bookings/" + id, cookie: e.cookie})
	wantStatus(t, abw, http.StatusOK, "")
	var detail map[string]any
	if err := json.Unmarshal(abw.Body.Bytes(), &detail); err != nil {
		t.Fatalf("decode response: %v: %s", err, abw.Body.String())
	}
	if detail["dropoffWindowLabel"] != "Sat 8–11 AM" || detail["pickupWindowLabel"] != "Sun 1–4 PM" {
		t.Errorf("admin booking = %v", detail)
	}
}

func TestManageAvailabilityCreditsOnlyBookingAndPreservesBlock(t *testing.T) {
	e := newActEnv(t, false)
	d := nextSaturday(7)
	id, _ := e.seedTrip(bookings.StatusConfirmed, d, d.AddDays(1), "wke-0800", false)
	_, err := e.blocks.Put(context.Background(), blocks.Block{Date: d, WindowID: "wke-1000"})
	if err != nil {
		t.Fatal(err)
	}
	get := func(path string) availabilityDay {
		t.Helper()
		w := httptest.NewRecorder()
		e.h.ServeHTTP(w, httptest.NewRequest("GET", path+"?from="+d.String()+"&to="+d.String(), nil))
		wantStatus(t, w, 200, "")
		var out struct{ Days []availabilityDay }
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil || len(out.Days) != 1 {
			t.Fatalf("bad availability: %s", w.Body.String())
		}
		return out.Days[0]
	}
	public := get("/api/availability")
	own := get("/api/manage/" + e.token(id) + "/availability")
	if public.Windows[0].Reason != "full" || !own.Available || !own.Windows[0].Available || own.Windows[1].Reason != "blocked" {
		t.Fatalf("public %+v, own %+v", public, own)
	}
}

func TestBlockedCollectionBlocksOverlappingReturn(t *testing.T) {
	confirmedCalendar(t)
	store := bigStockMem()
	cfg := config.Config{SelfPickupEnabled: true}
	blk := blocks.NewMemory()
	d := nextMonday(5)
	p := d.AddDays(1)
	_, err := blk.Put(context.Background(), blocks.Block{Date: p, WindowID: "wkd-1700"})
	if err != nil {
		t.Fatal(err)
	}
	router := fixtureRouter(RouterDeps{Config: cfg, Stock: store, Blocks: blk})
	do := func(method, path, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		if body != "" {
			r.Header.Set("Content-Type", "application/json")
		}
		w := httptest.NewRecorder()
		router.ServeHTTP(w, r)
		return w
	}
	body := strings.ReplaceAll(strings.ReplaceAll(holdBody(d, p, false, ""), "wke-0800", "wkd-1700"), "wke-1400", "wkd-1700")
	wantStatus(t, do("POST", "/api/holds", body), 409, "date_blocked")
	wantStatus(t, do("POST", "/api/holds", strings.Replace(body, `"pickupWindow":"wkd-1700"`, `"pickupWindow":"wkd-1900"`, 1)), 201, "")
	body = strings.Replace(body, `"dropoffWindow":"wkd-1700"`, `"dropoffWindow":"wkd-1900"`, 1)
	body = strings.Replace(body, `"selfReturn":false`, `"selfReturn":true`, 1)
	body = strings.Replace(body, `"pickupWindow":"wkd-1700"`, `"pickupWindow":"return-1800"`, 1)
	wantStatus(t, do("POST", "/api/holds", body), 409, "date_blocked")
	w := do("GET", "/api/availability?selfPickup=true&from="+p.String()+"&to="+p.String(), "")
	var av struct{ Days []availabilityDay }
	if err := json.Unmarshal(w.Body.Bytes(), &av); err != nil || len(av.Days) != 1 {
		t.Fatalf("unexpected availability: %s", w.Body.String())
	}
	if got := av.Days[0].ReturnWindows; len(got) != 1 || got[0].Reason != "blocked" {
		t.Fatalf("return availability: %+v", got)
	}
	for _, ws := range [][]windowJSON{av.Days[0].Windows, av.Days[0].DeliveryWindows} {
		if len(ws) != 2 || ws[0].Reason != "blocked" || ws[1].Reason != "full" {
			t.Fatalf("status on collection day: %+v", ws)
		}
	}
}

func TestRescheduleRejectsBlockedCollectionWindow(t *testing.T) {
	e := newActEnv(t, false)
	d := nextSaturday(10)
	pick := d.AddDays(1)
	id, _ := e.seedTrip(bookings.StatusConfirmed, d, pick, "wke-0800", false)
	_, err := e.blocks.Put(context.Background(), blocks.Block{Date: pick, WindowID: "wke-1600"})
	if err != nil {
		t.Fatal(err)
	}
	wantStatus(t, e.reschedule(id, d, "wke-0800", pick, "wke-1600"), http.StatusConflict, "date_blocked")
	if got := e.booking(id); got.Trip.PickupWindow != "wke-1400" {
		t.Fatalf("changed blocked trip: %+v", got.Trip)
	}
}

func TestRescheduleFixedReturnRejectsOverlapAndReleasesOldSlot(t *testing.T) {
	e := newActEnv(t, false)
	e.stock = bigStockMem()
	e.flaky.Store = e.stock
	e.store = bookings.NewMemoryWithStock(e.stock)
	e.h = fixtureRouter(RouterDeps{Config: config.Config{}, Stock: e.flaky, Bookings: e.store, Payments: e.pay, Blocks: e.blocks})
	ctx := context.Background()
	sat := nextSaturday(10)
	sun, mon := sat.AddDays(1), sat.AddDays(2)
	trip := stock.Trip{DropoffDate: sat, DropoffWindow: "wke-0800", PickupDate: sun, PickupWindow: "return-1000", SelfReturn: true, Plan: "1w"}
	hold := func(tr stock.Trip) string {
		t.Helper()
		id, err := e.stock.Hold(ctx, stock.HoldReq{Days: calendar.HeldDays(tr.DropoffDate, tr.PickupDate, 1), Need: opsNeed(), Trip: tr, ExpiresAt: time.Now().Add(time.Hour)})
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	hid := hold(trip)
	id := e.seed(bookings.StatusConfirmed, 30, func(b *bookings.Booking) {
		b.HoldID, b.Trip, b.SelfReturn, b.AddOns = hid, trip, true, opsAddOns
	})
	if err := e.stock.ConfirmForBooking(ctx, hid, id); err != nil {
		t.Fatal(err)
	}
	competing := hold(stock.Trip{DropoffDate: sun, DropoffWindow: "wke-0800", PickupDate: mon, PickupWindow: "wkd-1700", Plan: "1w"})
	oldSlot := stock.Slot{Date: sun, WindowID: "return-1000"}
	newSlot := stock.Slot{Date: mon, WindowID: "return-1800"}
	check := func(date calendar.Date, window string, old, newCount int) {
		t.Helper()
		booking := e.booking(id)
		h, err := e.stock.Get(ctx, hid)
		if err != nil {
			t.Fatal(err)
		}
		usage, err := e.stock.WindowUsage(ctx, sat, mon)
		if err != nil {
			t.Fatal(err)
		}
		if booking.Trip.PickupDate != date || booking.Trip.PickupWindow != window || h.Trip != booking.Trip || usage[oldSlot] != old || usage[newSlot] != newCount {
			t.Fatalf("booking %+v, hold %+v, usage %v", booking.Trip, h.Trip, usage)
		}
	}
	wantStatus(t, e.reschedule(id, sat, "wke-0800", mon, "return-1800"), http.StatusConflict, "window_full")
	check(sun, "return-1000", 1, 0)
	if err := e.stock.Release(ctx, competing); err != nil {
		t.Fatal(err)
	}
	wantStatus(t, e.reschedule(id, sat, "wke-0800", mon, "return-1800"), http.StatusOK, "")
	check(mon, "return-1800", 0, 1)
}

func TestBlockWarnsOnlyForOverlappingFixedMovingReturn(t *testing.T) {
	e := newOpsEnv(t)
	sat := nextSaturday(10)
	trip := stock.Trip{DropoffDate: sat.AddDays(-1), DropoffWindow: "wkd-1700", PickupDate: sat, PickupWindow: "return-1000", SelfReturn: true, Plan: "1w"}
	hid, err := e.stock.Hold(context.Background(), stock.HoldReq{Days: calendar.HeldDays(trip.DropoffDate, sat, 1), Need: opsNeed(), Trip: trip, ExpiresAt: time.Now().Add(time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	id := e.seed(hid, bookings.StatusConfirmed, func(b *bookings.Booking) {
		b.SelfReturn = true
		b.Trip = trip
	})
	for _, tc := range []struct {
		window string
		count  int
	}{{"wke-0800", 0}, {"wke-1000", 1}} {
		response := e.do(adminReq{method: http.MethodPost, path: "/blocks", cookie: e.cookie, body: map[string]string{"date": sat.String(), "windowId": tc.window, "reason": "Owner unavailable"}})
		wantStatus(t, response, http.StatusCreated, "")
		var warning struct{ ExistingStops []stopJSON }
		if err := json.Unmarshal(response.Body.Bytes(), &warning); err != nil {
			t.Fatal(err)
		}
		if len(warning.ExistingStops) != tc.count || (tc.count == 1 && warning.ExistingStops[0].BookingID != id) {
			t.Fatalf("%s reported %+v", tc.window, warning.ExistingStops)
		}
	}
}
