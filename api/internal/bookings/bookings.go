// Package bookings stores booking records: who is renting, where, the priced quote and where the booking is in its
// payment flow. A booking never holds card data.
package bookings

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"time"

	"github.com/luke-king-0/Daywagon/api/internal/attribution"
	"github.com/luke-king-0/Daywagon/api/internal/calendar"
	"github.com/luke-king-0/Daywagon/api/internal/pricing"
	"github.com/luke-king-0/Daywagon/api/internal/stock"
)

// Booking statuses.
const (
	StatusPendingPayment = "pending_payment"
	StatusPendingReview  = "pending_review"
	StatusConfirmed      = "confirmed"
	StatusExpired        = "expired"
	StatusFailed         = "failed"
	StatusNeedsAttention = "needs_attention"
	// StatusDelivered: the doorstep drop-off is done, or the self-pickup kit was handed over.
	StatusDelivered = "delivered"
	// StatusCollected: the pickup is done, or the self-return kit was received.
	StatusCollected = "collected"
	// StatusDeclined: the owner declined a booking in review.
	StatusDeclined = "declined"
	// StatusAwaitingPayment: the owner approved a booking in review, but the saved card could not be charged. The
	// customer pays the deposit through a Checkout link, and the webhook then confirms the booking.
	StatusAwaitingPayment = "awaiting_payment"
	// StatusCancelled: the owner cancelled the booking.
	StatusCancelled = "cancelled"
)

// Settled is true for statuses the owner moves a booking to after it was confirmed or reviewed. A late payment
// event never changes a booking in one of them.
func Settled(status string) bool {
	return status == StatusDelivered || status == StatusCollected || status == StatusDeclined || status == StatusCancelled
}

// Checkout modes, as recorded on the booking.
const (
	ModePayment = "payment"
	ModeSetup   = "setup"
)

// Errors; callers map them to API error codes.
var (
	ErrNotFound = errors.New("booking not found")
	// ErrWrongStatus means SetStatus or Apply found the booking in a different status than expected, or missing.
	ErrWrongStatus = errors.New("booking is not in the expected status")
	// ErrWriteConflict means the booking still allows the action, but concurrent writes exhausted the retries.
	ErrWriteConflict = errors.New("booking write conflicted")
	// ErrRefundRecorded means Apply with OnlyIfNoRefund found a refund already recorded, and wrote nothing.
	ErrRefundRecorded = errors.New("refund already recorded")
	// ErrDepositRecorded means Apply with OnlyIfNoDeposit found a different deposit PaymentIntent already recorded, so
	// another payment won, and wrote nothing.
	ErrDepositRecorded = errors.New("deposit already recorded")
	// ErrTripChanged means Reschedule found the booking's dates or windows different from the ones the caller read, so
	// another reschedule won, and wrote nothing.
	ErrTripChanged = errors.New("booking dates changed")
	// ErrHoldClaimed means another booking already owns the hold, so Create wrote nothing.
	ErrHoldClaimed = errors.New("hold already has a booking")
	// ErrHoldNotPending means the hold is not a live pending hold (settled, released, expired or missing), so Create
	// wrote nothing.
	ErrHoldNotPending = errors.New("hold is not a live pending hold")
)

// Contact is the customer's details. They are personal data: never log them.
type Contact struct {
	Name  string `json:"name"`
	Phone string `json:"phone"`
	Email string `json:"email"`
	Notes string `json:"notes,omitempty"`
}

// Address is a resolved place, saved under the Storage intended use.
type Address struct {
	PlaceID string  `json:"placeId"`
	Label   string  `json:"label"`
	Lat     float64 `json:"lat"`
	Lng     float64 `json:"lng"`
}

// Handoff records the customer pickup or return location as shown at booking.
type Handoff struct {
	Label        string `json:"label"`
	Address      string `json:"address"`
	Instructions string `json:"instructions"`
}

// Booking is one booking record. ID, CreatedAt and the Session fields are set by the store or later updates.
type Booking struct {
	Product string
	Items   map[string]int
	ID      string
	Status  string
	Mode    string
	HoldID  string
	Trip    stock.Trip
	// SelfReturn is true when the customer returns the kit and has no pickup address.
	SelfReturn bool
	// SelfPickup is true when the customer collects the kit at the handoff spot. Dropoff is then empty, and
	// Handoff holds the spot snapshot.
	SelfPickup bool
	Handoff    *Handoff
	AddOns     pricing.AddOns
	Contact    Contact
	Dropoff    Address
	Pickup     *Address
	Quote      pricing.Result
	// HandoffReminder is set by the evening sweep and cleared when the outbound stop changes or closes.
	HandoffReminder bool
	// TermsVersion is the draft of the rental terms the customer agreed to, and AgreedAt (RFC 3339, UTC) is when.
	TermsVersion string
	AgreedAt     string
	// Source is the sanitized UTM and referrer host of the visit that led here. It may be empty.
	Source attribution.Source
	// SubmissionID and Fingerprint identify the customer attempt that created the booking: the client's per-attempt id
	// and a SHA-256 of the normalized request. A retry is a replay only when both match. CheckoutExpiresAt (RFC 3339,
	// UTC) and CheckoutBase are the Checkout inputs persisted before the Stripe call, so a retry after an ambiguous
	// Stripe error sends identical parameters under the same idempotency key.
	SubmissionID      string
	Fingerprint       string
	CheckoutExpiresAt string
	CheckoutBase      string
	CheckoutReturnKey string // Separate secret for the post-Checkout receipt; never part of a manage link.
	// CheckoutKeysBurned counts the idempotency keys Stripe answered 5xx under. The next session key is
	// "checkout-<id>" plus a suffix of burned keys + sessions found + 1 (no suffix for 1).
	CheckoutKeysBurned int
	// SessionID is the Checkout session, set by SetSession.
	SessionID string
	// CheckoutURL is the hosted Checkout page for the session, so a repeated request can return it.
	CheckoutURL string
	// CardSaved is true once a setup-mode Checkout has saved the card.
	CardSaved bool
	CreatedAt string
	// confirmationQueued is the durable, private, once-per-booking outbox marker.
	confirmationQueued bool
	// CountsOut is what went out (the kit plus add-ons), set when the kit is collected. CountsReturned is what came
	// back, and MissingItems is true when any returned count is below its CountsOut.
	CountsOut      *Counts
	CountsReturned *Counts
	MissingItems   bool
	// Stripe ids and payment times. These are ids, never card data. The API never returns these fields directly;
	// duplicate-payment history entries record the PaymentIntent id in HistoryDetails.Reason.
	// StripeCustomerID and PaymentMethodID come from the Checkout session (the method from its SetupIntent in setup
	// mode, and from its PaymentIntent in payment mode). DepositPaymentIntentID is the paid deposit.
	StripeCustomerID       string
	PaymentMethodID        string
	DepositPaymentIntentID string
	DepositPaidAt          string
	// DepositRefundID and DepositRefundedAt record the deposit refund. DepositRefundFailed is true when a refund was asked for and
	// Stripe did not take it, until a retry succeeds.
	DepositRefundID     string
	DepositRefundedAt   string
	DepositRefundFailed bool
	// PaySessionID is the pay-now Checkout session of an awaiting_payment booking, kept so a cancel can expire it.
	// PayLinkAttempt and PayLinkExpiresAt are the parameters of the pay-link attempt in progress, written before the
	// Stripe call so a retry sends identical parameters under the same idempotency key.
	PaySessionID string
	// DepositRefundAttempt is the suffix of the deposit refund's idempotency key. It moves on only after Stripe definitely
	// refused a refund, so a retry after a timeout replays the same key.
	DepositRefundAttempt string
	PayLinkAttempt       string
	PayLinkExpiresAt     string
	// ManageTokenHash is the SHA-256 (hex) of the customer's manage token, empty until one is made. ManageIssuedAt and
	// ManageExpiresAt bound the token's use. The token itself is only readable through ManageToken on the store.
	ManageTokenHash string
	ManageIssuedAt  time.Time
	ManageExpiresAt time.Time
	manageToken     string
	// StopKeys are the exact schedule rows the booking occupies, and Revision counts the writes that move them. Every
	// stop-affecting write is conditioned on the revision it read and bumps it; OperationID names the last reschedule.
	StopKeys    []StopKey
	Revision    int
	OperationID string
	// History is the admin actions on the booking, oldest first.
	History []HistoryEntry
	// BalanceStatus is where the balance (quote total minus deposit) stands, set when the booking is confirmed; empty
	// on a booking confirmed before balances existed (see EffectiveBalanceStatus). BalanceAttempts counts the claimed
	// charge attempts and is the suffix of the off-session idempotency key. BalanceErrorKind is the kind of the last
	// failure, never a Stripe message. BalanceRefundID is the refund of a paid balance on a cancelled booking.
	BalanceRefundStatus     string
	BalanceRefundAttempt    int
	MoneyVersion            int
	MoneyCheckedAt          string
	BalanceStatus           string
	BalanceAttempts         int
	BalanceLastAttemptDate  calendar.Date
	BalanceIntentGeneration int
	BalancePaymentIntentID  string
	BalancePaidAt           string
	BalanceErrorKind        string
	BalanceRefundID         string
	// Extras are the owner's extension, late and damage charges.
	Extras []ExtraCharge
}

// IsShortDelivery reports whether a party booking recorded fewer delivered items than were ordered.
func (b Booking) IsShortDelivery() bool {
	return b.Product == pricing.Party && b.CountsOut != nil && b.CountsOut.Short(Counts(b.Items))
}

// Counts is a count per rentable item, keyed by the stock SKU: bigTotes, smallTotes and dollies on a tote booking,
// chairs, tables6 and coolers on a party booking. The keys match the JSON and DynamoDB attribute names the three tote
// counts always had, so stored bookings read unchanged. A missing key is zero.
type Counts map[string]int

// ToteCounts is the three tote counts as a Counts.
func ToteCounts(bigTotes, dollies int) Counts {
	return Counts{"bigTotes": bigTotes, "dollies": dollies}
}

// Short reports whether any count in out is above the same count in c.
func (c Counts) Short(out Counts) bool {
	for k, n := range out {
		if c[k] < n {
			return true
		}
	}
	return false
}

// Clone returns a copy that shares nothing with c. A nil Counts clones to nil.
func (c Counts) Clone() Counts {
	if c == nil {
		return nil
	}
	out := make(Counts, len(c))
	for k, n := range c {
		out[k] = n
	}
	return out
}

// HistoryEntry is one admin action: what, when (RFC 3339, UTC) and its few details.
type HistoryEntry struct {
	Action  string         `json:"action"`
	At      string         `json:"at"`
	Details HistoryDetails `json:"details"`
}

// HistoryDetails holds counts, amounts, the refund choice, and the owner's reason text (or the PaymentIntent id on
// duplicate-payment entries). No other personal data.
type HistoryDetails struct {
	Counts *Counts `json:"counts,omitempty"`
	Refund *bool   `json:"refund,omitempty"`
	Reason string  `json:"reason,omitempty"`
	// Charged is the deposit charged to the saved card at approval, and Refunded the amount refunded, both in cents.
	Charged         *int64 `json:"charged,omitempty"`
	RefundConfirmed bool   `json:"refundConfirmed,omitempty"`
	Refunded        *int64 `json:"refunded,omitempty"`
	RefundKeySuffix string `json:"refundKeySuffix,omitempty"`
	PendingRefundID string `json:"pendingRefundId,omitempty"`
	// RefundCents is what a customer cancel refunds (zero when the deposit is kept or none was paid); Reason then
	// holds why (full_refund, late_cancel or no_deposit_paid).
	RefundCents *int64 `json:"refundCents,omitempty"`
	// From and To are a customer reschedule's old and new dates and windows.
	From *TripDates `json:"from,omitempty"`
	To   *TripDates `json:"to,omitempty"`
}

// TripDates are a booking's dates and windows, as a reschedule records them.
type TripDates struct {
	PartyDate     calendar.Date `json:"partyDate,omitempty"`
	DropoffDate   calendar.Date `json:"dropoffDate"`
	DropoffWindow string        `json:"dropoffWindow"`
	PickupDate    calendar.Date `json:"pickupDate"`
	PickupWindow  string        `json:"pickupWindow"`
}

// DatesOf is the dates and windows of a trip.
func DatesOf(t stock.Trip) TripDates {
	return TripDates{PartyDate: t.PartyDate, DropoffDate: t.DropoffDate, DropoffWindow: t.DropoffWindow, PickupDate: t.PickupDate, PickupWindow: t.PickupWindow}
}

// Reschedule is a customer's move of a booking's dates. Entry is the history entry written with it.
type Reschedule struct {
	// From is the dates the caller read; the write fails with ErrTripChanged if the booking no longer has them.
	From TripDates
	To   TripDates
	// Entry is appended to the history.
	Entry HistoryEntry
	// Days are the days the hold covers after the move, cleaning days included.
	Days []calendar.Date
}

// Transition is a status change made by an admin action. The status, the history entry, the counts and the
// schedule items are written together.
type Transition struct {
	From, To string
	Entry    HistoryEntry
	// CountsOut and CountsReturned are stored when set. MissingItems is stored with them.
	CountsOut      *Counts
	CountsReturned *Counts
	MissingItems   bool
	// Payment is stored with the transition when set.
	Payment *PaymentFields
	// OnlyIfNoRefund makes the write fail with ErrRefundRecorded when the booking already has a refundId, so two
	// requests that refund together record it once.
	OnlyIfNoRefund bool
	// OnlyIfNoDeposit makes the write fail with ErrDepositRecorded when the booking already records a deposit
	// PaymentIntent other than t.Payment.DepositPaymentIntentID. The status change and the intent are one conditional
	// write, so of two payments racing for one booking exactly one is recorded and the other is refunded.
	OnlyIfNoDeposit bool
	// ExpectedRevision pins the admin action to the trip that was displayed.
	ExpectedRevision *int
	// ExpectedBalanceIntent prevents cancellation from racing the first intent attachment.
	ExpectedBalanceIntent *string
	ExpectedMoneyVersion  *int
}

// PaymentFields are payment attributes to store. An empty string leaves the attribute as it is. DepositRefundFailed is
// stored when not nil.
type PaymentFields struct {
	StripeCustomerID       string
	PaymentMethodID        string
	DepositPaymentIntentID string
	DepositPaidAt          string
	CheckoutURL            string
	DepositRefundID        string
	DepositRefundedAt      string
	DepositRefundFailed    *bool
	PaySessionID           string
	DepositRefundAttempt   string
	PayLinkAttempt         string
	PayLinkExpiresAt       string
	BalanceRefundStatus    string
	// CheckoutKeysBurned is the number of idempotency keys a Stripe 5xx has used up. A positive value is stored.
	CheckoutKeysBurned int
}

// Store persists bookings.
type Store interface {
	// Create saves b under a new random id, which it returns, and in the same step claims b.HoldID for it, so a hold
	// has at most one live booking. replaces is the id of a failed booking that owns the claim now, or empty. If
	// another booking claims the hold, Create returns ErrHoldClaimed. A missing, expired, or settled hold
	// returns ErrHoldNotPending. Create writes nothing in either case. It ignores b.ID and b.CreatedAt.
	Create(ctx context.Context, b Booking, replaces string) (id string, err error)
	// HoldOwner returns the id of the booking that owns the hold, or ErrNotFound.
	HoldOwner(ctx context.Context, holdID string) (string, error)
	// Get returns ErrNotFound for an unknown id.
	Get(ctx context.Context, id string) (Booking, error)
	// SetStatus changes the status from one value to another, and returns ErrWrongStatus when the booking is not
	// currently in from (or does not exist). It keeps the schedule index in step, in the same transaction: a move
	// into an indexed status writes the booking's schedule items, a move to the same kind of status rewrites their
	// status, and a move out deletes them. A move into a status that wants a manage token (see WantsToken) by
	// SetStatus, Apply or MarkCardSaved also creates the token in the same transaction, once: a booking that has one
	// keeps it.
	SetStatus(ctx context.Context, id, from, to string) error
	// Apply moves the booking from t.From to t.To like SetStatus (ErrWrongStatus when it is not in From, or missing)
	// and in the same transaction appends t.Entry to its history, stores any counts, and writes any t.Payment fields.
	// The first paid confirmation also enqueues the customer's confirmation snapshot atomically.
	// With t.OnlyIfNoRefund, Apply fails with ErrRefundRecorded if a refund is already recorded.
	Apply(ctx context.Context, id string, t Transition) error
	// SetPayment stores the payment fields without a status change. It is idempotent. An unknown id returns ErrNotFound.
	SetPayment(ctx context.Context, id string, p PaymentFields) error
	// SetSession records the Checkout session id, and the Checkout URL unless it is empty. An unknown id returns
	// ErrNotFound.
	SetSession(ctx context.Context, id, sessionID, checkoutURL string) error
	// MarkCardSaved sets CardSaved on a setup-mode booking and, in the same transaction, writes its schedule items
	// (a pending_review booking enters the index here). It is idempotent. An unknown id returns ErrNotFound.
	MarkCardSaved(ctx context.Context, id string) error
	// Reschedule moves a confirmed or awaiting_payment booking to r.To in ONE transaction with the hold's stock: the
	// stock write set (versions, allocations, mirror, hold revision), the booking's dates, history and token expiry,
	// and the schedule stops (old-only keys deleted, new ones put). ErrWrongStatus when the booking is in another
	// status or missing, ErrTripChanged when its dates are not r.From, and the stock errors (ErrSoldOut,
	// ErrNotConfirmed, ErrNotFound, ErrConflict) when the hold cannot move; nothing is written then.
	Reschedule(ctx context.Context, id string, r Reschedule) error
	// ManageToken returns the raw manage token kept on the booking row and when it was issued, or ErrNotFound when it
	// has none or it expired. It exists only so the public booking status (within ManagePublicWindow of issue) and the
	// admin booking detail can show the link.
	ManageToken(ctx context.Context, id string) (string, time.Time, error)
	// ListByPhone returns recent bookings whose contact phone matches phoneHash (from HashPhone), newest first.
	ListByPhone(ctx context.Context, phoneHash string) ([]Booking, error)
	// Schedule lists the schedule items whose date is from..to inclusive, in any order.
	Schedule(ctx context.Context, from, to calendar.Date) ([]ScheduleItem, error)
	// FlagHandoffReminder opens an owner task if the outbound stop still matches before and has no reminder.
	FlagHandoffReminder(ctx context.Context, before Booking) (bool, error)
	// HandoffReminders lists current open outbound handoff tasks.
	HandoffReminders(ctx context.Context) ([]Booking, error)
	// PendingMoney lists bookings with unsettled payments, oldest check first, reading up to pageSize per query.
	PendingMoney(ctx context.Context, pageSize int32) ([]string, error)
	// SaveMoney compares the booking status, trip revision and money version before storing a new snapshot.
	SaveMoney(ctx context.Context, before Booking, next MoneyState) error
	// HasEvent reports whether the webhook event id was marked.
	HasEvent(ctx context.Context, eventID string) (bool, error)
	// MarkEvent records a webhook event id with a 30 day ttl, after the event was fully handled. It returns
	// first=false when the event was already recorded.
	MarkEvent(ctx context.Context, eventID string) (first bool, err error)
}

const (
	// eventTTL is how long a webhook event marker lives. Stripe retries for up to 3 days.
	eventTTL = 30 * 24 * time.Hour
	// devIntentsKey prefixes the webhooks-table key of a dev fake booking's PaymentIntents.
	devIntentsKey = "devfake_intents#"
)

// ValidID reports whether id has the shape every store generates: 32 lowercase hex digits.
func ValidID(id string) bool { return stock.ValidID(id) }

func newID(read func([]byte) (int, error)) (string, error) {
	raw := make([]byte, 16)
	if _, err := read(raw); err != nil {
		return "", err
	}
	return hex.EncodeToString(raw), nil
}

var defaultRand = rand.Read
