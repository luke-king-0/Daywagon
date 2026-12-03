package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/luke-king-0/Daywagon/api/internal/balance"
	"github.com/luke-king-0/Daywagon/api/internal/bookings"
	"github.com/luke-king-0/Daywagon/api/internal/payments"
	"github.com/luke-king-0/Daywagon/api/internal/places"
	"github.com/luke-king-0/Daywagon/api/internal/pricing"
)

type taxFixturePlaces struct{ *fakePlaces }

func (f taxFixturePlaces) Resolve(ctx context.Context, id string) (places.Place, error) {
	return f.ResolveForStorage(ctx, id)
}

type ohioRateFixture struct {
	address pricing.TaxAddress
	rate    float64
	calls   int
}

func (f *ohioRateFixture) RoundTrip(r *http.Request) (*http.Response, error) {
	f.calls++
	var in struct {
		Address pricing.TaxAddress `json:"inputAddress"`
		Date    string             `json:"date"`
	}
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil || in.Address != f.address || in.Date != "12/03/2026" {
		return nil, fmt.Errorf("unexpected Ohio fixture request")
	}
	address, err := json.Marshal(f.address)
	if err != nil {
		return nil, err
	}
	rates := "[]"
	if f.rate != 0 {
		rates = fmt.Sprintf(`[{"stateFips":"39","countyFips":"39025","totalTaxRate":%g}]`, f.rate)
	}
	body := fmt.Sprintf(`{"addressStatus":"Found","foundAddress":{"address":%s},"taxRates":{"date":"2026-12-03","salesTaxRateData":%s}}`, address, rates)
	return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body))}, nil
}

func TestTaxRehearsalCheckout(t *testing.T) {
	for _, tc := range []struct {
		state      string
		selfPickup bool
	}{{"OH", false}, {"KY", false}, {"OH", true}, {"KY", true}} {
		state := tc.state
		t.Run(fmt.Sprintf("%s/selfPickup=%t", state, tc.selfPickup), func(t *testing.T) {
			e := newWebhookEnv()
			e.cfg.Stage = "local"
			confirmedCalendar(t)
			e.cfg.SelfPickupEnabled = true
			other := "KY"
			zip := "45102"
			if state == "KY" {
				zip = "41071"
				other = "OH"
			}
			address := pricing.TaxAddress{Street: "1 Near St", City: "Fixture City", State: state, ZIP: zip}
			ohio := &ohioRateFixture{address: address, rate: 0.07}
			pick := e.places.known["near"]
			pick.PlaceID = "collection"
			e.places.known[pick.PlaceID] = pick
			fixture := &TaxRehearsal{Date: "2026-12-03", OhioFixture: ohio, Handoff: address, Delivery: map[string]pricing.TaxAddress{
				"near": address, "collection": {Street: "2 Other St", City: "Other City", State: other, ZIP: "41071"},
			}}
			h := fixtureRouter(RouterDeps{Config: e.cfg, Places: taxFixturePlaces{e.places}, Routes: e.routes, Stock: e.stock, Bookings: e.bookings, Payments: e.pay, TaxRehearsal: fixture})
			call := func(method, path, body string) *httptest.ResponseRecorder {
				w := httptest.NewRecorder()
				r := httptest.NewRequest(method, path, strings.NewReader(body))
				r.Header.Set("Content-Type", "application/json")
				h.ServeHTTP(w, r)
				return w
			}
			q := call(http.MethodPost, "/api/quote", fmt.Sprintf(`{"pricingModel":"visit-zones","selfPickup":%t,"dropoffPlaceId":"near","dropoff":{"lat":0,"lng":0},"pickup":{"lat":39.036,"lng":-84.23}}`, tc.selfPickup))
			wantStatus(t, q, http.StatusOK, "")
			var estimate pricing.Result
			if err := json.Unmarshal(q.Body.Bytes(), &estimate); err != nil {
				t.Fatal(err)
			}
			rate := int64(600)
			if state == "OH" {
				rate = 700
			}
			if estimate.Tax == nil || estimate.Tax.RateBasisPoints != rate || estimate.Tax.Date != fixture.Date ||
				estimate.Tax.TaxableCents != estimate.SubtotalCents || estimate.TaxCents != (estimate.SubtotalCents*rate+5000)/10000 {
				t.Fatalf("wrong possession tax: %+v", estimate)
			}
			hold := e.holdWith(t, "wke-0800", tc.selfPickup, 0)
			book := func(total int64) string {
				if tc.selfPickup {
					request := strings.Replace(pickupBookBody(hold, true, false, ""), `"placeId":"near"`, `"placeId":"collection"`, 1)
					return strings.TrimSuffix(request, "}") + fmt.Sprintf(`,"acceptedTotalCents":%d}`, total)
				}
				return bookBody(hold, "near", "collection", goodContact, fmt.Sprintf(`,"acceptedTotalCents":%d`, total))
			}
			accepted := estimate
			if state == "OH" {
				ohio.rate = 0
				wantStatus(t, call(http.MethodPost, "/api/bookings", book(estimate.TotalCents)), http.StatusUnprocessableEntity, "tax_unresolved")
				ohio.rate = .08
				w := call(http.MethodPost, "/api/bookings", book(estimate.TotalCents))
				wantStatus(t, w, http.StatusConflict, "total_changed")
				var revised struct{ Quote pricing.Result }
				if err := json.Unmarshal(w.Body.Bytes(), &revised); err != nil {
					t.Fatal(err)
				}
				accepted = revised.Quote
				if accepted.TotalCents <= estimate.TotalCents || accepted.Tax == nil || accepted.Tax.RateBasisPoints != 800 {
					t.Fatalf("wrong revised total: %+v", accepted)
				}
			}
			if len(e.pay.Inputs()) != 0 {
				t.Fatal("payment began before total acceptance")
			}
			body := book(accepted.TotalCents)
			e.pay.LoseCreateReply = true
			wantStatus(t, call(http.MethodPost, "/api/bookings", body), http.StatusBadGateway, "payments_unavailable")
			if len(e.pay.Inputs()) != 1 {
				t.Fatal("expected one simulated deposit checkout")
			}
			input := e.pay.Inputs()[0]
			id := input.BookingID
			if input.AmountCents != accepted.DepositCents {
				t.Fatalf("deposit = %d, want %d", input.AmountCents, accepted.DepositCents)
			}
			ohio.rate = .09
			calls := ohio.calls
			e.pay.LoseCreateReply = false
			retry := call(http.MethodPost, "/api/bookings", body)
			wantStatus(t, retry, http.StatusOK, "")
			if decodeBookingResp(t, retry).BookingID != id || e.pay.SessionsCreated() != 1 || ohio.calls != calls {
				t.Fatal("replay repriced or opened a duplicate payment")
			}
			saved := e.booking(t, id)
			if saved.Quote.TotalCents != accepted.TotalCents || saved.Quote.Tax == nil || *saved.Quote.Tax != *accepted.Tax {
				t.Fatalf("booking tax changed: %+v", saved.Quote)
			}
			e.event("evt_tax", payments.EventCompleted, id)
			e.pay.ParseEvent.SessionID = saved.SessionID
			e.pay.ParseEvent.PaymentIntentID = "pi_fixture_deposit"
			e.pay.ParseEvent.CustomerID = "cus_tax_fixture"
			wantStatus(t, e.hook("{}"), http.StatusOK, "")
			saved = e.booking(t, id)
			if saved.Status != bookings.StatusConfirmed {
				t.Fatalf("payment not recorded: %s", saved.Status)
			}
			receipt := call(http.MethodGet, "/api/bookings/"+id, "")
			wantStatus(t, receipt, http.StatusOK, "")
			got := decode(t, receipt)
			if got["totalCents"] != float64(accepted.TotalCents) || got["balanceCents"] != float64(accepted.TotalCents-input.AmountCents) {
				t.Fatalf("receipt disagrees with saved total and balance: %v", got)
			}
			ctx := context.Background()
			if err := e.bookings.SetStatus(ctx, id, bookings.StatusConfirmed, bookings.StatusDelivered); err != nil {
				t.Fatal(err)
			}
			if result, err := balance.Charge(ctx, e.bookings, e.pay, saved, 0); err != nil || result != balance.ResultPaid {
				t.Fatalf("simulated balance: %s %v", result, err)
			}
			paid := e.booking(t, id)
			intent, err := e.pay.RetrieveIntent(ctx, paid.BalancePaymentIntentID)
			if err != nil || intent.AmountCents != accepted.DueLaterCents ||
				intent.AmountCents+input.AmountCents != accepted.TotalCents || e.pay.CreatedCharges() != 1 {
				t.Fatalf("balance payment disagrees with saved quote: %+v %v", intent, err)
			}

		})
	}
}

func TestTaxRehearsalRejectsUnverifiedDelivery(t *testing.T) {
	for _, mismatch := range []bool{false, true} {
		t.Run(fmt.Sprintf("mismatch=%t", mismatch), func(t *testing.T) {
			e := newWebhookEnv()
			e.cfg.Stage = "local"
			confirmedCalendar(t)
			fixture := &TaxRehearsal{Date: "2026-12-03"}
			if mismatch {
				address := pricing.TaxAddress{Street: "1 Near St", City: "Fixture City", State: "KY", ZIP: "41071"}
				fixture.Delivery = map[string]pricing.TaxAddress{"near": address, "other": address}
				place := e.places.known["near"]
				place.PlaceID = "other"
				e.places.known["near"] = place
			}
			h := fixtureRouter(RouterDeps{Config: e.cfg, Places: taxFixturePlaces{e.places}, Routes: e.routes, Stock: e.stock, Bookings: e.bookings, Payments: e.pay, TaxRehearsal: fixture})
			quote := httptest.NewRequest(http.MethodPost, "/api/quote", strings.NewReader(`{"pricingModel":"visit-zones","dropoffPlaceId":"near","dropoff":{"lat":39.036,"lng":-84.23},"pickup":{"lat":39.036,"lng":-84.23}}`))
			quote.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()
			h.ServeHTTP(w, quote)
			wantStatus(t, w, http.StatusUnprocessableEntity, "tax_unresolved")

			hold := e.holdWith(t, "wke-0800", false, 0)
			w = httptest.NewRecorder()
			h.ServeHTTP(w, postBooking(bookBody(hold, "near", "near", goodContact, "")))
			wantStatus(t, w, http.StatusUnprocessableEntity, "tax_unresolved")
			if len(e.pay.Inputs()) != 0 {
				t.Fatal("payment began with unresolved tax")
			}
		})
	}
}

func TestTaxRehearsalDisabledOutsideFakeEnvironments(t *testing.T) {
	for _, tc := range []struct {
		name, stage string
		pay         payments.Checkout
	}{
		{"production with fake payments", "prod", &payments.Fake{}},
		{"local with real processor", "local", &payments.Stripe{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newWebhookEnv()
			e.cfg.Stage = tc.stage
			h := fixtureRouter(RouterDeps{Config: e.cfg, Routes: e.routes, Payments: tc.pay, TaxRehearsal: &TaxRehearsal{}})
			req := httptest.NewRequest(http.MethodPost, "/api/quote", strings.NewReader(`{"pricingModel":"visit-zones","dropoff":{"lat":39.036,"lng":-84.23},"pickup":{"lat":39.036,"lng":-84.23}}`))
			req.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()
			h.ServeHTTP(w, req)
			wantStatus(t, w, http.StatusOK, "")
			var q pricing.Result
			if err := json.Unmarshal(w.Body.Bytes(), &q); err != nil {
				t.Fatal(err)
			}
			if q.Tax != nil {
				t.Fatalf("unexpected rehearsal tax in legacy quote: %+v", q)
			}
		})
	}
}
