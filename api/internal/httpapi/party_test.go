package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/luke-king-0/Daywagon/api/internal/bookings"
	"github.com/luke-king-0/Daywagon/api/internal/calendar"
	"github.com/luke-king-0/Daywagon/api/internal/config"
	"github.com/luke-king-0/Daywagon/api/internal/funnel"
	"github.com/luke-king-0/Daywagon/api/internal/payments"
	"github.com/luke-king-0/Daywagon/api/internal/pricing"
	"github.com/luke-king-0/Daywagon/api/internal/stock"
)

func nextWeekday(after calendar.Date, wd time.Weekday) calendar.Date {
	d := after
	for d.Weekday() != wd {
		d = d.AddDays(1)
	}
	return d
}

func dateAtNY(t *testing.T, d calendar.Date, hour int) time.Time {
	t.Helper()
	tm, err := time.ParseInLocation("2006-01-02", string(d), calendar.NewYork())
	if err != nil {
		t.Fatalf("parse %s: %v", d, err)
	}
	return time.Date(tm.Year(), tm.Month(), tm.Day(), hour, 0, 0, 0, calendar.NewYork())
}

func TestPartyQuotePricingAndDemand(t *testing.T) {
	rec := &fakeRecorder{}
	r := fixtureRouter(RouterDeps{
		Config:   config.Config{Hub: testHub, Stage: "dev", SelfPickupEnabled: true},
		Routes:   newFakeRoutes(),
		Demand:   rec,
		Payments: &payments.Fake{},
	})

	// GET /api/pricing exposes party catalogue.
	pw := httptest.NewRecorder()
	r.ServeHTTP(pw, httptest.NewRequest(http.MethodGet, "/api/pricing", nil))
	if pw.Code != http.StatusOK {
		t.Fatalf("pricing: %d %s", pw.Code, pw.Body)
	}
	var pr struct {
		Party pricing.PartyConfig `json:"party"`
	}
	if err := json.Unmarshal(pw.Body.Bytes(), &pr); err != nil {
		t.Fatalf("decode pricing: %v", err)
	}
	if pr.Party.PickupMinimumCents != 3500 || pr.Party.MinOrderCents != 5000 || pr.Party.Items["chairs"].Max != 48 {
		t.Fatalf("unexpected party pricing: %+v", pr.Party)
	}

	// POST /api/quote with one dropoff address (24 guests = 24 chairs + 4 tables, ~5 mi).
	body := `{"product":"party","items":{"chairs":24,"tables6":4},"dropoff":{"lat":39.036,"lng":-84.23},"plan":"party-weekend"}`
	qw := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/quote", strings.NewReader(quoteBody(body)))
	req.Header.Set("Content-Type", "application/json")
	r.ServeHTTP(qw, req)
	if qw.Code != http.StatusOK {
		t.Fatalf("party quote: %d %s", qw.Code, qw.Body)
	}
	var q pricing.Result
	if err := json.Unmarshal(qw.Body.Bytes(), &q); err != nil {
		t.Fatalf("decode quote: %v", err)
	}
	if q.TotalCents != 17187 || q.DepositCents != 2500 || q.TaxCents != 1087 || q.Tax != nil {
		t.Errorf("unexpected party quote: %+v", q)
	}
	if len(rec.got) != 1 || rec.got[0].Product != pricing.Party || rec.got[0].Items["chairs"] != 24 {
		t.Errorf("demand entry = %+v", rec.got)
	}

	// Cooler-only and below delivery minimum rejected.
	for _, tc := range []struct {
		body, code string
	}{
		{`{"product":"party","items":{"coolers":1},"dropoff":{"lat":39.036,"lng":-84.23}}`, "invalid_party_items"},
		{`{"product":"party","items":{"chairs":10},"dropoff":{"lat":39.036,"lng":-84.23}}`, "party_delivery_minimum"},
	} {
		w := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/api/quote", strings.NewReader(quoteBody(tc.body)))
		req.Header.Set("Content-Type", "application/json")
		r.ServeHTTP(w, req)
		if w.Code != http.StatusBadRequest || errCode(t, w) != tc.code {
			t.Errorf("%s: got %d %s, want 400 %s", tc.body, w.Code, w.Body, tc.code)
		}
	}
}

func TestPartyAvailabilityHoldBookingAndManageFlow(t *testing.T) {
	cal := calendar.DefaultConfig()
	today := cal.Today(time.Now())
	sat1 := nextWeekday(today.AddDays(10), time.Saturday)
	fri1, sun1 := sat1.AddDays(-1), sat1.AddDays(1)
	sat2 := sat1.AddDays(7)
	fri2, mon2 := sat2.AddDays(-1), sat2.AddDays(2)

	st := stock.NewMemory(stock.DefaultConfig().Limits)
	bs := bookings.NewMemoryWithStock(st)
	pay := &payments.Fake{}
	pl := newFakePlaces()
	cfg := config.Config{Stage: "local", Hub: testHub, PublicBaseURL: "https://rent.example.test"}
	fc := funnel.NewMemory()
	r := fixtureRouter(RouterDeps{
		Config:   cfg,
		Places:   pl,
		Routes:   newFakeRoutes(),
		Stock:    st,
		Payments: pay,
		Bookings: bs,
		Funnel:   fc,
	})

	qw := httptest.NewRecorder()
	qr := httptest.NewRequest(http.MethodPost, "/api/quote", strings.NewReader(quoteBody(
		`{"product":"party","items":{"chairs":24,"tables6":4,"fourInARow":1,"stackingBlocks":1},"dropoff":{"lat":39.036,"lng":-84.23},"plan":"party-weekend"}`)))
	qr.Header.Set("Content-Type", "application/json")
	r.ServeHTTP(qw, qr)
	quote := quoteRes(t, qw)

	// 1. Availability for party SKUs.
	aw := httptest.NewRecorder()
	r.ServeHTTP(aw, httptest.NewRequest(http.MethodGet, "/api/availability?from="+fri1.String()+"&to="+mon2.String()+"&product=party&chairs=24&tables6=4&fourInARow=1&stackingBlocks=1", nil))
	if aw.Code != http.StatusOK {
		t.Fatalf("availability: %d %s", aw.Code, aw.Body)
	}
	var avail struct {
		Days []availabilityDay `json:"days"`
	}
	if err := json.Unmarshal(aw.Body.Bytes(), &avail); err != nil {
		t.Fatalf("decode avail: %v", err)
	}
	if len(avail.Days) == 0 || !avail.Days[0].Fits {
		t.Fatalf("expected fitting party days, got %+v", avail.Days)
	}

	// Reject cooler-only availability.
	badAvail := httptest.NewRecorder()
	r.ServeHTTP(badAvail, httptest.NewRequest(http.MethodGet, "/api/availability?from="+fri1.String()+"&to="+sun1.String()+"&product=party&coolers=1", nil))
	if badAvail.Code != http.StatusBadRequest || errCode(t, badAvail) != "invalid_party_items" {
		t.Fatalf("cooler-only avail: %d %s", badAvail.Code, badAvail.Body)
	}

	// 2. Hold requires partyDate.
	noPartyReq := httptest.NewRequest(http.MethodPost, "/api/holds", strings.NewReader(
		`{"product":"party","items":{"chairs":24,"tables6":4,"fourInARow":1,"stackingBlocks":1},"dropoffDate":"`+fri1.String()+`","dropoffWindow":"wkd-1700","pickupDate":"`+sun1.String()+`","pickupWindow":"wke-1400","plan":"party-weekend"}`))
	noPartyReq.Header.Set("Content-Type", "application/json")
	noPartyHold := httptest.NewRecorder()
	r.ServeHTTP(noPartyHold, noPartyReq)
	if noPartyHold.Code != http.StatusBadRequest || errCode(t, noPartyHold) != "invalid_date" {
		t.Fatalf("hold without partyDate: %d %s", noPartyHold.Code, noPartyHold.Body)
	}

	// Valid party hold.
	holdReq := httptest.NewRequest(http.MethodPost, "/api/holds", strings.NewReader(
		`{"product":"party","items":{"chairs":24,"tables6":4,"fourInARow":1,"stackingBlocks":1},"partyDate":"`+sat1.String()+`","dropoffDate":"`+fri1.String()+`","dropoffWindow":"wkd-1700","pickupDate":"`+sun1.String()+`","pickupWindow":"wke-1400","plan":"party-weekend"}`))
	holdReq.Header.Set("Content-Type", "application/json")
	hw := httptest.NewRecorder()
	r.ServeHTTP(hw, holdReq)
	if hw.Code != http.StatusCreated {
		t.Fatalf("party hold: %d %s", hw.Code, hw.Body)
	}
	var holdResp struct {
		HoldID string `json:"holdId"`
	}
	if err := json.Unmarshal(hw.Body.Bytes(), &holdResp); err != nil {
		t.Fatalf("decode hold: %v", err)
	}

	// 3. Create party booking (one dropoff address, copied to pickup, single place lookup).
	bw := httptest.NewRecorder()
	partyBody := `{
		"product":"party",
		"items":{"chairs":24,"tables6":4,"coolers":0,"fourInARow":1,"stackingBlocks":1},
		"submissionId":"11111111-1111-4111-8111-111111111111",
		"holdId":"` + holdResp.HoldID + `",
		"plan":"party-weekend",
		"partyDate":"` + sat1.String() + `",
		"dropoffDate":"` + fri1.String() + `",
		"dropoffWindow":"wkd-1700",
		"pickupDate":"` + sun1.String() + `",
		"pickupWindow":"wke-1400",
		"dropoff":{"placeId":"near"},
		"contact":{"name":"Pat Party","phone":"5135550199","email":"pat@example.com"},
		"notes":"Leave at: Driveway. Stairs: no.",
		"agreedTerms":true,
		"termsVersion":"` + pricing.DefaultConfig().TermsVersion + `"
	}`
	changed := httptest.NewRecorder()
	r.ServeHTTP(changed, postBooking(strings.Replace(partyBody, `"chairs":24`, `"chairs":25`, 1)))
	wantStatus(t, changed, http.StatusConflict, "hold_mismatch")
	r.ServeHTTP(bw, postBooking(partyBody))
	if bw.Code != http.StatusCreated {
		t.Fatalf("create party booking: %d %s", bw.Code, bw.Body)
	}
	if len(pl.storageCalls) != 1 {
		t.Errorf("party single-address place calls = %v, want 1", pl.storageCalls)
	}
	var bResp struct {
		BookingID string `json:"bookingId"`
	}
	if err := json.Unmarshal(bw.Body.Bytes(), &bResp); err != nil {
		t.Fatalf("decode booking: %v", err)
	}

	saved, err := bs.Get(context.Background(), bResp.BookingID)
	if err != nil {
		t.Fatal(err)
	}
	if saved.Quote.TotalCents != quote.TotalCents || saved.Quote.DepositCents != quote.DepositCents {
		t.Fatalf("checkout quote differs from storefront: %+v vs %+v", saved.Quote, quote.Result)
	}
	if saved.Quote.Tax != nil || saved.Quote.DepositCents != 2500 || saved.Quote.TotalCents != 24659 ||
		saved.Quote.TaxCents != 1559 || saved.Quote.DueLaterCents != 22159 {
		t.Fatalf("unexpected saved party quote: %+v", saved.Quote)
	}

	if inputs := pay.Inputs(); len(inputs) != 1 || inputs[0].AmountCents != saved.Quote.DepositCents {
		t.Fatal("party checkout did not charge the saved deposit")
	}

	// Complete the same checkout through the webhook, then capture its confirmation.
	ctx := context.Background()
	pay.ParseEvent = payments.Event{
		ID: "evt_party_rehearsal", Type: payments.EventCompleted, BookingID: bResp.BookingID,
		SessionID: saved.SessionID, PaymentStatus: "paid", PaymentIntentID: "pi_party_1",
	}
	hook := httptest.NewRecorder()
	r.ServeHTTP(hook, httptest.NewRequest(http.MethodPost, "/api/stripe/webhook", strings.NewReader("{}")))
	wantStatus(t, hook, http.StatusOK, "")
	expectConfirmationCapture(t, bs, bResp.BookingID, 1)
	token, _, err := bs.ManageToken(ctx, bResp.BookingID)
	if err != nil {
		t.Fatalf("ManageToken: %v", err)
	}

	// 4. GET /api/bookings/{id} exposes product, items, partyDate and 48h cancelDeadline.
	sw := httptest.NewRecorder()
	r.ServeHTTP(sw, httptest.NewRequest(http.MethodGet, "/api/bookings/"+bResp.BookingID, nil))
	if sw.Code != http.StatusOK {
		t.Fatalf("get booking: %d %s", sw.Code, sw.Body)
	}
	var status bookingStatusJSON
	if err := json.Unmarshal(sw.Body.Bytes(), &status); err != nil {
		t.Fatalf("decode status: %v", err)
	}
	if status.Status != bookings.StatusConfirmed || status.DepositCents != 2500 || status.BalanceCents != 22159 {
		t.Fatalf("receipt payment state: %+v", status)
	}
	if status.Product != pricing.Party || status.PartyDate != sat1.String() || status.Items["chairs"] != 24 || status.Items["coolers"] != 0 || status.Items[pricing.FourInARow] != 1 || status.Items[pricing.StackingBlocks] != 1 {
		t.Errorf("unexpected status: %+v", status)
	}
	wantDeadline := dateAtNY(t, fri1.AddDays(-2), 17)
	if got, err := time.Parse(time.RFC3339, status.CancelDeadline); err != nil || !got.Equal(wantDeadline) {
		t.Errorf("cancelDeadline = %q, want %s", status.CancelDeadline, wantDeadline.Format(time.RFC3339))
	}

	// 5. Manage view shows 48-hour policy, product, items, partyDate.
	mw := httptest.NewRecorder()
	r.ServeHTTP(mw, httptest.NewRequest(http.MethodGet, "/api/manage/"+token, nil))
	if mw.Code != http.StatusOK {
		t.Fatalf("manage view: %d %s", mw.Code, mw.Body)
	}
	var mv manageViewJSON
	if err := json.Unmarshal(mw.Body.Bytes(), &mv); err != nil {
		t.Fatalf("decode manage view: %v", err)
	}
	if mv.Product != pricing.Party || mv.PartyDate != sat1.String() || mv.CancelFreeHours != 48 || mv.Items["chairs"] != 24 || mv.Items["tables6"] != 4 || mv.Items[pricing.FourInARow] != 1 || mv.Items[pricing.StackingBlocks] != 1 {
		t.Errorf("unexpected manage view: %+v", mv)
	}

	// 6. Manage availability works for party bookings and excludes own hold.
	maw := httptest.NewRecorder()
	r.ServeHTTP(maw, httptest.NewRequest(http.MethodGet, "/api/manage/"+token+"/availability?from="+fri1.String()+"&to="+mon2.String()+"&product=party&chairs=24&tables6=4&fourInARow=1&stackingBlocks=1", nil))
	if maw.Code != http.StatusOK {
		t.Fatalf("manage availability: %d %s", maw.Code, maw.Body)
	}

	// 7. Manage reschedule requires explicit partyDate on party bookings.
	noPartyResch := httptest.NewRequest(http.MethodPost, "/api/manage/"+token+"/reschedule", strings.NewReader(
		`{"dropoffDate":"`+fri2.String()+`","dropoffWindow":"wkd-1700","pickupDate":"`+mon2.String()+`","pickupWindow":"wkd-1900"}`))
	noPartyResch.Header.Set("Content-Type", "application/json")
	noPartyRw := httptest.NewRecorder()
	r.ServeHTTP(noPartyRw, noPartyResch)
	if noPartyRw.Code != http.StatusBadRequest || errCode(t, noPartyRw) != "invalid_date" {
		t.Fatalf("reschedule without partyDate: %d %s", noPartyRw.Code, noPartyRw.Body)
	}

	// Manage reschedule to next Saturday (Fri -> Mon) updates partyDate and stock atomically.
	reschReq := httptest.NewRequest(http.MethodPost, "/api/manage/"+token+"/reschedule", strings.NewReader(
		`{"partyDate":"`+sat2.String()+`","dropoffDate":"`+fri2.String()+`","dropoffWindow":"wkd-1700","pickupDate":"`+mon2.String()+`","pickupWindow":"wkd-1900"}`))
	reschReq.Header.Set("Content-Type", "application/json")
	rw := httptest.NewRecorder()
	r.ServeHTTP(rw, reschReq)
	if rw.Code != http.StatusOK {
		t.Fatalf("manage reschedule: %d %s", rw.Code, rw.Body)
	}
	var mv2 manageViewJSON
	if err := json.Unmarshal(rw.Body.Bytes(), &mv2); err != nil {
		t.Fatalf("decode reschedule: %v", err)
	}
	if mv2.PartyDate != sat2.String() || mv2.DropoffDate != fri2.String() || mv2.PickupDate != mon2.String() {
		t.Errorf("rescheduled view = %+v", mv2)
	}

	// 8. 48-hour cancel rule: at 49h before fri2 17:00 -> full refund; at 47h before -> deposit kept.
	origNow := manageNow
	t.Cleanup(func() { manageNow = origNow })
	fri2Start := dateAtNY(t, fri2, 17)
	manageNow = func() time.Time { return fri2Start.Add(-49 * time.Hour) }
	mw49 := httptest.NewRecorder()
	r.ServeHTTP(mw49, httptest.NewRequest(http.MethodGet, "/api/manage/"+token, nil))
	var v49 manageViewJSON
	_ = json.Unmarshal(mw49.Body.Bytes(), &v49)
	if v49.CancelRefundCents != 2500 || !v49.CanReschedule {
		t.Errorf("at 49h: refund=%d canReschedule=%v, want 2500 true", v49.CancelRefundCents, v49.CanReschedule)
	}
	manageNow = func() time.Time { return fri2Start.Add(-47 * time.Hour) }
	mw47 := httptest.NewRecorder()
	r.ServeHTTP(mw47, httptest.NewRequest(http.MethodGet, "/api/manage/"+token, nil))
	var v47 manageViewJSON
	_ = json.Unmarshal(mw47.Body.Bytes(), &v47)
	if v47.CancelRefundCents != 0 || v47.CanReschedule {
		t.Errorf("at 47h: refund=%d canReschedule=%v, want 0 false", v47.CancelRefundCents, v47.CanReschedule)
	}

	// 9. Funnel event with product=party.
	evReq := httptest.NewRequest(http.MethodPost, "/api/events", strings.NewReader(`{"name":"quote_shown","product":"party"}`))
	evReq.Header.Set("Content-Type", "application/json")
	ew := httptest.NewRecorder()
	r.ServeHTTP(ew, evReq)
	if ew.Code != http.StatusNoContent {
		t.Fatalf("party event: %d %s", ew.Code, ew.Body)
	}
	month, day := time.Now().In(cal.Location).Format("2006-01"), time.Now().In(cal.Location).Format("2006-01-02")
	if got := fc.Count(month, day, "party_quote_shown"); got != 1 {
		t.Errorf("party_quote_shown count = %d, want 1", got)
	}
}

func TestPartyWebhookConfirmAndExpire(t *testing.T) {
	cal := calendar.DefaultConfig()
	sat := nextWeekday(cal.Today(time.Now()).AddDays(12), time.Saturday)
	fri, sun := sat.AddDays(-1), sat.AddDays(1)

	e := newWebhookEnv()
	r := fixtureRouter(RouterDeps{
		Config:   e.cfg,
		Places:   e.places,
		Routes:   e.routes,
		Stock:    e.stock,
		Payments: e.pay,
		Bookings: e.bookings,
	})

	mkParty := func(subID, dropWin, pickWin string) (string, string) {
		t.Helper()
		hw := httptest.NewRecorder()
		hr := httptest.NewRequest(http.MethodPost, "/api/holds", strings.NewReader(
			`{"product":"party","items":{"chairs":20,"tables6":2},"partyDate":"`+sat.String()+`","dropoffDate":"`+fri.String()+`","dropoffWindow":"`+dropWin+`","pickupDate":"`+sun.String()+`","pickupWindow":"`+pickWin+`","plan":"party-weekend"}`))
		hr.Header.Set("Content-Type", "application/json")
		r.ServeHTTP(hw, hr)
		if hw.Code != http.StatusCreated {
			t.Fatalf("hold: %d %s", hw.Code, hw.Body)
		}
		var h struct {
			HoldID string `json:"holdId"`
		}
		_ = json.Unmarshal(hw.Body.Bytes(), &h)
		bw := httptest.NewRecorder()
		r.ServeHTTP(bw, postBooking(`{
			"product":"party","items":{"chairs":20,"tables6":2},
			"submissionId":"`+subID+`","holdId":"`+h.HoldID+`","plan":"party-weekend",
			"partyDate":"`+sat.String()+`","dropoffDate":"`+fri.String()+`","dropoffWindow":"`+dropWin+`",
			"pickupDate":"`+sun.String()+`","pickupWindow":"`+pickWin+`",
			"dropoff":{"placeId":"near"},
			"contact":{"name":"Pat Party","phone":"5135550199","email":"pat@example.com"},
			"agreedTerms":true,"termsVersion":"`+pricing.DefaultConfig().TermsVersion+`"
		}`))
		if bw.Code != http.StatusCreated {
			t.Fatalf("book: %d %s", bw.Code, bw.Body)
		}
		var out bookingResp
		_ = json.Unmarshal(bw.Body.Bytes(), &out)
		return out.BookingID, h.HoldID
	}

	// Completed payment confirms hold and notifies.
	id1, hold1 := mkParty("22222222-2222-4222-8222-222222222222", "wkd-1700", "wke-1400")
	e.event("evt_party_ok", payments.EventCompleted, id1)
	if w := e.hook(`{}`, "Stripe-Signature", "t=1,v1=ok"); w.Code != http.StatusOK {
		t.Fatalf("webhook completed: %d %s", w.Code, w.Body)
	}
	if b := e.booking(t, id1); b.Status != bookings.StatusConfirmed || b.Product != pricing.Party {
		t.Errorf("confirmed party booking = %+v", b)
	}
	if st := e.holdStatus(t, hold1); st != stock.StatusConfirmed {
		t.Errorf("hold status = %q, want confirmed", st)
	}
	if pendingConfirmations(t, e.queue) != 1 {
		t.Errorf("notify count = %d, want 1", pendingConfirmations(t, e.queue))
	}

	// Expired session releases party hold and expires booking.
	id2, hold2 := mkParty("33333333-3333-4333-8333-333333333333", "wkd-1900", "wke-1600")
	e.expiredEvent(t, "evt_party_exp", id2)
	if w := e.hook(`{}`, "Stripe-Signature", "t=1,v1=ok"); w.Code != http.StatusOK {
		t.Fatalf("webhook expired: %d %s", w.Code, w.Body)
	}
	if b := e.booking(t, id2); b.Status != bookings.StatusExpired {
		t.Errorf("expired party booking status = %q", b.Status)
	}
	if st := e.holdStatus(t, hold2); st != stock.StatusReleased {
		t.Errorf("released hold status = %q", st)
	}
}

func TestPartyStockLimitAndDatedShortage(t *testing.T) {
	limits := stock.DefaultConfig().Limits
	limits[pricing.Tables6] = 5
	st := stock.NewMemory(limits)
	d := nextSaturday(10)
	_, err := st.Hold(context.Background(), stock.HoldReq{Days: []calendar.Date{d}, Need: stock.Need{pricing.Tables6: 2}, ExpiresAt: time.Now().Add(time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	r := fixtureRouter(RouterDeps{Stock: st})
	get := func(path string, out any) {
		t.Helper()
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
		if w.Code != http.StatusOK {
			t.Fatalf("status %d", w.Code)
		}
		if err := json.Unmarshal(w.Body.Bytes(), out); err != nil {
			t.Fatal(err)
		}
	}
	var catalogue pricingResponse
	get("/api/pricing", &catalogue)
	if catalogue.Owned[pricing.Tables6] != 5 {
		t.Fatalf("owned = %v", catalogue.Owned)
	}
	var result struct{ Days []availabilityDay }
	get("/api/availability?product=party&tables6=4&from="+d.String()+"&to="+d.String(), &result)
	if len(result.Days) != 1 || result.Days[0].Shortages[pricing.Tables6] != 3 || result.Days[0].Fits {
		t.Fatalf("days = %+v", result.Days)
	}
}

func TestPartyAvailabilityDistinguishesHeldGames(t *testing.T) {
	day := nextWeekday(calendar.DefaultConfig().Today(time.Now()).AddDays(10), time.Friday)
	games := []string{pricing.FourInARow, pricing.StackingBlocks}
	for _, held := range games {
		st := stock.NewMemory(stock.DefaultConfig().Limits)
		_, err := st.Hold(context.Background(), stock.HoldReq{Days: []calendar.Date{day}, Need: stock.Need{held: 1}, ExpiresAt: time.Now().Add(time.Hour)})
		if err != nil {
			t.Fatal(err)
		}
		r := fixtureRouter(RouterDeps{Stock: st})
		for _, requested := range games {
			w := httptest.NewRecorder()
			r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/availability?from="+day.String()+"&to="+day.String()+"&product=party&chairs=12&"+requested+"=1", nil))
			var result struct{ Days []availabilityDay }
			if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &result) != nil || len(result.Days) != 1 {
				t.Fatalf("availability: %d %s", w.Code, w.Body)
			}
			got := result.Days[0]
			remaining, short := got.Shortages[requested]
			if got.Fits != (held != requested) || short != (held == requested) || remaining != 0 {
				t.Errorf("held %s, requested %s: %+v", held, requested, got)
			}
		}
	}
}

func TestPartyBookingFingerprintDistinguishesGames(t *testing.T) {
	r := bookingRequest{Product: pricing.Party, Items: map[string]int{"chairs": 12}}
	fingerprint := func() string { return r.fingerprint(bookings.Contact{}, pricing.PartyPlan) }
	without := fingerprint()
	r.Items[pricing.FourInARow] = 0
	r.Items[pricing.StackingBlocks] = 0
	if fingerprint() != without {
		t.Fatal("explicit zero games changed the fingerprint")
	}
	r.Items[pricing.FourInARow] = 1
	four := fingerprint()
	r.Items[pricing.FourInARow] = 0
	r.Items[pricing.StackingBlocks] = 1
	blocks := fingerprint()
	if four == blocks || four == without || blocks == without {
		t.Fatal("distinct game selections share a booking fingerprint")
	}
}
