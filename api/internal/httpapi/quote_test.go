package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/luke-king-0/ReadyBorrow/api/internal/attribution"
	"github.com/luke-king-0/ReadyBorrow/api/internal/config"
	"github.com/luke-king-0/ReadyBorrow/api/internal/demand"
	"github.com/luke-king-0/ReadyBorrow/api/internal/pricing"
	"github.com/luke-king-0/ReadyBorrow/api/internal/routes"
)

type fakeRecorder struct {
	got []demand.Entry
	err error
}

func (f *fakeRecorder) Record(_ context.Context, e demand.Entry) error {
	f.got = append(f.got, e)
	return f.err
}

var testHub = pricing.Point{Lat: 39.028, Lng: -84.218}

// fakeRoutes answers by destination latitude: miles maps it to a road distance, lat 39.6 finds no route,
// and any other missing key is an outage.
type fakeRoutes struct {
	mu    sync.Mutex
	miles map[float64]float64
	calls []pricing.Point
	from  []pricing.Point
}

func newFakeRoutes() *fakeRoutes {
	return &fakeRoutes{miles: map[float64]float64{39: 3, 39.036: 5, 39.077: 20.4, 40: 31}}
}

func (f *fakeRoutes) Route(_ context.Context, from, to pricing.Point) (routes.Route, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.from = append(f.from, from)
	f.calls = append(f.calls, to)
	m, ok := f.miles[to.Lat]
	if to.Lat == 39.6 {
		return routes.Route{}, routes.ErrNoRoute
	}
	if !ok {
		return routes.Route{}, errors.New("boom")
	}
	mid := pricing.Point{Lat: (from.Lat + to.Lat) / 2, Lng: (from.Lng+to.Lng)/2 + 0.01}
	return routes.Route{Meters: m * 1609.344, Path: []pricing.Point{from, mid, to}}, nil
}

func postQuoteWith(rp routes.Provider, rec demand.Recorder, body string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodPost, "/api/quote", strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	NewRouter(config.Config{Hub: testHub, Stage: "dev", SelfPickupEnabled: true}, nil, rp, nil, rec, nil, nil, nil, nil, nil, nil).ServeHTTP(w, r)
	return w
}

func postQuote(rec demand.Recorder, body string) *httptest.ResponseRecorder {
	return postQuoteWith(newFakeRoutes(), rec, body)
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
	if !e.SelfReturn || e.PickupMiles != nil || e.Plan != "1w" || e.TripMiles != res.Trips[0].RoadMiles || e.Time.IsZero() {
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
	if e.PickupMiles == nil || math.Abs(e.DropoffMiles-5) > 0.01 || math.Abs(*e.PickupMiles-20.4) > 0.01 {
		t.Fatalf("miles = %+v", e)
	}
	if math.Abs(e.TripMiles-(res.Trips[0].RoadMiles+res.Trips[1].RoadMiles)) > 0.01 {
		t.Fatalf("TripMiles = %v", e.TripMiles)
	}
	if e.BigTotePacks != 1 || e.SmallTotePacks != 3 || e.DollyPacks != 2 || e.Plan != "2w" || e.SelfReturn {
		t.Fatalf("entry = %+v", e)
	}
}

func TestQuoteResponseHasPaths(t *testing.T) {
	fr := newFakeRoutes()
	w := postQuoteWith(fr, nil, `{"dropoff":{"lat":39.036,"lng":-84.23},"pickup":{"lat":39.077,"lng":-84.177}}`)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, body %s", w.Code, w.Body)
	}
	var res struct {
		Trips []struct {
			Kind          string       `json:"kind"`
			RoadMiles     float64      `json:"roadMiles"`
			BilledMiles   int          `json:"billedMiles"`
			BillableMiles int          `json:"billableMiles"`
			FeeCents      int64        `json:"feeCents"`
			FreePath      [][2]float64 `json:"freePath"`
			PaidPath      [][2]float64 `json:"paidPath"`
		} `json:"trips"`
		Lines []pricing.Line `json:"lines"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &res); err != nil {
		t.Fatal(err)
	}
	if len(res.Trips) != 2 {
		t.Fatalf("trips = %+v", res.Trips)
	}
	d, p := res.Trips[0], res.Trips[1]
	// 5 road mi is all free; 20.4 road mi bills 21, 9 past the free 12.
	if d.RoadMiles != 5 || d.BilledMiles != 5 || d.BillableMiles != 0 || len(d.FreePath) != 3 || len(d.PaidPath) != 0 {
		t.Fatalf("dropoff = %+v", d)
	}
	if p.RoadMiles != 20.4 || p.BilledMiles != 21 || p.BillableMiles != 9 || p.FeeCents != 1800 || len(p.FreePath) < 2 || len(p.PaidPath) < 2 {
		t.Fatalf("pickup = %+v", p)
	}
	if p.FreePath[len(p.FreePath)-1] != p.PaidPath[0] || p.FreePath[0] != [2]float64{testHub.Lng, testHub.Lat} {
		t.Fatalf("pickup paths do not join at the split: %v / %v", p.FreePath, p.PaidPath)
	}
	if !strings.Contains(w.Body.String(), `"paidPath":[]`) {
		t.Fatalf("empty paidPath must be [], body %s", w.Body)
	}
	if len(fr.calls) != 2 || fr.from[0] != testHub || fr.from[1] != testHub {
		t.Fatalf("route calls = %v from %v", fr.calls, fr.from)
	}
	found := false
	for _, l := range res.Lines {
		found = found || l.Why == "Collection: 21 road mi, 9 mi past free delivery"
	}
	if !found {
		t.Fatalf("lines = %+v", res.Lines)
	}
}

func TestQuoteSelfReturnOneRouteCall(t *testing.T) {
	fr := newFakeRoutes()
	w := postQuoteWith(fr, nil, `{"dropoff":{"lat":39.036,"lng":-84.23},"pickup":{"lat":39.077,"lng":-84.177},"selfReturn":true}`)
	if w.Code != http.StatusOK || len(fr.calls) != 1 || fr.calls[0].Lat != 39.036 {
		t.Fatalf("status = %d, calls = %v", w.Code, fr.calls)
	}
}

func TestQuoteRouteErrorIs502(t *testing.T) {
	// 39.5 is unknown to the fake, so its route fails with an outage error.
	for name, body := range map[string]string{
		"dropoff fails": `{"dropoff":{"lat":39.5,"lng":-84.2},"selfReturn":true}`,
		"pickup fails":  `{"dropoff":{"lat":39.036,"lng":-84.23},"pickup":{"lat":39.5,"lng":-84.2}}`,
	} {
		t.Run(name, func(t *testing.T) {
			rec := &fakeRecorder{}
			w := postQuote(rec, body)
			if w.Code != http.StatusBadGateway || errCode(t, w) != "route_unavailable" || len(rec.got) != 0 {
				t.Fatalf("status = %d, body %s, recorded %d", w.Code, w.Body, len(rec.got))
			}
		})
	}
}

func TestQuoteBothLookupsFailIs502(t *testing.T) {
	rec := &fakeRecorder{}
	w := postQuote(rec, `{"dropoff":{"lat":39.5,"lng":-84.2},"pickup":{"lat":39.6,"lng":-84.2}}`)
	if w.Code != http.StatusBadGateway || errCode(t, w) != "route_unavailable" || len(rec.got) != 0 {
		t.Fatalf("status = %d, body %s, recorded %d", w.Code, w.Body, len(rec.got))
	}
}

func TestQuoteNoRouteIs422(t *testing.T) {
	for name, body := range map[string]string{
		"dropoff": `{"dropoff":{"lat":39.6,"lng":-84.2},"selfReturn":true}`,
		"both":    `{"dropoff":{"lat":39.6,"lng":-84.2},"pickup":{"lat":39.6,"lng":-84.1}}`,
	} {
		t.Run(name, func(t *testing.T) {
			rec := &fakeRecorder{}
			w := postQuote(rec, body)
			if w.Code != http.StatusUnprocessableEntity || errCode(t, w) != "no_route" || len(rec.got) != 0 {
				t.Fatalf("status = %d, body %s, recorded %d", w.Code, w.Body, len(rec.got))
			}
		})
	}
	// An outage on one side wins over no route on the other: retrying may help.
	w := postQuote(nil, `{"dropoff":{"lat":39.6,"lng":-84.2},"pickup":{"lat":39.5,"lng":-84.1}}`)
	if w.Code != http.StatusBadGateway || errCode(t, w) != "route_unavailable" {
		t.Fatalf("mixed: status = %d, body %s", w.Code, w.Body)
	}
}

func TestQuoteCoordinateRangesSkipRoutes(t *testing.T) {
	for name, body := range map[string]string{
		"pickup lat 91":   `{"dropoff":{"lat":39.036,"lng":-84.23},"pickup":{"lat":91,"lng":-84}}`,
		"dropoff lng":     `{"dropoff":{"lat":39.036,"lng":-181},"selfReturn":true}`,
		"pickup lng 181":  `{"dropoff":{"lat":39.036,"lng":-84.23},"pickup":{"lat":39,"lng":181}}`,
		"pickup lng -181": `{"dropoff":{"lat":39.036,"lng":-84.23},"pickup":{"lat":39,"lng":-181}}`,
	} {
		t.Run(name, func(t *testing.T) {
			fr := newFakeRoutes()
			w := postQuoteWith(fr, nil, body)
			if w.Code != http.StatusBadRequest || errCode(t, w) != "invalid_location" || len(fr.calls) != 0 {
				t.Fatalf("status = %d, body %s, calls %d", w.Code, w.Body, len(fr.calls))
			}
		})
	}
}

func TestQuoteNilRoutesIs503(t *testing.T) {
	rec := &fakeRecorder{}
	w := postQuoteWith(nil, rec, selfReturnBody)
	if w.Code != http.StatusServiceUnavailable || errCode(t, w) != "route_unavailable" || len(rec.got) != 0 {
		t.Fatalf("status = %d, body %s", w.Code, w.Body)
	}
}

func TestQuoteInvalidInputSkipsRoutes(t *testing.T) {
	fr := newFakeRoutes()
	w := postQuoteWith(fr, nil, `{"dropoff":{"lat":39,"lng":-84},"selfReturn":true,"plan":"3w"}`)
	if w.Code != http.StatusBadRequest || len(fr.calls) != 0 {
		t.Fatalf("status = %d, calls = %v", w.Code, fr.calls)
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
	writeQuoteError(context.Background(), w, pricing.ErrTotalBelowDeposit)
	if w.Code != http.StatusInternalServerError || errCode(t, w) != "quote_failed" {
		t.Fatalf("status = %d, body %s", w.Code, w.Body)
	}
	w = httptest.NewRecorder()
	writeQuoteError(context.Background(), w, fmt.Errorf("x: %w", pricing.ErrInvalidPlan))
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
	NewRouter(config.Config{}, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil).ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/quote", nil))
	if w.Code != http.StatusMethodNotAllowed || w.Header().Get("Allow") != http.MethodPost || errCode(t, w) != "method_not_allowed" {
		t.Fatalf("status = %d, allow = %q", w.Code, w.Header().Get("Allow"))
	}
}

func TestQuoteRecordsSanitizedSource(t *testing.T) {
	rec := &fakeRecorder{}
	body := `{"dropoff":{"lat":39.036,"lng":-84.23},"selfReturn":true,"source":{"utmSource":"flyer","utmMedium":"a b","utmCampaign":"` +
		strings.Repeat("z", 120) + `","referrer":"example.org"}}`
	if w := postQuote(rec, body); w.Code != http.StatusOK {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	want := attribution.Source{UTMSource: "flyer", UTMCampaign: strings.Repeat("z", 100), Referrer: "example.org"}
	if len(rec.got) != 1 || rec.got[0].Source != want {
		t.Fatalf("recorded = %+v", rec.got)
	}
	rec = &fakeRecorder{}
	postQuote(rec, `{"dropoff":{"lat":39.036,"lng":-84.23},"selfReturn":true}`)
	if len(rec.got) != 1 || !rec.got[0].Source.IsZero() {
		t.Errorf("no source sent: %+v", rec.got)
	}
}

func TestQuoteOutOfAreaSkipsRoutes(t *testing.T) {
	for name, body := range map[string]string{
		"far dropoff": `{"dropoff":{"lat":41,"lng":-84.2},"selfReturn":true}`,
		"far pickup":  `{"dropoff":{"lat":39.036,"lng":-84.23},"pickup":{"lat":41,"lng":-84.2}}`,
	} {
		t.Run(name, func(t *testing.T) {
			fr := newFakeRoutes()
			rec := &fakeRecorder{}
			w := postQuoteWith(fr, rec, body)
			if w.Code != http.StatusBadRequest || errCode(t, w) != "out_of_area" || len(fr.calls) != 0 || len(rec.got) != 0 {
				t.Fatalf("status = %d, body %s, calls %d", w.Code, w.Body, len(fr.calls))
			}
		})
	}
}

func TestQuoteRequiresJSONContentType(t *testing.T) {
	for name, ct := range map[string]string{
		"none":       "",
		"text/plain": "text/plain",
		"form":       "application/x-www-form-urlencoded",
		"lookalike":  "application/jsonp",
	} {
		t.Run(name, func(t *testing.T) {
			fr := newFakeRoutes()
			w := httptest.NewRecorder()
			r := httptest.NewRequest(http.MethodPost, "/api/quote", strings.NewReader(selfReturnBody))
			if ct != "" {
				r.Header.Set("Content-Type", ct)
			}
			NewRouter(config.Config{Hub: testHub}, nil, fr, nil, nil, nil, nil, nil, nil, nil, nil).ServeHTTP(w, r)
			if w.Code != http.StatusUnsupportedMediaType || errCode(t, w) != "unsupported_media_type" || len(fr.calls) != 0 {
				t.Fatalf("status = %d, body %s", w.Code, w.Body)
			}
		})
	}
	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodPost, "/api/quote", strings.NewReader(selfReturnBody))
	r.Header.Set("Content-Type", "Application/JSON; charset=utf-8")
	NewRouter(config.Config{Hub: testHub}, nil, newFakeRoutes(), nil, nil, nil, nil, nil, nil, nil, nil).ServeHTTP(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("json with charset: status = %d, body %s", w.Code, w.Body)
	}
}

func quoteRes(t *testing.T, w *httptest.ResponseRecorder) quoteResponse {
	t.Helper()
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, body %s", w.Code, w.Body)
	}
	var res quoteResponse
	if err := json.Unmarshal(w.Body.Bytes(), &res); err != nil {
		t.Fatal(err)
	}
	return res
}

func lineCodes(res quoteResponse) []string {
	codes := []string{}
	for _, l := range res.Lines {
		codes = append(codes, l.Code)
	}
	return codes
}

func TestQuoteIndependentChoices(t *testing.T) {
	const drop = `"dropoff":{"lat":39.036,"lng":-84.23}` // 5 road mi, within free miles
	const pick = `"pickup":{"lat":39.077,"lng":-84.177}` // 20.4 road mi, 9 billable
	tests := []struct {
		name, body string
		subtotal   int64
		codes      []string
		trips      []string
		calls      int
	}{
		{"both doorstep", `{` + drop + `,` + pick + `}`, 13900 + 1800, []string{"base", "pickup_distance"}, []string{"dropoff", "pickup"}, 2},
		{"self-pickup", `{"selfPickup":true,` + pick + `}`, 12900 + 1800, []string{"base", "pickup_distance", "self_pickup"}, []string{"pickup"}, 1},
		{"self-return", `{` + drop + `,"selfReturn":true}`, 11900, []string{"base", "self_return"}, []string{"dropoff"}, 1},
		{"both self-service", `{"selfPickup":true,"selfReturn":true}`, 10900, []string{"base", "self_pickup", "self_return"}, []string{}, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fr := newFakeRoutes()
			rec := &fakeRecorder{}
			res := quoteRes(t, postQuoteWith(fr, rec, tt.body))
			if res.SubtotalCents != tt.subtotal || !slices.Equal(lineCodes(res), tt.codes) || len(fr.calls) != tt.calls || res.NeedsReview {
				t.Fatalf("subtotal %d lines %v calls %d review %v", res.SubtotalCents, lineCodes(res), len(fr.calls), res.NeedsReview)
			}
			kinds := []string{}
			for _, tr := range res.Trips {
				kinds = append(kinds, tr.Kind)
			}
			if !slices.Equal(kinds, tt.trips) {
				t.Fatalf("trips = %v, want %v", kinds, tt.trips)
			}
			if len(rec.got) != 1 || rec.got[0].SelfPickup != strings.Contains(tt.body, "selfPickup") {
				t.Fatalf("entries = %+v", rec.got)
			}
		})
	}
}

func TestQuoteBothSelfServiceNeedsNoAddressesOrProvider(t *testing.T) {
	w := postQuoteWith(nil, nil, `{"selfPickup":true,"selfReturn":true,"plan":"2w"}`)
	res := quoteRes(t, w)
	// 13900 + 4000 - 1000 - 2000
	if res.SubtotalCents != 14900 || len(res.Trips) != 0 {
		t.Fatalf("res = %+v", res)
	}
}

func TestQuoteSkippedLegsNeverRouteOrReview(t *testing.T) {
	// Skipped legs carry an out-of-area point, a no-route point and a far point; none may be looked at.
	for name, body := range map[string]string{
		"self-pickup out of area":    `{"selfPickup":true,"dropoff":{"lat":41,"lng":-80},"pickup":{"lat":39.077,"lng":-84.177}}`,
		"self-pickup no route":       `{"selfPickup":true,"dropoff":{"lat":39.6,"lng":-84.2},"pickup":{"lat":39.077,"lng":-84.177}}`,
		"self-return out of area":    `{"selfReturn":true,"dropoff":{"lat":39.036,"lng":-84.23},"pickup":{"lat":41,"lng":-80}}`,
		"self-return far (review)":   `{"selfReturn":true,"dropoff":{"lat":39.036,"lng":-84.23},"pickup":{"lat":40,"lng":-84.2}}`,
		"both, invalid coords given": `{"selfPickup":true,"selfReturn":true,"dropoff":{"lat":999,"lng":0},"pickup":{"lat":999,"lng":0}}`,
	} {
		t.Run(name, func(t *testing.T) {
			fr := newFakeRoutes()
			res := quoteRes(t, postQuoteWith(fr, nil, body))
			if res.NeedsReview {
				t.Fatalf("needsReview set by a skipped leg")
			}
			for _, c := range fr.calls {
				if c.Lat == 41 || c.Lat == 40 || c.Lat == 39.6 || c.Lat == 999 {
					t.Fatalf("skipped leg was routed: %v", fr.calls)
				}
			}
		})
	}
}

func TestQuoteRetainedLegKeepsReviewAndOutOfArea(t *testing.T) {
	w := postQuote(nil, `{"selfPickup":true,"pickup":{"lat":40,"lng":-84.2}}`)
	if res := quoteRes(t, w); !res.NeedsReview {
		t.Fatalf("far retained pickup should need review")
	}
	fr := newFakeRoutes()
	w = postQuoteWith(fr, nil, `{"selfReturn":true,"dropoff":{"lat":41,"lng":-80}}`)
	if w.Code != http.StatusBadRequest || errCode(t, w) != "out_of_area" || len(fr.calls) != 0 {
		t.Fatalf("status = %d body %s calls %v", w.Code, w.Body, fr.calls)
	}
}

func TestQuoteOldShapePricesAsBefore(t *testing.T) {
	// Pinned: pre-selfPickup requests. 13900 + 1800 distance, tax 6.75%.
	res := quoteRes(t, postQuote(nil, `{"dropoff":{"lat":39.036,"lng":-84.23},"pickup":{"lat":39.077,"lng":-84.177},"plan":"1w"}`))
	if res.SubtotalCents != 15700 || res.TaxCents != 1060 || res.TotalCents != 16760 || res.DueLaterCents != 14260 {
		t.Fatalf("res = %+v", res.Result)
	}
	res = quoteRes(t, postQuote(nil, selfReturnBody))
	if res.SubtotalCents != 11900 || res.TaxCents != 803 || res.TotalCents != 12703 {
		t.Fatalf("self-return res = %+v", res.Result)
	}
}

func TestQuoteInvalidCombinations(t *testing.T) {
	for name, tc := range map[string]struct{ body, code string }{
		"self-pickup, no pickup": {`{"selfPickup":true}`, "pickup_required"},
		"doorstep, no dropoff":   {`{"selfReturn":true}`, "invalid_location"},
		"self-pickup bad pickup": {`{"selfPickup":true,"pickup":{"lat":39}}`, "invalid_location"},
		"selfPickup not a bool":  {`{"selfPickup":"yes","selfReturn":true}`, "invalid_json"},
		"self-service, bad plan": {`{"selfPickup":true,"selfReturn":true,"plan":"3w"}`, "invalid_plan"},
	} {
		t.Run(name, func(t *testing.T) {
			fr := newFakeRoutes()
			w := postQuoteWith(fr, &fakeRecorder{}, tc.body)
			if w.Code != http.StatusBadRequest || errCode(t, w) != tc.code || len(fr.calls) != 0 {
				t.Fatalf("status = %d body %s calls %v", w.Code, w.Body, fr.calls)
			}
		})
	}
}
