package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/luke-king-0/Daywagon/api/internal/bookings"
	"github.com/luke-king-0/Daywagon/api/internal/calendar"
	"github.com/luke-king-0/Daywagon/api/internal/config"
	"github.com/luke-king-0/Daywagon/api/internal/payments"
	"github.com/luke-king-0/Daywagon/api/internal/pricing"
	"github.com/luke-king-0/Daywagon/api/internal/stock"
)

func scheduleFor(t *testing.T, s bookings.Store, id string) []bookings.ScheduleItem {
	t.Helper()
	items, err := s.Schedule(context.Background(), "2000-01-01", "2100-01-01")
	if err != nil {
		t.Fatal(err)
	}
	var out []bookings.ScheduleItem
	for _, it := range items {
		if it.BookingID == id {
			out = append(out, it)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].SK() < out[j].SK() })
	return out
}

func TestWebhookWritesScheduleOnConfirmAndIsIdempotent(t *testing.T) {
	e := newWebhookEnv()
	id, _ := e.book(t, "near")
	if got := scheduleFor(t, e.bookings, id); len(got) != 0 {
		t.Fatalf("unpaid booking indexed: %+v", got)
	}
	e.event("evt_1", payments.EventCompleted, id)
	if w := e.hook("{}"); w.Code != http.StatusOK {
		t.Fatalf("status = %d", w.Code)
	}
	b := e.booking(t, id)
	got := scheduleFor(t, e.bookings, id)
	if len(got) != 2 || got[0].Kind != bookings.KindDropoff || got[1].Kind != bookings.KindPickup ||
		got[0].Date != b.Trip.DropoffDate || got[1].Date != b.Trip.PickupDate ||
		got[0].Status != bookings.StatusConfirmed || got[1].WindowID != b.Trip.PickupWindow {
		t.Fatalf("items = %+v", got)
	}
	// Stripe retries the same event, and sends a second event for the same session: nothing changes or fails.
	if w := e.hook("{}"); w.Code != http.StatusOK {
		t.Fatalf("same event status = %d", w.Code)
	}
	e.event("evt_2", payments.EventCompleted, id)
	if w := e.hook("{}"); w.Code != http.StatusOK {
		t.Fatalf("second event status = %d", w.Code)
	}
	if again := scheduleFor(t, e.bookings, id); len(again) != 2 || again[0] != got[0] || again[1] != got[1] {
		t.Fatalf("after retries = %+v", again)
	}
}

func TestWebhookWritesScheduleForSetupModeCardSaved(t *testing.T) {
	e := newWebhookEnv()
	id, _ := e.book(t, "far")
	if got := scheduleFor(t, e.bookings, id); len(got) != 0 {
		t.Fatalf("booking indexed before its card was saved: %+v", got)
	}
	e.event("evt_1", payments.EventCompleted, id)
	e.pay.ParseEvent.PaymentStatus = "no_payment_required"
	e.hook("{}")
	got := scheduleFor(t, e.bookings, id)
	if len(got) != 2 || got[0].Status != bookings.StatusPendingReview {
		t.Fatalf("items = %+v", got)
	}
	e.event("evt_2", payments.EventCompleted, id)
	e.hook("{}")
	if again := scheduleFor(t, e.bookings, id); len(again) != 2 {
		t.Fatalf("after retry = %+v", again)
	}
}

func TestWebhookNeverIndexesExpiredOrFailed(t *testing.T) {
	for _, dropoff := range []string{"near", "far"} {
		e := newWebhookEnv()
		id, _ := e.book(t, dropoff)
		e.expiredEvent(t, "evt_1", id)
		e.hook("{}")
		if got := scheduleFor(t, e.bookings, id); len(got) != 0 {
			t.Errorf("%s expired: %+v", dropoff, got)
		}
	}
	e := newWebhookEnv()
	id, _ := e.book(t, "near")
	if err := e.bookings.SetStatus(context.Background(), id, bookings.StatusPendingPayment, bookings.StatusFailed); err != nil {
		t.Fatal(err)
	}
	if got := scheduleFor(t, e.bookings, id); len(got) != 0 {
		t.Errorf("failed: %+v", got)
	}
}

func TestWebhookNeedsAttentionIsListedWithItsStatus(t *testing.T) {
	e := newWebhookEnv()
	id, holdID := e.book(t, "near")
	if err := e.stock.ReleaseForBooking(context.Background(), holdID, id); err != nil {
		t.Fatal(err)
	}
	e.event("evt_1", payments.EventCompleted, id)
	e.hook("{}")
	got := scheduleFor(t, e.bookings, id)
	if len(got) != 2 || got[0].Status != bookings.StatusNeedsAttention || got[1].Status != bookings.StatusNeedsAttention {
		t.Fatalf("items = %+v", got)
	}
	// A confirmed booking that later needs attention changes status in place, never duplicating.
	e2 := newWebhookEnv()
	id2, _ := e2.book(t, "near")
	e2.event("evt_1", payments.EventCompleted, id2)
	e2.hook("{}")
	if err := e2.bookings.SetStatus(context.Background(), id2, bookings.StatusConfirmed, bookings.StatusNeedsAttention); err != nil {
		t.Fatal(err)
	}
	if got := scheduleFor(t, e2.bookings, id2); len(got) != 2 || got[0].Status != bookings.StatusNeedsAttention {
		t.Fatalf("after move = %+v", got)
	}
}

// dayEnv is the router with admin and bookings, and a signed-in owner.
type dayEnv struct {
	*adminEnv
	store  *bookings.Memory
	cookie string
}

func newDayEnv(t *testing.T) *dayEnv {
	t.Helper()
	e := newAdminEnv(t)
	store := bookings.NewMemory()
	e.h = NewRouter(RouterDeps{Config: config.Config{}, Bookings: store, Admin: e.svc})
	_, cookie, _ := e.enrolOwner()
	return &dayEnv{adminEnv: e, store: store, cookie: cookie}
}

func (e *dayEnv) get(path string) map[string]any {
	e.t.Helper()
	w := e.do(adminReq{method: http.MethodGet, path: path, cookie: e.cookie})
	wantStatus(e.t, w, http.StatusOK, "")
	if w.Header().Get("Cache-Control") != "no-store" {
		e.t.Errorf("cache-control = %q", w.Header().Get("Cache-Control"))
	}
	return decode(e.t, w)
}

func (e *dayEnv) seed(hold string, status string, mut func(*bookings.Booking)) string {
	e.t.Helper()
	b := bookings.Booking{
		CheckoutReturnKey: strings.Repeat("e", 64), CheckoutExpiresAt: time.Now().Add(time.Hour).Format(time.RFC3339),
		Status: bookings.StatusPendingPayment, Mode: bookings.ModePayment, HoldID: hold,
		Trip:    stock.Trip{DropoffDate: "2026-12-05", DropoffWindow: "sat-am", PickupDate: "2026-12-12", PickupWindow: "sat-pm", Plan: "1w"},
		AddOns:  pricing.AddOns{BigTotePacks: 1, DollyPacks: 1},
		Contact: bookings.Contact{Name: "Pat Doe", Phone: "5135550100", Email: "pat@example.com", Notes: "Gate code 1"},
		Dropoff: bookings.Address{PlaceID: "p1", Label: "1 Main St", Lat: 39.03, Lng: -84.22},
		Pickup:  &bookings.Address{PlaceID: "p2", Label: "2 Oak Ave", Lat: 39.04, Lng: -84.23},
		Quote: pricing.Result{
			Lines: []pricing.Line{{Code: "kit", Label: "Starter kit", AmountCents: 9900}}, TotalCents: 9900,
			DepositCents: 2500, DueLaterCents: 7400, PricingVersion: "v1",
		},
	}
	if mut != nil {
		mut(&b)
	}
	id, err := e.store.Create(context.Background(), b, "")
	if err != nil {
		e.t.Fatal(err)
	}
	if err := e.store.SetSession(context.Background(), id, "cs_secret_1", ""); err != nil {
		e.t.Fatal(err)
	}
	if status != bookings.StatusPendingPayment {
		if err := e.store.SetStatus(context.Background(), id, bookings.StatusPendingPayment, status); err != nil {
			e.t.Fatal(err)
		}
	}
	return id
}

func TestAdminDayEndpointsNeedASession(t *testing.T) {
	e := newDayEnv(t)
	id := e.seed("a0000000000000000000000000000001", bookings.StatusConfirmed, nil)
	for _, path := range []string{"/week?from=2026-12-05", "/day?date=2026-12-05", "/upcoming?from=2026-12-05", "/bookings/" + id} {
		wantStatus(t, e.do(adminReq{method: http.MethodGet, path: path}), http.StatusUnauthorized, "unauthorized")
		wantStatus(t, e.do(adminReq{method: http.MethodGet, path: path, cookie: "nope"}), http.StatusUnauthorized, "unauthorized")
	}
}

func TestAdminDayOrderAndStopFields(t *testing.T) {
	e := newDayEnv(t)
	// A: doorstep both ways. B: self-pickup at the handoff, self-return. C: doorstep, later window.
	a := e.seed("a0000000000000000000000000000001", bookings.StatusConfirmed, nil)
	b := e.seed("a0000000000000000000000000000002", bookings.StatusConfirmed, func(b *bookings.Booking) {
		b.SelfPickup, b.Trip.SelfPickup, b.SelfReturn, b.Pickup, b.Dropoff = true, true, true, nil, bookings.Address{}
		b.Handoff = &bookings.Handoff{Label: "Handoff spot", Address: "1 Spot St", Instructions: "Text on arrival"}
		b.Trip.DropoffWindow = "pickup-sat-am"
		b.Contact.Name = "Sam Roe"
	})
	c := e.seed("a0000000000000000000000000000003", bookings.StatusConfirmed, func(b *bookings.Booking) {
		b.Trip.DropoffWindow, b.Trip.PickupWindow = "sat-pm", "sat-am"
		b.AddOns = pricing.AddOns{}
		b.Contact.Name = "Kim Lee"
	})
	// Not on the index: never shown.
	e.seed("a0000000000000000000000000000004", bookings.StatusPendingPayment, nil)
	e.seed("a0000000000000000000000000000005", bookings.StatusExpired, nil)

	stops := func(v map[string]any) []map[string]any {
		var out []map[string]any
		for _, s := range v["stops"].([]any) {
			out = append(out, s.(map[string]any))
		}
		return out
	}
	d1 := stops(e.get("/day?date=2026-12-05"))
	if len(d1) != 3 || d1[0]["bookingId"] != a || d1[1]["bookingId"] != b || d1[2]["bookingId"] != c {
		t.Fatalf("12-05 order = %+v", d1)
	}
	s := d1[0]
	if s["kind"] != "dropoff" || s["windowId"] != "sat-am" || s["windowLabel"] != "Sat 8–11 AM" || s["status"] != "confirmed" ||
		s["customerName"] != "Pat Doe" || s["customerPhone"] != "5135550100" {
		t.Errorf("dropoff stop = %+v", s)
	}
	addr := s["address"].(map[string]any)
	if addr["label"] != "1 Main St" || addr["lat"] != 39.03 || addr["lng"] != -84.22 {
		t.Errorf("address = %+v", addr)
	}
	// 1 kit (20 big, 5 small, 1 dolly) plus one big-tote pack and one dolly pack.
	packs := s["packs"].(map[string]any)
	if packs["bigTotes"].(float64) <= 20 || packs["smallTotes"] != float64(5) || packs["dollies"].(float64) <= 1 {
		t.Errorf("packs = %+v", packs)
	}
	h := d1[1]
	if h["kind"] != "handoff_pickup" || h["windowLabel"] != "Sat 9–10 AM" || h["handoffLabel"] != "Handoff spot" || h["address"] != nil {
		t.Errorf("handoff stop = %+v", h)
	}
	if d1[2]["windowLabel"] != "Sat 1–4 PM" {
		t.Errorf("late dropoff = %+v", d1[2])
	}

	d2 := stops(e.get("/day?date=2026-12-12"))
	// 8 AM first; then at 1 PM the pickup before the self-return.
	if len(d2) != 3 || d2[0]["bookingId"] != c || d2[1]["bookingId"] != a || d2[2]["bookingId"] != b {
		t.Fatalf("12-12 order = %+v", d2)
	}
	if d2[1]["kind"] != "pickup" || d2[1]["address"].(map[string]any)["label"] != "2 Oak Ave" {
		t.Errorf("pickup stop = %+v", d2[1])
	}
	r := d2[2]
	if r["kind"] != "self_return" || r["address"] != nil || r["handoffLabel"] != nil || r["customerName"] != "Sam Roe" {
		t.Errorf("self-return stop = %+v", r)
	}
	if got := stops(e.get("/day?date=2026-12-06")); len(got) != 0 {
		t.Errorf("empty day = %+v", got)
	}
}

func TestAdminDayShowsNeedsAttentionStatus(t *testing.T) {
	e := newDayEnv(t)
	e.seed("a0000000000000000000000000000001", bookings.StatusNeedsAttention, nil)
	got := e.get("/day?date=2026-12-05")["stops"].([]any)
	if len(got) != 1 || got[0].(map[string]any)["status"] != "needs_attention" {
		t.Fatalf("stops = %+v", got)
	}
}

func TestAdminDayValidatesInput(t *testing.T) {
	e := newDayEnv(t)
	for _, path := range []string{"/day", "/day?date=", "/day?date=2026-02-30", "/day?date=12/05/2026", "/upcoming?from=nope"} {
		wantStatus(t, e.do(adminReq{method: http.MethodGet, path: path, cookie: e.cookie}), http.StatusBadRequest, "invalid_date")
	}
	for _, path := range []string{"/upcoming?from=2026-12-05&days=0", "/upcoming?from=2026-12-05&days=61", "/upcoming?from=2026-12-05&days=x", "/upcoming?days=-1"} {
		wantStatus(t, e.do(adminReq{method: http.MethodGet, path: path, cookie: e.cookie}), http.StatusBadRequest, "invalid_range")
	}
	if got := e.get("/upcoming?from=2026-12-05&days=60")["days"].([]any); len(got) != 60 {
		t.Errorf("60 days = %d", len(got))
	}
	if got := e.get("/upcoming?from=2026-12-05")["days"].([]any); len(got) != 14 {
		t.Errorf("default days = %d", len(got))
	}
	if got := e.get("/upcoming")["days"].([]any); len(got) != 14 {
		t.Errorf("default from, days = %d", len(got))
	}
}

func TestAdminUpcomingCountsAcrossMonthBoundary(t *testing.T) {
	e := newDayEnv(t)
	e.seed("a0000000000000000000000000000001", bookings.StatusConfirmed, func(b *bookings.Booking) {
		b.Trip.DropoffDate, b.Trip.PickupDate = "2026-12-31", "2027-01-02"
	})
	e.seed("a0000000000000000000000000000002", bookings.StatusConfirmed, func(b *bookings.Booking) {
		b.Trip.DropoffDate, b.Trip.PickupDate, b.SelfReturn, b.Pickup = "2026-12-31", "2027-01-02", true, nil
	})
	e.seed("a0000000000000000000000000000003", bookings.StatusNeedsAttention, func(b *bookings.Booking) {
		b.SelfPickup, b.Trip.SelfPickup, b.Dropoff = true, true, bookings.Address{}
		b.Trip.DropoffDate, b.Trip.PickupDate = "2027-01-01", "2027-01-09"
	})
	e.seed("a0000000000000000000000000000004", bookings.StatusExpired, func(b *bookings.Booking) {
		b.Trip.DropoffDate = "2026-12-31"
	})
	v := e.get("/upcoming?from=2026-12-30&days=5")
	if v["from"] != "2026-12-30" || v["to"] != "2027-01-03" {
		t.Errorf("range = %v to %v", v["from"], v["to"])
	}
	days := v["days"].([]any)
	if len(days) != 5 {
		t.Fatalf("days = %d", len(days))
	}
	want := map[string][]float64{ // date: dropoff, handoff_pickup, pickup, self_return, total, needsAttention
		"2026-12-30": {0, 0, 0, 0, 0, 0},
		"2026-12-31": {2, 0, 0, 0, 2, 0},
		"2027-01-01": {0, 1, 0, 0, 1, 1},
		"2027-01-02": {0, 0, 1, 1, 2, 0},
		"2027-01-03": {0, 0, 0, 0, 0, 0},
	}
	for _, d := range days {
		m := d.(map[string]any)
		w := want[m["date"].(string)]
		got := []float64{m["dropoff"].(float64), m["handoffPickup"].(float64), m["pickup"].(float64), m["selfReturn"].(float64), m["total"].(float64), m["needsAttention"].(float64)}
		for i := range w {
			if got[i] != w[i] {
				t.Errorf("%v = %v, want %v", m["date"], got, w)
				break
			}
		}
	}
}

func TestAdminBookingDetail(t *testing.T) {
	e := newDayEnv(t)
	id := e.seed("a0000000000000000000000000000001", bookings.StatusConfirmed, nil)
	w := e.do(adminReq{method: http.MethodGet, path: "/bookings/" + id, cookie: e.cookie})
	wantStatus(t, w, http.StatusOK, "")
	if strings.Contains(w.Body.String(), "cs_secret_1") {
		t.Error("the Stripe session id leaked")
	}
	v := decode(t, w)
	for k, want := range map[string]any{ //nolint:gosec // test fixture, not a credential
		"id": id, "status": "confirmed", "plan": "1w", "dropoffDate": "2026-12-05", "dropoffWindowLabel": "Sat 8–11 AM",
		"pickupDate": "2026-12-12", "pickupWindowLabel": "Sat 1–4 PM", "notes": "Gate code 1", "selfPickup": false, "selfReturn": false,
		"depositCents": 2500.0, "dueLaterCents": 7400.0, "hasSession": true,
	} {
		if v[k] != want {
			t.Errorf("%s = %v, want %v", k, v[k], want)
		}
	}
	c := v["contact"].(map[string]any)
	if c["name"] != "Pat Doe" || c["phone"] != "5135550100" || c["email"] != "pat@example.com" {
		t.Errorf("contact = %+v", c)
	}
	if d := v["dropoff"].(map[string]any); d["label"] != "1 Main St" || d["lat"] != 39.03 || d["lng"] != -84.22 {
		t.Errorf("dropoff = %+v", d)
	}
	if p := v["pickup"].(map[string]any); p["label"] != "2 Oak Ave" {
		t.Errorf("pickup = %+v", p)
	}
	q := v["quote"].(map[string]any)
	if len(q["lines"].([]any)) != 1 || q["totalCents"] != 9900.0 || q["pricingVersion"] != "v1" {
		t.Errorf("quote = %+v", q)
	}
	if v["createdAt"] == "" || v["createdAt"] == nil {
		t.Error("createdAt missing")
	}

	sp := e.seed("a0000000000000000000000000000002", bookings.StatusPendingReview, func(b *bookings.Booking) {
		b.SelfPickup, b.Trip.SelfPickup, b.SelfReturn, b.Pickup, b.Dropoff = true, true, true, nil, bookings.Address{}
		b.Handoff = &bookings.Handoff{Label: "Handoff spot", Address: "1 Spot St", Instructions: "Text on arrival"}
		b.Trip.DropoffWindow = "pickup-sat-am"
	})
	v = decode(t, e.do(adminReq{method: http.MethodGet, path: "/bookings/" + sp, cookie: e.cookie}))
	if v["dropoff"] != nil || v["pickup"] != nil || v["selfPickup"] != true || v["selfReturn"] != true || v["dropoffWindowLabel"] != "Sat 9–10 AM" {
		t.Errorf("self-pickup detail = %+v", v)
	}
	if h := v["handoff"].(map[string]any); h["label"] != "Handoff spot" || h["instructions"] != "Text on arrival" {
		t.Errorf("handoff = %+v", h)
	}

	wantStatus(t, e.do(adminReq{method: http.MethodGet, path: "/bookings/not-an-id", cookie: e.cookie}), http.StatusBadRequest, "invalid_booking")
	wantStatus(t, e.do(adminReq{method: http.MethodGet, path: "/bookings/ffffffffffffffffffffffffffffffff", cookie: e.cookie}), http.StatusNotFound, "not_found")
}

func TestAdminBookingDetailHasSavedCard(t *testing.T) {
	e := newDayEnv(t)
	ctx := context.Background()

	// Payment-mode booking with saved Stripe customer + payment method (b.CardSaved stays false).
	paid := e.seed("a0000000000000000000000000000010", bookings.StatusConfirmed, nil)
	if err := e.store.SetPayment(ctx, paid, bookings.PaymentFields{
		StripeCustomerID:       "cus_secret_pay",
		PaymentMethodID:        "pm_secret_pay",
		DepositPaymentIntentID: "pi_secret_pay",
		DepositPaidAt:          "2026-12-01T15:00:00Z",
	}); err != nil {
		t.Fatal(err)
	}
	w := e.do(adminReq{method: http.MethodGet, path: "/bookings/" + paid, cookie: e.cookie})
	wantStatus(t, w, http.StatusOK, "")
	for _, secret := range []string{"cus_secret_pay", "pm_secret_pay", "pi_secret_pay"} {
		if strings.Contains(w.Body.String(), secret) {
			t.Errorf("stripe id %q leaked", secret)
		}
	}
	v := decode(t, w)
	if v["cardSaved"] != false || v["hasSavedCard"] != true || v["depositPaid"] != true || v["depositPaidAt"] != "2026-12-01T15:00:00Z" {
		t.Errorf("paid payment-mode detail = %+v", v)
	}

	// Payment-mode booking without a payment method has hasSavedCard=false.
	noPM := e.seed("a0000000000000000000000000000011", bookings.StatusConfirmed, nil)
	if err := e.store.SetPayment(ctx, noPM, bookings.PaymentFields{StripeCustomerID: "cus_only"}); err != nil {
		t.Fatal(err)
	}
	v = decode(t, e.do(adminReq{method: http.MethodGet, path: "/bookings/" + noPM, cookie: e.cookie}))
	if v["hasSavedCard"] != false {
		t.Errorf("missing payment method: hasSavedCard = %v", v["hasSavedCard"])
	}

	// Setup-mode booking marked CardSaved has both cardSaved and hasSavedCard true.
	setup := e.seed("a0000000000000000000000000000012", bookings.StatusPendingReview, func(b *bookings.Booking) {
		b.Mode = bookings.ModeSetup
	})
	if err := e.store.MarkCardSaved(ctx, setup); err != nil {
		t.Fatal(err)
	}
	v = decode(t, e.do(adminReq{method: http.MethodGet, path: "/bookings/" + setup, cookie: e.cookie}))
	if v["cardSaved"] != true || v["hasSavedCard"] != true {
		t.Errorf("setup-mode detail = %+v", v)
	}
}

func TestAdminDayLogsNoPersonalData(t *testing.T) {
	e := newDayEnv(t)
	id := e.seed("a0000000000000000000000000000001", bookings.StatusConfirmed, nil)
	e.log.Reset()
	e.h = NewRouter(RouterDeps{Config: config.Config{}, Bookings: failingGet{e.store}, Admin: e.svc})
	for _, path := range []string{"/week?from=2026-12-05", "/day?date=2026-12-05", "/bookings/" + id} {
		wantStatus(t, e.do(adminReq{method: http.MethodGet, path: path, cookie: e.cookie}), http.StatusServiceUnavailable, "booking_unavailable")
	}
	for _, secret := range []string{"Pat Doe", "5135550100", "pat@example.com", "1 Main St", "Gate code"} {
		if strings.Contains(e.log.String(), secret) {
			t.Errorf("log contains %q: %s", secret, e.log)
		}
	}
	if e.log.Len() == 0 {
		t.Error("failure was not logged at all")
	}
}

// failingGet fails booking reads with an error whose text carries personal data, as a careless driver might.
type failingGet struct{ *bookings.Memory }

func (failingGet) Get(context.Context, string) (bookings.Booking, error) {
	return bookings.Booking{}, errPersonal
}

var errPersonal = &personalErr{}

type personalErr struct{}

func (*personalErr) Error() string { return "read Pat Doe 5135550100 failed" }

// An orphan schedule item (its booking is gone) is skipped; the day still answers.
func TestAdminDaySkipsOrphanItems(t *testing.T) {
	e := newDayEnv(t)
	id := e.seed("a0000000000000000000000000000001", bookings.StatusConfirmed, nil)
	e.seed("a0000000000000000000000000000002", bookings.StatusConfirmed, nil)
	e.h = NewRouter(RouterDeps{Config: config.Config{}, Bookings: hidingBooking{e.store, id}, Admin: e.svc})
	got := e.get("/day?date=2026-12-05")["stops"].([]any)
	if len(got) != 1 || got[0].(map[string]any)["bookingId"] == id {
		t.Fatalf("stops = %+v", got)
	}
	if !strings.Contains(e.log.String(), "schedule_orphan") || strings.Contains(e.log.String(), "Pat Doe") {
		t.Errorf("log = %s", e.log)
	}
}

// hidingBooking reports one booking as missing while its schedule items remain.
type hidingBooking struct {
	*bookings.Memory
	id string
}

type staleSchedule struct {
	bookings.Store
	items []bookings.ScheduleItem
}

func (s staleSchedule) Schedule(context.Context, calendar.Date, calendar.Date) ([]bookings.ScheduleItem, error) {
	return s.items, nil
}

func TestAdminDaySkipsStaleStopsForAnExistingBooking(t *testing.T) {
	e := newDayEnv(t)
	id := e.seed("a0000000000000000000000000000001", bookings.StatusConfirmed, nil)
	ctx := context.Background()
	items, err := e.store.Schedule(ctx, "2026-12-05", "2026-12-05")
	if err != nil || len(items) != 1 {
		t.Fatalf("initial stops = %+v, %v", items, err)
	}
	wrongWindow := items[0]
	wrongWindow.WindowID = "sat-pm"
	store := staleSchedule{Store: e.store, items: append(items, wrongWindow)}
	e.h = NewRouter(RouterDeps{Config: config.Config{}, Bookings: store, Admin: e.svc})
	got := e.get("/day?date=2026-12-05")["stops"].([]any)
	if len(got) != 1 || got[0].(map[string]any)["windowId"] != items[0].WindowID {
		t.Fatalf("stale window included: %+v", got)
	}
	if err := e.store.Apply(ctx, id, bookings.Transition{From: bookings.StatusConfirmed, To: bookings.StatusCancelled}); err != nil {
		t.Fatal(err)
	}
	if got := e.get("/day?date=2026-12-05")["stops"].([]any); len(got) != 0 {
		t.Fatalf("cancelled stops included: %+v", got)
	}
}

func (h hidingBooking) Get(ctx context.Context, id string) (bookings.Booking, error) {
	if id == h.id {
		return bookings.Booking{}, bookings.ErrNotFound
	}
	return h.Memory.Get(ctx, id)
}

func TestAdminDayUnknownWindowSortsLast(t *testing.T) {
	e := newDayEnv(t)
	odd := e.seed("a0000000000000000000000000000001", bookings.StatusConfirmed, func(b *bookings.Booking) { b.Trip.DropoffWindow = "mystery" })
	late := e.seed("a0000000000000000000000000000002", bookings.StatusConfirmed, func(b *bookings.Booking) { b.Trip.DropoffWindow = "sat-pm" })
	got := e.get("/day?date=2026-12-05")["stops"].([]any)
	if len(got) != 2 || got[0].(map[string]any)["bookingId"] != late || got[1].(map[string]any)["bookingId"] != odd {
		t.Fatalf("order = %+v", got)
	}
	if got[1].(map[string]any)["windowLabel"] != "mystery" {
		t.Errorf("label = %v", got[1])
	}
}

// When the confirm that writes the schedule fails, the webhook answers 5xx (so Stripe retries) and nothing is indexed.
func TestWebhookConfirmFailureWritesNoScheduleItems(t *testing.T) {
	e := newWebhookEnv()
	id, _ := e.book(t, "near")
	e.event("evt_1", payments.EventCompleted, id)
	e.bookings = &failBookings{Store: e.bookings, setStatusErr: errors.New("transaction failed")}
	if w := e.hook("{}"); w.Code < 500 {
		t.Fatalf("status = %d", w.Code)
	}
	if got := scheduleFor(t, e.bookings, id); len(got) != 0 {
		t.Fatalf("items = %+v", got)
	}
}

// Stops that start together sort by kind (dropoff before pickup), whatever order the schedule table returns them in,
// and the schedule key's own kind order agrees.
func TestAdminDayKindTieBreakAtSameStart(t *testing.T) {
	e := newDayEnv(t)
	pick := e.seed("a0000000000000000000000000000001", bookings.StatusConfirmed, func(b *bookings.Booking) {
		b.Trip.DropoffDate, b.Trip.DropoffWindow, b.Trip.PickupDate, b.Trip.PickupWindow = "2026-11-28", "sat-am", "2026-12-05", "sat-pm"
	})
	drop := e.seed("a0000000000000000000000000000002", bookings.StatusConfirmed, func(b *bookings.Booking) { b.Trip.DropoffWindow = "sat-pm" })
	got := e.get("/day?date=2026-12-05")["stops"].([]any)
	if len(got) != 2 {
		t.Fatalf("stops = %+v", got)
	}
	first, second := got[0].(map[string]any), got[1].(map[string]any)
	if first["bookingId"] != drop || first["kind"] != "dropoff" || second["bookingId"] != pick || second["kind"] != "pickup" {
		t.Fatalf("order = %+v", got)
	}
}

func TestWeekMatchesDailyStopsAcrossMonthBoundary(t *testing.T) {
	e := newDayEnv(t)
	e.seed("a0000000000000000000000000000001", bookings.StatusConfirmed, nil)
	start := calendar.Date("2026-11-30")
	w := e.do(adminReq{method: http.MethodGet, path: "/week?from=" + start.String(), cookie: e.cookie})
	wantStatus(t, w, http.StatusOK, "")
	var days []struct {
		Date  string
		Stops []any
	}
	if err := json.Unmarshal(w.Body.Bytes(), &days); err != nil || len(days) != 7 {
		t.Fatalf("week length %d, error %v", len(days), err)
	}
	for i, day := range days {
		date := start.AddDays(i).String()
		if day.Date != date || !reflect.DeepEqual(day.Stops, e.get("/day?date=" + date)["stops"]) {
			t.Fatalf("week differs from day %s", date)
		}
	}
}
