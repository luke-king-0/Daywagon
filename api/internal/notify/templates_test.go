package notify

import (
	"strings"
	"testing"

	"github.com/luke-king-0/Daywagon/api/internal/bookings"
	"github.com/luke-king-0/Daywagon/api/internal/calendar"
	"github.com/luke-king-0/Daywagon/api/internal/pricing"
	"github.com/luke-king-0/Daywagon/api/internal/stock"
)

//nolint:gosec // Fixture contains a public example URL and two handoff windows.
var details = Details{SiteURL: "https://daywagon.example", DropoffWindowLabel: "Fri 5–8 PM", PickupWindowLabel: "Mon 5–8 PM"}

func party() bookings.Booking {
	return bookings.Booking{
		Product: "party",
		Items:   map[string]int{"chairs": 24, "tables6": 4, "coolers": 1},
		Contact: bookings.Contact{Name: "Pat Doe"},
		Trip:    stock.Trip{DropoffDate: calendar.Date("2027-05-14"), PickupDate: calendar.Date("2027-05-17")},
	}
}

func TestPartyConfirmationNeverSaysTotes(t *testing.T) {
	m := Confirmation(party(), details)
	// The cross-sell line offers totes on purpose; everything else is about the party.
	all := strings.ToLower(m.Subject + "\n" + strings.ReplaceAll(m.Body, CrossSell(party(), details.SiteURL), ""))
	for _, bad := range []string{"tote", "kit", "dolly", "dollies", "72 hours"} {
		if strings.Contains(all, bad) {
			t.Errorf("party confirmation mentions %q:\n%s", bad, m.Body)
		}
	}
	for _, want := range []string{"Hi Pat,", "24 chairs, 4 6 ft tables and 1 cooler", "Fri, May 14, Fri 5–8 PM", "Mon, May 17, Mon 5–8 PM", "stacked", "48 hours", "/?page=reservation"} {
		if !strings.Contains(m.Body, want) {
			t.Errorf("party confirmation missing %q:\n%s", want, m.Body)
		}
	}
	if !strings.Contains(m.Subject, "party rental") {
		t.Errorf("subject = %q", m.Subject)
	}
}

func TestPartyCrossSellOffersTotes(t *testing.T) {
	line := CrossSell(party(), "https://x.test")
	if line != "Moving soon? Rent a tote kit, delivered to your door: https://x.test/?rent=moving" {
		t.Errorf("line = %q", line)
	}
}

func TestToteConfirmationCrossSellsParty(t *testing.T) {
	b := bookings.Booking{Contact: bookings.Contact{Name: "Sam"}, Trip: stock.Trip{DropoffDate: calendar.Date("2027-05-14"), PickupDate: calendar.Date("2027-05-21")}}
	m := Confirmation(b, details)
	for _, want := range []string{"Hi Sam,", "tote rental", "72 hours", "Rent tables and chairs", "/?rent=party"} {
		if !strings.Contains(m.Body, want) {
			t.Errorf("tote confirmation missing %q:\n%s", want, m.Body)
		}
	}
	if strings.Contains(m.Body, "chairs, ") || strings.Contains(m.Body, "stacked") {
		t.Errorf("tote confirmation has party copy:\n%s", m.Body)
	}
}

func TestPartyItemsLine(t *testing.T) {
	for _, tc := range []struct {
		items map[string]int
		want  string
	}{
		{map[string]int{"chairs": 1}, "1 chair"},
		{map[string]int{"chairs": 2, "tables6": 1}, "2 chairs and 1 6 ft table"},
		{map[string]int{pricing.Chairs: 2, pricing.FourInARow: 1, pricing.StackingBlocks: 1}, "2 chairs, 1 giant four-in-a-row set and 1 giant stacking block set"},
		{map[string]int{}, "your items"},
	} {
		if got := PartyItemsLine(tc.items); got != tc.want {
			t.Errorf("PartyItemsLine(%v) = %q, want %q", tc.items, got, tc.want)
		}
	}
}

func TestPartySelfPickupConfirmationUsesWillCallCopy(t *testing.T) {
	b := party()
	b.SelfPickup = true
	b.SelfReturn = true
	m := Confirmation(b, details)
	for _, want := range []string{"Pick-up: Fri, May 14, Fri 5–8 PM", "Return: Mon, May 17, Mon 5–8 PM", "handoff spot", "48 hours before pick-up"} {
		if !strings.Contains(m.Body, want) {
			t.Errorf("will-call confirmation missing %q:\n%s", want, m.Body)
		}
	}
	for _, bad := range []string{"50 feet", "before we collect them", "48 hours before delivery"} {
		if strings.Contains(m.Body, bad) {
			t.Errorf("will-call confirmation still says %q:\n%s", bad, m.Body)
		}
	}
}

func TestConfirmationShowsBookedAmountsAndSharedLookup(t *testing.T) {
	b := party()
	b.Quote = pricing.Result{TotalCents: 17827, DepositCents: 2500, Lines: []pricing.Line{
		{Code: "dropoff_distance", Label: "Delivery (paired rate)", AmountCents: 1350},
		{Code: "pickup_distance", Label: "Collection (paired rate)", AmountCents: 3850},
	}}
	b.DepositPaymentIntentID = "pi_test"
	b.Trip.DropoffWindow = "wkd-1700"
	d := Details{SiteURL: "https://daywagon.example/"}
	m := Confirmation(b, d)
	for _, want := range []string{"Delivery (paired rate): $13.50", "Collection (paired rate): $38.50", "Rental total: $178.27", "Deposit paid: $25.00", "Remaining rental balance: $153.27", "https://daywagon.example/?page=reservation", "5–7 pm"} {
		if !strings.Contains(m.Body, want) {
			t.Errorf("missing %q", want)
		}
	}
	if strings.Contains(m.Body, "?manage=") {
		t.Fatal("confirmation contains a private URL")
	}
	b.Quote.TotalCents = 2500
	if !strings.Contains(Confirmation(b, d).Body, "Remaining rental balance: $0.00") {
		t.Fatal("full payment missing")
	}
}

func TestConfirmationShowsFixedMovingReturn(t *testing.T) {
	b := bookings.Booking{SelfReturn: true, Trip: stock.Trip{DropoffDate: "2026-12-05", PickupDate: "2026-12-12", PickupWindow: "return-1000"}}
	m := Confirmation(b, Details{})
	if !strings.Contains(m.Body, "Return: Sat, Dec 12, 10–10:30 am") || strings.Contains(m.Body, "Return by") {
		t.Fatalf("confirmation = %s", m.Body)
	}
}
