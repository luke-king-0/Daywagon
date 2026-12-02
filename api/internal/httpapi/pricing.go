package httpapi

import (
	"cmp"
	"context"
	"maps"
	"net/http"
	"slices"
	"time"

	"github.com/luke-king-0/Daywagon/api/internal/bookings"
	"github.com/luke-king-0/Daywagon/api/internal/config"
	"github.com/luke-king-0/Daywagon/api/internal/pricing"
	"github.com/luke-king-0/Daywagon/api/internal/stock"
)

type planJSON struct {
	Code       string `json:"code"`
	Name       string `json:"name"`
	ExtraCents int64  `json:"extraCents"`
	// Days is the most days between drop-off and pickup on this plan.
	Days int `json:"days"`
}

type addOnJSON struct {
	Key        string `json:"key"`
	Qty        int    `json:"qty"`
	PriceCents int64  `json:"priceCents"`
	Max        int    `json:"max"`
}

type pricingResponse struct {
	Owned                   stock.Need          `json:"owned,omitempty"`
	CancelFreeHours         map[string]int      `json:"cancelFreeHours"`
	Party                   pricing.PartyConfig `json:"party"`
	FreeRoadMiles           int                 `json:"freeRoadMiles"`
	PerMileCents            int64               `json:"perMileCents"`
	ReviewRoadMiles         float64             `json:"reviewRoadMiles"`
	BaseCents               int64               `json:"baseCents"`
	SelfReturnDiscountCents int64               `json:"selfReturnDiscountCents"`
	SelfPickupDiscountCents int64               `json:"selfPickupDiscountCents"`
	DepositCents            int64               `json:"depositCents"`
	Plans                   []planJSON          `json:"plans"`
	AddOns                  []addOnJSON         `json:"addOns"`
	Version                 string              `json:"version"`
	TermsVersion            string              `json:"termsVersion"`
	// SelfPickupAvailable is true only when self-pickup can be booked, so the site offers it only then.
	SelfPickupAvailable bool `json:"selfPickupAvailable"`
	// HandoffLabel names the handoff spot. Sent only while self-pickup is available, never a placeholder.
	HandoffLabel string `json:"handoffLabel,omitempty"`
}

// pricingConfig publishes the price list so the site never hard-codes numbers.
func pricingConfig(cfg config.Config, store stock.Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		c := pricing.DefaultConfig()
		planDays := calendarFor(cfg).PlanMaxDays
		pack := func(key string, p pricing.AddOnPack) addOnJSON {
			return addOnJSON{Key: key, Qty: p.Qty, PriceCents: p.PriceCents, Max: p.Max}
		}
		plans := make([]planJSON, 0, len(c.Plans))
		for _, code := range slices.Sorted(maps.Keys(c.Plans)) {
			p := c.Plans[code]
			plans = append(plans, planJSON{Code: code, Name: p.Name, ExtraCents: p.ExtraCents, Days: planDays[code]})
		}
		slices.SortFunc(plans, func(a, b planJSON) int {
			if c := cmp.Compare(a.Days, b.Days); c != 0 {
				return c
			}
			return cmp.Compare(a.Code, b.Code)
		})
		cal := calendarFor(cfg)
		label := ""
		if cal.Handoff.Enabled {
			label = cal.Handoff.Label
		}
		var owned stock.Need
		if store != nil {
			ctx, cancel := context.WithTimeout(r.Context(), lookupTimeout)
			defer cancel()
			today := cal.Today(time.Now())
			keys := stock.DefaultConfig().Limits
			_, counts, err := store.Capacity(ctx, keys, today, today)
			if err == nil {
				owned = stock.Need{}
				for sku := range keys {
					owned[sku] = counts[sku]
				}
			} else {
				logWarnKind(ctx, "catalog inventory unavailable", err)
			}
		}
		writeJSON(w, http.StatusOK, pricingResponse{Owned: owned,
			CancelFreeHours:         map[string]int{"moving": bookings.CancelPolicyFor("").FullRefundHours, pricing.Party: bookings.CancelPolicyFor(pricing.Party).FullRefundHours},
			Party:                   c.Party,
			FreeRoadMiles:           c.FreeRoadMilesPerTrip,
			PerMileCents:            c.PerMileCents,
			ReviewRoadMiles:         c.ReviewRoadMiles,
			BaseCents:               c.BaseCents,
			SelfReturnDiscountCents: c.SelfReturnDiscountCents,
			SelfPickupDiscountCents: c.SelfPickupDiscountCents,
			DepositCents:            c.DepositCents,
			Plans:                   plans,
			AddOns:                  []addOnJSON{pack("bigTotes", c.BigTotes), pack("smallTotes", c.SmallTotes), pack("dollies", c.Dollies)},
			Version:                 c.Version,
			TermsVersion:            c.TermsVersion,
			SelfPickupAvailable:     cal.Handoff.Enabled,
			HandoffLabel:            label,
		})
	}
}
