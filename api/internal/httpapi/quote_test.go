package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/luke-king-0/ReadyBorrow/api/internal/config"
	"github.com/luke-king-0/ReadyBorrow/api/internal/demand"
	"github.com/luke-king-0/ReadyBorrow/api/internal/pricing"
)

type fakeRecorder struct {
	got []demand.Entry
	err error
}

func (f *fakeRecorder) Record(_ context.Context, e demand.Entry) error {
	f.got = append(f.got, e)
	return f.err
}

func postQuote(rec demand.Recorder, body string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodPost, "/api/quote", strings.NewReader(body))
	NewRouter(config.Config{Hub: pricing.Point{Lat: 39.028, Lng: -84.218}}, nil, nil, rec).ServeHTTP(w, r)
	return w
}

const selfReturnBody = `{"dropoff":{"lat":39.036,"lng":-84.23},"selfReturn":true,"plan":"1w"}`

func TestQuoteSelfReturn(t *testing.T) {
	rec := &fakeRecorder{}
	w := postQuote(rec, selfReturnBody)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, body %s", w.Code, w.Body)
	}
	var res pricing.Result
	if err := json.Unmarshal(w.Body.Bytes(), &res); err != nil {
		t.Fatal(err)
	}
	if len(res.Lines) == 0 || len(res.Trips) != 1 || res.TotalCents == 0 || res.DepositCents != 2500 || res.PricingVersion == "" {
		t.Fatalf("unexpected result: %+v", res)
	}
	if len(rec.got) != 1 {
		t.Fatalf("recorded %d entries, want 1", len(rec.got))
	}
	e := rec.got[0]
	if !e.SelfReturn || e.PickupMiles != nil || e.Plan != "1w" || e.TripMiles != res.Trips[0].Miles || e.Time.IsZero() {
		t.Fatalf("entry = %+v", e)
	}
}

func TestQuoteWithPickup(t *testing.T) {
	rec := &fakeRecorder{}
	w := postQuote(rec, `{"dropoff":{"lat":39.036,"lng":-84.23},"pickup":{"lat":39.077,"lng":-84.177},"plan":"2w","addOns":{"bigTotes":1,"smallTotes":3,"dollies":2}}`)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, body %s", w.Code, w.Body)
	}
	var res pricing.Result
	_ = json.Unmarshal(w.Body.Bytes(), &res)
	if len(res.Trips) != 2 {
		t.Fatalf("trips = %d, want 2", len(res.Trips))
	}
	if len(rec.got) != 1 {
		t.Fatalf("entries = %+v", rec.got)
	}
	e := rec.got[0]
	if e.PickupMiles == nil || math.Abs(e.DropoffMiles-res.Trips[0].Miles) > 0.01 || math.Abs(*e.PickupMiles-res.Trips[1].Miles) > 0.01 {
		t.Fatalf("miles = %+v", e)
	}
	if math.Abs(e.TripMiles-(res.Trips[0].Miles+res.Trips[1].Miles)) > 0.01 {
		t.Fatalf("TripMiles = %v", e.TripMiles)
	}
	if e.BigTotePacks != 1 || e.SmallTotePacks != 3 || e.DollyPacks != 2 || e.Plan != "2w" || e.SelfReturn {
		t.Fatalf("entry = %+v", e)
	}
}

func TestQuoteFarDropoffNeedsReview(t *testing.T) {
	rec := &fakeRecorder{}
	w := postQuote(rec, `{"dropoff":{"lat":40.0,"lng":-84.2},"selfReturn":true}`)
	if w.Code != http.StatusOK || len(rec.got) != 1 || !rec.got[0].NeedsReview {
		t.Fatalf("status = %d, entries = %+v", w.Code, rec.got)
	}
}

func TestWriteQuoteErrorMapping(t *testing.T) {
	w := httptest.NewRecorder()
	writeQuoteError(w, pricing.ErrTotalBelowDeposit)
	if w.Code != http.StatusInternalServerError || errCode(t, w) != "quote_failed" {
		t.Fatalf("status = %d, body %s", w.Code, w.Body)
	}
	w = httptest.NewRecorder()
	writeQuoteError(w, fmt.Errorf("x: %w", pricing.ErrInvalidPlan))
	if w.Code != http.StatusBadRequest || errCode(t, w) != "invalid_plan" {
		t.Fatalf("wrapped: status = %d, body %s", w.Code, w.Body)
	}
}

func TestQuoteSelfReturnIgnoresPickup(t *testing.T) {
	rec := &fakeRecorder{}
	w := postQuote(rec, `{"dropoff":{"lat":39.036,"lng":-84.23},"pickup":{"lat":40,"lng":-80},"selfReturn":true}`)
	if w.Code != http.StatusOK || len(rec.got) != 1 || rec.got[0].PickupMiles != nil {
		t.Fatalf("status = %d, entries = %+v", w.Code, rec.got)
	}
}

func TestQuoteDefaultsPlan(t *testing.T) {
	rec := &fakeRecorder{}
	w := postQuote(rec, `{"dropoff":{"lat":39.036,"lng":-84.23},"selfReturn":true}`)
	if w.Code != http.StatusOK || rec.got[0].Plan != "1w" {
		t.Fatalf("status = %d, entries = %+v", w.Code, rec.got)
	}
}

func TestQuoteErrors(t *testing.T) {
	big := `{"dropoff":{"lat":39,"lng":-84},"selfReturn":true,"plan":"` + strings.Repeat("x", 17<<10) + `"}`
	for name, tc := range map[string]struct{ body, code string }{
		"malformed json":   {`{"dropoff":`, "invalid_json"},
		"unknown field":    {`{"dropoff":{"lat":39,"lng":-84},"selfReturn":true,"extra":1}`, "invalid_json"},
		"oversized body":   {big, "invalid_json"},
		"lat out of range": {`{"dropoff":{"lat":91,"lng":-84},"selfReturn":true}`, "invalid_location"},
		"missing dropoff":  {`{"selfReturn":true}`, "invalid_location"},
		"empty dropoff":    {`{"dropoff":{},"selfReturn":true}`, "invalid_location"},
		"dropoff no lng":   {`{"dropoff":{"lat":39},"selfReturn":true}`, "invalid_location"},
		"pickup no lat":    {`{"dropoff":{"lat":39,"lng":-84},"pickup":{"lng":-84}}`, "invalid_location"},
		"trailing garbage": {`{"dropoff":{"lat":39,"lng":-84},"selfReturn":true} xyz`, "invalid_json"},
		"bad plan":         {`{"dropoff":{"lat":39,"lng":-84},"selfReturn":true,"plan":"3w"}`, "invalid_plan"},
		"packs 11":         {`{"dropoff":{"lat":39,"lng":-84},"selfReturn":true,"addOns":{"dollies":11}}`, "invalid_add_ons"},
		"pickup missing":   {`{"dropoff":{"lat":39,"lng":-84}}`, "pickup_required"},
	} {
		t.Run(name, func(t *testing.T) {
			rec := &fakeRecorder{}
			w := postQuote(rec, tc.body)
			if w.Code != http.StatusBadRequest {
				t.Fatalf("status = %d, want 400", w.Code)
			}
			if got := errCode(t, w); got != tc.code {
				t.Fatalf("error = %q, want %q", got, tc.code)
			}
			if len(rec.got) != 0 {
				t.Fatalf("recorded demand for a rejected quote")
			}
		})
	}
}

func TestQuoteRecorderErrorStillOK(t *testing.T) {
	rec := &fakeRecorder{err: errors.New("boom")}
	w := postQuote(rec, selfReturnBody)
	if w.Code != http.StatusOK || len(rec.got) != 1 {
		t.Fatalf("status = %d, recorded %d", w.Code, len(rec.got))
	}
}

func TestQuoteNilRecorder(t *testing.T) {
	if w := postQuote(nil, selfReturnBody); w.Code != http.StatusOK {
		t.Fatalf("status = %d", w.Code)
	}
}

func TestQuoteGetIs405(t *testing.T) {
	w := httptest.NewRecorder()
	NewRouter(config.Config{}, nil, nil, nil).ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/quote", nil))
	if w.Code != http.StatusMethodNotAllowed || w.Header().Get("Allow") != http.MethodPost || errCode(t, w) != "method_not_allowed" {
		t.Fatalf("status = %d, allow = %q", w.Code, w.Header().Get("Allow"))
	}
}
