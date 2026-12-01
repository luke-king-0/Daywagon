package sms

import (
	"fmt"
	"strings"
	"time"

	"github.com/luke-king-0/ReadyBorrow/api/internal/bookings"
)

const (
	smsOptOutFooter = "Reply STOP to opt out, HELP for help."
	// maxLookupLinks caps how many reservation links appear in one lookup text.
	maxLookupLinks = 3
)

// LookupLink is one booking's date label and reservation sign-in URL for a lookup text.
type LookupLink struct {
	DateLabel string
	URL       string
}

// LookupMessage formats one transactional SMS with reservation sign-in link(s).
func LookupMessage(links []LookupLink) string {
	if len(links) == 1 {
		return fmt.Sprintf("ReadyBorrow: Open your reservation link to sign in: %s You'll verify your phone with a separate code. Msg & data rates may apply. %s", links[0].URL, smsOptOutFooter)
	}
	if len(links) > maxLookupLinks {
		links = links[:maxLookupLinks]
	}
	parts := make([]string, 0, len(links))
	for _, l := range links {
		if l.DateLabel != "" {
			parts = append(parts, l.DateLabel+": "+l.URL)
		} else {
			parts = append(parts, l.URL)
		}
	}
	return fmt.Sprintf("ReadyBorrow: Your reservation sign-in links: %s. Verify your phone with a separate code. Msg & data rates may apply. %s", strings.Join(parts, "; "), smsOptOutFooter)
}

// OTPMessage formats the short-lived, single-use verification code SMS.
func OTPMessage(code string) string {
	return fmt.Sprintf("ReadyBorrow: Your sign-in code is %s. It expires in 10 minutes. Don't share this code. Msg & data rates may apply. %s", code, smsOptOutFooter)
}

// ConfirmationMessage formats a consent-based booking confirmation SMS. A party rental never mentions totes or kits.
func ConfirmationMessage(b bookings.Booking, dropWindowLabel, manageURL string) string {
	what := "tote rental"
	if b.Product == "party" {
		what = "party rental"
	}
	day := formatDay(b.Trip.DropoffDate.String())
	when := day
	if dropWindowLabel != "" {
		when += " (" + dropWindowLabel + ")"
	}
	var s strings.Builder
	fmt.Fprintf(&s, "ReadyBorrow: Your %s is confirmed for %s.", what, when)
	if manageURL != "" {
		fmt.Fprintf(&s, " Sign in to manage: %s", manageURL)
	}
	s.WriteString(" Message frequency varies. Msg & data rates may apply. " + smsOptOutFooter)
	return s.String()
}

// ReminderMessage formats a consent-based day-before reminder SMS for a scheduled stop.
func ReminderMessage(b bookings.Booking, leg, windowLabel, manageURL string) string {
	what := "tote"
	if b.Product == "party" {
		what = "party"
	}
	var action, dateStr string
	if leg == bookings.LegDropoff {
		dateStr = b.Trip.DropoffDate.String()
		if b.SelfPickup {
			action = "pick-up"
		} else {
			action = "delivery"
		}
	} else {
		dateStr = b.Trip.PickupDate.String()
		if b.SelfReturn {
			action = "return"
		} else {
			action = "collection"
		}
	}
	when := formatDay(dateStr)
	if windowLabel != "" && (leg != bookings.LegPickup || !b.SelfReturn || b.Product == "party") {
		when += ", " + windowLabel
	}
	var s strings.Builder
	fmt.Fprintf(&s, "ReadyBorrow reminder: Your %s %s is tomorrow (%s).", what, action, when)
	if manageURL != "" {
		fmt.Fprintf(&s, " Sign in to manage: %s", manageURL)
	}
	s.WriteString(" " + smsOptOutFooter)
	return s.String()
}

// StopReply is the mandatory confirmation text sent when a customer replies STOP.
func StopReply() string {
	return "ReadyBorrow: You are opted out and will receive no more texts. Reply START to opt back in."
}

// StartReply is the confirmation text sent when a customer replies START.
func StartReply() string {
	return "ReadyBorrow: You are opted back in to ReadyBorrow texts. " + smsOptOutFooter
}

// HelpReply is the customer support text sent when a customer replies HELP.
func HelpReply(supportContact string) string {
	if strings.TrimSpace(supportContact) != "" {
		return fmt.Sprintf("ReadyBorrow Rentals: Need help with your booking? Contact us at %s. Msg & data rates may apply. Reply STOP to opt out.", strings.TrimSpace(supportContact))
	}
	return "ReadyBorrow Rentals: Need help with your booking? Visit our site for support details. Msg & data rates may apply. Reply STOP to opt out."
}

func formatDay(iso string) string {
	t, err := time.Parse("2006-01-02", iso)
	if err != nil {
		return iso
	}
	return t.Format("Mon, Jan 2")
}
