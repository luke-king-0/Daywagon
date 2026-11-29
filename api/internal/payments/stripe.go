package payments

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/stripe/stripe-go/v87"
	"github.com/stripe/stripe-go/v87/webhook"
)

const (
	currency      = "usd"
	productName   = "ReadyBorrow deposit"
	metaBookingID = "bookingId"
	httpTimeout   = 10 * time.Second
)

// Stripe is the real Checkout implementation. It holds the secret key and webhook signing secret, so it never
// logs or formats them.
type Stripe struct {
	client        *stripe.Client
	webhookSecret string
}

// Option customizes NewStripe.
type Option func(*stripe.BackendConfig)

// WithBaseURL points the SDK at another API host, such as an httptest server.
func WithBaseURL(u string) Option {
	return func(c *stripe.BackendConfig) { c.URL = stripe.String(u) }
}

// WithHTTPClient replaces the SDK's HTTP client.
func WithHTTPClient(h *http.Client) Option {
	return func(c *stripe.BackendConfig) { c.HTTPClient = h }
}

// NewStripe builds a client from the API secret key and the webhook signing secret.
func NewStripe(secretKey, webhookSecret string, opts ...Option) *Stripe {
	cfg := &stripe.BackendConfig{
		HTTPClient: &http.Client{Timeout: httpTimeout},
		// The SDK's default logger writes request details to stderr. Our code logs error kinds only.
		LeveledLogger: &stripe.LeveledLogger{Level: stripe.LevelNull},
	}
	for _, o := range opts {
		o(cfg)
	}
	return &Stripe{
		client:        stripe.NewClient(secretKey, stripe.WithBackends(stripe.NewBackendsWithConfig(cfg))),
		webhookSecret: webhookSecret,
	}
}

// CreateSession creates a hosted Checkout session. The booking id is the idempotency key, so a retried call
// returns the same session.
func (s *Stripe) CreateSession(ctx context.Context, in SessionInput) (Session, error) {
	params := &stripe.CheckoutSessionCreateParams{
		SuccessURL: stripe.String(in.SuccessURL),
		CancelURL:  stripe.String(in.CancelURL),
		ExpiresAt:  stripe.Int64(in.ExpiresAt.Unix()),
		Metadata:   map[string]string{metaBookingID: in.BookingID},
	}
	if in.Email != "" {
		params.CustomerEmail = stripe.String(in.Email)
	}
	switch in.Mode {
	case ModePayment:
		if in.AmountCents <= 0 {
			return Session{}, errors.New("payments: payment mode needs a positive amount")
		}
		params.Mode = stripe.String(string(stripe.CheckoutSessionModePayment))
		params.CustomerCreation = stripe.String("always")
		// The SDK has no field for payment_method_types, so it goes in as an extra form parameter.
		params.AddExtra("payment_method_types[0]", "card")
		params.LineItems = []*stripe.CheckoutSessionCreateLineItemParams{{
			Quantity: stripe.Int64(1),
			PriceData: &stripe.CheckoutSessionCreateLineItemPriceDataParams{
				Currency:    stripe.String(currency),
				UnitAmount:  stripe.Int64(in.AmountCents),
				ProductData: &stripe.CheckoutSessionCreateLineItemPriceDataProductDataParams{Name: stripe.String(productName)},
			},
		}}
		params.PaymentIntentData = &stripe.CheckoutSessionCreatePaymentIntentDataParams{
			SetupFutureUsage: stripe.String("off_session"),
			Metadata:         map[string]string{metaBookingID: in.BookingID},
		}
	case ModeSetup:
		params.Mode = stripe.String(string(stripe.CheckoutSessionModeSetup))
		params.Currency = stripe.String(currency)
		params.SetupIntentData = &stripe.CheckoutSessionCreateSetupIntentDataParams{
			Metadata: map[string]string{metaBookingID: in.BookingID},
		}
	default:
		return Session{}, fmt.Errorf("payments: unknown mode %q", in.Mode)
	}
	params.SetIdempotencyKey("checkout-" + in.BookingID)

	cs, err := s.client.V1CheckoutSessions.Create(ctx, params)
	if err != nil {
		return Session{}, fmt.Errorf("create checkout session: %w", err)
	}
	return Session{ID: cs.ID, URL: cs.URL}, nil
}

// Parse verifies the signature with the SDK (default five-minute tolerance) and maps the event.
func (s *Stripe) Parse(payload []byte, sigHeader string) (Event, error) {
	// Event API versions follow the endpoint, not this SDK. We read only stable fields (ids and metadata), so a
	// version mismatch must not reject a correctly signed event.
	ev, err := webhook.ConstructEventWithOptions(payload, sigHeader, s.webhookSecret,
		webhook.ConstructEventOptions{IgnoreAPIVersionMismatch: true})
	if err != nil {
		return Event{}, fmt.Errorf("%w: %v", ErrInvalidSignature, err)
	}
	switch string(ev.Type) {
	case EventCompleted, EventExpired:
	default:
		return Event{}, ErrIgnored
	}
	var cs struct {
		ID            string            `json:"id"`
		PaymentStatus string            `json:"payment_status"`
		Metadata      map[string]string `json:"metadata"`
	}
	if err := json.Unmarshal(ev.Data.Raw, &cs); err != nil {
		return Event{}, fmt.Errorf("decode checkout session: %w", err)
	}
	if cs.Metadata[metaBookingID] == "" {
		// Signed by Stripe but not created by us, such as a payment link on the same account.
		return Event{}, ErrIgnored
	}
	return Event{ID: ev.ID, Type: string(ev.Type), BookingID: cs.Metadata[metaBookingID], SessionID: cs.ID, PaymentStatus: cs.PaymentStatus}, nil
}
