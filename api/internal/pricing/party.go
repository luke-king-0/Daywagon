package pricing

import (
	"errors"
	"fmt"
	"slices"
)

// Party is the product code for party rentals (tables, chairs, coolers).
const Party = "party"

// Stable SKU keys are persisted in bookings and inventory.
const (
	Chairs  = "chairs"
	Tables6 = "tables6"
	Coolers = "coolers"
)

// PartySKUs returns the catalogue order used by quotes and saved request fingerprints.
func PartySKUs() []string {
	keys := make([]string, len(partyCatalogue))
	for i, item := range partyCatalogue {
		keys[i] = item.Key
	}
	return keys
}

// PartyEquipment defines one stable item in quote, inventory and email order.
type PartyEquipment struct {
	Key, Singular, Plural string
	Pricing               PartyItem
}

var partyCatalogue = [...]PartyEquipment{
	{Chairs, "chair", "chairs", PartyItem{"White folding chair", 325, 48}},
	{Tables6, "6 ft table", "6 ft tables", PartyItem{"6 ft folding table", 1400, 8}},
	{Coolers, "cooler", "coolers", PartyItem{"Large cooler", 1500, 4}},
}

// PartyCatalogue returns a copy so callers cannot change the canonical order.
func PartyCatalogue() []PartyEquipment { return slices.Clone(partyCatalogue[:]) }

// PartyPlan is the single weekend/overnight rental plan code for party rentals.
const PartyPlan = "party-weekend"

// ErrPartyItems reports an invalid party product, SKU, item count or self-pickup combination.
var ErrPartyItems = errors.New("invalid party items")

// ErrPartyPickupMinimum reports a pickup order below the equipment minimum.
var ErrPartyPickupMinimum = errors.New("party pickup minimum")

// ErrPartyMinimum reports a delivered party order below the minimum item subtotal.
var ErrPartyMinimum = errors.New("party delivery minimum")

// PartyItem holds the label, per-party price in cents and maximum orderable count for one party SKU.
type PartyItem struct {
	Label      string `json:"label"`
	PriceCents int64  `json:"priceCents"`
	Max        int    `json:"max"`
}

// PartyConfig holds the party rental catalogue, flat delivery/collection fee and delivery item minimum.
type PartyConfig struct {
	PickupMinimumCents int64                `json:"pickupMinimumCents"`
	Items              map[string]PartyItem `json:"items"`
	DeliveryCents      int64                `json:"deliveryCents"`
	MinOrderCents      int64                `json:"minOrderCents"`
}

func defaultParty() PartyConfig {
	items := make(map[string]PartyItem, len(partyCatalogue))
	for _, item := range partyCatalogue {
		items[item.Key] = item.Pricing
	}
	return PartyConfig{Items: items, DeliveryCents: 4000, MinOrderCents: 5000, PickupMinimumCents: 3500}
}

// ValidateSelection checks product, plan, add-ons, party items and delivery minimum before routing or quoting.
func ValidateSelection(cfg Config, in Input) error {
	if in.Product != Party {
		if (in.Product != "" && in.Product != "moving-kit") || len(in.Items) > 0 {
			return ErrPartyItems
		}
		return Validate(cfg, in.Plan, in.AddOns)
	}
	if in.Plan != PartyPlan {
		return ErrInvalidPlan
	}
	if in.AddOns != (AddOns{}) || (in.Items[Chairs] == 0 && in.Items[Tables6] == 0) || in.SelfPickup != in.SelfReturn {
		return ErrPartyItems
	}
	var amount int64
	for sku, n := range in.Items {
		item, ok := cfg.Party.Items[sku]
		if !ok || n < 0 || n > item.Max {
			return ErrPartyItems
		}
		amount += int64(n) * item.PriceCents
	}
	if in.SelfPickup && amount < cfg.Party.PickupMinimumCents {
		return ErrPartyPickupMinimum
	}
	if !in.SelfPickup && amount < cfg.Party.MinOrderCents {
		return ErrPartyMinimum
	}
	return nil
}

func partyLines(cfg PartyConfig, in Input) []Line {
	var lines []Line
	for _, sku := range PartySKUs() {
		n := in.Items[sku]
		if n == 0 {
			continue
		}
		item := cfg.Items[sku]
		lines = append(lines, Line{Code: sku, Label: fmt.Sprintf("%d × %s", n, item.Label), AmountCents: int64(n) * item.PriceCents, Why: "Weekend rental"})
	}
	if !in.SelfPickup {
		lines = append(lines, Line{Code: "party_delivery", Label: "Delivery and collection", AmountCents: cfg.DeliveryCents, Why: "Stacked ground-level delivery"})
	}
	return lines
}
