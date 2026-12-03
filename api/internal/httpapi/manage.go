package httpapi

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/luke-king-0/Daywagon/api/internal/bookings"
	"github.com/luke-king-0/Daywagon/api/internal/calendar"
	"github.com/luke-king-0/Daywagon/api/internal/config"
	"github.com/luke-king-0/Daywagon/api/internal/pricing"
	"github.com/luke-king-0/Daywagon/api/internal/sms"
)

// manageNow is the clock for the customer change rules. Tests replace it.
var manageNow = time.Now

// managePath is the customer's link relative to the site, /?manage=<token>. The server builds no absolute URL: a GET
// carries no Origin header, so the site origin is often unknown here. The page prefixes its own origin.
func managePath(token string) string { return "/?manage=" + token }

// bookingManagePath returns the link for the signed-in owner.
func bookingManagePath(ctx context.Context, store bookings.Store, id string) string {
	token, _, err := store.ManageToken(ctx, id)
	if errors.Is(err, bookings.ErrNotFound) {
		return ""
	}
	if err != nil {
		logErrorKind(ctx, "manage token read failed", err)
		return ""
	}
	return managePath(token)
}

// manageViewJSON is what the manage link shows. It carries no email, phone, coordinates, Stripe ids, history or hash.
type manageViewJSON struct {
	Product            string         `json:"product,omitempty"`
	Items              map[string]int `json:"items,omitempty"`
	PartyDate          string         `json:"partyDate,omitempty"`
	FirstName          string         `json:"firstName"`
	Status             string         `json:"status"`
	Plan               string         `json:"plan"`
	DropoffDate        string         `json:"dropoffDate"`
	DropoffWindow      string         `json:"dropoffWindow"`
	DropoffWindowLabel string         `json:"dropoffWindowLabel"`
	PickupDate         string         `json:"pickupDate"`
	PickupWindow       string         `json:"pickupWindow"`
	PickupWindowLabel  string         `json:"pickupWindowLabel"`
	Packs              itemCountsJSON `json:"packs"`
	// AddOns are the add-on pack counts as availability and holds take them (Packs is the items, kit included).
	AddOns itemCountsJSON `json:"addOns"`
	// HeldDays are the calendar days this booking's stock holds, buffer day included, so a reschedule can offer them
	// to the booking itself.
	HeldDays          []string     `json:"heldDays"`
	DropoffLabel      string       `json:"dropoffLabel,omitempty"`
	PickupLabel       string       `json:"pickupLabel,omitempty"`
	SelfPickup        bool         `json:"selfPickup"`
	SelfReturn        bool         `json:"selfReturn"`
	Handoff           *handoffJSON `json:"handoff,omitempty"`
	Reference         string       `json:"reference,omitempty"`
	DeliverySlot      *receiptStop `json:"deliverySlot,omitempty"`
	CollectionSlot    *receiptStop `json:"collectionSlot,omitempty"`
	TotalCents        int64        `json:"totalCents"`
	PaidCents         int64        `json:"paidCents"`
	RemainingCents    int64        `json:"remainingCents"`
	DepositCents      int64        `json:"depositCents"`
	DepositPayLink    string       `json:"depositPayLink,omitempty"`
	DepositPaid       bool         `json:"depositPaid"`
	DueLaterCents     int64        `json:"dueLaterCents"`
	ReschedulesUsed   int          `json:"reschedulesUsed"`
	ReschedulesLeft   int          `json:"reschedulesLeft"`
	CanReschedule     bool         `json:"canReschedule"`
	CanCancel         bool         `json:"canCancel"`
	CancelRefundCents int64        `json:"cancelRefundCents"`
	CancelPolicyText  string       `json:"cancelPolicyText"`
	// BalanceCents is the part of the total not covered by the deposit. BalanceStatus is where it stands (none, due,
	// charging, paid, failed, action_required, or held while a short delivery awaits balance adjustment), empty until
	// the booking is confirmed. CanPayBalance is true when the customer may pay it now from the manage page.
	BalanceCents  int64  `json:"balanceCents"`
	BalanceStatus string `json:"balanceStatus"`
	CanPayBalance bool   `json:"canPayBalance"`
	// CancelFreeHours is the cutoff for a free cancel and for a date change: hours before the current drop-off.
	CancelFreeHours int `json:"cancelFreeHours"`
	// CancelDeadline is that cutoff as a moment (RFC 3339, New York time), so the page can name the date. Omitted when
	// the drop-off is unknown.
	CancelDeadline string `json:"cancelDeadline,omitempty"`
	// Refund is how a cancelled booking's deposit ended. Present only on a cancelled booking whose deposit was paid.
	Refund              *manageRefundJSON `json:"refund,omitempty"`
	BalanceRefundStatus string            `json:"balanceRefundStatus,omitempty"`
}

// manageRefundJSON is the outcome of a cancelled booking's deposit: Cents refunded (or being refunded), Kept when the
// customer's own late cancel kept it under the policy, Failed when the automatic refund did not go through and the
// owner finishes it by hand.
type manageRefundJSON struct {
	Cents   int64 `json:"cents"`
	Kept    bool  `json:"kept"`
	Failed  bool  `json:"failed"`
	Pending bool  `json:"pending,omitempty"`
}

// confirmedDepositRefund requires the provider-confirmed history entry written with the refund ID.
func confirmedDepositRefund(b bookings.Booking) *int64 {
	if b.DepositRefundID != "" {
		for i := len(b.History) - 1; i >= 0; i-- {
			h := b.History[i]
			if (h.Action == "refunded" || h.Action == "refunded_late") && h.Details.RefundConfirmed {
				return h.Details.Refunded
			}
		}
	}
	return nil
}

// refundOutcome reads how a cancelled booking's deposit ended from its record.
func refundOutcome(b bookings.Booking) *manageRefundJSON {
	if b.Status != bookings.StatusCancelled || b.DepositPaymentIntentID == "" {
		return nil
	}
	cents := customerRefundCents(b)
	if confirmed := confirmedDepositRefund(b); confirmed != nil {
		return &manageRefundJSON{Cents: *confirmed}
	}
	request, pending := depositRefundRequest(b)
	pending = pending || b.DepositRefundID != ""
	if pending || b.DepositRefundFailed {
		if request.RefundCents != nil {
			cents = *request.RefundCents
		} else if cents == 0 {
			cents = b.Quote.DepositCents
		}
		return &manageRefundJSON{Cents: cents, Pending: pending, Failed: !pending && b.DepositRefundFailed}
	}
	if cents == 0 && !keptByPolicy(b) {
		return nil
	}
	return &manageRefundJSON{Cents: cents, Kept: keptByPolicy(b), Failed: !keptByPolicy(b)}
}

// firstName is the first word of a name.
func firstName(name string) string {
	f := strings.Fields(name)
	if len(f) == 0 {
		return ""
	}
	return f[0]
}

// heldDayStrings is the booking's held days as plain dates: drop-off through pickup plus the buffer days.
func heldDayStrings(cal calendar.Config, b bookings.Booking) []string {
	days := calendar.HeldDays(b.Trip.DropoffDate, b.Trip.PickupDate, cal.BufferDays)
	out := make([]string, 0, len(days))
	for _, d := range days {
		out = append(out, d.String())
	}
	return out
}

func reschedulesUsed(b bookings.Booking) int {
	n := 0
	for _, h := range b.History {
		if h.Action == actionRescheduledByCustomer {
			n++
		}
	}
	return n
}

// canCancelStatus is true for the statuses a customer may cancel from, and canRescheduleStatus for those a customer may
// move the dates from.
func canCancelStatus(status string) bool {
	return status == bookings.StatusConfirmed || status == bookings.StatusAwaitingPayment || status == bookings.StatusPendingReview
}

func canRescheduleStatus(status string) bool {
	return status == bookings.StatusConfirmed || status == bookings.StatusAwaitingPayment
}

// manageBooking reads only the booking authenticated by the reservation middleware.
func manageBooking(w http.ResponseWriter, r *http.Request) (bookings.Booking, bool) {
	b, ok := r.Context().Value(reservationKey{}).(bookings.Booking)
	if !ok {
		reservationError(w, http.StatusUnauthorized, "verification_required")
	}
	return b, ok
}

func manageView(cfg config.Config) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if b, ok := manageBooking(w, r); ok {
			out := buildManageView(cfg, b, manageNow())
			if out.DepositPayLink != "" {
				// Stripe's token-free return can read this receipt in the same browser (including a new tab).
				// The grant remains bound to the original verified reservation session and its expiry.
				if session := reservationCookie(r, reservationSessionCookie); session != "" {
					(reservationAPI{cfg: cfg}).setCookie(w, checkoutReturnPath(b.ID), depositReturnCookie, session, int(sms.SessionTTL.Seconds()))
				}
			}
			writeJSON(w, http.StatusOK, out)
		}
	}
}

// customerPayment summarizes recorded payments before either view applies its disclosure rules.
func customerPayment(b bookings.Booking) (paid int64, state string) {
	state = bookings.EffectiveBalanceStatus(b)
	if b.DepositPaymentIntentID != "" {
		paid = b.Quote.DepositCents
	}
	if state == bookings.BalancePaid {
		paid += bookings.BalanceCents(b.Quote)
	}
	if bookings.BalanceChargeable(b.Status) && b.IsShortDelivery() && state != bookings.BalancePaid && state != bookings.BalanceNone {
		state = "held"
	}
	return paid, state
}

func buildManageView(cfg config.Config, b bookings.Booking, now time.Time) manageViewJSON {
	cal := calendarFor(cfg)
	policy := cancelPolicyFor(b)
	used := reschedulesUsed(b)
	packs := packsOf(b)
	if b.Product == pricing.Party {
		packs = itemCountsJSON{}
	}
	out := manageViewJSON{
		Product: b.Product, Items: b.Items, PartyDate: b.Trip.PartyDate.String(),
		FirstName: firstName(b.Contact.Name), Status: b.Status, Plan: b.Trip.Plan,
		DropoffDate: b.Trip.DropoffDate.String(), DropoffWindow: b.Trip.DropoffWindow,
		DropoffWindowLabel: windowLabel(cal.DropoffWindows(b.SelfPickup), b.Trip.DropoffWindow),
		PickupDate:         b.Trip.PickupDate.String(), PickupWindow: b.Trip.PickupWindow,
		PickupWindowLabel: windowLabel(cal.DropoffWindows(isParty(b) && b.SelfReturn), b.Trip.PickupWindow),
		Packs:             packs, AddOns: itemCountsJSON{BigTotes: b.AddOns.BigTotePacks, SmallTotes: b.AddOns.SmallTotePacks, Dollies: b.AddOns.DollyPacks},
		HeldDays: heldDayStrings(cal, b), SelfPickup: b.SelfPickup, SelfReturn: b.SelfReturn,
		Reference: bookingReference(b.ID), TotalCents: b.Quote.TotalCents,
		DepositCents: b.Quote.DepositCents, DepositPaid: b.DepositPaymentIntentID != "", DueLaterCents: b.Quote.DueLaterCents,
		ReschedulesUsed: used, ReschedulesLeft: max(0, bookings.MaxReschedules-used),
		CanCancel:        canCancelStatus(b.Status),
		CancelPolicyText: policy.Text(b.Quote.DepositCents, b.SelfPickup), CancelFreeHours: policy.FullRefundHours,
		Refund: refundOutcome(b),
	}
	if at, ok := policy.Deadline(cal, b); ok {
		out.CancelDeadline = at.Format(time.RFC3339)
	}
	if b.Status == bookings.StatusAwaitingPayment && b.PaySessionID != "" {
		out.DepositPayLink = b.CheckoutURL
	}
	paid, state := customerPayment(b)
	out.PaidCents = paid
	out.BalanceRefundStatus = b.BalanceRefundStatus
	out.BalanceCents = bookings.BalanceCents(b.Quote)
	if bookings.BalanceChargeable(b.Status) {
		out.BalanceStatus = state
		if b.Status == bookings.StatusConfirmed && out.BalanceStatus != bookings.BalancePaid && out.BalanceStatus != bookings.BalanceNone && state != "held" {
			out.BalanceStatus = "awaiting_handoff"
		}
		if out.BalanceStatus == bookings.BalanceNone || out.BalanceStatus == "held" {
			out.BalanceCents = 0
			out.DueLaterCents = 0
		}
		out.CanPayBalance = (cfg.StripePublishableKey != "" || cfg.FakePaymentsEnabled) &&
			!b.BalanceBlocked() &&
			b.BalancePaymentIntentID != "" && (out.BalanceStatus == bookings.BalanceFailed || out.BalanceStatus == bookings.BalanceActionRequired)
	}
	if b.Status != bookings.StatusCancelled && b.Status != bookings.StatusDeclined &&
		out.BalanceStatus != bookings.BalanceNone && out.BalanceStatus != "held" {
		out.RemainingCents = max(0, out.TotalCents-out.PaidCents)
	}
	if bookings.BalanceChargeable(b.Status) {
		out.DeliverySlot = receiptWindow(cal, b.Trip.DropoffDate, b.Trip.DropoffWindow, b.SelfPickup)
		if !b.SelfReturn || isParty(b) {
			out.CollectionSlot = receiptWindow(cal, b.Trip.PickupDate, b.Trip.PickupWindow, b.SelfReturn)
		}
	}
	out.CanReschedule = canRescheduleStatus(b.Status) && used < bookings.MaxReschedules &&
		bookings.AtLeastHoursBefore(cal, b, now, policy.FullRefundHours)
	if !b.SelfPickup {
		out.DropoffLabel = b.Dropoff.Label
	}
	if b.Pickup != nil {
		out.PickupLabel = b.Pickup.Label
	}
	if (b.SelfPickup || b.SelfReturn) && b.Handoff != nil {
		out.Handoff = &handoffJSON{Label: b.Handoff.Label, Address: b.Handoff.Address, Instructions: b.Handoff.Instructions}
	}
	if out.CanCancel {
		out.CancelRefundCents, _ = policy.RefundFor(cal, b, now)
	}
	return out
}
