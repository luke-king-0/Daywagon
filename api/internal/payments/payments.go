// Package payments creates Stripe Checkout sessions and verifies Stripe webhooks. Everything else in the API
// depends on the Checkout interface, so tests use Fake and never reach Stripe.
package payments

import (
	"context"
	"errors"
	"time"
)

// Mode is how a Checkout session collects the card.
type Mode string

const (
	// ModePayment charges the deposit and keeps the card for the later balance charge.
	ModePayment Mode = "payment"
	// ModeSetup saves the card and charges nothing, for bookings the owner must review first.
	ModeSetup Mode = "setup"
)

// Webhook event types this package maps. Any other type parses to ErrIgnored.
const (
	EventCompleted = "checkout.session.completed"
	EventExpired   = "checkout.session.expired"
)

// ErrIgnored means the event is validly signed but is not one the API acts on. The webhook answers 200.
var ErrIgnored = errors.New("payments: event ignored")

// ErrInvalidSignature means the payload failed signature or timestamp verification, or was not a Stripe event.
var ErrInvalidSignature = errors.New("payments: invalid signature")

// SessionInput describes one Checkout session. AmountCents is used in payment mode only.
type SessionInput struct {
	BookingID   string
	Mode        Mode
	AmountCents int64
	Email       string
	ExpiresAt   time.Time
	SuccessURL  string
	CancelURL   string
}

// Session is a created Checkout session.
type Session struct {
	ID  string
	URL string
}

// Event is a verified webhook event reduced to what the API needs.
type Event struct {
	ID        string
	Type      string
	BookingID string
	SessionID string
	// PaymentStatus is the session's payment_status: "paid", "unpaid" or "no_payment_required".
	PaymentStatus string
}

// Checkout is the payment provider.
type Checkout interface {
	CreateSession(ctx context.Context, in SessionInput) (Session, error)
	// Parse verifies the Stripe-Signature header against the raw payload and maps the event. It returns
	// ErrInvalidSignature when verification fails and ErrIgnored for event types the API does not handle.
	Parse(payload []byte, sigHeader string) (Event, error)
}
