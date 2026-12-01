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
	metaPurpose   = "purpose"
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

// CreateSession creates a hosted Checkout session. It uses in.IdempotencyKey when set and defaults to
// "checkout-" + in.BookingID, so a retried call returns the same session.
func (s *Stripe) CreateSession(ctx context.Context, in SessionInput) (Session, error) {
	params := &stripe.CheckoutSessionCreateParams{
		SuccessURL: stripe.String(in.SuccessURL),
		CancelURL:  stripe.String(in.CancelURL),
		ExpiresAt:  stripe.Int64(in.ExpiresAt.Unix()),
		// The reference and metadata let a retry find every session a booking ever made (ListSessions), even one whose
		// create reply was lost.
		ClientReferenceID: stripe.String(in.BookingID),
		Metadata:          map[string]string{metaBookingID: in.BookingID, metaPurpose: PurposeDeposit},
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
			Metadata:         map[string]string{metaBookingID: in.BookingID},
			SetupFutureUsage: stripe.String("off_session"),
		}
	case ModeSetup:
		params.Mode = stripe.String(string(stripe.CheckoutSessionModeSetup))
		// Always create a Customer, so the saved card has an owner to charge off-session later.
		params.CustomerCreation = stripe.String("always")
		params.Currency = stripe.String(currency)
		params.SetupIntentData = &stripe.CheckoutSessionCreateSetupIntentDataParams{
			Metadata: map[string]string{metaBookingID: in.BookingID},
		}
	default:
		return Session{}, fmt.Errorf("payments: unknown mode %q", in.Mode)
	}
	key := in.IdempotencyKey
	if key == "" {
		key = "checkout-" + in.BookingID
	}
	params.SetIdempotencyKey(key)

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
	case EventIntentSucceeded, EventIntentFailed, EventIntentCanceled:
		var pi struct {
			ID       string            `json:"id"`
			Metadata map[string]string `json:"metadata"`
		}
		if err := json.Unmarshal(ev.Data.Raw, &pi); err != nil {
			return Event{}, fmt.Errorf("decode payment intent: %w", err)
		}
		purpose := pi.Metadata[metaPurpose]
		bookingID, submissionID := intentMetadata(pi.Metadata)
		if bookingID == "" || (purpose != PurposeBalance && purpose != PurposeExtra) {
			return Event{}, ErrIgnored
		}
		return Event{ID: ev.ID, Type: string(ev.Type), BookingID: bookingID,
			PaymentIntentID: pi.ID, Purpose: purpose, SubmissionID: submissionID}, nil
	default:
		return Event{}, ErrIgnored
	}
	var cs struct {
		ID            string            `json:"id"`
		Mode          string            `json:"mode"`
		PaymentStatus string            `json:"payment_status"`
		PaymentIntent string            `json:"payment_intent"`
		Customer      string            `json:"customer"`
		SetupIntent   string            `json:"setup_intent"`
		Metadata      map[string]string `json:"metadata"`
	}
	if err := json.Unmarshal(ev.Data.Raw, &cs); err != nil {
		return Event{}, fmt.Errorf("decode checkout session: %w", err)
	}
	if cs.Metadata[metaBookingID] == "" {
		// Signed by Stripe but not created by us, such as a payment link on the same account.
		return Event{}, ErrIgnored
	}
	return Event{
		ID: ev.ID, Type: string(ev.Type), BookingID: cs.Metadata[metaBookingID], SessionID: cs.ID, PaymentStatus: cs.PaymentStatus,
		Mode: cs.Mode, PaymentIntentID: cs.PaymentIntent, CustomerID: cs.Customer, SetupIntentID: cs.SetupIntent,
		Purpose: cs.Metadata[metaPurpose],
	}, nil
}

// SetupPaymentMethod retrieves the SetupIntent a setup-mode session created and returns its payment method id. The
// checkout.session.completed event carries the SetupIntent id but not the method, and an event cannot be expanded, so
// this is one read. The SDK retries it on network errors.
func (s *Stripe) SetupPaymentMethod(ctx context.Context, setupIntentID string) (string, error) {
	si, err := s.client.V1SetupIntents.Retrieve(ctx, setupIntentID, nil)
	if err != nil {
		return "", fmt.Errorf("retrieve setup intent: %w", err)
	}
	if si.PaymentMethod == nil || si.PaymentMethod.ID == "" {
		return "", errors.New("payments: setup intent has no payment method")
	}
	return si.PaymentMethod.ID, nil
}

// IntentPaymentMethod retrieves a PaymentIntent and returns its payment method id. It is one read, as for
// SetupPaymentMethod, because the completed event carries only the PaymentIntent id.
func (s *Stripe) IntentPaymentMethod(ctx context.Context, paymentIntentID string) (string, error) {
	pi, err := s.client.V1PaymentIntents.Retrieve(ctx, paymentIntentID, nil)
	if err != nil {
		return "", fmt.Errorf("retrieve payment intent: %w", err)
	}
	if pi.PaymentMethod == nil || pi.PaymentMethod.ID == "" {
		return "", errors.New("payments: payment intent has no payment method")
	}
	return pi.PaymentMethod.ID, nil
}

// RetrieveSession reads a Checkout session's status and payment status.
func (s *Stripe) RetrieveSession(ctx context.Context, sessionID string) (Session, error) {
	cs, err := s.client.V1CheckoutSessions.Retrieve(ctx, sessionID, nil)
	if err != nil {
		return Session{}, fmt.Errorf("retrieve checkout session: %w", err)
	}
	return Session{ID: cs.ID, URL: cs.URL, Status: string(cs.Status), PaymentStatus: string(cs.PaymentStatus)}, nil
}

// maxListedSessions bounds one ListSessions call, so a runaway account cannot hold a webhook or booking request open.
const maxListedSessions = 2000

// ListSessions lists the Checkout sessions created at or after createdFrom, following every page. A session without
// our booking reference is returned with an empty BookingID. More than maxListedSessions is an error: the caller must
// not decide anything from a partial list.
func (s *Stripe) ListSessions(ctx context.Context, createdFrom time.Time) ([]Session, error) {
	params := &stripe.CheckoutSessionListParams{CreatedRange: &stripe.RangeQueryParams{GreaterThanOrEqual: createdFrom.Unix()}}
	params.Limit = stripe.Int64(100)
	var out []Session
	for cs, err := range s.client.V1CheckoutSessions.List(ctx, params).All(ctx) {
		if err != nil {
			return nil, fmt.Errorf("list checkout sessions: %w", err)
		}
		if len(out) >= maxListedSessions {
			return nil, errors.New("payments: too many checkout sessions to list")
		}
		id := cs.ClientReferenceID
		if id == "" {
			id = cs.Metadata[metaBookingID]
		}
		sess := Session{ID: cs.ID, URL: cs.URL, Status: string(cs.Status), PaymentStatus: string(cs.PaymentStatus),
			BookingID: id, Mode: string(cs.Mode), Created: time.Unix(cs.Created, 0).UTC()}
		if cs.PaymentIntent != nil {
			sess.PaymentIntentID = cs.PaymentIntent.ID
		}
		out = append(out, sess)
	}
	return out, nil
}

// ExpireSession expires an open Checkout session.
func (s *Stripe) ExpireSession(ctx context.Context, sessionID string) error {
	if _, err := s.client.V1CheckoutSessions.Expire(ctx, sessionID, nil); err != nil {
		return fmt.Errorf("expire checkout session: %w", err)
	}
	return nil
}

// ChargeOffSession creates and confirms a PaymentIntent on the saved card with off_session set, so Stripe asks for
// no customer action and fails the charge when the bank wants it. The idempotency key makes a retry return the
// first result.
func (s *Stripe) ChargeOffSession(ctx context.Context, in ChargeInput) (Charge, error) {
	if in.AmountCents <= 0 || in.CustomerID == "" || in.PaymentMethodID == "" || in.IdempotencyKey == "" {
		return Charge{}, errors.New("payments: off-session charge needs an amount, customer, payment method and key")
	}
	params := &stripe.PaymentIntentCreateParams{
		Amount:        stripe.Int64(in.AmountCents),
		Currency:      stripe.String(currency),
		Customer:      stripe.String(in.CustomerID),
		PaymentMethod: stripe.String(in.PaymentMethodID),
		Confirm:       stripe.Bool(true),
		OffSession:    stripe.Bool(true),
		Description:   stripe.String(productName),
		Metadata:      map[string]string{metaBookingID: in.BookingID},
	}
	// Card only, as at Checkout. It also avoids the return_url a confirm with redirect methods would need.
	params.AddExtra("payment_method_types[0]", "card")
	params.SetIdempotencyKey(in.IdempotencyKey)
	pi, err := s.client.V1PaymentIntents.Create(ctx, params)
	if err != nil {
		return Charge{}, mapChargeError(err)
	}
	switch pi.Status {
	case stripe.PaymentIntentStatusSucceeded:
		return Charge{PaymentIntentID: pi.ID}, nil
	case stripe.PaymentIntentStatusRequiresAction:
		return Charge{}, ErrAuthenticationRequired
	case stripe.PaymentIntentStatusRequiresPaymentMethod:
		return Charge{}, ErrCardDeclined
	}
	return Charge{}, fmt.Errorf("payments: unexpected payment intent status %q", pi.Status)
}

// mapChargeError turns a Stripe card error into the typed error, keeping the stripe.Error in the chain so callers
// still log its code, type and status.
func mapChargeError(err error) error {
	var se *stripe.Error
	if !errors.As(err, &se) {
		return fmt.Errorf("create payment intent: %w", err)
	}
	switch {
	case se.Code == stripe.ErrorCodeAuthenticationRequired:
		return fmt.Errorf("%w: %w", ErrAuthenticationRequired, se)
	case se.Type == stripe.ErrorTypeCard, se.Code == stripe.ErrorCodeCardDeclined, se.Code == stripe.ErrorCodeExpiredCard,
		se.Code == stripe.ErrorCodeIncorrectCVC, se.Code == stripe.ErrorCodeIncorrectNumber, se.Code == stripe.ErrorCodeInvalidCVC,
		se.Code == stripe.ErrorCodeInvalidExpiryMonth, se.Code == stripe.ErrorCodeInvalidExpiryYear, se.Code == stripe.ErrorCodeInvalidNumber:
		return fmt.Errorf("%w: %w", ErrCardDeclined, se)
	}
	return fmt.Errorf("create payment intent: %w", err)
}

// Refund refunds the PaymentIntent (the whole payment when AmountCents is 0). The key makes a retry return the
// first refund.
func (s *Stripe) Refund(ctx context.Context, in RefundInput) (RefundResult, error) {
	if in.PaymentIntentID == "" || in.IdempotencyKey == "" {
		return RefundResult{}, errors.New("payments: refund needs a payment intent and key")
	}
	params := &stripe.RefundCreateParams{PaymentIntent: stripe.String(in.PaymentIntentID)}
	if in.AmountCents > 0 {
		params.Amount = stripe.Int64(in.AmountCents)
	}
	params.SetIdempotencyKey(in.IdempotencyKey)
	r, err := s.client.V1Refunds.Create(ctx, params)
	if err != nil {
		return RefundResult{}, fmt.Errorf("create refund: %w", err)
	}
	return RefundResult{RefundID: r.ID, Status: string(r.Status), AmountCents: r.Amount}, nil
}
