package pricing

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"strings"
	"time"
)

// ErrTaxUnresolved means an explicit rental tax quote cannot be calculated.
var ErrTaxUnresolved = errors.New("rental tax unresolved")

// TaxSnapshot records a resolved rate and the caller's explicit tax inputs.
type TaxSnapshot struct {
	Source          string
	Jurisdiction    string
	Date            string
	RateBasisPoints int64
	TaxableCents    int64
}

// QuoteWithRentalTax never substitutes the legacy estimate for missing tax.
func QuoteWithRentalTax(cfg Config, in Input, tax TaxSnapshot) (Result, error) {
	_, err := time.Parse(time.DateOnly, tax.Date)
	if err != nil || strings.TrimSpace(tax.Source) == "" || strings.TrimSpace(tax.Jurisdiction) == "" ||
		tax.RateBasisPoints <= 0 || tax.RateBasisPoints > 10000 || tax.TaxableCents < 0 || in.Product == Party {
		return Result{}, ErrTaxUnresolved
	}
	return quote(cfg, in, &tax)
}

// TaxAddress must come from a server-verified delivery or configured handoff,
// never from an unverified label, coordinates, or the end-of-rental stop.
type TaxAddress struct {
	Street string `json:"streetAddress"`
	City   string `json:"city"`
	State  string `json:"state"`
	ZIP    string `json:"zipCode"`
}

// PossessionAddress picks the verified place where the customer receives the rental.
func PossessionAddress(selfPickup bool, delivery, handoff TaxAddress) (TaxAddress, error) {
	a := delivery
	if selfPickup {
		a = handoff
	}
	if strings.TrimSpace(a.Street) == "" || strings.TrimSpace(a.City) == "" || (a.State != "OH" && a.State != "KY") ||
		len(a.ZIP) != 5 || strings.Trim(a.ZIP, "0123456789") != "" {
		return TaxAddress{}, ErrTaxUnresolved
	}
	return a, nil
}

// LookupOhioTax uses the caller's transport and full endpoint. No default host,
// credentials or runtime wiring are supplied. The fixture transport stays offline.
func LookupOhioTax(ctx context.Context, transport http.RoundTripper, endpoint string, a TaxAddress, date string, taxableCents int64) (TaxSnapshot, error) {
	d, err := time.Parse(time.DateOnly, date)
	if _, addressErr := PossessionAddress(false, a, TaxAddress{}); addressErr != nil ||
		a.State != "OH" || err != nil || taxableCents < 0 || transport == nil {
		return TaxSnapshot{}, ErrTaxUnresolved
	}
	body, err := json.Marshal(struct {
		Address  TaxAddress `json:"inputAddress"`
		Date     string     `json:"date"`
		TaxTypes []string   `json:"taxTypes"`
	}{a, d.Format("01/02/2006"), []string{"salesAndUse"}})
	if err != nil {
		return TaxSnapshot{}, ErrTaxUnresolved
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return TaxSnapshot{}, ErrTaxUnresolved
	}
	req.Header.Set("Content-Type", "application/json")
	client := http.Client{Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	res, err := client.Do(req)
	if err != nil {
		return TaxSnapshot{}, ErrTaxUnresolved
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusOK {
		return TaxSnapshot{}, ErrTaxUnresolved
	}
	var out struct {
		ErrorCode        string
		ErrorMessage     string
		ErrorDescription string
		AddressStatus    string
		FoundAddress     struct{ Address TaxAddress }
		TaxRates         struct {
			Date             string
			SalesTaxRateData []struct {
				StateFips    string
				CountyFips   string
				TotalTaxRate float64
			}
		}
	}
	const maxResponseBytes = 64 << 10
	data, err := io.ReadAll(io.LimitReader(res.Body, maxResponseBytes+1))
	if err != nil || len(data) > maxResponseBytes || json.Unmarshal(data, &out) != nil || ctx.Err() != nil ||
		out.ErrorCode != "" || out.ErrorMessage != "" || out.ErrorDescription != "" ||
		out.AddressStatus != "Found" || out.TaxRates.Date != date || len(out.TaxRates.SalesTaxRateData) != 1 {
		return TaxSnapshot{}, ErrTaxUnresolved
	}
	found := out.FoundAddress.Address
	if found.State != a.State || found.ZIP != a.ZIP || !sameAddressText(found.Street, a.Street) || !sameAddressText(found.City, a.City) {
		return TaxSnapshot{}, ErrTaxUnresolved
	}
	rate := out.TaxRates.SalesTaxRateData[0]
	// Fixtures model fractional rates. Reject unsupported precision rather than
	// quietly rounding the rate. Verify units with official samples before wiring.
	bp := rate.TotalTaxRate * 10000
	rounded := math.Round(bp)
	if rate.StateFips != "39" || len(rate.CountyFips) != 5 || !strings.HasPrefix(rate.CountyFips, "39") ||
		strings.Trim(rate.CountyFips, "0123456789") != "" || rounded <= 0 || rounded > 10000 || math.Abs(bp-rounded) > 1e-8 {
		return TaxSnapshot{}, ErrTaxUnresolved
	}
	return TaxSnapshot{"ohio-finder", rate.CountyFips, date, int64(rounded), taxableCents}, nil
}

func sameAddressText(a, b string) bool {
	return strings.EqualFold(strings.Join(strings.Fields(a), " "), strings.Join(strings.Fields(b), " "))
}
