package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/luke-king-0/Daywagon/api/internal/calendar"
	"github.com/luke-king-0/Daywagon/api/internal/config"
	"github.com/luke-king-0/Daywagon/api/internal/stock"
)

var testCal = calendar.DefaultConfig()

func today() calendar.Date { return testCal.Today(time.Now()) }

// nextSaturday returns the first Saturday at least minAhead days from today.
func nextSaturday(minAhead int) calendar.Date {
	d := today().AddDays(minAhead)
	for d.Weekday() != time.Saturday {
		d = d.AddDays(1)
	}
	return d
}

type countingStore struct {
	stock.Store
	sweeps atomic.Int32
}

func (c *countingStore) Sweep(ctx context.Context, now time.Time, limit int) (int, error) {
	c.sweeps.Add(1)
	return c.Store.Sweep(ctx, now, limit)
}

func newMem() *stock.Memory { return stock.NewMemory(stock.DefaultConfig().Limits) }

func serve(store stock.Store, method, target, body string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	r := httptest.NewRequest(method, target, strings.NewReader(body))
	if body != "" {
		r.Header.Set("Content-Type", "application/json")
	}
	NewRouter(RouterDeps{Config: config.Config{}, Stock: store}).ServeHTTP(w, r)
	return w
}

type availResp struct {
	Days []struct {
		Date    string `json:"date"`
		Windows []struct {
			ID        string `json:"id"`
			Label     string `json:"label"`
			Available bool   `json:"available"`
			Reason    string `json:"reason"`
		} `json:"windows"`
		ReturnWindows []windowJSON `json:"returnWindows"`
		Available     bool         `json:"available"`
		Fits          bool         `json:"fits"`
		PickupFits    bool         `json:"pickupFits"`
		Blocked       bool         `json:"blocked"`
		Full          bool         `json:"full"`
	} `json:"days"`
}

func getAvail(t *testing.T, store stock.Store, query string) availResp {
	t.Helper()
	w := serve(store, http.MethodGet, "/api/availability?"+query, "")
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, body %s", w.Code, w.Body)
	}
	var out availResp
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestAvailabilityShape(t *testing.T) {
	sat := nextSaturday(2)
	out := getAvail(t, newMem(), "from="+sat.String()+"&to="+sat.AddDays(2).String())
	if len(out.Days) != 3 {
		t.Fatalf("days = %d, want 3", len(out.Days))
	}
	d := out.Days[0]
	if d.Date != sat.String() || !d.Available || !d.Fits || !d.PickupFits {
		t.Errorf("sat = %+v", d)
	}
	if len(d.Windows) != 5 || d.Windows[0].ID != "wke-0800" || d.Windows[0].Label != "8–10 am" || !d.Windows[0].Available {
		t.Errorf("sat windows = %+v", d.Windows)
	}
	if len(out.Days[1].Windows) != 5 || out.Days[1].Windows[0].ID != "wke-0800" {
		t.Errorf("sun windows = %+v", out.Days[1].Windows)
	}
	if mon := out.Days[2]; len(mon.Windows) != 2 || mon.Windows[0].ID != "wkd-1700" || mon.Windows[0].Label != "5–7 pm" || mon.Windows[1].ID != "wkd-1900" {
		t.Errorf("mon windows = %+v", mon.Windows)
	}
}

func TestAvailabilityOffersWeekdayEveningWindows(t *testing.T) {
	sat := nextSaturday(2)
	out := getAvail(t, newMem(), "from="+sat.String()+"&to="+sat.AddDays(2).String())
	mon := out.Days[2]
	if len(mon.Windows) != 2 || !mon.Fits || !mon.PickupFits || !mon.Available {
		t.Errorf("monday = %+v, want weekday evening windows available", mon)
	}
	if !out.Days[0].Available {
		t.Errorf("saturday should be available")
	}
}

func TestAvailabilityClamps(t *testing.T) {
	td := today()
	out := getAvail(t, newMem(), "from="+td.AddDays(-5).String()+"&to="+td.AddDays(10).String())
	if got := out.Days[0].Date; got != td.AddDays(2).String() {
		t.Errorf("first day = %s, want today+lead %s", got, td.AddDays(2))
	}
	if got := out.Days[len(out.Days)-1].Date; got != td.AddDays(10).String() {
		t.Errorf("last day = %s", got)
	}
	out = getAvail(t, newMem(), "from="+td.AddDays(50).String()+"&to="+td.AddDays(100).String())
	if got := out.Days[len(out.Days)-1].Date; got != td.AddDays(60).String() {
		t.Errorf("last day = %s, want horizon %s", got, td.AddDays(60))
	}
	out = getAvail(t, newMem(), "from="+td.String()+"&to="+td.AddDays(1).String())
	if len(out.Days) != 0 {
		t.Errorf("days wholly inside the lead time = %d, want 0", len(out.Days))
	}
}

func TestAvailabilityBadRequests(t *testing.T) {
	td := today()
	f, to := td.AddDays(3).String(), td.AddDays(5).String()
	cases := []struct{ name, query, code string }{
		{"missing from", "to=" + to, "invalid_date"},
		{"bad to", "from=" + f + "&to=2026-02-30", "invalid_date"},
		{"reversed", "from=" + to + "&to=" + f, "invalid_range"},
		{"too long", "from=" + f + "&to=" + td.AddDays(3+62).String(), "invalid_range"},
		{"non-numeric pack", "from=" + f + "&to=" + to + "&bigTotes=x", "invalid_add_ons"},
		{"negative pack", "from=" + f + "&to=" + to + "&dollies=-1", "invalid_add_ons"},
		{"too many packs", "from=" + f + "&to=" + to + "&smallTotes=11", "invalid_add_ons"},
	}
	for _, c := range cases {
		w := serve(newMem(), http.MethodGet, "/api/availability?"+c.query, "")
		if w.Code != http.StatusBadRequest || errCode(t, w) != c.code {
			t.Errorf("%s: status %d body %s, want 400 %s", c.name, w.Code, w.Body, c.code)
		}
	}
}

func TestAvailabilityDayThatDoesNotFit(t *testing.T) {
	d := nextSaturday(4)
	mem := newMem()
	// Leave 29 big totes in use on d, so the 20-tote kit cannot fit there.
	if _, err := mem.Hold(context.Background(), stock.HoldReq{
		Days: []calendar.Date{d}, Need: stock.Need{stock.BigTotes: 29}, ExpiresAt: time.Now().Add(time.Hour),
	}); err != nil {
		t.Fatal(err)
	}
	out := getAvail(t, mem, "from="+d.AddDays(-2).String()+"&to="+d.AddDays(2).String())
	byDate := map[string]int{}
	for i, day := range out.Days {
		byDate[day.Date] = i
	}
	at := func(x calendar.Date) int { return byDate[x.String()] }
	if day := out.Days[at(d)]; day.Fits || day.Available || day.PickupFits {
		t.Errorf("full day = %+v, want all false", day)
	}
	// The day before fits, and pickupFits is false because its buffer crosses the full day.
	if day := out.Days[at(d.AddDays(-1))]; !day.Fits || day.PickupFits {
		t.Errorf("day before = %+v, want fits=true pickupFits=false", day)
	}
	if day := out.Days[at(d.AddDays(1))]; !day.Fits || !day.Available || !day.PickupFits {
		t.Errorf("day after = %+v, want all true", day)
	}
}

func TestAvailabilityAddOnsRaiseNeed(t *testing.T) {
	d := nextSaturday(4)
	mem := newMem()
	// 6 in use: the kit (20) fits in the 24 free, but kit plus 1 pack (25) does not.
	if _, err := mem.Hold(context.Background(), stock.HoldReq{
		Days: []calendar.Date{d}, Need: stock.Need{stock.BigTotes: 5}, ExpiresAt: time.Now().Add(time.Hour),
	}); err != nil {
		t.Fatal(err)
	}
	q := "from=" + d.String() + "&to=" + d.String()
	if !getAvail(t, mem, q).Days[0].Fits {
		t.Error("kit alone should fit")
	}
	if getAvail(t, mem, q+"&bigTotes=1").Days[0].Fits {
		t.Error("kit + 1 big pack = 25 with 6 used should not fit")
	}
}

func TestAvailabilitySweeps(t *testing.T) {
	d := nextSaturday(4)
	cs := &countingStore{Store: newMem()}
	getAvail(t, cs, "from="+d.String()+"&to="+d.String())
	if cs.sweeps.Load() != 1 {
		t.Errorf("sweeps = %d, want 1", cs.sweeps.Load())
	}
}

func TestAvailabilityNilStore(t *testing.T) {
	d := nextSaturday(4)
	w := serve(nil, http.MethodGet, "/api/availability?from="+d.String()+"&to="+d.String(), "")
	if w.Code != http.StatusServiceUnavailable || errCode(t, w) != "availability_unavailable" {
		t.Errorf("status %d body %s", w.Code, w.Body)
	}
}

func holdBody(drop, pick calendar.Date, selfReturn bool, extra string) string {
	pickWindow := "wke-1400"
	if selfReturn {
		pickWindow = calendar.ReturnWindow(pick).ID
	}
	return `{"dropoffDate":"` + drop.String() + `","dropoffWindow":"wke-0800","pickupDate":"` + pick.String() +
		`","pickupWindow":"` + pickWindow + `","plan":"1w","selfReturn":` + strconv.FormatBool(selfReturn) + `,"addOns":{"bigTotes":0,"smallTotes":0,"dollies":0}` + extra + `}`
}

func TestHoldCreated(t *testing.T) {
	sat := nextSaturday(3)
	mem := newMem()
	before := time.Now()
	w := serve(mem, http.MethodPost, "/api/holds", holdBody(sat, sat.AddDays(1), false, ""))
	if w.Code != http.StatusCreated {
		t.Fatalf("status = %d, body %s", w.Code, w.Body)
	}
	var out struct {
		HoldID    string `json:"holdId"`
		ExpiresAt string `json:"expiresAt"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	exp, err := time.Parse(time.RFC3339, out.ExpiresAt)
	if err != nil || out.HoldID == "" {
		t.Fatalf("body = %s", w.Body)
	}
	if d := exp.Sub(before); d < 29*time.Minute || d > 31*time.Minute {
		t.Errorf("expires in %v, want about 30m", d)
	}
	used, _ := mem.Used(context.Background(), sat, sat.AddDays(3))
	for _, day := range []calendar.Date{sat, sat.AddDays(1), sat.AddDays(2)} {
		if used[day][stock.BigTotes] != 25 || used[day][stock.SmallTotes] != 0 || used[day][stock.Dollies] != 1 {
			t.Errorf("used on %s = %v, want the kit", day, used[day])
		}
	}
	if len(used[sat.AddDays(3)]) != 0 {
		t.Errorf("day after the buffer should be untouched: %v", used[sat.AddDays(3)])
	}
}

func TestHoldAddOnsRaiseCounters(t *testing.T) {
	sat := nextSaturday(3)
	mem := newMem()
	body := strings.Replace(holdBody(sat, sat.AddDays(1), false, ""), `"bigTotes":0`, `"bigTotes":1`, 1)
	if w := serve(mem, http.MethodPost, "/api/holds", body); w.Code != http.StatusCreated {
		t.Fatalf("status = %d, body %s", w.Code, w.Body)
	}
	used, _ := mem.Used(context.Background(), sat, sat)
	if used[sat][stock.BigTotes] != 30 {
		t.Errorf("big totes = %d, want 25", used[sat][stock.BigTotes])
	}
}

func TestHoldBadRequests(t *testing.T) {
	sat := nextSaturday(3)
	sun := sat.AddDays(1)
	rep := func(from, to string) string { return strings.Replace(holdBody(sat, sun, false, ""), from, to, 1) }
	farSat := nextSaturday(61)
	cases := []struct{ name, body, code string }{
		{"bad json", `{`, "invalid_json"},
		{"unknown field", holdBody(sat, sun, false, `,"x":1`), "invalid_json"},
		{"trailing json", holdBody(sat, sun, false, "") + `{}`, "invalid_json"},
		{"bad date", rep(sat.String(), "2026-02-30"), "invalid_date"},
		{"bad window", rep("wke-0800", "wkd-1700"), "invalid_window"},
		{"too far", holdBody(farSat, farSat.AddDays(1), false, ""), "too_far"},
		{"same-day pickup", strings.Replace(holdBody(sat, sat, false, ""), `"wke-1400"`, `"wke-1200"`, 1), "invalid_range"},
		{"pickup before drop", strings.Replace(strings.Replace(holdBody(sun, sat, false, ""), `"wke-1400"`, `"wke-1200"`, 1), `"wke-0800"`, `"wke-1400"`, 1), "invalid_range"},
		{"over plan", holdBody(sat, sat.AddDays(8), false, ""), "invalid_range"},
		{"bad plan", rep(`"1w"`, `"3w"`), "invalid_plan"},
		{"bad add-ons", rep(`"dollies":0`, `"dollies":11`), "invalid_add_ons"},
		{"negative add-ons", rep(`"smallTotes":0`, `"smallTotes":-1`), "invalid_add_ons"},
	}
	for _, c := range cases {
		w := serve(newMem(), http.MethodPost, "/api/holds", c.body)
		if w.Code != http.StatusBadRequest || errCode(t, w) != c.code {
			t.Errorf("%s: status %d body %s, want 400 %s", c.name, w.Code, w.Body, c.code)
		}
	}
}

func TestHoldTooSoon(t *testing.T) {
	// The handler reads time.Now directly, so a too-soon booking depends on the weekday. Assert the mapping instead.
	w := httptest.NewRecorder()
	writeHoldError(context.Background(), w, calendar.ErrTooSoon)
	if w.Code != http.StatusBadRequest || errCode(t, w) != "too_soon" {
		t.Errorf("status %d body %s, want 400 too_soon", w.Code, w.Body)
	}
}

func TestHoldSoldOut(t *testing.T) {
	sat := nextSaturday(3)
	mem := newMem()
	body := holdBody(sat, sat.AddDays(1), false, "")
	// Two kits need 40 of 30 big totes, so the second hold (on different windows) is sold out.
	if w := serve(mem, http.MethodPost, "/api/holds", body); w.Code != http.StatusCreated {
		t.Fatalf("first hold: %d %s", w.Code, w.Body)
	}
	otherWin := strings.Replace(strings.Replace(body, `"wke-0800"`, `"wke-1000"`, 1), `"wke-1400"`, `"wke-1600"`, 1)
	w := serve(mem, http.MethodPost, "/api/holds", otherWin)
	if w.Code != http.StatusConflict || errCode(t, w) != "sold_out" {
		t.Errorf("second hold: %d %s, want 409 sold_out", w.Code, w.Body)
	}
	used, _ := mem.Used(context.Background(), sat, sat)
	if used[sat][stock.BigTotes] != 25 {
		t.Errorf("a refused hold must not move counters: %v", used[sat])
	}
}

func TestHoldNilStore(t *testing.T) {
	sat := nextSaturday(3)
	w := serve(nil, http.MethodPost, "/api/holds", holdBody(sat, sat.AddDays(1), false, ""))
	if w.Code != http.StatusServiceUnavailable || errCode(t, w) != "hold_unavailable" {
		t.Errorf("status %d body %s", w.Code, w.Body)
	}
}

func TestExpiredHoldIsSweptOnNextRequest(t *testing.T) {
	sat := nextSaturday(3)
	days := calendar.HeldDays(sat, sat.AddDays(1), 1)
	mem := stock.NewMemoryWithClock(stock.DefaultConfig().Limits, func() time.Time { return time.Now().Add(-2 * time.Minute) })
	// A stale hold took the last big totes and is already past its expiry.
	if _, err := mem.Hold(context.Background(), stock.HoldReq{
		Days: days, Need: stock.Need{stock.BigTotes: 30}, ExpiresAt: time.Now().Add(-time.Minute),
	}); err != nil {
		t.Fatal(err)
	}
	body := holdBody(sat, sat.AddDays(1), false, "")
	if w := serve(mem, http.MethodPost, "/api/holds", body); w.Code != http.StatusCreated {
		t.Fatalf("hold after expiry: %d %s, want 201 (swept)", w.Code, w.Body)
	}
	used, _ := mem.Used(context.Background(), sat, sat)
	if used[sat][stock.BigTotes] != 25 {
		t.Errorf("big totes = %d, want 20: the expired 30 should be freed", used[sat][stock.BigTotes])
	}

	// Availability sweeps too.
	mem2 := stock.NewMemoryWithClock(stock.DefaultConfig().Limits, func() time.Time { return time.Now().Add(-2 * time.Minute) })
	if _, err := mem2.Hold(context.Background(), stock.HoldReq{
		Days: days, Need: stock.Need{stock.BigTotes: 30}, ExpiresAt: time.Now().Add(-time.Minute),
	}); err != nil {
		t.Fatal(err)
	}
	if out := getAvail(t, mem2, "from="+sat.String()+"&to="+sat.String()); !out.Days[0].Fits {
		t.Error("availability should see the expired hold's stock freed")
	}
}

type conflictStore struct{ stock.Store }

func (conflictStore) Hold(context.Context, stock.HoldReq) (string, error) {
	return "", stock.ErrConflict
}

func TestHoldBusyOnConflict(t *testing.T) {
	sat := nextSaturday(3)
	w := serve(conflictStore{newMem()}, http.MethodPost, "/api/holds", holdBody(sat, sat.AddDays(1), false, ""))
	if w.Code != http.StatusServiceUnavailable || errCode(t, w) != "hold_busy" {
		t.Errorf("status %d body %s", w.Code, w.Body)
	}
}

type failStore struct {
	stock.Store
	slotErr, holdErr, usedErr, sweepErr, releaseErr, getErr, extendErr, confirmErr error
}

func (f failStore) WindowUsageForBooking(ctx context.Context, from, to calendar.Date, booking string) (map[stock.Slot]int, error) {
	if f.slotErr != nil {
		return nil, f.slotErr
	}
	return f.Store.WindowUsageForBooking(ctx, from, to, booking)
}

func (f failStore) Get(ctx context.Context, id string) (stock.Info, error) {
	if f.getErr != nil {
		return stock.Info{}, f.getErr
	}
	return f.Store.Get(ctx, id)
}

func (f failStore) Extend(ctx context.Context, id string, until time.Time) error {
	if f.extendErr != nil {
		return f.extendErr
	}
	return f.Store.Extend(ctx, id, until)
}

func (f failStore) ConfirmForBooking(ctx context.Context, id, bookingID string, trip ...stock.Trip) error {
	if f.confirmErr != nil {
		return f.confirmErr
	}
	return f.Store.ConfirmForBooking(ctx, id, bookingID, trip...)
}

func (f failStore) Hold(ctx context.Context, req stock.HoldReq) (string, error) {
	if f.holdErr != nil {
		return "", f.holdErr
	}
	return f.Store.Hold(ctx, req)
}

func (f failStore) Capacity(ctx context.Context, need stock.Need, from, to calendar.Date) (map[calendar.Date]map[string]int, stock.Need, error) {
	if f.usedErr != nil {
		return nil, nil, f.usedErr
	}
	return f.Store.Capacity(ctx, need, from, to)
}

func (f failStore) Sweep(ctx context.Context, now time.Time, limit int) (int, error) {
	if f.sweepErr != nil {
		return 0, f.sweepErr
	}
	return f.Store.Sweep(ctx, now, limit)
}

func (f failStore) Release(ctx context.Context, id string) error {
	if f.releaseErr != nil {
		return f.releaseErr
	}
	return f.Store.Release(ctx, id)
}

func (f failStore) ReleaseForBooking(ctx context.Context, id, bookingID string) error {
	if f.releaseErr != nil {
		return f.releaseErr
	}
	return f.Store.ReleaseForBooking(ctx, id, bookingID)
}

var errBoom = errors.New("boom")

func TestHoldGenericStoreError(t *testing.T) {
	sat := nextSaturday(3)
	w := serve(failStore{Store: newMem(), holdErr: errBoom}, http.MethodPost, "/api/holds", holdBody(sat, sat.AddDays(1), false, ""))
	if w.Code != http.StatusServiceUnavailable || errCode(t, w) != "hold_unavailable" {
		t.Errorf("status %d body %s", w.Code, w.Body)
	}
}

func TestAvailabilityUsedError(t *testing.T) {
	d := nextSaturday(4)
	w := serve(failStore{Store: newMem(), usedErr: errBoom}, http.MethodGet, "/api/availability?from="+d.String()+"&to="+d.String(), "")
	if w.Code != http.StatusServiceUnavailable || errCode(t, w) != "availability_unavailable" {
		t.Errorf("status %d body %s", w.Code, w.Body)
	}
}

func TestAvailabilitySlotReadFailure(t *testing.T) {
	d := nextMonday(5)
	w := serve(failStore{Store: newMem(), slotErr: errBoom}, http.MethodGet, "/api/availability?from="+d.String()+"&to="+d.String(), "")
	wantStatus(t, w, http.StatusServiceUnavailable, "availability_unavailable")
	if strings.Contains(w.Body.String(), `"days"`) {
		t.Fatal("advertised unverified availability")
	}
}

func TestSweepErrorIsNotFatal(t *testing.T) {
	sat := nextSaturday(3)
	store := failStore{Store: newMem(), sweepErr: errBoom}
	if w := serve(store, http.MethodPost, "/api/holds", holdBody(sat, sat.AddDays(1), false, "")); w.Code != http.StatusCreated {
		t.Errorf("hold status %d body %s, want 201", w.Code, w.Body)
	}
	if out := getAvail(t, store, "from="+sat.String()+"&to="+sat.String()); len(out.Days) != 1 {
		t.Errorf("days = %d, want 1", len(out.Days))
	}
}

func TestHoldTwoWeekPlan(t *testing.T) {
	sat := nextSaturday(3)
	pick := sat.AddDays(14)
	body := strings.Replace(holdBody(sat, pick, false, ""), `"plan":"1w"`, `"plan":"2w"`, 1)
	body = strings.Replace(body, `"wke-1400"`, `"wke-1200"`, 1)
	mem := newMem()
	if w := serve(mem, http.MethodPost, "/api/holds", body); w.Code != http.StatusCreated {
		t.Fatalf("status = %d, body %s", w.Code, w.Body)
	}
	used, _ := mem.Used(context.Background(), sat, pick.AddDays(2))
	for _, day := range calendar.HeldDays(sat, pick, 1) {
		if used[day][stock.BigTotes] != 25 {
			t.Errorf("used on %s = %v, want the kit", day, used[day])
		}
	}
	if len(used) != 16 || len(used[pick.AddDays(2)]) != 0 {
		t.Errorf("counted days = %d, want 16 (drop through pickup + buffer)", len(used))
	}
}

func TestHoldPlanOmitted(t *testing.T) {
	sat := nextSaturday(3)
	body := strings.Replace(holdBody(sat, sat.AddDays(1), false, ""), `"plan":"1w",`, "", 1)
	if w := serve(newMem(), http.MethodPost, "/api/holds", body); w.Code != http.StatusCreated {
		t.Errorf("status = %d, body %s, want 201", w.Code, w.Body)
	}
}

func TestAvailabilityLooksPastTo(t *testing.T) {
	d := nextSaturday(4)
	mem := newMem()
	// Big totes are full on every day after d, all outside the queried range, so no pickup day can take the kit.
	if _, err := mem.Hold(context.Background(), stock.HoldReq{
		Days: calendar.HeldDays(d.AddDays(1), d.AddDays(16), 0), Need: stock.Need{stock.BigTotes: 30}, ExpiresAt: time.Now().Add(time.Hour),
	}); err != nil {
		t.Fatal(err)
	}
	day := getAvail(t, mem, "from="+d.String()+"&to="+d.String()).Days[0]
	if !day.Fits || day.Available || day.PickupFits {
		t.Errorf("day = %+v, want fits only", day)
	}
}

const unknownID = "0123456789abcdef0123456789abcdef"

func TestReleaseHold(t *testing.T) {
	sat := nextSaturday(3)
	mem := newMem()
	w := serve(mem, http.MethodPost, "/api/holds", holdBody(sat, sat.AddDays(1), false, ""))
	var out struct {
		HoldID string `json:"holdId"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil || out.HoldID == "" {
		t.Fatalf("hold: %d %s", w.Code, w.Body)
	}
	// Releasing twice gives 204 both times, and the stock is back after the first.
	for i := 0; i < 2; i++ {
		if w := serve(mem, http.MethodDelete, "/api/holds/"+out.HoldID, ""); w.Code != http.StatusNoContent || w.Body.Len() != 0 {
			t.Fatalf("release %d: status %d body %s", i, w.Code, w.Body)
		}
	}
	used, _ := mem.Used(context.Background(), sat, sat.AddDays(2))
	for day, c := range used {
		if c[stock.BigTotes] != 0 {
			t.Errorf("used on %s = %v, want 0 after release", day, c)
		}
	}
	if w := serve(mem, http.MethodDelete, "/api/holds/"+unknownID, ""); w.Code != http.StatusNoContent {
		t.Errorf("unknown id: status %d body %s, want 204", w.Code, w.Body)
	}
}

func TestReleaseHoldErrors(t *testing.T) {
	for _, id := range []string{"nope", "ABCDEF0123456789ABCDEF0123456789", unknownID + "0"} {
		w := serve(newMem(), http.MethodDelete, "/api/holds/"+id, "")
		if w.Code != http.StatusBadRequest || errCode(t, w) != "invalid_hold" {
			t.Errorf("%s: status %d body %s, want 400 invalid_hold", id, w.Code, w.Body)
		}
	}
	w := serve(failStore{Store: newMem(), releaseErr: errBoom}, http.MethodDelete, "/api/holds/"+unknownID, "")
	if w.Code != http.StatusServiceUnavailable || errCode(t, w) != "hold_unavailable" {
		t.Errorf("store error: status %d body %s", w.Code, w.Body)
	}
	w = serve(nil, http.MethodDelete, "/api/holds/"+unknownID, "")
	if w.Code != http.StatusServiceUnavailable || errCode(t, w) != "hold_unavailable" {
		t.Errorf("nil store: status %d body %s", w.Code, w.Body)
	}
}

func TestHoldRecordsTrip(t *testing.T) {
	sat := nextSaturday(3)
	mem := newMem()
	w := serve(mem, http.MethodPost, "/api/holds", holdBody(sat, sat.AddDays(1), false, ""))
	var out struct {
		HoldID string `json:"holdId"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	got, err := mem.Get(context.Background(), out.HoldID)
	if err != nil {
		t.Fatal(err)
	}
	want := stock.Trip{DropoffDate: sat, DropoffWindow: "wke-0800", PickupDate: sat.AddDays(1), PickupWindow: "wke-1400", Plan: "1w"}
	if got.Trip != want {
		t.Errorf("trip = %+v, want %+v", got.Trip, want)
	}
}
