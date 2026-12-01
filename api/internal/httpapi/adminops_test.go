package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/luke-king-0/ReadyBorrow/api/internal/blocks"
	"github.com/luke-king-0/ReadyBorrow/api/internal/bookings"
	"github.com/luke-king-0/ReadyBorrow/api/internal/calendar"
	"github.com/luke-king-0/ReadyBorrow/api/internal/config"
	"github.com/luke-king-0/ReadyBorrow/api/internal/pricing"
	"github.com/luke-king-0/ReadyBorrow/api/internal/stock"
)

// flakyStock fails the first ShortenTo or ReleaseConfirmed call, then works. A non-nil freeErr fails every ShortenTo, and
// ReleaseConfirmedForBooking follows failRelease like ReleaseConfirmed.
type flakyStock struct {
	stock.Store
	failFree, failRelease bool
	freeErr               error
}

func (f *flakyStock) ShortenTo(ctx context.Context, id string, lastHeld calendar.Date) error {
	if f.freeErr != nil {
		return f.freeErr
	}
	if f.failFree {
		f.failFree = false
		return errors.New("boom")
	}
	return f.Store.ShortenTo(ctx, id, lastHeld)
}

func (f *flakyStock) ReleaseConfirmed(ctx context.Context, id string) error {
	if f.failRelease {
		f.failRelease = false
		return errors.New("boom")
	}
	return f.Store.ReleaseConfirmed(ctx, id)
}

func (f *flakyStock) ReleaseConfirmedForBooking(ctx context.Context, id, bookingID string) error {
	if f.failRelease {
		f.failRelease = false
		return errors.New("boom")
	}
	return f.Store.ReleaseConfirmedForBooking(ctx, id, bookingID)
}

type opsEnv struct {
	*dayEnv
	stock  *stock.Memory
	flaky  *flakyStock
	blocks *blocks.Memory
}

func newOpsEnv(t *testing.T) *opsEnv {
	t.Helper()
	d := newDayEnv(t)
	m := newMem()
	d.store = bookings.NewMemoryWithStock(m)
	e := &opsEnv{dayEnv: d, stock: m, flaky: &flakyStock{Store: m}, blocks: blocks.NewMemory()}
	d.h = NewRouter(config.Config{}, nil, nil, nil, nil, e.flaky, nil, d.store, nil, nil, nil, WithAdmin(d.svc), WithBlocks(e.blocks))
	return e
}

var opsAddOns = pricing.AddOns{BigTotePacks: 1, DollyPacks: 1}

func opsNeed() stock.Need {
	return stock.NeedFor(stock.DefaultConfig(), pricing.DefaultConfig(), opsAddOns)
}

// seedOps makes a booking with a confirmed hold over drop..pick plus the buffer day, in the given status.
func (e *opsEnv) seedOps(t *testing.T, drop, pick calendar.Date, status string) (id, holdID string) {
	t.Helper()
	ctx := context.Background()
	hid, err := e.stock.Hold(ctx, stock.HoldReq{Days: calendar.HeldDays(drop, pick, 1), Need: opsNeed(), ExpiresAt: time.Now().Add(time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	review := status == bookings.StatusPendingReview
	st := status
	if review {
		st = bookings.StatusPendingPayment
	}
	id = e.seed(hid, st, func(b *bookings.Booking) {
		b.Trip.DropoffDate, b.Trip.PickupDate = drop, pick
		b.AddOns = opsAddOns
		if review {
			b.Status, b.Mode = bookings.StatusPendingReview, bookings.ModeSetup
		}
	})
	if err := e.stock.ConfirmForBooking(ctx, hid, id); err != nil {
		t.Fatal(err)
	}
	if review {
		if err := e.store.MarkCardSaved(ctx, id); err != nil {
			t.Fatal(err)
		}
	}
	return id, hid
}

func (e *opsEnv) act(id, action string, body any) *httptest.ResponseRecorder {
	if action == "delivered" && body == nil {
		b, _ := e.store.Get(context.Background(), id)
		body = map[string]any{"revision": b.Revision}
	}
	return e.do(adminReq{method: http.MethodPost, path: "/bookings/" + id + "/" + action, body: body, cookie: e.cookie})
}

func (e *opsEnv) used(t *testing.T, from, to calendar.Date) map[calendar.Date]map[string]int {
	t.Helper()
	u, err := e.stock.Used(context.Background(), from, to)
	if err != nil {
		t.Fatal(err)
	}
	return u
}

func (e *opsEnv) booking(t *testing.T, id string) bookings.Booking {
	t.Helper()
	b, err := e.store.Get(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestAdminOpsNeedASession(t *testing.T) {
	e := newOpsEnv(t)
	id, _ := e.seedOps(t, today().AddDays(3), today().AddDays(10), bookings.StatusConfirmed)
	for _, c := range []struct{ method, path string }{
		{http.MethodPost, "/bookings/" + id + "/delivered"},
		{http.MethodPost, "/bookings/" + id + "/collected"},
		{http.MethodPost, "/bookings/" + id + "/decline"},
		{http.MethodGet, "/blocks"},
		{http.MethodPost, "/blocks"},
		{http.MethodDelete, "/blocks/2026-12-05"},
	} {
		w := e.do(adminReq{method: c.method, path: c.path, body: map[string]string{}})
		wantStatus(t, w, http.StatusUnauthorized, "unauthorized")
		w = e.do(adminReq{method: c.method, path: c.path, body: map[string]string{}, cookie: "nope"})
		wantStatus(t, w, http.StatusUnauthorized, "unauthorized")
	}
	if e.booking(t, id).Status != bookings.StatusConfirmed {
		t.Error("an unauthenticated call changed the booking")
	}
}

func TestDeliveredTransitionsAndRefusals(t *testing.T) {
	e := newOpsEnv(t)
	drop, pick := today().AddDays(3), today().AddDays(10)
	id, _ := e.seedOps(t, drop, pick, bookings.StatusConfirmed)
	request := adminReq{method: http.MethodPost, path: "/bookings/" + id + "/delivered", cookie: e.cookie, body: map[string]int{}}
	wantStatus(t, e.do(request), http.StatusBadRequest, "revision_required")
	if b := e.booking(t, id); b.Status != bookings.StatusConfirmed || len(b.History) != 0 {
		t.Fatal("delivered without a revision changed the booking")
	}

	w := e.act(id, "delivered", nil)
	wantStatus(t, w, http.StatusOK, "")
	if w.Header().Get("Cache-Control") != "no-store" {
		t.Errorf("cache-control = %q", w.Header().Get("Cache-Control"))
	}
	if got := decode(t, w); got["status"] != "delivered" || got["id"] != id {
		t.Errorf("body = %v", got)
	}
	b := e.booking(t, id)
	if b.Status != bookings.StatusDelivered || len(b.History) != 1 || b.History[0].Action != "delivered" || b.History[0].At == "" {
		t.Errorf("booking = %+v", b)
	}
	items := scheduleFor(t, e.store, id)
	if len(items) != 2 || items[0].Status != bookings.StatusDelivered || items[1].Status != bookings.StatusDelivered {
		t.Errorf("schedule = %+v", items)
	}
	// The stop stays on the day view with its status.
	day := e.get("/day?date=" + drop.String())["stops"].([]any)
	if len(day) != 1 || day[0].(map[string]any)["status"] != "delivered" {
		t.Errorf("day = %+v", day)
	}

	wantStatus(t, e.act(id, "delivered", nil), http.StatusConflict, "wrong_status")
	if n := len(e.booking(t, id).History); n != 1 {
		t.Errorf("a refused action added history: %d", n)
	}
	review, _ := e.seedOps(t, drop.AddDays(20), pick.AddDays(20), bookings.StatusPendingReview)
	wantStatus(t, e.act(review, "delivered", nil), http.StatusConflict, "wrong_status")
	wantStatus(t, e.act("a0000000000000000000000000000fff", "delivered", nil), http.StatusNotFound, "not_found")
	wantStatus(t, e.act("not-an-id", "delivered", nil), http.StatusBadRequest, "invalid_booking")
}

func TestCollectedEarlyFreesLaterDaysButKeepsTheBufferDay(t *testing.T) {
	e := newOpsEnv(t)
	drop, pick := today().AddDays(-2), today().AddDays(5) // out since 2 days ago, planned back in 5
	id, hold := e.seedOps(t, drop, pick, bookings.StatusConfirmed)
	need := opsNeed()

	wantStatus(t, e.act(id, "collected", map[string]int{"bigTotes": 1, "smallTotes": 1, "dollies": 1}), http.StatusConflict, "wrong_status")
	if got := e.used(t, drop, pick.AddDays(1)); len(got) != 9 || got[pick.AddDays(1)][stock.BigTotes] != need[stock.BigTotes] {
		t.Fatalf("a refused collection touched stock: %v", got)
	}
	wantStatus(t, e.act(id, "delivered", nil), http.StatusOK, "")

	for _, bad := range []any{
		map[string]int{"bigTotes": -1, "smallTotes": 5, "dollies": 1},
		map[string]int{"bigTotes": 1000, "smallTotes": 5, "dollies": 1},
		map[string]int{"bigTotes": 1, "smallTotes": 5},
		map[string]any{"bigTotes": 1.5, "smallTotes": 5, "dollies": 1},
		map[string]any{"bigTotes": 1, "smallTotes": 5, "dollies": 1, "extra": 1},
	} {
		w := e.act(id, "collected", bad)
		if w.Code != http.StatusBadRequest {
			t.Errorf("%v: status %d %s", bad, w.Code, w.Body)
		}
	}
	if e.booking(t, id).Status != bookings.StatusDelivered {
		t.Fatal("a bad request changed the booking")
	}

	// 1 pack each: 20+packQty big out. Return one big tote fewer.
	big := need[stock.BigTotes] - 1
	w := e.act(id, "collected", map[string]int{"bigTotes": big, "smallTotes": need[stock.SmallTotes], "dollies": need[stock.Dollies]})
	wantStatus(t, w, http.StatusOK, "")
	got := decode(t, w)
	if got["status"] != "collected" || got["missingItems"] != true ||
		got["countsOut"].(map[string]any)["bigTotes"] != float64(need[stock.BigTotes]) ||
		got["countsReturned"].(map[string]any)["bigTotes"] != float64(big) {
		t.Errorf("body = %v", got)
	}
	b := e.booking(t, id)
	if b.Status != bookings.StatusCollected || !b.MissingItems || b.CountsOut == nil || b.CountsOut.BigTotes != need[stock.BigTotes] ||
		b.CountsReturned.BigTotes != big || len(b.History) != 2 || b.History[1].Action != "collected" ||
		b.History[1].Details.Counts == nil || b.History[1].Details.Counts.BigTotes != big {
		t.Errorf("booking = %+v", b)
	}

	// Days up to tomorrow (the buffer day after collection) stay held; everything later is free.
	used := e.used(t, drop, pick.AddDays(1))
	for d := drop; d <= pick.AddDays(1); d = d.AddDays(1) {
		want := 0
		if d <= today().AddDays(1) {
			want = need[stock.BigTotes]
		}
		if used[d][stock.BigTotes] != want || used[d][stock.Dollies] != need[stock.Dollies]*boolInt(want > 0) {
			t.Errorf("%s = %v, want big %d", d, used[d], want)
		}
	}
	info, _ := e.stock.Get(context.Background(), hold)
	if info.Status != stock.StatusConfirmed || info.EndsAt != today().AddDays(2).String()+"T00:00" {
		t.Errorf("hold = %+v", info)
	}

	// The stop stays on the schedule with its status; a repeat is refused and frees nothing more.
	if items := scheduleFor(t, e.store, id); len(items) != 2 || items[0].Status != bookings.StatusCollected {
		t.Errorf("schedule = %+v", items)
	}
	wantStatus(t, e.act(id, "collected", map[string]int{"bigTotes": 1, "smallTotes": 1, "dollies": 1}), http.StatusConflict, "wrong_status")
	if again := e.used(t, drop, pick.AddDays(1)); !sameUsed(again, used) {
		t.Errorf("a repeat changed stock: %v", again)
	}
	if err := e.stock.ShortenTo(context.Background(), hold, today().AddDays(1)); err != nil {
		t.Fatal(err)
	}
	// Freeing every day again, which includes already freed ones, only takes the days not freed yet.
	for d := drop; d <= pick.AddDays(1); d = d.AddDays(1) {
		if used[d][stock.BigTotes] != e.used(t, d, d)[d][stock.BigTotes] && d > today().AddDays(1) {
			t.Errorf("%s was freed twice", d)
		}
		if e.used(t, d, d)[d][stock.BigTotes] < 0 {
			t.Errorf("%s went negative", d)
		}
	}
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

func sameUsed(a, b map[calendar.Date]map[string]int) bool {
	for _, x := range []map[calendar.Date]map[string]int{a, b} {
		for d := range x {
			for _, ty := range stock.Types {
				if a[d][ty] != b[d][ty] {
					return false
				}
			}
		}
	}
	return true
}

func TestCollectedAllReturnedIsNotMissing(t *testing.T) {
	e := newOpsEnv(t)
	id, _ := e.seedOps(t, today().AddDays(-2), today().AddDays(5), bookings.StatusDelivered)
	need := opsNeed()
	// Extra returned (more than went out) is not missing.
	w := e.act(id, "collected", map[string]int{"bigTotes": need[stock.BigTotes] + 3, "smallTotes": need[stock.SmallTotes], "dollies": need[stock.Dollies]})
	wantStatus(t, w, http.StatusOK, "")
	if decode(t, w)["missingItems"] != false || e.booking(t, id).MissingItems {
		t.Errorf("flagged missing: %v", decode(t, w))
	}
	detail := e.get("/bookings/" + id) // detail carries the counts and the history
	if detail["missingItems"] != false || detail["countsOut"] == nil || len(detail["history"].([]any)) != 1 {
		t.Errorf("detail = %v", detail)
	}
}

func TestCollectedAfterThePlannedPickupFreesNothingExtra(t *testing.T) {
	e := newOpsEnv(t)
	drop, pick := today().AddDays(-9), today().AddDays(-2)
	id, _ := e.seedOps(t, drop, pick, bookings.StatusDelivered)
	before := e.used(t, drop, pick.AddDays(1))
	need := opsNeed()
	wantStatus(t, e.act(id, "collected", map[string]int{"bigTotes": need[stock.BigTotes], "smallTotes": need[stock.SmallTotes], "dollies": need[stock.Dollies]}), http.StatusOK, "")
	if after := e.used(t, drop, pick.AddDays(1)); !sameUsed(before, after) {
		t.Errorf("late collection changed stock: %v -> %v", before, after)
	}
}

func TestCollectedStockFailureLeavesDeliveredAndRetryWorks(t *testing.T) {
	e := newOpsEnv(t)
	drop, pick := today().AddDays(-2), today().AddDays(5)
	id, _ := e.seedOps(t, drop, pick, bookings.StatusDelivered)
	need := opsNeed()
	body := map[string]int{"bigTotes": need[stock.BigTotes], "smallTotes": need[stock.SmallTotes], "dollies": need[stock.Dollies]}
	e.flaky.failFree = true
	wantStatus(t, e.act(id, "collected", body), http.StatusServiceUnavailable, "hold_unavailable")
	if e.booking(t, id).Status != bookings.StatusDelivered {
		t.Fatal("status moved although stock was not freed")
	}
	wantStatus(t, e.act(id, "collected", body), http.StatusOK, "")
	if e.used(t, pick, pick)[pick][stock.BigTotes] != 0 {
		t.Error("stock not freed after retry")
	}
}

func TestDeclineReleasesAllStockAndDeletesTheSchedule(t *testing.T) {
	e := newOpsEnv(t)
	drop, pick := today().AddDays(10), today().AddDays(17)
	id, hold := e.seedOps(t, drop, pick, bookings.StatusPendingReview)
	other, _ := e.seedOps(t, drop.AddDays(20), pick.AddDays(20), bookings.StatusPendingReview) // another booking keeps its units
	if got := scheduleFor(t, e.store, id); len(got) != 2 || got[0].Status != bookings.StatusPendingReview {
		t.Fatalf("schedule = %+v", got)
	}
	need := opsNeed()

	w := e.act(id, "decline", map[string]string{"reason": "  Out of area  "})
	wantStatus(t, w, http.StatusOK, "")
	if got := decode(t, w); got["status"] != "declined" {
		t.Errorf("body = %v", got)
	}
	b := e.booking(t, id)
	if b.Status != bookings.StatusDeclined || len(b.History) != 1 || b.History[0].Action != "declined" || b.History[0].Details.Reason != "Out of area" {
		t.Errorf("booking = %+v", b)
	}
	if got := scheduleFor(t, e.store, id); len(got) != 0 {
		t.Errorf("schedule after decline = %+v", got)
	}
	if got := scheduleFor(t, e.store, other); len(got) != 2 {
		t.Errorf("another booking's schedule = %+v", got)
	}
	info, _ := e.stock.Get(context.Background(), hold)
	if info.Status != stock.StatusReleased {
		t.Errorf("hold = %+v", info)
	}
	for d, m := range e.used(t, drop, pick.AddDays(1)) {
		if m[stock.BigTotes] != 0 || m[stock.SmallTotes] != 0 || m[stock.Dollies] != 0 {
			t.Errorf("%s = %v, want zero", d, m)
		}
	}
	for d, m := range e.used(t, drop.AddDays(20), pick.AddDays(21)) {
		if m[stock.BigTotes] != need[stock.BigTotes] || m[stock.SmallTotes] != need[stock.SmallTotes] || m[stock.Dollies] != need[stock.Dollies] {
			t.Errorf("%s = %v, want exactly the other booking's units", d, m)
		}
	}

	// A repeat finishes any release but adds no history and moves no more stock.
	wantStatus(t, e.act(id, "decline", nil), http.StatusOK, "")
	if n := len(e.booking(t, id).History); n != 1 {
		t.Errorf("history = %d", n)
	}
	if m := e.used(t, drop, drop)[drop]; m[stock.BigTotes] != 0 {
		t.Errorf("repeat changed stock: %v", m)
	}
	if m := e.used(t, drop.AddDays(20), drop.AddDays(20))[drop.AddDays(20)]; m[stock.BigTotes] != need[stock.BigTotes] {
		t.Errorf("repeat touched another booking: %v", m)
	}
	// Not from other statuses.
	conf, _ := e.seedOps(t, drop.AddDays(40), pick.AddDays(40), bookings.StatusConfirmed)
	wantStatus(t, e.act(conf, "decline", nil), http.StatusConflict, "wrong_status")
	wantStatus(t, e.act("a0000000000000000000000000000fff", "decline", nil), http.StatusNotFound, "not_found")
	wantStatus(t, e.act(other, "decline", map[string]string{"reason": strings.Repeat("x", 501)}), http.StatusBadRequest, "invalid_reason")
}

func TestDeclineReleaseFailureIsRepairedByRepeating(t *testing.T) {
	e := newOpsEnv(t)
	drop, pick := today().AddDays(10), today().AddDays(17)
	id, hold := e.seedOps(t, drop, pick, bookings.StatusPendingReview)
	e.flaky.failRelease = true
	wantStatus(t, e.act(id, "decline", nil), http.StatusServiceUnavailable, "hold_unavailable")
	if e.booking(t, id).Status != bookings.StatusDeclined {
		t.Fatal("status should already be declined")
	}
	wantStatus(t, e.act(id, "decline", nil), http.StatusOK, "")
	if info, _ := e.stock.Get(context.Background(), hold); info.Status != stock.StatusReleased {
		t.Errorf("hold = %+v", info)
	}
	if got := e.used(t, drop, pick.AddDays(1)); !sameUsed(got, map[calendar.Date]map[string]int{}) {
		t.Errorf("stock left: %v", got)
	}
	if n := len(e.booking(t, id).History); n != 1 {
		t.Errorf("history = %d", n)
	}
}

func TestLateWebhookNeverMovesAFulfilledOrDeclinedBooking(t *testing.T) {
	e := newWebhookEnv()
	id, _ := e.book(t, "near")
	e.event("evt_1", "checkout.session.completed", id)
	e.hook("{}")
	ctx := context.Background()
	if err := e.bookings.Apply(ctx, id, bookings.Transition{From: bookings.StatusConfirmed, To: bookings.StatusDelivered, Entry: bookings.HistoryEntry{Action: "delivered"}}); err != nil {
		t.Fatal(err)
	}
	e.event("evt_2", "checkout.session.completed", id)
	if w := e.hook("{}"); w.Code != http.StatusOK {
		t.Fatalf("status = %d", w.Code)
	}
	e.event("evt_3", "checkout.session.expired", id)
	e.hook("{}")
	if got := e.booking(t, id).Status; got != bookings.StatusDelivered {
		t.Errorf("status = %s", got)
	}
}

func TestBlocksCRUDAndExistingStops(t *testing.T) {
	e := newOpsEnv(t)
	day := today().AddDays(6)
	id, _ := e.seedOps(t, day, today().AddDays(13), bookings.StatusConfirmed)

	w := e.do(adminReq{method: http.MethodPost, path: "/blocks", cookie: e.cookie, body: map[string]string{"date": day.String(), "reason": " Family event "}})
	wantStatus(t, w, http.StatusCreated, "")
	if w.Header().Get("Cache-Control") != "no-store" {
		t.Error("not no-store")
	}
	got := decode(t, w)
	blk := got["block"].(map[string]any)
	stops := got["existingStops"].([]any)
	if blk["date"] != day.String() || blk["reason"] != "Family event" || len(stops) != 1 || stops[0].(map[string]any)["bookingId"] != id ||
		stops[0].(map[string]any)["customerPhone"] != "5135550100" {
		t.Errorf("body = %v", got)
	}
	// The same shape /day returns.
	dayStops := e.get("/day?date=" + day.String())["stops"].([]any)
	if len(dayStops) != 1 || dayStops[0].(map[string]any)["windowLabel"] != stops[0].(map[string]any)["windowLabel"] {
		t.Errorf("day = %v", dayStops)
	}
	// An empty day returns an empty list, not null.
	w = e.do(adminReq{method: http.MethodPost, path: "/blocks", cookie: e.cookie, body: map[string]string{"date": today().AddDays(30).String()}})
	wantStatus(t, w, http.StatusCreated, "")
	if s, ok := decode(t, w)["existingStops"].([]any); !ok || len(s) != 0 {
		t.Errorf("existingStops = %v", decode(t, w)["existingStops"])
	}

	list := e.get("/blocks")
	if bl := list["blocks"].([]any); len(bl) != 2 || bl[0].(map[string]any)["date"] != day.String() || list["from"] != today().String() ||
		list["to"] != today().AddDays(89).String() {
		t.Errorf("list = %v", list)
	}
	if bl := e.get("/blocks?from=" + today().AddDays(20).String() + "&to=" + today().AddDays(40).String())["blocks"].([]any); len(bl) != 1 {
		t.Errorf("ranged list = %v", bl)
	}

	wantStatus(t, e.do(adminReq{method: http.MethodDelete, path: "/blocks/" + day.String(), cookie: e.cookie}), http.StatusNoContent, "")
	wantStatus(t, e.do(adminReq{method: http.MethodDelete, path: "/blocks/" + day.String(), cookie: e.cookie}), http.StatusNoContent, "")
	if bl := e.get("/blocks")["blocks"].([]any); len(bl) != 1 {
		t.Errorf("after delete = %v", bl)
	}
	// The booking is untouched.
	if e.booking(t, id).Status != bookings.StatusConfirmed {
		t.Error("a block changed a booking")
	}
}

func TestBlocksValidation(t *testing.T) {
	e := newOpsEnv(t)
	post := func(body any) *httptest.ResponseRecorder {
		return e.do(adminReq{method: http.MethodPost, path: "/blocks", cookie: e.cookie, body: body})
	}
	wantStatus(t, post(map[string]string{"date": "nope"}), http.StatusBadRequest, "invalid_date")
	wantStatus(t, post(map[string]string{"date": ""}), http.StatusBadRequest, "invalid_date")
	wantStatus(t, post(map[string]string{"date": today().AddDays(-1).String()}), http.StatusBadRequest, "invalid_date")
	wantStatus(t, post(map[string]string{"date": today().String(), "reason": strings.Repeat("é", 501)}), http.StatusBadRequest, "invalid_reason")
	wantStatus(t, post(map[string]any{"date": today().String(), "x": 1}), http.StatusBadRequest, "invalid_json")
	wantStatus(t, post(map[string]string{"date": today().String(), "reason": strings.Repeat("é", 500)}), http.StatusCreated, "")
	wantStatus(t, e.do(adminReq{method: http.MethodDelete, path: "/blocks/nope", cookie: e.cookie}), http.StatusBadRequest, "invalid_date")
	wantStatus(t, e.do(adminReq{method: http.MethodGet, path: "/blocks?from=2026-01-01&to=2028-01-01", cookie: e.cookie}), http.StatusBadRequest, "invalid_range")
	wantStatus(t, e.do(adminReq{method: http.MethodGet, path: "/blocks?from=2026-02-01&to=2026-01-01", cookie: e.cookie}), http.StatusBadRequest, "invalid_range")
	wantStatus(t, e.do(adminReq{method: http.MethodGet, path: "/blocks?from=x", cookie: e.cookie}), http.StatusBadRequest, "invalid_date")

	// Without a blocks store the routes answer 503.
	e.h = NewRouter(config.Config{}, nil, nil, nil, nil, nil, nil, e.store, nil, nil, nil, WithAdmin(e.svc))
	wantStatus(t, e.do(adminReq{method: http.MethodGet, path: "/blocks", cookie: e.cookie}), http.StatusServiceUnavailable, "blocks_unavailable")
}

// blocksRouter is the public router with a blocks store.
func blocksRouter(st stock.Store, blk blocks.Store) http.Handler {
	return NewRouter(config.Config{}, nil, nil, nil, nil, st, nil, nil, nil, nil, nil, WithBlocks(blk))
}

func TestAvailabilityMarksBlockedDays(t *testing.T) {
	st, blk := newMem(), blocks.NewMemory()
	sat := nextSaturday(3)
	_, _ = blk.Put(context.Background(), blocks.Block{Date: sat})
	w := httptest.NewRecorder()
	blocksRouter(st, blk).ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/availability?from="+sat.AddDays(-1).String()+"&to="+sat.AddDays(1).String(), nil))
	if w.Code != http.StatusOK {
		t.Fatalf("status %d %s", w.Code, w.Body)
	}
	var out struct {
		Days []struct {
			Date                                 string
			Available, Fits, PickupFits, Blocked bool
			Windows                              []any
		}
	}
	if err := decodeInto(w, &out); err != nil {
		t.Fatal(err)
	}
	for _, d := range out.Days {
		if d.Date == sat.String() {
			if !d.Blocked || d.Available || d.PickupFits || !d.Fits {
				t.Errorf("blocked day = %+v", d)
			}
		} else if d.Blocked || d.PickupFits != true {
			t.Errorf("other day = %+v", d)
		}
	}
	// Without blocks the day is available as before.
	w = httptest.NewRecorder()
	blocksRouter(st, nil).ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/availability?from="+sat.String()+"&to="+sat.String(), nil))
	_ = decodeInto(w, &out)
	if len(out.Days) != 1 || !out.Days[0].Available || out.Days[0].Blocked {
		t.Errorf("unblocked = %+v", out.Days)
	}
}

type countingBlocks struct {
	blocks.Store
	lists int
}

func (c *countingBlocks) List(ctx context.Context, from, to calendar.Date) ([]blocks.Block, error) {
	c.lists++
	return c.Store.List(ctx, from, to)
}

func TestAvailabilityReadsBlocksWithOneQuery(t *testing.T) {
	cb := &countingBlocks{Store: blocks.NewMemory()}
	w := httptest.NewRecorder()
	blocksRouter(newMem(), cb).ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/availability?from="+today().AddDays(3).String()+"&to="+today().AddDays(40).String(), nil))
	if w.Code != http.StatusOK || cb.lists != 1 {
		t.Errorf("status %d, lists %d", w.Code, cb.lists)
	}
}

func TestHoldsRefuseBlockedDropoffAndPickupBeforeAnyStockWrite(t *testing.T) {
	blk := blocks.NewMemory()
	st := &countingStore{Store: newMem()}
	drop := nextSaturday(3)
	pick := drop.AddDays(14)
	post := func() *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		body := strings.Replace(holdBody(drop, pick, ""), `"plan":"1w"`, `"plan":"2w"`, 1)
		body = strings.Replace(body, `"sun-pm"`, `"sat-pm"`, 1)
		r := httptest.NewRequest(http.MethodPost, "/api/holds", strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		blocksRouter(st, blk).ServeHTTP(w, r)
		return w
	}
	for _, blocked := range []calendar.Date{drop, pick} {
		_, _ = blk.Put(context.Background(), blocks.Block{Date: blocked})
		w := post()
		wantStatus(t, w, http.StatusConflict, "date_blocked")
		if used, _ := st.Used(context.Background(), drop, pick.AddDays(2)); len(used) != 0 {
			t.Errorf("stock written for a blocked %s: %v", blocked, used)
		}
		if st.sweeps.Load() != 0 {
			t.Error("the sweep ran before the block check")
		}
		_ = blk.Delete(context.Background(), blocked)
	}
	// A blocked day in the middle of the stay does not stop the hold.
	_, _ = blk.Put(context.Background(), blocks.Block{Date: drop.AddDays(3)})
	wantStatus(t, post(), http.StatusCreated, "")
}

func decodeInto(w *httptest.ResponseRecorder, v any) error {
	return json.Unmarshal(w.Body.Bytes(), v)
}

func TestAvailabilityNeedsSomeFreePickupDayInThePlanRange(t *testing.T) {
	st, blk := newMem(), blocks.NewMemory()
	d := nextSaturday(4)
	get := func() (avail, blocked bool) {
		w := httptest.NewRecorder()
		blocksRouter(st, blk).ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/availability?from="+d.String()+"&to="+d.String(), nil))
		var out struct {
			Days []struct{ Available, Blocked bool }
		}
		if err := decodeInto(w, &out); err != nil || len(out.Days) != 1 {
			t.Fatalf("body %s: %v", w.Body, err)
		}
		return out.Days[0].Available, out.Days[0].Blocked
	}
	put := func(day calendar.Date) { _, _ = blk.Put(context.Background(), blocks.Block{Date: day}) }
	if a, _ := get(); !a {
		t.Fatal("unblocked day should be available")
	}
	// The first pickup days (Sunday d+1, and Saturday d+7) are blocked, a later one is free.
	put(d.AddDays(1))
	if a, _ := get(); !a {
		t.Error("a blocked earliest pickup with a later free one should stay available")
	}
	// Every weekend pickup day in the longest plan range is blocked (weekdays stay unblocked).
	for _, off := range []int{1, 7, 8, 14} {
		put(d.AddDays(off))
	}
	if a, bl := get(); a || bl {
		t.Errorf("all pickups blocked: available %v blocked %v", a, bl)
	}
	_ = blk.Delete(context.Background(), d.AddDays(14))
	if a, _ := get(); !a {
		t.Error("one free pickup day at the end of the range should make the day available")
	}

	// Near HorizonDays: a drop-off whose earliest weekend pickup (d+MinDays=d+3+) passes horizonEnd is unavailable.
	horizon := today().AddDays(calendar.DefaultConfig().HorizonDays)
	lastWeekend := horizon
	for len(calendar.DefaultConfig().WindowsOn(lastWeekend)) == 0 {
		lastWeekend = lastWeekend.AddDays(-1)
	}
	w := httptest.NewRecorder()
	blocksRouter(st, blk).ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/availability?from="+lastWeekend.String()+"&to="+lastWeekend.String(), nil))
	var out struct {
		Days []struct{ Available bool }
	}
	if err := decodeInto(w, &out); err != nil || len(out.Days) != 1 || out.Days[0].Available {
		t.Errorf("lastWeekend %s = %d %s (%+v)", lastWeekend, w.Code, w.Body, out)
	}
}

func TestDeclineWithAPendingHoldReleasesIt(t *testing.T) {
	e := newOpsEnv(t)
	drop, pick := today().AddDays(10), today().AddDays(17)
	ctx := context.Background()
	hid, err := e.stock.Hold(ctx, stock.HoldReq{Days: calendar.HeldDays(drop, pick, 1), Need: opsNeed(), ExpiresAt: time.Now().Add(time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	id := e.seed(hid, bookings.StatusPendingPayment, func(b *bookings.Booking) {
		b.Trip.DropoffDate, b.Trip.PickupDate, b.AddOns = drop, pick, opsAddOns
		b.Status, b.Mode = bookings.StatusPendingReview, bookings.ModeSetup
	})
	_ = e.store.MarkCardSaved(ctx, id)
	for range 2 { // and a repeat
		wantStatus(t, e.act(id, "decline", nil), http.StatusOK, "")
	}
	if info, _ := e.stock.Get(ctx, hid); info.Status != stock.StatusReleased {
		t.Errorf("hold = %+v", info)
	}
	if !sameUsed(e.used(t, drop, pick.AddDays(1)), nil) {
		t.Errorf("stock left: %v", e.used(t, drop, pick.AddDays(1)))
	}
	if b := e.booking(t, id); b.Status != bookings.StatusDeclined || len(b.History) != 1 {
		t.Errorf("booking = %+v", b)
	}
	if got := scheduleFor(t, e.store, id); len(got) != 0 {
		t.Errorf("schedule = %+v", got)
	}
}

type failSchedule struct{ bookings.Store }

func (failSchedule) Schedule(context.Context, calendar.Date, calendar.Date) ([]bookings.ScheduleItem, error) {
	return nil, errors.New("boom")
}

func TestBlockAddSurvivesAFailedStopsRead(t *testing.T) {
	e := newOpsEnv(t)
	day := today().AddDays(6)
	e.h = NewRouter(config.Config{}, nil, nil, nil, nil, e.flaky, nil, failSchedule{e.store}, nil, nil, nil, WithAdmin(e.svc), WithBlocks(e.blocks))
	w := e.do(adminReq{method: http.MethodPost, path: "/blocks", cookie: e.cookie, body: map[string]string{"date": day.String(), "reason": "A"}})
	wantStatus(t, w, http.StatusCreated, "")
	got := decode(t, w)
	if v, present := got["existingStops"]; !present || v != nil || got["stopsUnavailable"] != true || got["block"].(map[string]any)["date"] != day.String() {
		t.Errorf("body = %v", got)
	}
	if bl, _ := e.blocks.List(context.Background(), day, day); len(bl) != 1 {
		t.Error("the block was not saved")
	}
}

func TestReblockKeepsCreatedAtAndChangesTheReason(t *testing.T) {
	e := newOpsEnv(t)
	day := today().AddDays(6)
	n := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	e.blocks.Now = func() time.Time { return n }
	post := func(reason string) map[string]any {
		w := e.do(adminReq{method: http.MethodPost, path: "/blocks", cookie: e.cookie, body: map[string]string{"date": day.String(), "reason": reason}})
		wantStatus(t, w, http.StatusCreated, "")
		return decode(t, w)["block"].(map[string]any)
	}
	first := post("A")
	e.blocks.Now = func() time.Time { return n.Add(48 * time.Hour) }
	second := post("B")
	if second["createdAt"] != first["createdAt"] || second["reason"] != "B" {
		t.Errorf("first %v second %v", first, second)
	}
}

func TestCollectedAllowsMissingOrReleasedHold(t *testing.T) {
	need := opsNeed()
	body := map[string]int{"bigTotes": need[stock.BigTotes], "smallTotes": need[stock.SmallTotes], "dollies": need[stock.Dollies]}

	t.Run("missing hold", func(t *testing.T) {
		e := newOpsEnv(t)
		id, _ := e.seedOps(t, today().AddDays(-2), today().AddDays(5), bookings.StatusDelivered)
		// A router over stock that never held it: the booking's hold is missing there.
		e.h = NewRouter(config.Config{}, nil, nil, nil, nil, newMem(), nil, e.store, nil, nil, nil, WithAdmin(e.svc), WithBlocks(e.blocks))
		wantStatus(t, e.act(id, "collected", body), http.StatusOK, "")
		if e.booking(t, id).Status != bookings.StatusCollected {
			t.Errorf("status = %s", e.booking(t, id).Status)
		}
	})

	t.Run("already released hold", func(t *testing.T) {
		e := newOpsEnv(t)
		drop, pick := today().AddDays(-2), today().AddDays(5)
		id, hid := e.seedOps(t, drop, pick, bookings.StatusDelivered)
		if err := e.stock.ReleaseConfirmedForBooking(context.Background(), hid, id); err != nil {
			t.Fatal(err)
		}
		wantStatus(t, e.act(id, "collected", body), http.StatusOK, "")
		if e.booking(t, id).Status != bookings.StatusCollected {
			t.Errorf("status = %s", e.booking(t, id).Status)
		}
	})
}

type failBlocks struct{ blocks.Store }

func (failBlocks) List(context.Context, calendar.Date, calendar.Date) ([]blocks.Block, error) {
	return nil, errors.New("ddb down")
}

func TestBlocksReadFailureFailsClosed(t *testing.T) {
	st := &countingStore{Store: newMem()}
	r := blocksRouter(st, failBlocks{})
	sat := nextSaturday(3)

	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/availability?from="+sat.String()+"&to="+sat.String(), nil))
	wantStatus(t, w, http.StatusServiceUnavailable, "availability_unavailable")

	w = httptest.NewRecorder()
	body := strings.Replace(holdBody(sat, sat.AddDays(7), ""), `"sun-pm"`, `"sat-pm"`, 1)
	req := httptest.NewRequest(http.MethodPost, "/api/holds", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	r.ServeHTTP(w, req)
	wantStatus(t, w, http.StatusServiceUnavailable, "hold_unavailable")
	if used, _ := st.Used(context.Background(), sat, sat.AddDays(9)); len(used) != 0 {
		t.Errorf("stock written on block read failure: %v", used)
	}
}

// A conflicted write is a failure the owner can retry, never a silent 200.
func TestAdminActionWriteConflictIsNotSuccess(t *testing.T) {
	e := newOpsEnv(t)
	id, _ := e.seedOps(t, today().AddDays(3), today().AddDays(10), bookings.StatusConfirmed)
	e.h = NewRouter(config.Config{}, nil, nil, nil, nil, e.flaky, nil, applyConflict{Store: e.store}, nil, nil, nil, WithAdmin(e.svc), WithBlocks(e.blocks))
	w := e.act(id, "delivered", nil)
	if w.Code != http.StatusServiceUnavailable && w.Code != http.StatusConflict {
		t.Fatalf("status = %d, body %s", w.Code, w.Body)
	}
	if got := e.booking(t, id).Status; got != bookings.StatusConfirmed {
		t.Errorf("status = %q", got)
	}
}
