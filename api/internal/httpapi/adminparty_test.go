package httpapi

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/luke-king-0/ReadyBorrow/api/internal/bookings"
	"github.com/luke-king-0/ReadyBorrow/api/internal/calendar"
	"github.com/luke-king-0/ReadyBorrow/api/internal/stock"
)

var partyItems = map[string]int{"chairs": 24, "tables6": 4, "coolers": 1}

// seedParty is seedOps for a party booking: the hold is a tote hold (the admin code only shortens it), and the booking
// carries the party's items and no tote add-ons.
func (e *opsEnv) seedParty(t *testing.T, drop, pick calendar.Date, status string) string {
	t.Helper()
	ctx := context.Background()
	hid, err := e.stock.Hold(ctx, stock.HoldReq{Days: calendar.HeldDays(drop, pick, 1), Need: opsNeed(), ExpiresAt: time.Now().Add(time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	id := e.seed(hid, status, func(b *bookings.Booking) {
		b.Trip.DropoffDate, b.Trip.PickupDate = drop, pick
		b.Product, b.Items = "party", map[string]int{"chairs": 24, "tables6": 4, "coolers": 1}
	})
	if err := e.stock.ConfirmForBooking(ctx, hid, id); err != nil {
		t.Fatal(err)
	}
	return id
}

func TestPartyDeliveredNeedsTheItemCounts(t *testing.T) {
	e := newOpsEnv(t)
	id := e.seedParty(t, today().AddDays(3), today().AddDays(5), bookings.StatusConfirmed)
	rev := e.booking(t, id).Revision
	for _, bad := range []any{
		map[string]any{"revision": rev},
		map[string]any{"revision": rev, "items": map[string]int{"chairs": 24, "tables6": 4}},
		map[string]any{"revision": rev, "items": map[string]int{"chairs": 24, "tables6": 4, "coolers": -1}},
		map[string]any{"revision": rev, "items": map[string]int{"bigTotes": 1, "smallTotes": 1, "dollies": 1}},
		map[string]any{"revision": rev, "items": map[string]int{"chairs": 24, "tables6": 4, "coolers": 1, "extra": 1}},
	} {
		wantStatus(t, e.act(id, "delivered", bad), http.StatusBadRequest, "invalid_counts")
	}
	if b := e.booking(t, id); b.Status != bookings.StatusConfirmed || len(b.History) != 0 || b.CountsOut != nil {
		t.Fatalf("a refused delivery changed the booking: %+v", b)
	}

	w := e.act(id, "delivered", map[string]any{"revision": rev, "items": map[string]int{"chairs": 22, "tables6": 4, "coolers": 1}})
	wantStatus(t, w, http.StatusOK, "")
	if got := decode(t, w); got["shortDelivery"] != true || got["countsOut"].(map[string]any)["chairs"] != float64(22) {
		t.Errorf("body = %v", got)
	}
	b := e.booking(t, id)
	if b.Status != bookings.StatusDelivered || b.CountsOut == nil || (*b.CountsOut)["chairs"] != 22 ||
		len(b.History) != 1 || (*b.History[0].Details.Counts)["chairs"] != 22 {
		t.Errorf("booking = %+v", b)
	}
}

func TestPartyDeliveredInFullIsNotShort(t *testing.T) {
	e := newOpsEnv(t)
	id := e.seedParty(t, today().AddDays(3), today().AddDays(5), bookings.StatusConfirmed)
	w := e.act(id, "delivered", map[string]any{"revision": e.booking(t, id).Revision, "items": partyItems})
	wantStatus(t, w, http.StatusOK, "")
	if got := decode(t, w); got["shortDelivery"] != false {
		t.Errorf("shortDelivery = %v", got["shortDelivery"])
	}
}

func TestToteDeliveredRefusesItemCounts(t *testing.T) {
	e := newOpsEnv(t)
	id, _ := e.seedOps(t, today().AddDays(3), today().AddDays(10), bookings.StatusConfirmed)
	w := e.act(id, "delivered", map[string]any{"revision": e.booking(t, id).Revision, "items": partyItems})
	wantStatus(t, w, http.StatusBadRequest, "invalid_counts")
	if e.booking(t, id).Status != bookings.StatusConfirmed {
		t.Error("a refused delivery changed the booking")
	}
}

func TestPartyCollectedComparesWithWhatWasLeft(t *testing.T) {
	e := newOpsEnv(t)
	id := e.seedParty(t, today().AddDays(-1), today().AddDays(1), bookings.StatusConfirmed)
	wantStatus(t, e.act(id, "delivered", map[string]any{"revision": e.booking(t, id).Revision, "items": map[string]int{"chairs": 22, "tables6": 4, "coolers": 1}}), http.StatusOK, "")

	// Tote counts are not a party's counts.
	wantStatus(t, e.act(id, "collected", map[string]int{"bigTotes": 1, "smallTotes": 1, "dollies": 1}), http.StatusBadRequest, "invalid_counts")
	wantStatus(t, e.act(id, "collected", map[string]int{"chairs": 22, "tables6": 4}), http.StatusBadRequest, "invalid_counts")
	if e.booking(t, id).Status != bookings.StatusDelivered {
		t.Fatal("a bad request changed the booking")
	}

	// 22 chairs were left (2 short at delivery), so 22 back is nothing missing.
	w := e.act(id, "collected", map[string]int{"chairs": 22, "tables6": 4, "coolers": 1})
	wantStatus(t, w, http.StatusOK, "")
	if got := decode(t, w); got["missingItems"] != false || got["countsOut"].(map[string]any)["chairs"] != float64(22) {
		t.Errorf("body = %v", got)
	}
	b := e.booking(t, id)
	if b.Status != bookings.StatusCollected || b.MissingItems || (*b.CountsReturned)["tables6"] != 4 {
		t.Errorf("booking = %+v", b)
	}
}

func TestPartyCollectedFlagsMissingItems(t *testing.T) {
	e := newOpsEnv(t)
	id := e.seedParty(t, today().AddDays(-1), today().AddDays(1), bookings.StatusConfirmed)
	wantStatus(t, e.act(id, "delivered", map[string]any{"revision": e.booking(t, id).Revision, "items": partyItems}), http.StatusOK, "")
	w := e.act(id, "collected", map[string]int{"chairs": 24, "tables6": 3, "coolers": 1})
	wantStatus(t, w, http.StatusOK, "")
	if got := decode(t, w); got["missingItems"] != true {
		t.Errorf("body = %v", got)
	}
	if b := e.booking(t, id); !b.MissingItems || b.Status != bookings.StatusCollected {
		t.Errorf("booking = %+v", b)
	}
}

func TestPartyCollectedWithoutDeliveryCountsUsesTheOrder(t *testing.T) {
	e := newOpsEnv(t)
	// A booking that went out before counts were taken at delivery: the order is what went out.
	id := e.seedParty(t, today().AddDays(-1), today().AddDays(1), bookings.StatusDelivered)
	w := e.act(id, "collected", map[string]int{"chairs": 23, "tables6": 4, "coolers": 1})
	wantStatus(t, w, http.StatusOK, "")
	if got := decode(t, w); got["missingItems"] != true || got["countsOut"].(map[string]any)["chairs"] != float64(24) {
		t.Errorf("body = %v", got)
	}
}

func TestPartyBookingViewsCarryItemsAndNoTotePacks(t *testing.T) {
	e := newOpsEnv(t)
	drop := today().AddDays(3)
	id := e.seedParty(t, drop, today().AddDays(5), bookings.StatusConfirmed)

	stops := e.get("/day?date=" + drop.String())["stops"].([]any)
	if len(stops) != 1 {
		t.Fatalf("stops = %v", stops)
	}
	st := stops[0].(map[string]any)
	if st["product"] != "party" || st["items"].(map[string]any)["chairs"] != float64(24) || st["packs"].(map[string]any)["bigTotes"] != float64(0) {
		t.Errorf("stop = %v", st)
	}

	detail := e.get("/bookings/" + id)
	if detail["product"] != "party" || detail["items"].(map[string]any)["coolers"] != float64(1) || detail["packs"].(map[string]any)["bigTotes"] != float64(0) {
		t.Errorf("detail = %v", detail)
	}

	// A tote booking has neither key and keeps its kit counts.
	toteID, _ := e.seedOps(t, drop.AddDays(10), drop.AddDays(17), bookings.StatusConfirmed)
	tote := e.get("/bookings/" + toteID)
	if _, ok := tote["product"]; ok {
		t.Errorf("tote detail has a product: %v", tote["product"])
	}
	if _, ok := tote["items"]; ok {
		t.Error("tote detail has items")
	}
	if tote["packs"].(map[string]any)["bigTotes"] == float64(0) {
		t.Errorf("tote packs = %v", tote["packs"])
	}
}

func TestPublicBookingStatusNamesAPartyRental(t *testing.T) {
	e := newOpsEnv(t)
	partyID := e.seedParty(t, today().AddDays(3), today().AddDays(5), bookings.StatusConfirmed)
	toteID, _ := e.seedOps(t, today().AddDays(10), today().AddDays(17), bookings.StatusConfirmed)
	get := func(id string) map[string]any {
		w := httptest.NewRecorder()
		e.h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/bookings/"+id, nil))
		wantStatus(t, w, http.StatusOK, "")
		return decode(t, w)
	}
	party := get(partyID)
	if party["product"] != "party" || party["items"].(map[string]any)["tables6"] != float64(4) {
		t.Errorf("party status = %v", party)
	}
	tote := get(toteID)
	if _, ok := tote["product"]; ok {
		t.Errorf("tote status has product: %v", tote)
	}
	if _, ok := tote["items"]; ok {
		t.Errorf("tote status has items: %v", tote)
	}
}
