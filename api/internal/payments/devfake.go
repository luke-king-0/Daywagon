package payments

import (
	"context"
	"encoding/json"
	"strings"
)

// DevFake is a Checkout for testing end-to-end on dev before Stripe keys are configured.
// CreateSession points straight to the booking's SuccessURL so the customer returns immediately, and Parse always
// fails closed so the Stripe webhook endpoint cannot be triggered by unauthenticated HTTP requests.
type DevFake struct {
	Fake
	store IntentStore
}

var _ Checkout = (*DevFake)(nil)

// NewDevFake returns a dev-only Checkout implementation.
func NewDevFake() *DevFake { return &DevFake{} }

// IntentStore keeps a dev booking's fake PaymentIntents outside Lambda memory, so a balance started on one
// container can be paid, confirmed or cancelled on another. The bytes are opaque to the store. A booking with no
// saved intents loads as nil.
type IntentStore interface {
	LoadDevIntents(ctx context.Context, bookingID string) ([]byte, error)
	SaveDevIntents(ctx context.Context, bookingID string, data []byte) error
}

// SetStore makes the fake's intent state survive across instances through store. Call it before serving requests.
func (d *DevFake) SetStore(store IntentStore) { d.store = store }

// bookingOfIntent is the booking id inside a fake intent id ("pi_fake_<booking>_<n>"), or "".
func bookingOfIntent(id string) string {
	rest, ok := strings.CutPrefix(id, "pi_fake_")
	if i := strings.LastIndex(rest, "_"); ok && i > 0 {
		return rest[:i]
	}
	return ""
}

// bookingOfCustomer is the booking id inside a dev customer id ("cus_dev_<booking>"), or "".
func bookingOfCustomer(id string) string {
	rest, _ := strings.CutPrefix(id, "cus_dev_")
	if rest == id {
		return ""
	}
	return rest
}

// load replaces the booking's in-memory intents with the saved ones.
func (d *DevFake) load(ctx context.Context, bookingID string) error {
	if d.store == nil || bookingID == "" {
		return nil
	}
	data, err := d.store.LoadDevIntents(ctx, bookingID)
	if err != nil || len(data) == 0 {
		return err
	}
	var saved []Intent
	if err := json.Unmarshal(data, &saved); err != nil {
		return err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.intents == nil {
		d.intents, d.intentBy = map[string]Intent{}, map[string]fakeIntentReply{}
	}
	for _, pi := range saved {
		d.intents[pi.ID] = pi
	}
	return nil
}

// save writes the booking's in-memory intents.
func (d *DevFake) save(ctx context.Context, bookingID string) error {
	if d.store == nil || bookingID == "" {
		return nil
	}
	d.mu.Lock()
	var mine []Intent
	for _, pi := range d.intents {
		if pi.BookingID == bookingID {
			mine = append(mine, pi)
		}
	}
	d.mu.Unlock()
	data, err := json.Marshal(mine) //nolint:gosec // dev fake intents with fake client secrets, never a real Stripe value
	if err != nil {
		return err
	}
	return d.store.SaveDevIntents(ctx, bookingID, data)
}

// withIntents runs op between a load and a save of the booking's intents.
func withIntents[T any](ctx context.Context, d *DevFake, bookingID string, op func() (T, error)) (T, error) {
	var zero T
	if err := d.load(ctx, bookingID); err != nil {
		return zero, err
	}
	out, err := op()
	if serr := d.save(ctx, bookingID); serr != nil && err == nil {
		return zero, serr
	}
	return out, err
}

// CreateIntent implements Checkout, keeping the intent for other instances.
func (d *DevFake) CreateIntent(ctx context.Context, in IntentInput) (Intent, error) {
	return withIntents(ctx, d, in.BookingID, func() (Intent, error) { return d.Fake.CreateIntent(ctx, in) })
}

// RetrieveIntent implements Checkout, reading what other instances saved.
func (d *DevFake) RetrieveIntent(ctx context.Context, id string) (Intent, error) {
	if err := d.load(ctx, bookingOfIntent(id)); err != nil {
		return Intent{}, err
	}
	return d.Fake.RetrieveIntent(ctx, id)
}

// ListIntents implements Checkout, reading what other instances saved.
func (d *DevFake) ListIntents(ctx context.Context, customer string) ([]Intent, error) {
	if err := d.load(ctx, bookingOfCustomer(customer)); err != nil {
		return nil, err
	}
	return d.Fake.ListIntents(ctx, customer)
}

// CancelIntent implements Checkout, keeping the result for other instances.
func (d *DevFake) CancelIntent(ctx context.Context, id string) (Intent, error) {
	return withIntents(ctx, d, bookingOfIntent(id), func() (Intent, error) { return d.Fake.CancelIntent(ctx, id) })
}

// PayFakeIntent completes an on-session fake payment, keeping the result for other instances.
func (d *DevFake) PayFakeIntent(ctx context.Context, id string) (Intent, error) {
	return withIntents(ctx, d, bookingOfIntent(id), func() (Intent, error) { return d.Fake.PayFakeIntent(ctx, id) })
}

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
	if _, err := d.RetrieveIntent(ctx, in.PaymentIntentID); err == nil {
		return d.Fake.Refund(ctx, in)
	}
	return RefundResult{RefundID: "re_dev_" + in.PaymentIntentID, Status: RefundSucceeded}, nil
}

// ConfirmIntent exercises the customer fallback for balances on the fake provider.
func (d *DevFake) ConfirmIntent(ctx context.Context, in ConfirmIntentInput) (Intent, error) {
	return withIntents(ctx, d, bookingOfIntent(in.IntentID), func() (Intent, error) {
		pi, err := d.Fake.RetrieveIntent(ctx, in.IntentID)
		if err != nil {
			return Intent{}, err
		}
		fallback := ""
		if pi.Purpose == PurposeBalance {
			fallback = FakeAuthenticate
		}
		return d.confirmIntent(ctx, in, fallback, false)
	})
}

// ExpireSession is a no-op for DevFake.
func (d *DevFake) ExpireSession(_ context.Context, _ string) error {
	return nil
}
