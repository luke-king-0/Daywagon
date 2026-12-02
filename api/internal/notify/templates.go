package notify

import (
	"fmt"
	"strings"
	"time"

	"github.com/luke-king-0/Daywagon/api/internal/bookings"
	"github.com/luke-king-0/Daywagon/api/internal/calendar"
)

// Message is the subject and plain-text body of one email.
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

func dayLine(d calendar.Date, window string) string {
	label := d.String()
	if t, err := time.Parse("2006-01-02", label); err == nil {
		label = t.Format("Mon, Jan 2")
	}
	if window == "" {
		return label
	}
	return label + ", " + window
}

func dollars(cents int64) string {
	return fmt.Sprintf("$%d.%02d", cents/100, cents%100)
}

func confirmationWindow(label, id string, handoff bool) string {
	if label != "" {
		return label
	}
	if w, ok := calendar.DefaultConfig().FindWindow(id, handoff); ok {
		return w.Label
	}
	return id
}

// Confirmation uses the booked quote and a shared phone sign-in URL.
func Confirmation(b bookings.Booking, d Details) Message {
	var s strings.Builder
	fmt.Fprintf(&s, "Hi %s,\n\n", firstName(b))
	subject := "Your Daywagon booking is confirmed"
	if isParty(b) {
		subject = "Your Daywagon party rental is confirmed"
		fmt.Fprintf(&s, "Your party rental is confirmed: %s.\n", PartyItemsLine(b.Items))
	} else {
		s.WriteString("Your tote rental is confirmed.\n")
		for _, item := range b.Quote.Lines {
			switch item.Code {
			case "base", "big_totes", "small_totes", "dollies":
				fmt.Fprintf(&s, "• %s\n", item.Label)
			}
		}
	}
	outbound, inbound := "Delivery", "Collection"
	if b.SelfPickup {
		outbound = "Pick-up"
	}
	if b.SelfReturn {
		inbound = "Return by"
	}
	drop := confirmationWindow(d.DropoffWindowLabel, b.Trip.DropoffWindow, b.SelfPickup)
	pick := confirmationWindow(d.PickupWindowLabel, b.Trip.PickupWindow, b.SelfReturn)
	if b.SelfReturn {
		if isParty(b) {
			inbound = "Return"
		} else {
			pick = ""
		}
	}
	fmt.Fprintf(&s, "\n%s: %s\n", outbound, dayLine(b.Trip.DropoffDate, drop))
	if !b.SelfPickup && b.Dropoff.Label != "" {
		fmt.Fprintln(&s, b.Dropoff.Label)
	}
	fmt.Fprintf(&s, "%s: %s\n", inbound, dayLine(b.Trip.PickupDate, pick))
	if !b.SelfReturn && b.Pickup != nil && b.Pickup.Label != "" && b.Pickup.Label != b.Dropoff.Label {
		fmt.Fprintln(&s, b.Pickup.Label)
	}
	if b.Handoff != nil && (b.SelfPickup || b.SelfReturn) {
		fmt.Fprintf(&s, "Handoff spot: %s %s\n", b.Handoff.Label, b.Handoff.Address)
		if b.Handoff.Instructions != "" {
			fmt.Fprintln(&s, b.Handoff.Instructions)
		}
	}
	if isParty(b) && b.SelfPickup {
		s.WriteString("Pick up and return your items at our handoff spot during the windows you chose. Please wipe off food, stack the chairs and fold the tables before returning them.\n")
	} else if isParty(b) {
		s.WriteString("We leave everything stacked at a ground-level spot within about 50 feet of our vehicle. Setup and takedown are not included.\n")
	}

	deposit := int64(0)
	if b.DepositPaidAt != "" || b.DepositPaymentIntentID != "" {
		deposit = b.Quote.DepositCents
	}
	fmt.Fprintf(&s, "\nRental total: %s\nDeposit paid: %s\nRemaining rental balance: %s\n",
		dollars(b.Quote.TotalCents), dollars(deposit), dollars(max(0, b.Quote.TotalCents-deposit)))
	if d.SiteURL != "" {
		fmt.Fprintf(&s, "\nManage your reservation: %s/?page=reservation\nEnter the phone number on your booking and verify the code we text you.\n", strings.TrimRight(d.SiteURL, "/"))
	}
	hours := bookings.CancelPolicyFor(b.Product).FullRefundHours
	fmt.Fprintf(&s, "\nCancel at least %d hours before %s for a full deposit refund.", hours, strings.ToLower(outbound))
	if isParty(b) {
		s.WriteString(" You can also move to another date free before then, subject to availability.")
	}
	s.WriteString("\n")
	s.WriteString("\n" + CrossSell(b, d.SiteURL) + "\n\nThanks,\nDaywagon\n")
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
	return Message{Subject: "We couldn't charge your balance", Body: body + "\n\nThanks,\nDaywagon\n"}
}
