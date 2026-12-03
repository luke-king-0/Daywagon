package pricing

import (
	"errors"
	"testing"
)

func TestPartyQuotesMatchDesignTable(t *testing.T) {
	cfg := DefaultConfig()
	near := 5.0
	cases := []struct {
		name     string
		items    map[string]int
		subtotal int64
		tax      int64
		total    int64
		deposit  int64
		dueLater int64
	}{
		{"16 guests", map[string]int{"chairs": 16, "tables6": 4}, 13500, 911, 14411, 2500, 11911},
		{"24 guests", map[string]int{"chairs": 24, "tables6": 4}, 16100, 1087, 17187, 2500, 14687},
		{"40 guests", map[string]int{"chairs": 40, "tables6": 6}, 24100, 1627, 25727, 2500, 23227},
		{"with cooler", map[string]int{"chairs": 20, "tables6": 2, "coolers": 1}, 13500, 911, 14411, 2500, 11911},
		{"with both games", map[string]int{Chairs: 16, Tables6: 4, FourInARow: 1, StackingBlocks: 1}, 20500, 1384, 21884, 2500, 19384},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res, err := Quote(cfg, Input{
				Product:      Party,
				Items:        tc.items,
				Plan:         PartyPlan,
				DropoffMiles: near,
				PickupMiles:  &near,
			})
			if err != nil {
				t.Fatalf("Quote: %v", err)
			}
			if res.SubtotalCents != tc.subtotal || res.TaxCents != tc.tax || res.TotalCents != tc.total || res.DepositCents != tc.deposit || res.DueLaterCents != tc.dueLater {
				t.Errorf("got sub=%d tax=%d tot=%d dep=%d due=%d, want %d %d %d %d %d",
					res.SubtotalCents, res.TaxCents, res.TotalCents, res.DepositCents, res.DueLaterCents,
					tc.subtotal, tc.tax, tc.total, tc.deposit, tc.dueLater)
			}
			if len(res.Trips) != 2 {
				t.Errorf("trips = %d, want 2", len(res.Trips))
			}
		})
	}
}

func TestPartySelfPickupWeekendPackage(t *testing.T) {
	cfg := DefaultConfig()
	res, err := Quote(cfg, Input{
		Product:    Party,
		Items:      map[string]int{"chairs": 16, "tables6": 4},
		Plan:       PartyPlan,
		SelfPickup: true,
		SelfReturn: true,
	})
	if err != nil {
		t.Fatalf("Quote: %v", err)
	}
	// 16 chairs and four tables cost $108 before tax.
	if res.SubtotalCents != 10800 || res.TotalCents != 11529 || res.DepositCents != 2500 || res.DueLaterCents != 9029 {
		t.Errorf("got sub=%d tot=%d dep=%d due=%d", res.SubtotalCents, res.TotalCents, res.DepositCents, res.DueLaterCents)
	}
	for _, l := range res.Lines {
		if l.Code == "party_delivery" || l.Code == "self_pickup" || l.Code == "self_return" {
			t.Errorf("unexpected line %+v", l)
		}
	}
}

func TestPartyDistanceAndReview(t *testing.T) {
	cfg := DefaultConfig()
	far := 32.0
	res, err := Quote(cfg, Input{
		Product:      Party,
		Items:        map[string]int{"chairs": 20},
		Plan:         PartyPlan,
		DropoffMiles: far,
		PickupMiles:  &far,
	})
	if err != nil {
		t.Fatalf("Quote: %v", err)
	}
	// 20 chairs ($65) + two $36 visits, each with 12 overage miles ($30) = $197.
	if res.SubtotalCents != 19700 || !res.NeedsReview {
		t.Errorf("sub=%d review=%v, want 19700 true", res.SubtotalCents, res.NeedsReview)
	}
}

func TestPartyValidationErrors(t *testing.T) {
	cfg := DefaultConfig()
	near := 5.0
	cases := []struct {
		name string
		in   Input
		want error
	}{
		{"cooler only", Input{Product: Party, Plan: PartyPlan, Items: map[string]int{"coolers": 2}, SelfPickup: true, SelfReturn: true}, ErrPartyItems},
		{"games only", Input{Product: Party, Plan: PartyPlan, Items: map[string]int{FourInARow: 1, StackingBlocks: 1}, SelfPickup: true, SelfReturn: true}, ErrPartyItems},
		{"over max games", Input{Product: Party, Plan: PartyPlan, Items: map[string]int{Chairs: 16, FourInARow: 2}, SelfPickup: true, SelfReturn: true}, ErrPartyItems},
		{"below pickup minimum", Input{Product: Party, Plan: PartyPlan, Items: map[string]int{"chairs": 10}, SelfPickup: true, SelfReturn: true}, ErrPartyPickupMinimum},
		{"empty items", Input{Product: Party, Plan: PartyPlan, Items: map[string]int{}, SelfPickup: true, SelfReturn: true}, ErrPartyItems},
		{"below delivery minimum", Input{Product: Party, Plan: PartyPlan, Items: map[string]int{"chairs": 10}, DropoffMiles: near, PickupMiles: &near}, ErrPartyMinimum},
		{"over max chairs", Input{Product: Party, Plan: PartyPlan, Items: map[string]int{"chairs": 49}, SelfPickup: true, SelfReturn: true}, ErrPartyItems},
		{"negative items", Input{Product: Party, Plan: PartyPlan, Items: map[string]int{"chairs": 20, "tables6": -1}, SelfPickup: true, SelfReturn: true}, ErrPartyItems},
		{"unknown sku", Input{Product: Party, Plan: PartyPlan, Items: map[string]int{"chairs": 20, "tents": 1}, SelfPickup: true, SelfReturn: true}, ErrPartyItems},
		{"mixed self flags", Input{Product: Party, Plan: PartyPlan, Items: map[string]int{"chairs": 20}, SelfPickup: true, SelfReturn: false}, ErrPartyItems},
		{"tote add-ons on party", Input{Product: Party, Plan: PartyPlan, Items: map[string]int{"chairs": 20}, AddOns: AddOns{BigTotePacks: 1}, SelfPickup: true, SelfReturn: true}, ErrPartyItems},
		{"wrong plan", Input{Product: Party, Plan: "1w", Items: map[string]int{"chairs": 20}, SelfPickup: true, SelfReturn: true}, ErrInvalidPlan},
		{"party items on moving", Input{Plan: "1w", Items: map[string]int{"chairs": 16, "tables6": 4}, DropoffMiles: near, PickupMiles: &near}, ErrPartyItems},
		{"unknown product", Input{Product: "tents", Plan: "1w", DropoffMiles: near, PickupMiles: &near}, ErrPartyItems},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if err := ValidateSelection(cfg, tc.in); !errors.Is(err, tc.want) {
				t.Errorf("got %v, want %v", err, tc.want)
			}
		})
	}
}
