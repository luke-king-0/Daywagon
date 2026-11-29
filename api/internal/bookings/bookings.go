// Package bookings stores booking records: who is renting, where, the priced quote and where the booking is in its
// payment flow. A booking never holds card data.
package bookings

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"time"

	"github.com/luke-king-0/ReadyBorrow/api/internal/attribution"
	"github.com/luke-king-0/ReadyBorrow/api/internal/calendar"
	"github.com/luke-king-0/ReadyBorrow/api/internal/pricing"
	"github.com/luke-king-0/ReadyBorrow/api/internal/stock"
)

// Booking statuses.
const (
	StatusPendingPayment = "pending_payment"
	StatusPendingReview  = "pending_review"
	StatusConfirmed      = "confirmed"
	StatusExpired        = "expired"
	StatusFailed         = "failed"
	StatusNeedsAttention = "needs_attention"
)

// Checkout modes, as recorded on the booking.
const (
	ModePayment = "payment"
	ModeSetup   = "setup"
)

// Errors; callers map them to API error codes.
var (
	ErrNotFound = errors.New("booking not found")
	// ErrWrongStatus means SetStatus found the booking in a different status than expected, or missing.
	ErrWrongStatus = errors.New("booking is not in the expected status")
	// ErrHoldClaimed means another booking already owns the hold, so Create wrote nothing.
	ErrHoldClaimed = errors.New("hold already has a booking")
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

// Handoff is the self-pickup handoff spot as the customer saw it at booking, kept so later config changes do not
// rewrite it.
type Handoff struct {
	Label        string `json:"label"`
	Address      string `json:"address"`
	Instructions string `json:"instructions"`
}

// Booking is one booking record. ID, CreatedAt and the Session fields are set by the store or later updates.
type Booking struct {
	ID     string
	Status string
	Mode   string
	HoldID string
	Trip   stock.Trip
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
	// TermsVersion is the draft of the rental terms the customer agreed to, and AgreedAt (RFC 3339, UTC) is when.
	TermsVersion string
	AgreedAt     string
	// Source is the sanitized UTM and referrer host of the visit that led here. It may be empty.
	Source attribution.Source
	// SessionID is the Checkout session, set by SetSession.
	SessionID string
	// CheckoutURL is the hosted Checkout page for the session, so a repeated request can return it.
	CheckoutURL string
	// CardSaved is true once a setup-mode Checkout has saved the card.
	CardSaved bool
	CreatedAt string
}

// Store persists bookings.
type Store interface {
	// Create saves b under a new random id, which it returns, and in the same step claims b.HoldID for it, so a hold
	// has at most one live booking. replaces is the id of a failed booking that owns the claim now, or empty. If
	// the hold is claimed by any other booking, Create writes nothing and returns ErrHoldClaimed. b.ID and
	// b.CreatedAt are ignored.
	Create(ctx context.Context, b Booking, replaces string) (id string, err error)
	// HoldOwner returns the id of the booking that owns the hold, or ErrNotFound.
	HoldOwner(ctx context.Context, holdID string) (string, error)
	// Get returns ErrNotFound for an unknown id.
	Get(ctx context.Context, id string) (Booking, error)
	// SetStatus changes the status from one value to another, and returns ErrWrongStatus when the booking is not
	// currently in from (or does not exist). It keeps the schedule index in step, in the same transaction: a move
	// into an indexed status writes the booking's schedule items, a move to the same kind of status rewrites their
	// status, and a move out deletes them.
	SetStatus(ctx context.Context, id, from, to string) error
	// SetSession records the Checkout session id, and the Checkout URL unless it is empty. An unknown id returns
	// ErrNotFound.
	SetSession(ctx context.Context, id, sessionID, checkoutURL string) error
	// MarkCardSaved sets CardSaved on a setup-mode booking and, in the same transaction, writes its schedule items
	// (a pending_review booking enters the index here). It is idempotent. An unknown id returns ErrNotFound.
	MarkCardSaved(ctx context.Context, id string) error
	// Schedule lists the schedule items whose date is from..to inclusive, in any order.
	Schedule(ctx context.Context, from, to calendar.Date) ([]ScheduleItem, error)
	// HasEvent reports whether the webhook event id was marked.
	HasEvent(ctx context.Context, eventID string) (bool, error)
	// MarkEvent records a webhook event id with a 30 day ttl, after the event was fully handled. It returns
	// first=false when the event was already recorded.
	MarkEvent(ctx context.Context, eventID string) (first bool, err error)
}

const (
	// eventTTL is how long a webhook event marker lives. Stripe retries for up to 3 days.
	eventTTL = 30 * 24 * time.Hour
	// claimTTL is how long a hold claim lives. A hold never lasts a day.
	claimTTL = 24 * time.Hour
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
