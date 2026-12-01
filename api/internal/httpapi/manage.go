package httpapi

import (
	"context"
	"crypto/subtle"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/luke-king-0/ReadyBorrow/api/internal/admin"
	"github.com/luke-king-0/ReadyBorrow/api/internal/bookings"
	"github.com/luke-king-0/ReadyBorrow/api/internal/calendar"
	"github.com/luke-king-0/ReadyBorrow/api/internal/config"
	"github.com/luke-king-0/ReadyBorrow/api/internal/pricing"
	"github.com/luke-king-0/ReadyBorrow/api/internal/reqlog"
)

// manageNow is the clock manage handlers use for expiry and rate-limit windows; tests replace it.
var manageNow = time.Now

const (
	// manageMissLimit is how many unknown, expired or malformed manage tokens one viewer IP may try per window.
	manageMissLimit  = 30
	manageMissWindow = 15 * time.Minute
)

// AttemptLimiter counts failures per scope inside a window. admin.Store satisfies it, so the manage endpoint reuses
// the admin attempt counters (kind=login-attempts, id=<scope>, a deleteAfter item in the admin table) and needs no new table actions.
type AttemptLimiter interface {
	Attempts(ctx context.Context, scope string, now time.Time) (int, error)
	RecordFailure(ctx context.Context, scope string, now time.Time, window time.Duration) (int, error)
}

// WithManageLimiter turns on the per-IP limit for the manage endpoints. Without it nothing is limited.
func WithManageLimiter(l AttemptLimiter) RouterOption {
	return func(o *routerOptions) { o.manageLimiter = l }
}

// manageScope is the hashed limiter scope of a viewer IP (never empty when the limiter runs). The raw IP is never stored.
func manageScope(r *http.Request) string {
	return admin.Hash("manage:ip:" + clientIP(r))
}

// managePath is the customer's link relative to the site, /?manage=<token>. The server builds no absolute URL: a GET
// carries no Origin header, so the site origin is often unknown here. The page prefixes its own origin.
func managePath(token string) string { return "/?manage=" + token }

// bookingManagePath reads the booking's raw token and returns its path, or "" when it has none (or the read failed:
// the page still works without the link, so a failure is logged by kind only). With publicOnly it returns the path
// only within ManagePublicWindow of the token's issue, so a booking id does not stay a manage credential.
func bookingManagePath(ctx context.Context, store bookings.Store, id string, publicOnly bool) string {
	token, issued, err := store.ManageToken(ctx, id)
	if errors.Is(err, bookings.ErrNotFound) {
		return ""
	}
	if err != nil {
		logErrorKind(ctx, "manage token read failed", err)
		return ""
	}
	if publicOnly && time.Since(issued) > bookings.ManagePublicWindow {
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
	DepositCents      int64        `json:"depositCents"`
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
	Refund *manageRefundJSON `json:"refund,omitempty"`
}

// manageRefundJSON is the outcome of a cancelled booking's deposit: Cents refunded (or being refunded), Kept when the
// customer's own late cancel kept it under the policy, Failed when the automatic refund did not go through and the
// owner finishes it by hand.
type manageRefundJSON struct {
	Cents  int64 `json:"cents"`
	Kept   bool  `json:"kept"`
	Failed bool  `json:"failed"`
}

// refundOutcome reads how a cancelled booking's deposit ended from its record.
func refundOutcome(b bookings.Booking) *manageRefundJSON {
	if b.Status != bookings.StatusCancelled || b.DepositPaymentIntentID == "" {
		return nil
	}
	cents := customerRefundCents(b)
	if cents == 0 && b.DepositRefundID != "" {
		cents = b.Quote.DepositCents // an admin cancel that refunded the whole deposit
	}
	return &manageRefundJSON{Cents: cents, Kept: keptByPolicy(b), Failed: b.DepositRefundFailed && b.DepositRefundID == ""}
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

// manageBooking finds the booking behind the request's manage token, with the per-IP limit on misses, or writes the
// answer (404, 429 or 503) and returns ok=false. Every answer is no-store: the token is a credential.
func manageBooking(w http.ResponseWriter, r *http.Request, store bookings.Store, limiter AttemptLimiter, now time.Time) (bookings.Booking, bool) {
	w.Header().Set("Cache-Control", "no-store")
	if store == nil {
		storeUnavailable(w, "booking_unavailable")
		return bookings.Booking{}, false
	}
	ctx, cancel := context.WithTimeout(r.Context(), lookupTimeout)
	defer cancel()
	// With no viewer IP (CloudFront always sets it and the origin guard blocks direct calls) there is nothing fair to
	// count against, so a shared bucket is not used and the limiter is skipped.
	if clientIP(r) == "" {
		limiter = nil
	}
	scope := manageScope(r)
	if limiter != nil {
		n, err := limiter.Attempts(ctx, scope, now)
		if err != nil {
			logWarnKind(ctx, "manage limiter read failed", err) // fail open: 256-bit tokens cannot be guessed anyway
		} else if n >= manageMissLimit {
			writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": "too_many_attempts"})
			return bookings.Booking{}, false
		}
	}
	miss := func() (bookings.Booking, bool) {
		if limiter != nil {
			if _, err := limiter.RecordFailure(ctx, scope, now, manageMissWindow); err != nil {
				logWarnKind(ctx, "manage limiter write failed", err)
			}
		}
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "not_found"})
		return bookings.Booking{}, false
	}
	token := chi.URLParam(r, "token")
	id, ok := bookings.ParseManageToken(token)
	if !ok {
		return miss()
	}
	reqlog.SetBookingID(ctx, id)
	b, err := store.Get(ctx, id)
	if errors.Is(err, bookings.ErrNotFound) {
		return miss()
	}
	if err != nil {
		logErrorKind(ctx, "manage booking read failed", err)
		storeUnavailable(w, "booking_unavailable")
		return bookings.Booking{}, false
	}
	hash := bookings.HashManageToken(token)
	if b.ManageTokenHash == "" || subtle.ConstantTimeCompare([]byte(b.ManageTokenHash), []byte(hash)) != 1 || !b.ManageExpiresAt.After(now) {
		return miss()
	}
	return b, true
}

func manageView(cfg config.Config, store bookings.Store, limiter AttemptLimiter) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		now := manageNow()
		b, ok := manageBooking(w, r, store, limiter, now)
		if !ok {
			return
		}
		writeJSON(w, http.StatusOK, buildManageView(cfg, b, now))
	}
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
		DepositCents: b.Quote.DepositCents, DepositPaid: b.DepositPaymentIntentID != "", DueLaterCents: b.Quote.DueLaterCents,
		ReschedulesUsed: used, ReschedulesLeft: max(0, bookings.MaxReschedules-used),
		CanCancel:        canCancelStatus(b.Status),
		CancelPolicyText: policy.Text(b.Quote.DepositCents, b.SelfPickup), CancelFreeHours: policy.FullRefundHours,
		Refund: refundOutcome(b),
	}
	if at, ok := policy.Deadline(cal, b); ok {
		out.CancelDeadline = at.Format(time.RFC3339)
	}
	out.BalanceCents = bookings.BalanceCents(b.Quote)
	if bookings.BalanceChargeable(b.Status) {
		out.BalanceStatus = bookings.EffectiveBalanceStatus(b)
		if b.Status == bookings.StatusConfirmed && out.BalanceStatus != bookings.BalancePaid && out.BalanceStatus != bookings.BalanceNone {
			out.BalanceStatus = "awaiting_handoff"
		}
		if b.IsShortDelivery() && out.BalanceStatus != bookings.BalancePaid && out.BalanceStatus != bookings.BalanceNone {
			out.BalanceStatus = "held"
		}
		if out.BalanceStatus == bookings.BalanceNone || out.BalanceStatus == "held" {
			out.BalanceCents = 0
			out.DueLaterCents = 0
		}
		out.CanPayBalance = (cfg.StripePublishableKey != "" || cfg.FakePaymentsEnabled) &&
			!b.BalanceBlocked() &&
			b.BalancePaymentIntentID != "" && (out.BalanceStatus == bookings.BalanceFailed || out.BalanceStatus == bookings.BalanceActionRequired)
	}
	out.CanReschedule = canRescheduleStatus(b.Status) && used < bookings.MaxReschedules &&
		bookings.AtLeastHoursBefore(cal, b, now, policy.FullRefundHours)
	if !b.SelfPickup {
		out.DropoffLabel = b.Dropoff.Label
	}
	if b.Pickup != nil {
		out.PickupLabel = b.Pickup.Label
	}
	if b.SelfPickup && b.Handoff != nil {
		out.Handoff = &handoffJSON{Label: b.Handoff.Label, Address: b.Handoff.Address, Instructions: b.Handoff.Instructions}
	}
	if out.CanCancel {
		out.CancelRefundCents, _ = policy.RefundFor(cal, b, now)
	}
	return out
}
