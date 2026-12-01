package httpapi

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/luke-king-0/ReadyBorrow/api/internal/config"
	"github.com/luke-king-0/ReadyBorrow/api/internal/pricing"
)

func TestPricingEndpoint(t *testing.T) {
	w := httptest.NewRecorder()
	NewRouter(config.Config{}, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil).ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/pricing", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d", w.Code)
	}
	var got pricingResponse
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	c := pricing.DefaultConfig()
	if got.FreeRoadMiles != c.FreeRoadMilesPerTrip || got.PerMileCents != c.PerMileCents || got.ReviewRoadMiles != c.ReviewRoadMiles ||
		got.BaseCents != c.BaseCents || got.SelfReturnDiscountCents != c.SelfReturnDiscountCents || got.SelfPickupDiscountCents != c.SelfPickupDiscountCents || got.SelfPickupDiscountCents != 1000 || got.DepositCents != c.DepositCents || got.Version != c.Version || got.TermsVersion != c.TermsVersion || got.TermsVersion == "" {
		t.Fatalf("scalars = %+v", got)
	}
	if len(got.Plans) != 3 ||
		got.Plans[0] != (planJSON{"4d", "4-day rental", -3000, 4}) ||
		got.Plans[1] != (planJSON{"1w", "1-week rental", 0, 7}) ||
		got.Plans[2] != (planJSON{"2w", "2-week rental", 4000, 14}) {
		t.Fatalf("plans = %+v", got.Plans)
	}
	want := []addOnJSON{{"bigTotes", 5, 2000, 10}, {"smallTotes", 5, 1500, 10}, {"dollies", 1, 1000, 10}}
	if len(got.AddOns) != 3 || got.AddOns[0] != want[0] || got.AddOns[1] != want[1] || got.AddOns[2] != want[2] {
		t.Fatalf("addOns = %+v", got.AddOns)
	}
}

func TestPricingSelfPickupAvailable(t *testing.T) {
	get := func(cfg config.Config) pricingResponse {
		w := httptest.NewRecorder()
		NewRouter(cfg, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil).ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/pricing", nil))
		var got pricingResponse
		if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		return got
	}
	// Placeholders remain, so the env var alone leaves it off.
	if r := get(config.Config{SelfPickupEnabled: true}); r.SelfPickupAvailable || r.HandoffLabel != "" {
		t.Errorf("available with placeholders: %+v", r)
	}
	confirmedCalendar(t)
	if r := get(config.Config{}); r.SelfPickupAvailable || r.HandoffLabel != "" {
		t.Errorf("available without the env var: %+v", r)
	}
	if r := get(config.Config{SelfPickupEnabled: true}); !r.SelfPickupAvailable || r.HandoffLabel != "Test spot" {
		t.Errorf("not available when enabled and confirmed: %+v", r)
	}
}
