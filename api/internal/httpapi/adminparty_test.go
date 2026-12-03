package httpapi

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/luke-king-0/Daywagon/api/internal/bookings"
	"github.com/luke-king-0/Daywagon/api/internal/calendar"
	"github.com/luke-king-0/Daywagon/api/internal/config"
	"github.com/luke-king-0/Daywagon/api/internal/payments"
	"github.com/luke-king-0/Daywagon/api/internal/stock"
)

var partyItems = map[string]int{"chairs": 24, "tables6": 4, "coolers": 1, "fourInARow": 1, "stackingBlocks": 0}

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
		b.Product, b.Items = "party", partyItems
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
		map[string]any{"revision": rev, "items": map[string]int{"chairs": 24, "tables6": 4, "coolers": -1, "fourInARow": 0, "stackingBlocks": 0}},
		map[string]any{"revision": rev, "items": map[string]int{"bigTotes": 1, "smallTotes": 1, "dollies": 1}},
		map[string]any{"revision": rev, "items": map[string]int{"chairs": 24, "tables6": 4, "coolers": 1, "fourInARow": 0, "extra": 1}},
	} {
		wantStatus(t, e.act(id, "delivered", bad), http.StatusBadRequest, "invalid_counts")
	}
	if b := e.booking(t, id); b.Status != bookings.StatusConfirmed || len(b.History) != 0 || b.CountsOut != nil {
		t.Fatalf("a refused delivery changed the booking: %+v", b)
	}

	w := e.act(id, "delivered", map[string]any{"revision": rev, "items": map[string]int{"chairs": 22, "tables6": 4, "coolers": 1, "fourInARow": 1, "stackingBlocks": 0}})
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
	wantStatus(t, e.act(id, "delivered", map[string]any{"revision": e.booking(t, id).Revision, "items": map[string]int{"chairs": 22, "tables6": 4, "coolers": 1, "fourInARow": 1, "stackingBlocks": 0}}), http.StatusOK, "")

	// Tote counts are not a party's counts.
	wantStatus(t, e.act(id, "collected", map[string]int{"bigTotes": 1, "smallTotes": 1, "dollies": 1}), http.StatusBadRequest, "invalid_counts")
	wantStatus(t, e.act(id, "collected", map[string]int{"chairs": 22, "tables6": 4}), http.StatusBadRequest, "invalid_counts")
	if e.booking(t, id).Status != bookings.StatusDelivered {
		t.Fatal("a bad request changed the booking")
	}

	// 22 chairs were left (2 short at delivery), so 22 back is nothing missing.
	w := e.act(id, "collected", map[string]int{"chairs": 22, "tables6": 4, "coolers": 1, "fourInARow": 1, "stackingBlocks": 0})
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
	w := e.act(id, "collected", map[string]int{"chairs": 24, "tables6": 4, "coolers": 1, "fourInARow": 0, "stackingBlocks": 0})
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
	w := e.act(id, "collected", map[string]int{"chairs": 23, "tables6": 4, "coolers": 1, "fourInARow": 0, "stackingBlocks": 0})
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

func TestShortPartyDeliveryHoldsBalanceAndExposesCountsOutOnDayStop(t *testing.T) {
	e := newOpsEnv(t)
	pay := &payments.Fake{}
	e.h = fixtureRouter(RouterDeps{
		Config:   config.Config{},
		Stock:    e.flaky,
		Payments: pay,
		Bookings: e.store,
		Admin:    e.svc,
		Blocks:   e.blocks,
	})
	drop, pick := today().AddDays(3), today().AddDays(5)
	ctx := context.Background()
	hid, err := e.stock.Hold(ctx, stock.HoldReq{Days: calendar.HeldDays(drop, pick, 1), Need: opsNeed(), ExpiresAt: time.Now().Add(time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	id := e.seed(hid, bookings.StatusConfirmed, func(b *bookings.Booking) {
		b.Trip.DropoffDate, b.Trip.PickupDate = drop, pick
		b.Product, b.Items = "party", map[string]int{"chairs": 24, "tables6": 4, "coolers": 1, "fourInARow": 0, "stackingBlocks": 0}
		b.StripeCustomerID = "cus_party_short"
		b.PaymentMethodID = "pm_party_short"
		b.Quote.TotalCents = 15799
		b.Quote.DepositCents = 2500
		b.Quote.DueLaterCents = 13299
		b.BalanceStatus = bookings.BalanceDue
	})
	if err := e.stock.ConfirmForBooking(ctx, hid, id); err != nil {
		t.Fatal(err)
	}
	b := e.booking(t, id)

	w := e.act(id, "delivered", map[string]any{
		"revision": b.Revision,
		"items":    map[string]int{"chairs": 20, "tables6": 4, "coolers": 1, "fourInARow": 0, "stackingBlocks": 0},
	})
	wantStatus(t, w, http.StatusOK, "")
	got := decode(t, w)
	if got["shortDelivery"] != true || got["balance"] != "held" {
		t.Fatalf("short delivery response = %v, want shortDelivery=true balance=held", got)
	}
	if len(pay.Confirmations()) != 0 || pay.CreatedCharges() != 0 {
		t.Fatalf("short delivery charged balance automatically: confirmations=%+v charges=%d", pay.Confirmations(), pay.CreatedCharges())
	}

	// Booking detail marks shortDelivery and disables CanCharge; manual charge-balance is rejected.
	detail := e.get("/bookings/" + id)
	if detail["shortDelivery"] != true {
		t.Errorf("detail shortDelivery = %v, want true", detail["shortDelivery"])
	}
	if bal := detail["balance"].(map[string]any); bal["canCharge"] != false {
		t.Errorf("detail balance.canCharge = %v, want false", bal["canCharge"])
	}
	wantStatus(t, e.act(id, "charge-balance", nil), http.StatusConflict, "wrong_status")
	if len(pay.Confirmations()) != 0 || pay.CreatedCharges() != 0 {
		t.Fatalf("manual charge-balance ran on short delivery: confirmations=%+v charges=%d", pay.Confirmations(), pay.CreatedCharges())
	}

	// Collection day stop exposes actual countsOut (20 chairs, not ordered 24) and shortDelivery.
	stops := e.get("/day?date=" + pick.String())["stops"].([]any)
	if len(stops) != 1 {
		t.Fatalf("collection stops = %v", stops)
	}
	st := stops[0].(map[string]any)
	if st["shortDelivery"] != true {
		t.Errorf("stop shortDelivery = %v, want true", st["shortDelivery"])
	}
	if out := st["countsOut"].(map[string]any); out["chairs"] != float64(20) {
		t.Errorf("stop countsOut = %v, want chairs=20", out)
	}
}

func TestManageShortDeliveryHidesPinnedBalanceAndBlockWarnsOnPartyReturn(t *testing.T) {
	e := newOpsEnv(t)
	pay := &payments.Fake{}
	e.h = fixtureRouter(RouterDeps{
		Config:   config.Config{StripePublishableKey: "pk_test_123"},
		Stock:    e.flaky,
		Payments: pay,
		Bookings: e.store,
		Admin:    e.svc,
		Blocks:   e.blocks,
	})
	ctx := context.Background()
	// Pick a future Saturday party: Fri dropoff, Sun self-return.
	sat := nextSaturday(3)
	drop, pick := sat.AddDays(-1), sat.AddDays(1)
	hid, err := e.stock.Hold(ctx, stock.HoldReq{Days: calendar.HeldDays(drop, pick, 1), Need: opsNeed(), ExpiresAt: time.Now().Add(time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	id := e.seed(hid, bookings.StatusConfirmed, func(b *bookings.Booking) {
		b.Product = "party"
		b.Items = map[string]int{"chairs": 24, "tables6": 4}
		b.SelfPickup, b.SelfReturn = true, true
		b.Handoff = &bookings.Handoff{Label: "Batavia handoff spot"}
		b.Trip = stock.Trip{
			PartyDate:     sat,
			DropoffDate:   drop,
			DropoffWindow: "wkd-1700",
			PickupDate:    pick,
			PickupWindow:  "wke-1400",
			Plan:          "party-weekend",
			SelfPickup:    true,
			SelfReturn:    true,
		}
		b.StripeCustomerID = "cus_party_ret"
		b.PaymentMethodID = "pm_party_ret"
		b.Quote.TotalCents = 10800
		b.Quote.DepositCents = 2500
		b.Quote.DueLaterCents = 8300
	})
	if err := e.stock.ConfirmForBooking(ctx, hid, id); err != nil {
		t.Fatal(err)
	}

	// Confirmed party booking cannot charge, adjust, or settle balance before delivery counts are recorded.
	preDetail := e.get("/bookings/" + id)
	if bal := preDetail["balance"].(map[string]any); bal["canCharge"] != false {
		t.Fatalf("confirmed party balance.canCharge = %v, want false", bal["canCharge"])
	}
	wantStatus(t, e.act(id, "charge-balance", nil), http.StatusConflict, "wrong_status")
	wantStatus(t, e.act(id, "settle-balance", nil), http.StatusConflict, "wrong_status")
	wantStatus(t, e.act(id, "charges", map[string]any{
		"submissionId": "11111111-1111-4111-8111-111111111110",
		"kind":         bookings.ExtraAdjustment,
		"amountCents":  7300,
	}), http.StatusConflict, "wrong_status")
	if len(pay.Confirmations()) != 0 || pay.CreatedCharges() != 0 {
		t.Fatalf("confirmed party charge-balance ran before delivery: confirmations=%+v charges=%d", pay.Confirmations(), pay.CreatedCharges())
	}

	// Closing the party self-return window warns the owner about the existing return appointment.
	blkRes := e.do(adminReq{method: http.MethodPost, path: "/blocks", cookie: e.cookie, body: map[string]string{"date": pick.String(), "windowId": "wke-1400", "reason": "Closed"}})
	wantStatus(t, blkRes, http.StatusCreated, "")
	blkBody := decode(t, blkRes)
	stops := blkBody["existingStops"].([]any)
	if len(stops) != 1 || stops[0].(map[string]any)["bookingId"] != id || stops[0].(map[string]any)["kind"] != bookings.KindHandoffReturn {
		t.Fatalf("existingStops = %v, want party handoff_return stop for %s", stops, id)
	}

	// Attach a failed balance intent before recording a short delivery, then verify the manage view and pay-balance
	// endpoint refuse to expose or pay the unadjusted full-quote intent.
	pi, err := pay.CreateIntent(ctx, payments.IntentInput{
		BookingID: id, Purpose: payments.PurposeBalance, AmountCents: 8300,
		CustomerID: "cus_party_ret", PaymentMethodID: "pm_party_ret", IdempotencyKey: "balance-pi:" + id + ":0",
	})
	if err != nil {
		t.Fatal(err)
	}
	b := e.booking(t, id)
	m := b.Money()
	m.IntentID, m.Status, m.ErrorKind = pi.ID, bookings.BalanceFailed, "card_declined"
	if err := e.store.SaveMoney(ctx, b, m); err != nil {
		t.Fatal(err)
	}
	token, _, err := e.store.ManageToken(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	b = e.booking(t, id)
	wantStatus(t, e.act(id, "delivered", map[string]any{
		"revision": b.Revision,
		"items":    map[string]int{"chairs": 20, "tables6": 4, "coolers": 0, "fourInARow": 0, "stackingBlocks": 0},
	}), http.StatusOK, "")

	viewReq := httptest.NewRequest(http.MethodGet, "/api/manage/"+token, nil)
	viewRes := httptest.NewRecorder()
	e.h.ServeHTTP(viewRes, viewReq)
	wantStatus(t, viewRes, http.StatusOK, "")
	viewBody := decode(t, viewRes)
	if viewBody["canPayBalance"] != false || viewBody["balanceStatus"] != "held" || viewBody["balanceCents"] != float64(0) || viewBody["dueLaterCents"] != float64(0) {
		t.Fatalf("manage view on unsettled short delivery = %v, want balanceStatus=held cents=0 canPayBalance=false", viewBody)
	}

	payReq := httptest.NewRequest(http.MethodPost, "/api/manage/"+token+"/pay-balance", nil)
	payRes := httptest.NewRecorder()
	e.h.ServeHTTP(payRes, payReq)
	wantStatus(t, payRes, http.StatusConflict, "wrong_status")

	// Adjusted balance is rejected until the original balance (and its pinned intent) is settled first.
	wantStatus(t, e.act(id, "charges", map[string]any{
		"submissionId": "11111111-1111-4111-8111-111111111111",
		"kind":         bookings.ExtraAdjustment,
		"amountCents":  7300,
		"note":         "20 of 24 chairs delivered",
	}), http.StatusConflict, "wrong_status")

	detailBefore := e.get("/bookings/" + id)
	if bal := detailBefore["balance"].(map[string]any); bal["canSettle"] != true {
		t.Fatalf("short delivery balance.canSettle = %v, want true", bal["canSettle"])
	}
	settleRes := e.act(id, "settle-balance", nil)
	wantStatus(t, settleRes, http.StatusOK, "")
	if got := decode(t, settleRes); got["balance"] != bookings.BalanceNone {
		t.Fatalf("settle-balance = %v, want balance=none", got)
	}
	detailAfter := e.get("/bookings/" + id)
	if bal := detailAfter["balance"].(map[string]any); bal["status"] != bookings.BalanceNone || bal["cents"] != float64(0) || bal["canSettle"] == true {
		t.Fatalf("detail balance after settle = %v", bal)
	}
	viewRes2 := httptest.NewRecorder()
	e.h.ServeHTTP(viewRes2, httptest.NewRequest(http.MethodGet, "/api/manage/"+token, nil))
	wantStatus(t, viewRes2, http.StatusOK, "")
	viewBody2 := decode(t, viewRes2)
	if viewBody2["balanceStatus"] != bookings.BalanceNone || viewBody2["balanceCents"] != float64(0) || viewBody2["dueLaterCents"] != float64(0) {
		t.Fatalf("manage view after settle = %v", viewBody2)
	}

	// After the original balance is cleared, the owner can charge the adjusted balance.
	adjRes := e.act(id, "charges", map[string]any{
		"submissionId": "11111111-1111-4111-8111-111111111111",
		"kind":         bookings.ExtraAdjustment,
		"amountCents":  7300,
		"note":         "20 of 24 chairs delivered",
	})
	wantStatus(t, adjRes, http.StatusCreated, "")
	if adj := decode(t, adjRes); adj["status"] != bookings.ExtraPaid || adj["kind"] != bookings.ExtraAdjustment {
		t.Fatalf("adjusted charge = %v", adj)
	}
}
