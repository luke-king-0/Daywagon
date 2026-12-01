package payments

import "context"

// DevFake is a Checkout for testing end-to-end on dev before Stripe keys are configured.
// CreateSession points straight to the booking's SuccessURL so the customer returns immediately, and Parse always
// fails closed so the Stripe webhook endpoint cannot be triggered by unauthenticated HTTP requests.
type DevFake struct{ Fake }

var _ Checkout = (*DevFake)(nil)

// NewDevFake returns a dev-only Checkout implementation.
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
func (d *DevFake) Refund(ctx context.Context, in RefundInput) (RefundResult, error) {
	if _, err := d.Fake.RetrieveIntent(ctx, in.PaymentIntentID); err == nil {
		return d.Fake.Refund(ctx, in)
	}
	return RefundResult{RefundID: "re_dev_" + in.PaymentIntentID, Status: RefundSucceeded}, nil
}

// ConfirmIntent exercises the customer fallback for balances on the fake provider.
func (d *DevFake) ConfirmIntent(ctx context.Context, in ConfirmIntentInput) (Intent, error) {
	pi, err := d.RetrieveIntent(ctx, in.IntentID)
	if err != nil {
		return Intent{}, err
	}
	fallback := ""
	if pi.Purpose == PurposeBalance {
		fallback = FakeAuthenticate
	}
	return d.confirmIntent(ctx, in, fallback, false)
}

// ExpireSession is a no-op for DevFake.
func (d *DevFake) ExpireSession(_ context.Context, _ string) error {
	return nil
}
