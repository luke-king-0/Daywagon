// Package pricing computes an itemised quote in integer cents. It is pure: no I/O, no clock, no logging.
package pricing

import (
	"errors"
	"fmt"
	"math"
)

// Validation errors; callers map them to API error codes.
var (
	ErrInvalidPlan    = errors.New("invalid plan")
	ErrInvalidAddOns  = errors.New("invalid add-ons")
	ErrPickupRequired = errors.New("pickup required unless self-return")
	ErrOutOfArea      = errors.New("point is outside the service area")
	// ErrTotalBelowDeposit guards a misconfigured price list; the due-later amount would go negative.
	ErrTotalBelowDeposit = errors.New("total is below deposit")
)

// AddOnPack is a purchasable bundle, e.g. +5 big totes.
type AddOnPack struct {
	Qty        int
	PriceCents int64
	// Max is the most packs one booking may take.
	Max int
}

// Config holds every price. All money is integer cents.
type Config struct {
	Party     PartyConfig
	BaseCents int64
	// SelfReturnDiscountCents and SelfPickupDiscountCents are the credits for a skipped pickup trip and a skipped
	// drop-off trip. BaseCents is the full-service price, so each credit comes off it.
	SelfReturnDiscountCents int64
	SelfPickupDiscountCents int64
	DepositCents            int64
	// FreeRoadMilesPerTrip is PROPOSED (roadmap D5, run decision), not founder-confirmed.
	FreeRoadMilesPerTrip int
	PerMileCents         int64
	// ReviewRoadMiles is PROPOSED too: a trip longer than this sets NeedsReview.
	ReviewRoadMiles float64
	// MaxServiceMiles is the straight-line distance from the hub beyond which a drop-off or pickup is refused,
	// before any paid route lookup.
	MaxServiceMiles float64
	// TaxRateBasisPoints applies to the whole subtotal; the deposit is part of the total, not extra.
	// todo: the Clermont County combined rate is unconfirmed; confirm before slice 08 go-live.
	TaxRateBasisPoints int64
	BigTotes           AddOnPack
	SmallTotes         AddOnPack
	Dollies            AddOnPack
	// Plans maps plan code to its price and display name; presence makes the plan valid.
	Plans   map[string]PlanOption
	Version string
	// TermsVersion names the draft of the rental terms a customer agrees to. A booking must quote it back.
	TermsVersion string
}

// Trip kinds, shared with callers that read Result.Trips.
const (
	KindDropoff = "dropoff"
	KindPickup  = "pickup"
)

// DefaultConfig returns the launch prices. PROPOSED, not founder-confirmed (roadmap D16): the add-on prices
// and the 2w plan with its +$40.
func DefaultConfig() Config {
	return Config{
		Party:                   defaultParty(),
		BaseCents:               13900,
		SelfReturnDiscountCents: 2000,
		SelfPickupDiscountCents: 1000,
		DepositCents:            2500,
		FreeRoadMilesPerTrip:    12,
		PerMileCents:            200,
		ReviewRoadMiles:         30,
		MaxServiceMiles:         100,
		TaxRateBasisPoints:      675,
		BigTotes:                AddOnPack{Qty: 5, PriceCents: 2000, Max: 10},
		SmallTotes:              AddOnPack{Qty: 5, PriceCents: 1500, Max: 10},
		Dollies:                 AddOnPack{Qty: 1, PriceCents: 1000, Max: 10},
		Plans: map[string]PlanOption{
			"4d": {ExtraCents: -3000, Name: "4-day rental", Why: "4-day rental"},
			"1w": {ExtraCents: 0, Name: "1-week rental"},
			"2w": {ExtraCents: 4000, Name: "2-week rental", Why: "One extra week"},
		},
		Version:      "2026-12-01.2",
		TermsVersion: "2026-12-02.preview.1",
	}
}

// PlanOption is a rental length with its extra price (negative for shorter plans) and the name customers see.
type PlanOption struct {
	ExtraCents int64
	Name       string
	Why        string
}

// AddOns counts packs, not items.
type AddOns struct {
	BigTotePacks, SmallTotePacks, DollyPacks int
}

// Input is one quote request. Miles are driving distances from the hub. SelfPickup means the customer collects
// the kit at the handoff spot, so there is no drop-off trip and DropoffMiles is ignored. SelfReturn means the
// customer brings it back, so there is no pickup trip and PickupMiles is nil.
type Input struct {
	Product      string
	Items        map[string]int
	DropoffMiles float64
	PickupMiles  *float64
	SelfPickup   bool
	SelfReturn   bool
	Plan         string
	AddOns       AddOns
}

// Line is one priced row of the quote.
type Line struct {
	Code        string `json:"code"`
	Label       string `json:"label"`
	AmountCents int64  `json:"amountCents"`
	Why         string `json:"why"`
}

// Trip is one priced drive leg from the hub (not stock.Trip, which is the dates and windows of a rental).
// BilledMiles is the road distance rounded up, which is what the customer sees and what the fee uses.
type Trip struct {
	Kind          string  `json:"kind"`
	RoadMiles     float64 `json:"roadMiles"`
	BilledMiles   int     `json:"billedMiles"`
	BillableMiles int     `json:"billableMiles"`
	FeeCents      int64   `json:"feeCents"`
	// NeedsReview is true when this trip's raw road miles exceed Config.ReviewRoadMiles.
	NeedsReview bool `json:"needsReview"`
}

// Result is the full quote.
type Result struct {
	Lines          []Line `json:"lines"`
	Trips          []Trip `json:"trips"`
	SubtotalCents  int64  `json:"subtotalCents"`
	TaxCents       int64  `json:"taxCents"`
	TotalCents     int64  `json:"totalCents"`
	DepositCents   int64  `json:"depositCents"`
	DueLaterCents  int64  `json:"dueLaterCents"`
	NeedsReview    bool   `json:"needsReview"`
	PricingVersion string `json:"pricingVersion"`
}

// Quote prices in. It returns the same Result for the same cfg and in.
func Quote(cfg Config, in Input) (Result, error) {
	if err := ValidateSelection(cfg, in); err != nil {
		return Result{}, err
	}
	if !in.SelfReturn && in.PickupMiles == nil {
		return Result{}, ErrPickupRequired
	}
	res := Result{Trips: []Trip{}, DepositCents: cfg.DepositCents, PricingVersion: cfg.Version}
	if in.Product == Party {
		res.Lines = partyLines(cfg.Party, in)
	} else {
		plan := cfg.Plans[in.Plan]

		baseWhy := "Includes delivery within the free miles"
		if in.SelfPickup {
			baseWhy = "The full kit, ready for you to pick up" // nobody delivers it
		}
		res = Result{
			Lines:          []Line{{Code: "base", Label: "Starter kit (20 big + 5 small totes, dolly)", AmountCents: cfg.BaseCents, Why: baseWhy}},
			Trips:          []Trip{},
			DepositCents:   cfg.DepositCents,
			PricingVersion: cfg.Version,
		}
		if plan.ExtraCents != 0 {
			why := plan.Why
			if why == "" {
				why = plan.Name
			}
			res.Lines = append(res.Lines, Line{Code: "plan_" + in.Plan, Label: plan.Name, AmountCents: plan.ExtraCents, Why: why})
		}
		res.Lines = appendPack(res.Lines, "big_totes", "big tote", "big totes", in.AddOns.BigTotePacks, cfg.BigTotes)
		res.Lines = appendPack(res.Lines, "small_totes", "small tote", "small totes", in.AddOns.SmallTotePacks, cfg.SmallTotes)
		res.Lines = appendPack(res.Lines, "dollies", "dolly", "dollies", in.AddOns.DollyPacks, cfg.Dollies)

	}
	legs := []struct {
		kind, label string
		miles       float64
	}{}
	if !in.SelfPickup {
		legs = append(legs, struct {
			kind, label string
			miles       float64
		}{KindDropoff, "Delivery", in.DropoffMiles})
	}
	if !in.SelfReturn {
		legs = append(legs, struct {
			kind, label string
			miles       float64
		}{KindPickup, "Collection", *in.PickupMiles})
	}
	for _, l := range legs {
		t := newTrip(cfg, l.kind, l.miles)
		res.Trips = append(res.Trips, t)
		res.NeedsReview = res.NeedsReview || t.NeedsReview
		if t.FeeCents > 0 {
			res.Lines = append(res.Lines, Line{
				Code:        l.kind + "_distance",
				Label:       l.label + " distance",
				AmountCents: t.FeeCents,
				Why:         fmt.Sprintf("%s: %d road mi, %d mi beyond included mileage", l.label, t.BilledMiles, t.BillableMiles),
			})
		}
	}
	if in.SelfPickup && in.Product != Party {
		res.Lines = append(res.Lines, Line{Code: "self_pickup", Label: "You pick it up at our spot", AmountCents: -cfg.SelfPickupDiscountCents, Why: "You pick the kit up at our spot, so there is no delivery trip"})
	}
	if in.SelfReturn && in.Product != Party {
		res.Lines = append(res.Lines, Line{Code: "self_return", Label: "You return it to our spot", AmountCents: -cfg.SelfReturnDiscountCents, Why: "You return the kit to our spot, so there is no collection trip"})
	}

	for _, l := range res.Lines {
		res.SubtotalCents += l.AmountCents
	}
	res.TaxCents = taxHalfUp(res.SubtotalCents, cfg.TaxRateBasisPoints)
	res.TotalCents = res.SubtotalCents + res.TaxCents
	if in.Product == Party {
		res.DepositCents = min(res.DepositCents, res.TotalCents)
	}
	if res.TotalCents < res.DepositCents {
		return Result{}, ErrTotalBelowDeposit
	}
	res.DueLaterCents = res.TotalCents - res.DepositCents
	return res, nil
}

// Validate checks the plan and add-ons, so callers can reject a request before paying for a route lookup.
func Validate(cfg Config, planCode string, a AddOns) error {
	if _, ok := cfg.Plans[planCode]; !ok {
		return ErrInvalidPlan
	}
	if !packOK(a.BigTotePacks, cfg.BigTotes) || !packOK(a.SmallTotePacks, cfg.SmallTotes) || !packOK(a.DollyPacks, cfg.Dollies) {
		return ErrInvalidAddOns
	}
	return nil
}

func packOK(n int, p AddOnPack) bool { return n >= 0 && n <= p.Max }

func appendPack(lines []Line, code, singular, plural string, n int, p AddOnPack) []Line {
	if n == 0 {
		return lines
	}
	items := n * p.Qty
	noun := plural
	if items == 1 {
		noun = singular
	}
	packs := "packs"
	if n == 1 {
		packs = "pack"
	}
	why := fmt.Sprintf("%d %s of %d", n, packs, p.Qty)
	if code == "dollies" {
		why = "Extra " + noun
	}
	return append(lines, Line{
		Code:        code,
		Label:       fmt.Sprintf("+%d %s", items, noun),
		AmountCents: int64(n) * p.PriceCents,
		Why:         why,
	})
}

// newTrip bills whole road miles, so 12.01 mi bills 1 and 12.0 bills 0.
func newTrip(cfg Config, kind string, roadMiles float64) Trip {
	billed := int(math.Ceil(roadMiles))
	billable := max(0, billed-cfg.FreeRoadMilesPerTrip)
	return Trip{
		Kind:          kind,
		RoadMiles:     math.Round(roadMiles*10) / 10,
		BilledMiles:   billed,
		BillableMiles: billable,
		FeeCents:      int64(billable) * cfg.PerMileCents,
		NeedsReview:   roadMiles > cfg.ReviewRoadMiles,
	}
}

// taxHalfUp rounds half-up to the cent, in integers. Subtotal is never negative with sane configs.
func taxHalfUp(subtotal, bps int64) int64 {
	return (subtotal*bps + 5000) / 10000
}
