package notify

import (
	"fmt"
	"strings"
	"time"

	"github.com/luke-king-0/ReadyBorrow/api/internal/bookings"
)

// Message is the subject and plain-text body of one email. Nothing sends it yet (see Noop): these are the words, so
// the copy is reviewed and tested before an SES sender exists.
type Message struct {
	Subject string
	Body    string
}

// Details are the customer-facing facts a template needs that the booking only holds as ids.
type Details struct {
	// SiteURL is the public site, for the cross-sell link, with no trailing slash.
	SiteURL string
	// ManageURL is the customer's private manage link. It may be empty, and the line is then left out.
	ManageURL string
	// DropoffWindowLabel and PickupWindowLabel are the calendar's labels, such as "Sat 8–11 AM".
	DropoffWindowLabel string
	PickupWindowLabel  string
}

// Party items, keyed by stock SKU, with their names.
var partyItemNames = []struct{ key, one, many string }{
	{"chairs", "chair", "chairs"},
	{"tables6", "6 ft table", "6 ft tables"},
	{"coolers", "cooler", "coolers"},
}

func isParty(b bookings.Booking) bool { return b.Product == "party" }

// PartyItemsLine is "24 chairs, 4 6 ft tables and 1 cooler".
func PartyItemsLine(items map[string]int) string {
	var parts []string
	for _, it := range partyItemNames {
		switch n := items[it.key]; {
		case n == 1:
			parts = append(parts, "1 "+it.one)
		case n > 1:
			parts = append(parts, fmt.Sprintf("%d %s", n, it.many))
		}
	}
	switch len(parts) {
	case 0:
		return "your items"
	case 1:
		return parts[0]
	}
	return strings.Join(parts[:len(parts)-1], ", ") + " and " + parts[len(parts)-1]
}

func firstName(b bookings.Booking) string {
	name := strings.TrimSpace(b.Contact.Name)
	if f, _, ok := strings.Cut(name, " "); ok {
		return f
	}
	if name == "" {
		return "there"
	}
	return name
}

func dayLine(d string, window string) string {
	t, err := time.Parse("2006-01-02", d)
	if err != nil {
		return strings.TrimSpace(d + ", " + window)
	}
	return t.Format("Mon, Jan 2") + ", " + window
}

// Confirmation is the booking-confirmed email. A party booking never mentions totes or kits.
func Confirmation(b bookings.Booking, d Details) Message {
	var s strings.Builder
	fmt.Fprintf(&s, "Hi %s,\n\n", firstName(b))
	if isParty(b) {
		fmt.Fprintf(&s, "Your party rental is confirmed: %s.\n\n", PartyItemsLine(b.Items))
		if b.SelfPickup {
			fmt.Fprintf(&s, "Pick-up: %s\n", dayLine(b.Trip.DropoffDate.String(), d.DropoffWindowLabel))
			fmt.Fprintf(&s, "Return: %s\n\n", dayLine(b.Trip.PickupDate.String(), d.PickupWindowLabel))
			s.WriteString("Pick up and return your items at our handoff spot during the windows you chose. " +
				"Please wipe off food, stack the chairs and fold the tables before returning them.\n\n")
			s.WriteString("Weather: cancel at least 48 hours before pick-up for a full deposit refund, or move to another date free, " +
				"subject to availability.\n")
		} else {
			fmt.Fprintf(&s, "Delivery: %s\n", dayLine(b.Trip.DropoffDate.String(), d.DropoffWindowLabel))
			fmt.Fprintf(&s, "Collection: %s\n\n", dayLine(b.Trip.PickupDate.String(), d.PickupWindowLabel))
			s.WriteString("We leave everything stacked at a ground-level spot within about 50 feet of our vehicle. " +
				"Please wipe off food, stack the chairs and fold the tables before we collect them. " +
				"Setup and takedown are not included.\n\n")
			s.WriteString("Weather: cancel at least 48 hours before delivery for a full deposit refund, or move to another date free, " +
				"subject to availability.\n")
		}
	} else {
		s.WriteString("Your tote rental is confirmed.\n\n")
		fmt.Fprintf(&s, "Delivery: %s\n", dayLine(b.Trip.DropoffDate.String(), d.DropoffWindowLabel))
		fmt.Fprintf(&s, "Collection: %s\n\n", dayLine(b.Trip.PickupDate.String(), d.PickupWindowLabel))
		s.WriteString("Cancel at least 72 hours before delivery for a full deposit refund.\n")
	}
	if d.ManageURL != "" {
		fmt.Fprintf(&s, "\nTo view or manage your reservation, open your sign-in link and verify the phone number on your booking: %s\n", d.ManageURL)
	}
	s.WriteString("\n" + CrossSell(b, d.SiteURL) + "\n\nThanks,\nReadyBorrow\n")
	subject := "Your ReadyBorrow booking is confirmed"
	if isParty(b) {
		subject = "Your ReadyBorrow party rental is confirmed"
	}
	return Message{Subject: subject, Body: s.String()}
}

// CrossSell is the one line that offers the other product: totes customers hear about tables and chairs, and party
// customers hear about totes. A booking holds one product, so a customer who wants both books twice.
func CrossSell(b bookings.Booking, siteURL string) string {
	if isParty(b) {
		return "Moving soon? Rent a tote kit, delivered to your door: " + siteURL + "/?rent=moving"
	}
	return "Hosting a housewarming or party? Tables and chairs from $2.50: " + siteURL + "/?rent=party"
}

// BalanceFailedCustomer is the note that asks the customer to pay the balance from their manage link.
func BalanceFailedCustomer(b bookings.Booking, d Details) Message {
	what := "your rental"
	if isParty(b) {
		what = "your party rental"
	}
	body := fmt.Sprintf("Hi %s,\n\nWe couldn't charge the balance for %s to your saved card.", firstName(b), what)
	if d.ManageURL != "" {
		body += " Open your sign-in link and verify the phone number on your booking to pay: " + d.ManageURL
	} else {
		body += " Please reply to this email and we'll sort it out."
	}
	return Message{Subject: "We couldn't charge your balance", Body: body + "\n\nThanks,\nReadyBorrow\n"}
}
