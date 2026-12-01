package payments

import (
	"cmp"
	"context"
	"errors"
	"fmt"

	"github.com/stripe/stripe-go/v87"
)

const metaSubmission = "submissionId"

func intentMetadata(metadata map[string]string) (bookingID, submissionID string) {
	// Existing intents can still be recovered by either retrieval or listing after the metadata change.
	return cmp.Or(metadata[metaBookingID], metadata["booking_id"]), cmp.Or(metadata[metaSubmission], metadata["submission_id"])
}

// CreateIntent creates a card-only PaymentIntent without charging it.
func (s *Stripe) CreateIntent(ctx context.Context, in IntentInput) (Intent, error) {
	if in.AmountCents <= 0 || in.CustomerID == "" || in.IdempotencyKey == "" {
		return Intent{}, errors.New("payments: payment intent needs an amount, customer and key")
	}
	params := &stripe.PaymentIntentCreateParams{
		Amount: stripe.Int64(in.AmountCents), Currency: stripe.String(currency),
		Customer: stripe.String(in.CustomerID), Confirm: stripe.Bool(false),
		ConfirmationMethod: stripe.String("automatic"), CaptureMethod: stripe.String("automatic"),
		Metadata: map[string]string{metaBookingID: in.BookingID, metaPurpose: in.Purpose},
	}
	params.AddExtra("payment_method_types[0]", "card")
	if in.PaymentMethodID != "" {
		params.PaymentMethod = stripe.String(in.PaymentMethodID)
	}
	if in.SubmissionID != "" {
		params.Metadata[metaSubmission] = in.SubmissionID
	}
	params.SetIdempotencyKey(in.IdempotencyKey)
	return stripeIntent(s.client.V1PaymentIntents.Create(ctx, params))
}

// RetrieveIntent reads the current provider state.
func (s *Stripe) RetrieveIntent(ctx context.Context, id string) (Intent, error) {
	return stripeIntent(s.client.V1PaymentIntents.Retrieve(ctx, id, nil))
}

// ConfirmIntent attempts a saved-card payment on an existing intent.
func (s *Stripe) ConfirmIntent(ctx context.Context, in ConfirmIntentInput) (Intent, error) {
	params := &stripe.PaymentIntentConfirmParams{OffSession: stripe.Bool(true), PaymentMethod: stripe.String(in.PaymentMethodID)}
	params.SetIdempotencyKey(in.IdempotencyKey)
	return stripeIntent(s.client.V1PaymentIntents.Confirm(ctx, in.IntentID, params))
}

// CancelIntent invalidates an existing intent.
func (s *Stripe) CancelIntent(ctx context.Context, id string) (Intent, error) {
	return stripeIntent(s.client.V1PaymentIntents.Cancel(ctx, id, nil))
}

// ListIntents reads every PaymentIntent for a customer through the paginated list API.
func (s *Stripe) ListIntents(ctx context.Context, customer string) ([]Intent, error) {
	params := &stripe.PaymentIntentListParams{Customer: stripe.String(customer)}
	var intents []Intent
	for pi, err := range s.client.V1PaymentIntents.List(ctx, params).All(ctx) {
		if err != nil {
			return nil, err
		}
		in, err := stripeIntent(pi, nil)
		if err != nil {
			return nil, err
		}
		intents = append(intents, in)
	}
	return intents, nil
}

func stripeIntent(pi *stripe.PaymentIntent, err error) (Intent, error) {
	if err != nil {
		return Intent{}, err
	}
	if pi == nil || pi.ID == "" {
		return Intent{}, errors.New("payments: missing payment intent")
	}
	bookingID, submissionID := intentMetadata(pi.Metadata)
	in := Intent{
		ID: pi.ID, ClientSecret: pi.ClientSecret, Status: string(pi.Status),
		BookingID: bookingID, Purpose: pi.Metadata[metaPurpose], SubmissionID: submissionID,
		Currency: string(pi.Currency), AmountCents: pi.Amount, ReceivedCents: pi.AmountReceived,
	}
	if pi.Customer != nil {
		in.CustomerID = pi.Customer.ID
	}
	if pi.LastPaymentError != nil {
		switch {
		case pi.LastPaymentError.Code == stripe.ErrorCodeAuthenticationRequired:
			in.ErrorKind = "authentication_required"
		case pi.LastPaymentError.Type == stripe.ErrorTypeCard:
			in.ErrorKind = "card_declined"
		default:
			in.ErrorKind = "stripe_rejected"
		}
	}
	return in, nil
}

// ListRefunds recovers a full refund even after its idempotency key has expired.
func (s *Stripe) ListRefunds(ctx context.Context, intentID string) ([]RefundResult, error) {
	if intentID == "" {
		return nil, fmt.Errorf("payments: missing refund payment intent")
	}
	var refunds []RefundResult
	params := &stripe.RefundListParams{PaymentIntent: stripe.String(intentID)}
	for r, err := range s.client.V1Refunds.List(ctx, params).All(ctx) {
		if err != nil {
			return nil, err
		}
		refunds = append(refunds, RefundResult{RefundID: r.ID, Status: string(r.Status), AmountCents: r.Amount})
	}
	return refunds, nil
}
