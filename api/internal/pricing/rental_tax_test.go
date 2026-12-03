package pricing_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/luke-king-0/Daywagon/api/internal/bookings"
	"github.com/luke-king-0/Daywagon/api/internal/pricing"
)

type finderFixture func(*http.Request) (*http.Response, error)

func (f finderFixture) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

const fixtureEndpoint = "https://finder.invalid/finder/api/v1/tax-rates/address"
const fixtureDate = "2026-08-13"

func finderBody(a pricing.TaxAddress, rate float64) string {
	address, _ := json.Marshal(a)
	return fmt.Sprintf(`{"addressStatus":"Found","foundAddress":{"address":%s},"taxRates":{"date":"2026-08-13","salesTaxRateData":[{"stateFips":"39","countyFips":"39061","totalTaxRate":%f}]}}`, address, rate)
}

func TestFinderRejectsUnresolved(t *testing.T) {
	a := pricing.TaxAddress{Street: "4485 Northland Ridge Blvd", City: "Columbus", State: "OH", ZIP: "43229"}
	valid := finderBody(a, .0675)
	for _, tc := range []struct {
		name, body string
		status     int
	}{
		{"error in success", `{"errorCode":"not_found"}`, 200},
		{"error alongside rate", strings.Replace(valid, "{", `{"errorCode":"failure",`, 1), 200},
		{"no rate", finderBody(a, 0), 200},
		{"coarse ZIP", strings.Replace(valid, "Found", "FoundLowConfidence", 1), 200},
		{"wrong street", strings.Replace(valid, "4485", "4486", 1), 200},
		{"wrong jurisdiction", strings.Replace(valid, "39061", "21061", 1), 200},
		{"wrong date", strings.Replace(valid, fixtureDate, "2026-08-12", 1), 200},
		{"throttled", valid, 429},
		{"gateway timeout", valid, 504},
		{"oversized", valid + strings.Repeat(" ", 64<<10) + "!", 200},
	} {
		t.Run(tc.name, func(t *testing.T) {
			transport := finderFixture(func(_ *http.Request) (*http.Response, error) {
				return &http.Response{StatusCode: tc.status, Body: io.NopCloser(strings.NewReader(tc.body))}, nil
			})
			tax, err := pricing.LookupOhioTax(t.Context(), transport, fixtureEndpoint, a, fixtureDate, 5000)
			if !errors.Is(err, pricing.ErrTaxUnresolved) || tax != (pricing.TaxSnapshot{}) {
				t.Fatalf("got %+v, %v", tax, err)
			}
		})
	}
	transport := finderFixture(func(r *http.Request) (*http.Response, error) {
		if _, ok := r.Context().Deadline(); !ok {
			t.Fatal("missing deadline")
		}
		<-r.Context().Done()
		return nil, r.Context().Err()
	})
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	if _, err := pricing.LookupOhioTax(ctx, transport, fixtureEndpoint, a, fixtureDate, 5000); !errors.Is(err, pricing.ErrTaxUnresolved) {
		t.Fatal(err)
	}
}

func TestPossessionRejectsBlankFields(t *testing.T) {
	for _, a := range []pricing.TaxAddress{
		{Street: "  ", City: "Cincinnati", State: "OH", ZIP: "45202"},
		{Street: "10 Example St", City: "  ", State: "OH", ZIP: "45202"},
	} {
		if _, err := pricing.PossessionAddress(false, a, pricing.TaxAddress{}); !errors.Is(err, pricing.ErrTaxUnresolved) {
			t.Fatalf("accepted blank field: %+v", a)
		}
	}
}

func TestSimulatedPossessionTaxSnapshot(t *testing.T) {
	oh := pricing.TaxAddress{Street: "10 Example St", City: "Cincinnati", State: "OH", ZIP: "45202"}
	ky := pricing.TaxAddress{Street: "20 Example St", City: "Covington", State: "KY", ZIP: "41011"}
	handoff := pricing.TaxAddress{Street: "7890 Beechmont Ave", City: "Cincinnati", State: "OH", ZIP: "45255"}
	for _, tc := range []struct {
		name                       string
		delivery, collection, want pricing.TaxAddress
		selfPickup, selfReturn     bool
	}{
		{"OH delivery KY collection", oh, ky, oh, false, false},
		{"KY delivery OH collection", ky, oh, ky, false, false},
		{"Beechmont pickup KY collection", pricing.TaxAddress{}, ky, handoff, true, false},
		{"KY delivery Beechmont return", ky, handoff, ky, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			// These are simulated server-resolved stops, not public request data.
			a, err := pricing.PossessionAddress(tc.selfPickup, tc.delivery, handoff)
			if err != nil || a != tc.want || a == tc.collection {
				t.Fatalf("possession: %+v %v", a, err)
			}
			rate := .0675
			resolve := func() pricing.TaxSnapshot {
				if a.State == "KY" {
					return pricing.TaxSnapshot{Source: "ky-dor-fixture", Jurisdiction: "KY", Date: fixtureDate, RateBasisPoints: int64(rate*10000 + .5), TaxableCents: 5000}
				}
				transport := finderFixture(func(r *http.Request) (*http.Response, error) {
					var payload struct {
						InputAddress pricing.TaxAddress
						Date         string
						TaxTypes     []string
					}
					if err := json.NewDecoder(r.Body).Decode(&payload); err != nil ||
						r.Method != http.MethodPost || r.URL.String() != fixtureEndpoint ||
						r.Header.Get("x-api-key") != "" || payload.InputAddress != tc.want ||
						payload.Date != "08/13/2026" || len(payload.TaxTypes) != 1 || payload.TaxTypes[0] != "salesAndUse" {
						t.Fatalf("unexpected Finder request: %+v, %v", payload, err)
					}
					return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(finderBody(a, rate)))}, nil
				})
				snapshot, err := pricing.LookupOhioTax(ctx, transport, fixtureEndpoint, a, fixtureDate, 5000)
				if err != nil {
					t.Fatal(err)
				}
				return snapshot
			}
			if a.State == "KY" {
				rate = .06
			}
			miles := 5.0
			in := pricing.Input{Plan: "1w", SelfPickup: tc.selfPickup, SelfReturn: tc.selfReturn, DropoffMiles: 5, PickupMiles: &miles}
			cfg := pricing.DefaultConfig()
			if q, err := pricing.QuoteWithRentalTax(cfg, in, pricing.TaxSnapshot{}); !errors.Is(err, pricing.ErrTaxUnresolved) || q.TotalCents != 0 {
				t.Fatalf("unresolved tax yielded payable quote: %+v %v", q, err)
			}
			tax := resolve()
			q, err := pricing.QuoteWithRentalTax(cfg, in, tax)
			if err != nil || q.Tax == nil || *q.Tax != tax || q.TaxCents != int64(5000*rate+.5) ||
				q.TotalCents != q.SubtotalCents+q.TaxCents || q.DepositCents+q.DueLaterCents != q.TotalCents {
				t.Fatalf("quote: %+v, %v", q, err)
			}
			store := bookings.NewMemory()
			id, err := store.Create(ctx, bookings.Booking{HoldID: "fixture", Quote: q}, "")
			if err != nil {
				t.Fatal(err)
			}
			rate = .08
			fresh, err := pricing.QuoteWithRentalTax(cfg, in, resolve())
			if err != nil || fresh.TotalCents == q.TotalCents {
				t.Fatalf("fresh quote: %+v, %v", fresh, err)
			}
			saved, err := store.Get(ctx, id)
			if err != nil || saved.Quote.Tax == nil || *saved.Quote.Tax != tax ||
				saved.Quote.TotalCents != q.TotalCents || saved.Quote.DepositCents != q.DepositCents {
				t.Fatalf("saved quote: %+v, %v", saved.Quote, err)
			}
		})
	}
}
