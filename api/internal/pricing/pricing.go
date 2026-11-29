// Package pricing computes an itemised quote in integer cents. It is pure: no I/O, no clock, no logging.
package pricing

import (
	"errors"
	"fmt"
	"math"
)

// Validation errors; callers map them to API error codes.
var (
	ErrInvalidPlan     = errors.New("invalid plan")
	ErrInvalidAddOns   = errors.New("invalid add-ons")
	ErrPickupRequired  = errors.New("pickup required unless self-return")
	ErrInvalidLocation = errors.New("invalid location")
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
	BaseCents               int64
	SelfReturnDiscountCents int64
	DepositCents            int64
	FreeMilesPerTrip        int
	PerMileCents            int64
	// ReviewMiles: a trip farther than this sets NeedsReview.
	ReviewMiles float64
	// TaxRateBasisPoints applies to the whole subtotal; the deposit is part of the total, not extra.
	// todo: the Clermont County combined rate is unconfirmed; confirm before slice 08 go-live.
	TaxRateBasisPoints int64
	BigTotes           AddOnPack
	SmallTotes         AddOnPack
	Dollies            AddOnPack
	// Plans maps plan code to its price and display name; presence makes the plan valid.
	Plans   map[string]PlanOption
	Version string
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
		BaseCents:               13900,
		SelfReturnDiscountCents: 2000,
		DepositCents:            2500,
		FreeMilesPerTrip:        10,
		PerMileCents:            200,
		ReviewMiles:             25,
		TaxRateBasisPoints:      675,
		BigTotes:                AddOnPack{Qty: 5, PriceCents: 2000, Max: 10},
		SmallTotes:              AddOnPack{Qty: 5, PriceCents: 1500, Max: 10},
		Dollies:                 AddOnPack{Qty: 1, PriceCents: 1000, Max: 10},
		Plans: map[string]PlanOption{
			"1w": {ExtraCents: 0, Name: "1-week rental"},
			"2w": {ExtraCents: 4000, Name: "2-week rental"},
		},
		Version: "2026-11-28.1",
	}
}

// PlanOption is a rental length with its extra price and the name customers see.
type PlanOption struct {
	ExtraCents int64
	Name       string
}

// AddOns counts packs, not items.
type AddOns struct {
	BigTotePacks, SmallTotePacks, DollyPacks int
}

// Input is one quote request. Pickup is nil when SelfReturn.
type Input struct {
	Hub, Dropoff Point
	Pickup       *Point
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

// Trip is one delivered leg from the hub.
type Trip struct {
	Kind          string  `json:"kind"`
	Miles         float64 `json:"miles"`
	BillableMiles int     `json:"billableMiles"`
	FeeCents      int64   `json:"feeCents"`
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
	plan, ok := cfg.Plans[in.Plan]
	if !ok {
		return Result{}, ErrInvalidPlan
	}
	if !packOK(in.AddOns.BigTotePacks, cfg.BigTotes) ||
		!packOK(in.AddOns.SmallTotePacks, cfg.SmallTotes) ||
		!packOK(in.AddOns.DollyPacks, cfg.Dollies) {
		return Result{}, ErrInvalidAddOns
	}
	if !in.SelfReturn && in.Pickup == nil {
		return Result{}, ErrPickupRequired
	}
	if !validPoint(in.Hub) || !validPoint(in.Dropoff) || (!in.SelfReturn && !validPoint(*in.Pickup)) {
		return Result{}, ErrInvalidLocation
	}

	res := Result{
		Lines:          []Line{{Code: "base", Label: "Starter kit (20 big + 5 small totes, dolly)", AmountCents: cfg.BaseCents, Why: "Includes delivery within the free miles"}},
		Trips:          []Trip{},
		DepositCents:   cfg.DepositCents,
		PricingVersion: cfg.Version,
	}
	if plan.ExtraCents != 0 {
		res.Lines = append(res.Lines, Line{Code: "plan_" + in.Plan, Label: plan.Name, AmountCents: plan.ExtraCents, Why: "One extra week"})
	}
	res.Lines = appendPack(res.Lines, "big_totes", "big tote", "big totes", in.AddOns.BigTotePacks, cfg.BigTotes)
	res.Lines = appendPack(res.Lines, "small_totes", "small tote", "small totes", in.AddOns.SmallTotePacks, cfg.SmallTotes)
	res.Lines = appendPack(res.Lines, "dollies", "dolly", "dollies", in.AddOns.DollyPacks, cfg.Dollies)

	legs := []struct {
		kind, label string
		to          Point
	}{{KindDropoff, "Drop-off", in.Dropoff}}
	if !in.SelfReturn {
		legs = append(legs, struct {
			kind, label string
			to          Point
		}{KindPickup, "Pickup", *in.Pickup})
	}
	for _, l := range legs {
		raw := Miles(in.Hub, l.to)
		t := newTrip(cfg, l.kind, raw)
		res.Trips = append(res.Trips, t)
		res.NeedsReview = res.NeedsReview || raw > cfg.ReviewMiles
		if t.FeeCents > 0 {
			res.Lines = append(res.Lines, Line{
				Code:        l.kind + "_distance",
				Label:       l.label + " distance fee",
				AmountCents: t.FeeCents,
				Why:         fmt.Sprintf("%s: %.1f mi, %d mi past free delivery", l.label, t.Miles, t.BillableMiles),
			})
		}
	}
	if in.SelfReturn {
		res.Lines = append(res.Lines, Line{Code: "self_return", Label: "Return it yourself", AmountCents: -cfg.SelfReturnDiscountCents, Why: "You bring the kit back, so there is no pickup trip"})
	}

	for _, l := range res.Lines {
		res.SubtotalCents += l.AmountCents
	}
	res.TaxCents = taxHalfUp(res.SubtotalCents, cfg.TaxRateBasisPoints)
	res.TotalCents = res.SubtotalCents + res.TaxCents
	if res.TotalCents < cfg.DepositCents {
		return Result{}, ErrTotalBelowDeposit
	}
	res.DueLaterCents = res.TotalCents - cfg.DepositCents
	return res, nil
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

func validPoint(p Point) bool {
	// Comparisons with NaN are false, so NaN fails the range checks; Inf fails them too.
	return p.Lat >= -90 && p.Lat <= 90 && p.Lng >= -180 && p.Lng <= 180
}

// newTrip bills whole miles from the raw distance, so 10.01 mi bills 1 and 10.0 bills 0.
func newTrip(cfg Config, kind string, raw float64) Trip {
	billable := max(0, int(math.Ceil(raw))-cfg.FreeMilesPerTrip)
	return Trip{
		Kind:          kind,
		Miles:         math.Round(raw*10) / 10,
		BillableMiles: billable,
		FeeCents:      int64(billable) * cfg.PerMileCents,
	}
}

// taxHalfUp rounds half-up to the cent, in integers. Subtotal is never negative with sane configs.
func taxHalfUp(subtotal, bps int64) int64 {
	return (subtotal*bps + 5000) / 10000
}
