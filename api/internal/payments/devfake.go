package payments

import "context"

// DevFake is a stateless Checkout for testing end-to-end on dev before Stripe keys are configured.
// CreateSession points straight to the booking's SuccessURL so the customer returns immediately, and Parse always
// fails closed so the Stripe webhook endpoint cannot be triggered by unauthenticated HTTP requests.
type DevFake struct{}

var _ Checkout = (*DevFake)(nil)

// NewDevFake returns a stateless dev-only Checkout implementation.
func NewDevFake() *DevFake { return &DevFake{} }

// CreateSession returns a dev session whose URL sends the customer directly to SuccessURL.
func (d *DevFake) CreateSession(_ context.Context, in SessionInput) (Session, error) {
	return Session{ID: "cs_dev_" + in.BookingID, URL: in.SuccessURL}, nil
}

// Parse always fails closed with ErrInvalidSignature so forged webhook requests are rejected with 400.
func (d *DevFake) Parse(_ []byte, _ string) (Event, error) {
	return Event{}, ErrInvalidSignature
}

// SetupPaymentMethod returns a deterministic dev payment method id.
func (d *DevFake) SetupPaymentMethod(_ context.Context, setupIntentID string) (string, error) {
	return "pm_dev_" + setupIntentID, nil
}

// IntentPaymentMethod returns a deterministic dev payment method id.
func (d *DevFake) IntentPaymentMethod(_ context.Context, paymentIntentID string) (string, error) {
	return "pm_dev_" + paymentIntentID, nil
}

// ChargeOffSession returns a deterministic dev payment intent id.
func (d *DevFake) ChargeOffSession(_ context.Context, in ChargeInput) (Charge, error) {
	return Charge{PaymentIntentID: "pi_dev_" + in.BookingID}, nil
}

// Refund returns a deterministic dev refund id.
func (d *DevFake) Refund(_ context.Context, in RefundInput) (RefundResult, error) {
	return RefundResult{RefundID: "re_dev_" + in.PaymentIntentID}, nil
}

// ExpireSession is a no-op for DevFake.
func (d *DevFake) ExpireSession(_ context.Context, _ string) error {
	return nil
}
