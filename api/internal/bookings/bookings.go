// Package bookings stores booking records: who is renting, where, the priced quote and where the booking is in its
// payment flow. A booking never holds card data.
package bookings

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"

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

// Booking is one booking record. ID, CreatedAt and the Session fields are set by the store or later updates.
type Booking struct {
	ID     string
	Status string
	Mode   string
	HoldID string
	Trip   stock.Trip
	// SelfReturn is true when the customer returns the kit and has no pickup address.
	SelfReturn bool
	AddOns     pricing.AddOns
	Contact    Contact
	Dropoff    Address
	Pickup     *Address
	Quote      pricing.Result
	// SessionID is the Checkout session, set by SetSession.
	SessionID string
	CreatedAt string
}

// Store persists bookings.
type Store interface {
	// Create saves b under a new random id, which it returns. b.ID and b.CreatedAt are ignored.
	Create(ctx context.Context, b Booking) (id string, err error)
	// Get returns ErrNotFound for an unknown id.
	Get(ctx context.Context, id string) (Booking, error)
	// SetStatus changes the status from one value to another, and returns ErrWrongStatus when the booking is not
	// currently in from (or does not exist).
	SetStatus(ctx context.Context, id, from, to string) error
	// SetSession records the Checkout session id. An unknown id returns ErrNotFound.
	SetSession(ctx context.Context, id, sessionID string) error
}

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
