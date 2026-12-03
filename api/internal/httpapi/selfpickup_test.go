package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/luke-king-0/Daywagon/api/internal/bookings"
	"github.com/luke-king-0/Daywagon/api/internal/calendar"
	"github.com/luke-king-0/Daywagon/api/internal/config"
	"github.com/luke-king-0/Daywagon/api/internal/payments"
	"github.com/luke-king-0/Daywagon/api/internal/places"
	"github.com/luke-king-0/Daywagon/api/internal/pricing"
	"github.com/luke-king-0/Daywagon/api/internal/stock"
)

// confirmedCalendar replaces the placeholder handoff text for the duration of a test.
func confirmedCalendar(t *testing.T) {
	t.Helper()
	orig := defaultCalendar
	defaultCalendar = func() calendar.Config {
		c := calendar.DefaultConfig()
		c.Handoff.Label, c.Handoff.Address, c.Handoff.Instructions = "Test spot", "1 Test St", "Knock twice"
		return c
	}
	t.Cleanup(func() { defaultCalendar = orig })
}

func pickupEnv(t *testing.T) *bookingEnv {
	t.Helper()
	confirmedCalendar(t)
	e := newBookingEnv()
	e.cfg.SelfPickupEnabled = true
	return e
}

// pickupHoldBody is a hold for a Saturday-to-Sunday trip. win is the drop-off or appointment window.
func pickupHoldBody(drop calendar.Date, win string, selfPickup bool, extra ...string) string {
	sp := ""
	if selfPickup {
		sp = `,"selfPickup":true`
	}
	for _, x := range extra {
		sp += x
	}
	pickWindow := "wke-1400"
	if strings.Contains(sp, `"selfReturn":true`) {
		pickWindow = calendar.ReturnWindow(drop.AddDays(1)).ID
	}
	return `{"dropoffDate":"` + drop.String() + `","dropoffWindow":"` + win + `","pickupDate":"` + drop.AddDays(1).String() +
		`","pickupWindow":"` + pickWindow + `","plan":"1w","addOns":{"bigTotes":0,"smallTotes":0,"dollies":0}` + sp + `}`
}

// holdWith holds a Saturday-to-Sunday trip `weeks` weeks after the first bookable one, so several holds fit the stock.
func (e *bookingEnv) holdWith(t *testing.T, win string, selfPickup bool, weeks int, extra ...string) string {
	t.Helper()
	w := e.do(http.MethodPost, "/api/holds", pickupHoldBody(nextSaturday(3+7*weeks), win, selfPickup, extra...))
	if w.Code != http.StatusCreated {
		t.Fatalf("hold status = %d, body %s", w.Code, w.Body)
	}
	var out struct {
		HoldID string `json:"holdId"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	return out.HoldID
}

// pickupBookBody builds a booking request; the drop-off and pickup places are included only when given.
func pickupBookBody(holdID string, selfPickup, selfReturn bool, dropID string) string {
	b := `{"submissionId":"` + testSubmissionID + `","holdId":"` + holdID + `","plan":"1w","addOns":{"bigTotes":0,"smallTotes":0,"dollies":0},"contact":` + goodContact +
		`,"agreedTerms":true,"termsVersion":"` + pricing.DefaultConfig().TermsVersion + `"`
	if selfPickup {
		b += `,"selfPickup":true`
	}
	if selfReturn {
		b += `,"selfReturn":true`
	} else {
		b += `,"pickup":{"placeId":"near"}`
	}
	if dropID != "" {
		b += `,"dropoff":{"placeId":"` + dropID + `"}`
	}
	return b + `}`
}

func TestAvailabilitySelfPickupReturnsHandoffWindows(t *testing.T) {
	sat := nextSaturday(2)
	q := "from=" + sat.String() + "&to=" + sat.AddDays(2).String()
	e := pickupEnv(t)
	w := e.do(http.MethodGet, "/api/availability?"+q+"&selfPickup=true", "")
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, body %s", w.Code, w.Body)
	}
	var out availResp
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if len(out.Days) != 3 || len(out.Days[0].Windows) != 5 || out.Days[0].Windows[0].ID != "wke-0800" ||
		out.Days[0].Windows[0].Label != "8–10 am" || len(out.Days[1].Windows) != 5 || out.Days[1].Windows[0].ID != "wke-0800" ||
		len(out.Days[2].Windows) != 2 || out.Days[2].Windows[0].ID != "wkd-1700" {
		t.Errorf("windows = %+v", out.Days)
	}
	if !out.Days[0].Available || !out.Days[0].Fits || !out.Days[0].PickupFits {
		t.Errorf("stock flags differ for self-pickup: %+v", out.Days[0])
	}
	// Without the flag, or with false, the delivery windows are returned.
	for _, extra := range []string{"", "&selfPickup=false"} {
		w := e.do(http.MethodGet, "/api/availability?"+q+extra, "")
		var plain availResp
		_ = json.Unmarshal(w.Body.Bytes(), &plain)
		if len(plain.Days[0].Windows) != 5 || plain.Days[0].Windows[0].ID != "wke-0800" {
			t.Errorf("%q windows = %+v", extra, plain.Days[0].Windows)
		}
	}
	if w := e.do(http.MethodGet, "/api/availability?"+q+"&selfPickup=maybe", ""); w.Code != http.StatusBadRequest || errCode(t, w) != "invalid_self_pickup" {
		t.Errorf("bad flag: %d %s", w.Code, w.Body)
	}
}

func TestAvailabilitySelfPickupSameStockRules(t *testing.T) {
	// Fill a day, then check the flags match with and without selfPickup.
	sat := nextSaturday(2)
	e := pickupEnv(t)
	e.holdWith(t, "wke-0800", false, 0)
	q := "from=" + sat.String() + "&to=" + sat.AddDays(3).String()
	var a, b availResp
	_ = json.Unmarshal(e.do(http.MethodGet, "/api/availability?"+q, "").Body.Bytes(), &a)
	_ = json.Unmarshal(e.do(http.MethodGet, "/api/availability?"+q+"&selfPickup=true", "").Body.Bytes(), &b)
	for i := range a.Days {
		if a.Days[i].Fits != b.Days[i].Fits || a.Days[i].PickupFits != b.Days[i].PickupFits {
			t.Errorf("day %d flags differ: %+v vs %+v", i, a.Days[i], b.Days[i])
		}
	}
}

func TestSelfPickupHoldWindows(t *testing.T) {
	e := pickupEnv(t)
	cases := []struct {
		name       string
		win        string
		selfPickup bool
		want       int
	}{
		{"weekend handoff window with selfPickup", "wke-0800", true, http.StatusCreated},
		{"legacy handoff window rejected with selfPickup", "pickup-sat-am", true, http.StatusBadRequest},
		{"weekday window on Saturday rejected with selfPickup", "wkd-1700", true, http.StatusBadRequest},
		{"legacy handoff window without selfPickup", "pickup-sat-am", false, http.StatusBadRequest},
		{"delivery window without selfPickup", "wke-0800", false, http.StatusCreated},
	}
	for i, c := range cases {
		w := e.do(http.MethodPost, "/api/holds", pickupHoldBody(nextSaturday(3+7*i), c.win, c.selfPickup))
		if w.Code != c.want || (c.want == http.StatusBadRequest && errCode(t, w) != "invalid_window") {
			t.Errorf("%s: status %d body %s", c.name, w.Code, w.Body)
		}
	}
}

func TestSelfPickupStoredOnHold(t *testing.T) {
	e := pickupEnv(t)
	for i0, sp := range []bool{true, false} {
		win := "wke-0800"
		if sp {
			win = "wke-1000"
		}
		id := e.holdWith(t, win, sp, i0)
		h, err := e.stock.Get(context.Background(), id)
		if err != nil || h.Trip.SelfPickup != sp || h.Trip.DropoffWindow != win {
			t.Errorf("selfPickup=%v: hold %+v err %v", sp, h.Trip, err)
		}
	}
}

func TestSelfPickupDisabled(t *testing.T) {
	e := newBookingEnv() // SelfPickupEnabled is false
	sat := nextSaturday(3)
	if w := e.do(http.MethodPost, "/api/holds", pickupHoldBody(sat, "wke-0800", true)); w.Code != http.StatusBadRequest || errCode(t, w) != "self_pickup_unavailable" {
		t.Errorf("hold: %d %s", w.Code, w.Body)
	}
	if w := e.do(http.MethodGet, "/api/availability?from="+sat.String()+"&to="+sat.String()+"&selfPickup=true", ""); w.Code != http.StatusBadRequest || errCode(t, w) != "self_pickup_unavailable" {
		t.Errorf("availability: %d %s", w.Code, w.Body)
	}
	holdID, _ := e.hold(t)
	w := e.do(http.MethodPost, "/api/bookings", pickupBookBody(holdID, true, false, ""))
	if w.Code != http.StatusBadRequest || errCode(t, w) != "self_pickup_unavailable" {
		t.Errorf("booking: %d %s", w.Code, w.Body)
	}
	if len(e.pay.Inputs()) != 0 || len(e.places.storageCalls) != 0 {
		t.Error("disabled self-pickup reached places or payments")
	}
	// Quotes still price it.
	if res := quoteRes(t, postQuoteWith(newFakeRoutes(), nil, `{"selfPickup":true,"selfReturn":true}`)); res.SubtotalCents != 6500 {
		t.Errorf("quote subtotal = %d", res.SubtotalCents)
	}
}

func TestBookingSelfPickup(t *testing.T) {
	e := pickupEnv(t)
	holdID := e.holdWith(t, "wke-0800", true, 0)
	// A drop-off sent with selfPickup is ignored.
	w := e.do(http.MethodPost, "/api/bookings", pickupBookBody(holdID, true, false, "far"))
	if w.Code != http.StatusCreated {
		t.Fatalf("status = %d, body %s", w.Code, w.Body)
	}
	var out bookingResp
	_ = json.Unmarshal(w.Body.Bytes(), &out)

	// Only the return address was resolved, and only one route was fetched.
	if len(e.places.storageCalls) != 1 || e.places.storageCalls[0] != "near" {
		t.Errorf("place calls = %v, want only the pickup", e.places.storageCalls)
	}
	if n := len(e.routes.(*fakeRoutes).calls); n != 1 {
		t.Errorf("route calls = %d, want 1", n)
	}

	b, err := e.bookings.Get(context.Background(), out.BookingID)
	if err != nil {
		t.Fatal(err)
	}
	want := defaultCalendar().Handoff
	if !b.SelfPickup || b.Handoff == nil || b.Handoff.Label != want.Label || b.Handoff.Address != want.Address ||
		b.Handoff.Instructions != want.Instructions || b.Trip.DropoffWindow != "wke-0800" {
		t.Errorf("booking = %+v handoff %+v", b, b.Handoff)
	}
	if b.Dropoff != (bookings.Address{}) || b.Pickup == nil {
		t.Errorf("addresses = %+v / %+v", b.Dropoff, b.Pickup)
	}

	// Parity: the stored total is the quote's for the same inputs.
	q := quoteRes(t, postQuoteWith(newFakeRoutes(), nil, `{"selfPickup":true,"pickup":{"lat":39.036,"lng":-84.23}}`))
	if b.Quote.TotalCents != q.TotalCents || b.Quote.DepositCents != q.DepositCents || b.Quote.SubtotalCents != q.SubtotalCents {
		t.Errorf("booking quote %+v != quote %+v", b.Quote, q.Result)
	}
	if in := e.pay.Inputs(); len(in) != 1 || in[0].AmountCents != q.DepositCents {
		t.Errorf("session = %+v", in)
	}

	// GET returns the flag, the handoff label and instructions, the appointment label, and no contact or address.
	g := e.do(http.MethodGet, "/api/bookings/"+out.BookingID, "")
	var got map[string]any
	_ = json.Unmarshal(g.Body.Bytes(), &got)
	if got["selfPickup"] != true || got["handoffLabel"] != want.Label || got["handoffAddress"] != want.Address || got["handoffInstructions"] != want.Instructions ||
		got["dropoffWindowLabel"] != "8–10 am" || got["pickupWindowLabel"] == "" {
		t.Errorf("GET = %s", g.Body)
	}
	for _, leak := range []string{"Pat", "5135550100", "pat@example.com", "Near St", "placeId"} {
		if strings.Contains(g.Body.String(), leak) {
			t.Errorf("GET leaks %q: %s", leak, g.Body)
		}
	}
}

func TestBookingSelfPickupHoldMismatch(t *testing.T) {
	e := pickupEnv(t)
	// The hold is a doorstep hold; the request asks for self-pickup.
	doorstep := e.holdWith(t, "wke-0800", false, 0)
	if w := e.do(http.MethodPost, "/api/bookings", pickupBookBody(doorstep, true, false, "")); w.Code != http.StatusConflict || errCode(t, w) != "hold_mismatch" {
		t.Errorf("doorstep hold, selfPickup request: %d %s", w.Code, w.Body)
	}
	// The hold is a self-pickup hold; the request omits it.
	pickup := e.holdWith(t, "wke-0800", true, 1)
	if w := e.do(http.MethodPost, "/api/bookings", pickupBookBody(pickup, false, false, "near")); w.Code != http.StatusConflict || errCode(t, w) != "hold_mismatch" {
		t.Errorf("self-pickup hold, doorstep request: %d %s", w.Code, w.Body)
	}
	if len(e.pay.Inputs()) != 0 || len(e.places.storageCalls) != 0 {
		t.Error("a mismatched hold reached places or payments")
	}
	// Doorstep still needs a drop-off.
	d2 := e.holdWith(t, "wke-0800", false, 2)
	if w := e.do(http.MethodPost, "/api/bookings", pickupBookBody(d2, false, false, "")); w.Code != http.StatusBadRequest || errCode(t, w) != "invalid_location" {
		t.Errorf("missing dropoff: %d %s", w.Code, w.Body)
	}
}

func TestSelfPickupExpiredHoldCannotCheckout(t *testing.T) {
	e := pickupEnv(t)
	holdID := e.holdWith(t, "wke-0800", true, 0)
	if err := e.stock.Release(context.Background(), holdID); err != nil {
		t.Fatal(err)
	}
	if w := e.do(http.MethodPost, "/api/bookings", pickupBookBody(holdID, true, false, "")); w.Code != http.StatusConflict || errCode(t, w) != "hold_expired" {
		t.Errorf("released hold: %d %s", w.Code, w.Body)
	}
}

func TestOldHoldAndBookingWithoutSelfPickupStillWork(t *testing.T) {
	e := pickupEnv(t)
	// A hold stored without the field (as before this change) reads as false and books as a doorstep drop-off.
	old, err := e.stock.Hold(context.Background(), stock.HoldReq{
		Days:      calendar.HeldDays(nextSaturday(3), nextSaturday(3).AddDays(1), 1),
		Need:      stock.NeedFor(stock.DefaultConfig(), pricing.DefaultConfig(), pricing.AddOns{}),
		Trip:      stock.Trip{DropoffDate: nextSaturday(3), DropoffWindow: "sat-am", PickupDate: nextSaturday(3).AddDays(1), PickupWindow: "sun-pm", Plan: "1w"},
		ExpiresAt: time.Now().Add(time.Hour),
	})
	if err != nil {
		t.Fatal(err)
	}
	w := e.do(http.MethodPost, "/api/bookings", bookBody(old, "near", "near", goodContact, ""))
	if w.Code != http.StatusCreated {
		t.Fatalf("status = %d, body %s", w.Code, w.Body)
	}
	var out bookingResp
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	b, _ := e.bookings.Get(context.Background(), out.BookingID)
	if b.SelfPickup || b.Handoff != nil || b.Dropoff.PlaceID != "near" {
		t.Errorf("booking = %+v", b)
	}
	g := e.do(http.MethodGet, "/api/bookings/"+out.BookingID, "")
	var got map[string]any
	_ = json.Unmarshal(g.Body.Bytes(), &got)
	if got["selfPickup"] != nil || got["handoffLabel"] != nil || got["handoffAddress"] != nil || got["handoffInstructions"] != nil || got["dropoffWindowLabel"] != "Sat 8–11 AM" {
		t.Errorf("GET = %s", g.Body)
	}
}

// TestFourCombinationsEndToEnd runs quote, hold and booking for each delivery and collection choice, with the
// repriced booking equal to the quote and only the doorstep stops looked up.
func TestFourCombinationsEndToEnd(t *testing.T) {
	tests := []struct {
		name                   string
		selfPickup, selfReturn bool
		subtotal               int64
		places, routeCalls     int
	}{
		{"both doorstep", false, false, 9200, 2, 2},
		{"self-pickup", true, false, 8000, 1, 1},
		{"self-return", false, true, 8000, 1, 1},
		{"both self-service", true, true, 6500, 0, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := pickupEnv(t)
			win := "wke-0800"
			// Quote: the same addresses the booking resolves (5 road miles, in the nearest zone).
			qb := `{`
			if tt.selfPickup {
				qb += `"selfPickup":true`
			} else {
				qb += `"dropoff":{"lat":39.036,"lng":-84.23}`
			}
			if tt.selfReturn {
				qb += `,"selfReturn":true`
			} else {
				qb += `,"pickup":{"lat":39.036,"lng":-84.23}`
			}
			q := quoteRes(t, postQuoteWith(newFakeRoutes(), nil, qb+`}`))
			if q.SubtotalCents != tt.subtotal {
				t.Fatalf("quote subtotal = %d, want %d", q.SubtotalCents, tt.subtotal)
			}

			var extra []string
			if tt.selfReturn {
				extra = append(extra, `,"selfReturn":true`)
			}
			holdID := e.holdWith(t, win, tt.selfPickup, 0, extra...)
			dropID := ""
			if !tt.selfPickup {
				dropID = "near"
			}
			w := e.do(http.MethodPost, "/api/bookings", pickupBookBody(holdID, tt.selfPickup, tt.selfReturn, dropID))
			if w.Code != http.StatusCreated {
				t.Fatalf("booking status = %d, body %s", w.Code, w.Body)
			}
			var out bookingResp
			_ = json.Unmarshal(w.Body.Bytes(), &out)
			b, err := e.bookings.Get(context.Background(), out.BookingID)
			if err != nil {
				t.Fatal(err)
			}
			if b.Quote.TotalCents != q.TotalCents || b.Quote.DepositCents != q.DepositCents || b.SelfPickup != tt.selfPickup || b.SelfReturn != tt.selfReturn {
				t.Errorf("booking %+v quote %+v", b, q.Result)
			}
			if len(e.places.storageCalls) != tt.places || len(e.routes.(*fakeRoutes).calls) != tt.routeCalls {
				t.Errorf("places %v, route calls %d", e.places.storageCalls, len(e.routes.(*fakeRoutes).calls))
			}
			if (b.Dropoff == bookings.Address{}) != tt.selfPickup || (b.Pickup == nil) != tt.selfReturn || (b.Handoff != nil) != (tt.selfPickup || tt.selfReturn) {
				t.Errorf("stored addresses %+v / %+v / %+v", b.Dropoff, b.Pickup, b.Handoff)
			}
			if in := e.pay.Inputs(); len(in) != 1 || in[0].AmountCents != q.DepositCents {
				t.Errorf("session = %+v", in)
			}

			webhook := webhookEnv{bookingEnv: e}
			webhook.event("evt_moving_paid", payments.EventCompleted, b.ID)
			e.pay.ParseEvent.SessionID = b.SessionID
			e.pay.ParseEvent.PaymentIntentID = "pi_moving_deposit"
			wantStatus(t, webhook.hook("{}"), http.StatusOK, "")
			expectConfirmationCapture(t, e.bookings.(*bookings.Memory), b.ID, 1)

			receipt := e.do(http.MethodGet, "/api/bookings/"+b.ID, "")
			wantStatus(t, receipt, http.StatusOK, "")
			got := decode(t, receipt)
			if got["status"] != bookings.StatusConfirmed || got["depositCents"] != float64(q.DepositCents) || got["balanceCents"] != float64(q.DueLaterCents) {
				t.Fatalf("receipt payment state: %v", got)
			}
			token, _, err := e.bookings.ManageToken(context.Background(), b.ID)
			if err != nil {
				t.Fatal(err)
			}
			manage := e.do(http.MethodGet, "/api/manage/"+token, "")
			wantStatus(t, manage, http.StatusOK, "")
			if tt.selfReturn && (got["collectionSlot"] == nil || got["handoffAddress"] != "1 Test St" ||
				!strings.Contains(manage.Body.String(), "1 Test St")) {
				t.Fatalf("return appointment or handoff missing: receipt %v, Manage %s", got, manage.Body)
			}

		})
	}
}

func TestSelfPickupPlaceholderGuard(t *testing.T) {
	original := defaultCalendar
	t.Cleanup(func() { defaultCalendar = original })
	defaultCalendar = func() calendar.Config { c := original(); c.Handoff.Label = "[FOUNDER TO CONFIRM]"; return c }
	e := newBookingEnv()
	e.cfg.SelfPickupEnabled = true
	sat := nextSaturday(3)
	if w := e.do(http.MethodPost, "/api/holds", pickupHoldBody(sat, "wke-0800", true)); w.Code != http.StatusBadRequest || errCode(t, w) != "self_pickup_unavailable" {
		t.Errorf("placeholders: %d %s", w.Code, w.Body)
	}
	if calendarFor(e.cfg).Handoff.Enabled {
		t.Error("enabled with placeholders")
	}
	// Each field alone blocks it.
	for name, set := range map[string]func(*calendar.Handoff){
		"label":        func(h *calendar.Handoff) { h.Label = "[FOUNDER TO CONFIRM] x" },
		"address":      func(h *calendar.Handoff) { h.Address = "[FOUNDER TO CONFIRM] x" },
		"instructions": func(h *calendar.Handoff) { h.Instructions = "[FOUNDER TO CONFIRM] x" },
	} {
		t.Run(name, func(t *testing.T) {
			confirmedCalendar(t)
			base := defaultCalendar
			defaultCalendar = func() calendar.Config { c := base(); set(&c.Handoff); return c }
			if calendarFor(e.cfg).Handoff.Enabled {
				t.Error("enabled with one placeholder field")
			}
		})
	}
	// Confirmed values and the env var enable it; without the env var it stays off.
	confirmedCalendar(t)
	if !calendarFor(e.cfg).Handoff.Enabled {
		t.Error("not enabled with confirmed values")
	}
	if calendarFor(config.Config{}).Handoff.Enabled {
		t.Error("enabled without the env var")
	}
}

func TestWarnSelfPickupPlaceholders(t *testing.T) {
	original := defaultCalendar
	t.Cleanup(func() { defaultCalendar = original })
	defaultCalendar = func() calendar.Config { c := original(); c.Handoff.Label = "[FOUNDER TO CONFIRM]"; return c }
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })

	WarnSelfPickupPlaceholders(config.Config{})
	if buf.Len() != 0 {
		t.Errorf("warned with the flag off: %s", buf.String())
	}
	WarnSelfPickupPlaceholders(config.Config{SelfPickupEnabled: true})
	if !strings.Contains(buf.String(), "placeholders") || strings.Contains(buf.String(), "FOUNDER") {
		t.Errorf("log = %q", buf.String())
	}
	buf.Reset()
	confirmedCalendar(t)
	WarnSelfPickupPlaceholders(config.Config{SelfPickupEnabled: true})
	if buf.Len() != 0 {
		t.Errorf("warned with confirmed values: %s", buf.String())
	}
}

func TestBeechmontHandoff(t *testing.T) {
	for _, stage := range []string{"dev", "prod"} {
		handoff := calendarFor(config.Config{Stage: stage, SelfPickupEnabled: true}).Handoff
		if !handoff.Enabled || handoff.Address != "7890 Beechmont Ave, Cincinnati, OH 45255" || len(handoff.Windows) != 20 {
			t.Errorf("%s handoff = %+v", stage, handoff)
		}
	}
}

func TestQuoteSelfPickupUnavailableWhenOff(t *testing.T) {
	rec := &fakeRecorder{}
	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodPost, "/api/quote", strings.NewReader(`{"pricingModel":"visit-zones","selfPickup":true,"selfReturn":true}`))
	r.Header.Set("Content-Type", "application/json")
	NewRouter(RouterDeps{
		Config: config.Config{Hub: testHub, Stage: "prod", SelfPickupEnabled: false},
		Routes: newFakeRoutes(),
		Demand: rec,
	}).ServeHTTP(w, r)
	if w.Code != http.StatusBadRequest || errCode(t, w) != "self_pickup_unavailable" || len(rec.got) != 0 {
		t.Errorf("status %d body %s rows %d", w.Code, w.Body, len(rec.got))
	}
	// Doorstep quotes are unaffected.
	if res := quoteRes(t, func() *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		r := httptest.NewRequest(http.MethodPost, "/api/quote", strings.NewReader(`{"pricingModel":"visit-zones","selfReturn":true,"dropoff":{"lat":39.036,"lng":-84.23}}`))
		r.Header.Set("Content-Type", "application/json")
		NewRouter(RouterDeps{Config: config.Config{Hub: testHub}, Routes: newFakeRoutes()}).ServeHTTP(w, r)
		return w
	}()); res.SubtotalCents != 8000 {
		t.Errorf("doorstep subtotal = %d", res.SubtotalCents)
	}
}

func TestGetSelfPickupBookingWithoutHandoff(t *testing.T) {
	e := pickupEnv(t)
	b := bookings.Booking{
		CheckoutReturnKey: strings.Repeat("e", 64), CheckoutExpiresAt: time.Now().Add(time.Hour).Format(time.RFC3339),
		Status: bookings.StatusConfirmed, Mode: bookings.ModePayment, HoldID: e.holdWith(t, "wke-0800", true, 0), SelfPickup: true,
		Trip: stock.Trip{DropoffDate: "2026-12-05", DropoffWindow: "wke-0800", PickupDate: "2026-12-06", PickupWindow: "wke-1400", Plan: "1w", SelfPickup: true},
	}
	id, err := e.bookings.Create(context.Background(), b, "")
	if err != nil {
		t.Fatal(err)
	}
	w := e.do(http.MethodGet, "/api/bookings/"+id, "")
	var got map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &got)
	if w.Code != http.StatusOK || got["selfPickup"] != true || got["handoffLabel"] != nil || got["handoffAddress"] != nil || got["handoffInstructions"] != nil {
		t.Errorf("status %d body %s", w.Code, w.Body)
	}
}

func TestBookingSelfPickupRetainedPickupOutOfArea(t *testing.T) {
	e := pickupEnv(t)
	e.places.known["ooa"] = places.Place{PlaceID: "ooa", Label: "Far Away", Lat: 41, Lng: -80}
	holdID := e.holdWith(t, "wke-0800", true, 0)
	body := strings.Replace(pickupBookBody(holdID, true, false, ""), `"pickup":{"placeId":"near"}`, `"pickup":{"placeId":"ooa"}`, 1)
	w := e.do(http.MethodPost, "/api/bookings", body)
	if w.Code != http.StatusBadRequest || errCode(t, w) != "out_of_area" {
		t.Fatalf("status %d body %s", w.Code, w.Body)
	}
	if len(e.pay.Inputs()) != 0 {
		t.Error("payment session created")
	}
	if _, err := e.bookings.HoldOwner(context.Background(), holdID); !errors.Is(err, bookings.ErrNotFound) {
		t.Errorf("booking stored: %v", err)
	}
}

// With selfPickup=true each day also carries deliveryWindows (the normal schedule, for the collection day) next to the
// handoff windows; without it the response has no such key, so older callers see the same shape as before.
func TestAvailabilitySelfPickupCarriesDeliveryWindows(t *testing.T) {
	sat := nextSaturday(2)
	q := "from=" + sat.String() + "&to=" + sat.AddDays(2).String()
	e := pickupEnv(t)
	days := func(extra string) []map[string]any {
		t.Helper()
		w := e.do(http.MethodGet, "/api/availability?"+q+extra, "")
		var out struct {
			Days []map[string]any `json:"days"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil || w.Code != http.StatusOK {
			t.Fatalf("status %d err %v body %s", w.Code, err, w.Body)
		}
		return out.Days
	}
	ids := func(v any) []string {
		var out []string
		list, _ := v.([]any)
		for _, x := range list {
			out = append(out, x.(map[string]any)["id"].(string))
		}
		return out
	}

	got := days("&selfPickup=true")
	if len(got) != 3 {
		t.Fatalf("days = %v", got)
	}
	if h, d := ids(got[0]["windows"]), ids(got[0]["deliveryWindows"]); len(h) != 5 || h[0] != "wke-0800" || len(d) != 5 || d[0] != "wke-0800" || d[4] != "wke-1600" {
		t.Errorf("saturday handoff %v delivery %v", h, d)
	}
	if d := ids(got[1]["deliveryWindows"]); len(d) != 5 || d[0] != "wke-0800" {
		t.Errorf("sunday delivery %v", d)
	}
	if d := ids(got[2]["deliveryWindows"]); len(d) != 2 || d[0] != "wkd-1700" || d[1] != "wkd-1900" {
		t.Errorf("monday delivery %v", d)
	}
	// The flags a collection day needs are on the same response.
	for _, k := range []string{"fits", "pickupFits", "blocked"} {
		if _, ok := got[0][k]; !ok {
			t.Errorf("missing %s", k)
		}
	}

	for _, extra := range []string{"", "&selfPickup=false"} {
		for i, d := range days(extra) {
			if _, ok := d["deliveryWindows"]; ok {
				t.Errorf("%q day %d has deliveryWindows", extra, i)
			}
		}
	}
}
