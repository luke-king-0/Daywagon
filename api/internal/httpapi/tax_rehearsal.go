package httpapi

import (
	"context"
	"net/http"

	"github.com/luke-king-0/Daywagon/api/internal/pricing"
)

// TaxRehearsal is injected by an offline harness, never loaded from a request
// or environment. Delivery keys are verified fixture place IDs, not labels.
type TaxRehearsal struct {
	Delivery    map[string]pricing.TaxAddress
	Handoff     pricing.TaxAddress
	Date        string
	OhioFixture http.RoundTripper
}

func (f *TaxRehearsal) apply(ctx context.Context, pr priced, deliveryID string) (pricing.Result, error) {
	address, err := pricing.PossessionAddress(pr.in.SelfPickup, f.Delivery[deliveryID], f.Handoff)
	if err != nil {
		return pricing.Result{}, err
	}
	// Rehearsal only: one fixed fixture date and the entire pre-tax subtotal
	// (rental, add-ons and visits). Balance is the remainder of this same quote.
	tax := pricing.TaxSnapshot{Source: "ky-rehearsal-fixture", Jurisdiction: "KY", Date: f.Date, RateBasisPoints: 600, TaxableCents: pr.res.SubtotalCents}
	if address.State == "OH" {
		tax, err = pricing.LookupOhioTax(ctx, f.OhioFixture, "https://ohio-tax-fixture.invalid", address, f.Date, pr.res.SubtotalCents)
		if err != nil {
			return pricing.Result{}, err
		}
		tax.Source = "ohio-finder-rehearsal-fixture"
	}
	return pricing.QuoteWithRentalTax(pricing.DefaultConfig(), pr.in, tax)
}
