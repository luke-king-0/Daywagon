// Package payments creates Stripe Checkout sessions and verifies Stripe webhooks. Everything else in the API
// depends on the Checkout interface, so tests use Fake and never reach Stripe.
package payments

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/stripe/stripe-go/v87"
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
	EventCompleted       = "checkout.session.completed"
	EventExpired         = "checkout.session.expired"
	EventIntentSucceeded = "payment_intent.succeeded"
	EventIntentFailed    = "payment_intent.payment_failed"
	EventIntentCanceled  = "payment_intent.canceled"
)

// ErrIgnored means the event is validly signed but is not one the API acts on. The webhook answers 200.
var ErrIgnored = errors.New("payments: event ignored")

// ErrInvalidSignature means the payload failed signature or timestamp verification, or was not a Stripe event.
var ErrInvalidSignature = errors.New("payments: invalid signature")

// ErrAuthenticationRequired means the bank wants the cardholder present (SCA), so an off-session charge cannot go
// through. The caller can ask the customer to authenticate.
var ErrAuthenticationRequired = errors.New("payments: authentication required")

// ErrCardDeclined means the payment method was refused, for example by the issuer or because the card expired.
var ErrCardDeclined = errors.New("payments: card declined")

// SessionInput describes one Checkout session. AmountCents is used in payment mode only.
type SessionInput struct {
	BookingID string
	// IdempotencyKey is the Stripe idempotency key. Empty means "checkout-" + BookingID. A booking that needs a second
	// session with different parameters (the pay link after a setup session) must pass its own key.
	IdempotencyKey string
	Mode           Mode
	AmountCents    int64
	Email          string
	ExpiresAt      time.Time
	SuccessURL     string
	CancelURL      string
}

// PaymentIntent metadata purposes.
const (
	PurposeBalance = "balance"
	PurposeExtra   = "extra"
	// PurposeDeposit is the metadata purpose of every deposit or card-saving Checkout session.
	PurposeDeposit = "deposit"
)

// Checkout session statuses returned by RetrieveSession.
const (
	SessionOpen     = "open"
	SessionComplete = "complete"
	SessionExpired  = "expired"
)

// Session is a Checkout session. Status and PaymentStatus are set by RetrieveSession only.
type Session struct {
	ID            string
	URL           string
	Status        string
	PaymentStatus string
	// BookingID, Mode, PaymentIntentID and Created are set by ListSessions only. BookingID is the client_reference_id,
	// or the bookingId metadata for a session made before the reference was sent.
	BookingID       string
	Mode            string
	PaymentIntentID string
	Created         time.Time
}

// Event is a verified webhook event reduced to what the API needs.
type Event struct {
	ID        string
	Type      string
	BookingID string
	SessionID string
	// PaymentStatus is the session's payment_status: "paid", "unpaid" or "no_payment_required".
	PaymentStatus string
	// Mode is the session's mode: "payment" or "setup".
	Mode string
	// Purpose distinguishes balance and extra PaymentIntent events from deposit and setup events.
	Purpose      string
	SubmissionID string
	// PaymentIntentID and CustomerID are set on a payment-mode session, SetupIntentID and CustomerID on a setup-mode
	// one. All are Stripe ids, never card data. Any may be empty.
	PaymentIntentID string
	CustomerID      string
	SetupIntentID   string
}

// ChargeInput is an off-session charge of a saved card. IdempotencyKey is required.
type ChargeInput struct {
	BookingID       string
	CustomerID      string
	PaymentMethodID string
	AmountCents     int64
	IdempotencyKey  string
}

// Charge is a successful charge.
type Charge struct{ PaymentIntentID string }

// IntentInput describes an unconfirmed card PaymentIntent.
type IntentInput struct {
	BookingID, Purpose, SubmissionID string
	CustomerID, PaymentMethodID      string
	AmountCents                      int64
	IdempotencyKey                   string
}

// PaymentIntent statuses returned by the provider.
const (
	IntentNeedsMethod  = "requires_payment_method"
	IntentNeedsConfirm = "requires_confirmation"
	IntentNeedsAction  = "requires_action"
	IntentProcessing   = "processing"
	IntentSucceeded    = "succeeded"
	IntentCanceled     = "canceled"
)

// Intent is the provider state relevant to a balance or extra. ClientSecret may only go to its customer.
type Intent struct {
	ID, ClientSecret, Status, ErrorKind string
	BookingID, Purpose, SubmissionID    string
	CustomerID, Currency                string
	AmountCents, ReceivedCents          int64
}

// ConfirmIntentInput confirms an existing PaymentIntent using a saved card.
type ConfirmIntentInput struct {
	IntentID, PaymentMethodID, IdempotencyKey string
}

// RefundInput refunds a PaymentIntent. AmountCents 0 means the whole payment. IdempotencyKey is required.
type RefundInput struct {
	PaymentIntentID string
	AmountCents     int64
	IdempotencyKey  string
}

// RefundResult is a created refund.
type RefundResult struct {
	RefundID    string
	Status      string
	AmountCents int64
}

// Refund statuses returned by the provider.
const (
	RefundSucceeded = "succeeded"
	RefundPending   = "pending"
	RefundFailed    = "failed"
)

// Checkout is the payment provider.
type Checkout interface {
	CreateSession(ctx context.Context, in SessionInput) (Session, error)
	// Parse verifies the Stripe-Signature header against the raw payload and maps the event. It returns
	// ErrInvalidSignature when verification fails and ErrIgnored for event types the API does not handle.
	Parse(payload []byte, sigHeader string) (Event, error)
	// SetupPaymentMethod returns the payment method id the SetupIntent saved.
	SetupPaymentMethod(ctx context.Context, setupIntentID string) (string, error)
	// IntentPaymentMethod returns the payment method id a PaymentIntent was paid with.
	IntentPaymentMethod(ctx context.Context, paymentIntentID string) (string, error)
	// RetrieveSession reads a Checkout session's real state: open, complete or expired.
	RetrieveSession(ctx context.Context, sessionID string) (Session, error)
	// ListSessions lists the Checkout sessions created at or after createdFrom, across every page, newest first or
	// not. An error means the list is unknown, never that it is empty: the caller must not create a session on it.
	ListSessions(ctx context.Context, createdFrom time.Time) ([]Session, error)
	// ExpireSession expires an open Checkout session, so its link can no longer be paid. Expiring a session that is
	// already complete or expired is an error the caller may ignore.
	ExpireSession(ctx context.Context, sessionID string) error
	// ChargeOffSession charges the saved card without the customer present. A card that needs authentication returns
	// an error that Is ErrAuthenticationRequired, and a refused card one that Is ErrCardDeclined. Any other error is
	// a Stripe or network failure and the charge may or may not exist: retrying with the same key is safe.
	ChargeOffSession(ctx context.Context, in ChargeInput) (Charge, error)
	CreateIntent(context.Context, IntentInput) (Intent, error)
	RetrieveIntent(context.Context, string) (Intent, error)
	ConfirmIntent(context.Context, ConfirmIntentInput) (Intent, error)
	CancelIntent(context.Context, string) (Intent, error)
	ListIntents(context.Context, string) ([]Intent, error)
	ListRefunds(context.Context, string) ([]RefundResult, error)
	// Refund refunds a PaymentIntent. A retry with the same key returns the same refund.
	Refund(ctx context.Context, in RefundInput) (RefundResult, error)
}

// DefiniteFailure reports whether err is a refusal Stripe answered with a 4xx status (not a rate limit or an
// in-progress conflict), so the request did not happen and a new idempotency key is safe. A timeout, network error
// or 5xx may have gone through, so the same key must be retried.
func DefiniteFailure(err error) bool {
	var se *stripe.Error
	if !errors.As(err, &se) {
		return false
	}
	s := se.HTTPStatusCode
	return s >= 400 && s < 500 && s != http.StatusTooManyRequests && s != http.StatusConflict
}

// ServerError reports whether err is a Stripe 5xx answer. Stripe caches such an answer under the idempotency key
// that made it, so the same key keeps returning it.
func ServerError(err error) bool {
	var se *stripe.Error
	return errors.As(err, &se) && se.HTTPStatusCode >= 500
}
