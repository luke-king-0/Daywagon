package payments

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strings"
	"time"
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
// saved intents loads as nil data and version 0. Every save is conditional on the version it loaded, so concurrent
// transitions (a pay racing a cancel) cannot overwrite each other: a save that lost the race reports saved=false and
// writes nothing, and the caller reloads and decides again.
type IntentStore interface {
	LoadDevIntents(ctx context.Context, bookingID string) (data []byte, version int64, err error)
	SaveDevIntents(ctx context.Context, bookingID string, data []byte, version int64) (saved bool, err error)
}

// maxIntentPasses bounds the load, change and save passes of one transition.
const maxIntentPasses = 5

// ErrIntentsConflict means concurrent writers kept winning the saved intents of a booking, so the change was not
// saved.
var ErrIntentsConflict = errors.New("payments: dev intents changed concurrently")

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

// load overlays the booking's saved intents on the shared in-memory ones and returns the saved version. Only Refund
// uses it, to see an intent before the shared fake refunds it. Intent transitions work on snapshots instead.
func (d *DevFake) load(ctx context.Context, bookingID string) (int64, error) {
	if d.store == nil || bookingID == "" {
		return 0, nil
	}
	saved, version, err := d.loadSaved(ctx, bookingID)
	if err != nil || len(saved) == 0 {
		return version, err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.intents == nil {
		d.intents, d.intentBy = map[string]Intent{}, map[string]fakeIntentReply{}
	}
	for _, pi := range saved {
		d.intents[pi.ID] = pi
	}
	return version, nil
}

func (d *DevFake) loadSaved(ctx context.Context, bookingID string) ([]Intent, int64, error) {
	data, version, err := d.store.LoadDevIntents(ctx, bookingID)
	if err != nil || len(data) == 0 {
		return nil, version, err
	}
	var saved []Intent
	if err := json.Unmarshal(data, &saved); err != nil {
		return nil, 0, err
	}
	return saved, version, nil
}

// snapshot returns a private Fake with the shared fake's settings and a copy of its intents, with the booking's saved
// intents laid over them, and the saved version. An operation changes only this copy, so a concurrent operation on
// the same instance never sees a change that has not won its conditional write. Without a store it is the shared fake.
func (d *DevFake) snapshot(ctx context.Context, bookingID string) (*Fake, int64, error) {
	if d.store == nil || bookingID == "" {
		return &d.Fake, 0, nil
	}
	saved, version, err := d.loadSaved(ctx, bookingID)
	if err != nil {
		return nil, 0, err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	f := &Fake{ChargeErr: d.ChargeErr, clock: d.clock, intents: maps.Clone(d.intents), intentBy: maps.Clone(d.intentBy),
		outcomes: slices.Clone(d.outcomes)}
	if f.intents == nil {
		f.intents, f.intentBy = map[string]Intent{}, map[string]fakeIntentReply{}
	}
	if f.intentBy == nil {
		f.intentBy = map[string]fakeIntentReply{}
	}
	for _, pi := range saved {
		f.intents[pi.ID] = pi
	}
	return f, version, nil
}

// save writes the snapshot's intents of the booking if the saved version is still version, and reports whether it did.
func (d *DevFake) save(ctx context.Context, snap *Fake, bookingID string, version int64) (bool, error) {
	var mine []Intent
	snap.mu.Lock()
	for _, pi := range snap.intents {
		if pi.BookingID == bookingID {
			mine = append(mine, pi)
		}
	}
	snap.mu.Unlock()
	slices.SortFunc(mine, func(a, b Intent) int { return cmp.Compare(a.ID, b.ID) })
	data, err := json.Marshal(mine) //nolint:gosec // dev fake intents with fake client secrets, never a real Stripe value
	if err != nil {
		return false, err
	}
	return d.store.SaveDevIntents(ctx, bookingID, data, version)
}

// commit folds a snapshot whose save won into the shared fake: the booking's intents, the idempotent replies, the
// confirmations made and the queued outcomes consumed (outcomesBefore is how many the snapshot started with).
func (d *DevFake) commit(snap *Fake, bookingID string, outcomesBefore int) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.intents == nil {
		d.intents, d.intentBy = map[string]Intent{}, map[string]fakeIntentReply{}
	}
	if d.intentBy == nil {
		d.intentBy = map[string]fakeIntentReply{}
	}
	for id, pi := range snap.intents {
		if pi.BookingID == bookingID {
			d.intents[id] = pi
		}
	}
	maps.Copy(d.intentBy, snap.intentBy)
	d.confirmations = append(d.confirmations, snap.confirmations...)
	if used := min(outcomesBefore-len(snap.outcomes), len(d.outcomes)); used > 0 {
		d.outcomes = d.outcomes[used:]
	}
}

// withIntents runs op on a snapshot of the booking's saved intents and writes the result back only if the saved
// version has not moved. When another writer saved in between, the snapshot is dropped and op runs again on the newer
// saved state, so the later transition sees the earlier one (a payment of an intent that was cancelled meanwhile
// fails, as on Stripe) instead of overwriting it. The shared in-memory state changes only after the write wins.
func withIntents[T any](ctx context.Context, d *DevFake, bookingID string, op func(f *Fake) (T, error)) (T, error) {
	var zero T
	if d.store == nil || bookingID == "" {
		return op(&d.Fake)
	}
	for range maxIntentPasses {
		snap, version, err := d.snapshot(ctx, bookingID)
		if err != nil {
			return zero, err
		}
		outcomesBefore := len(snap.outcomes)
		out, opErr := op(snap)
		saved, serr := d.save(ctx, snap, bookingID, version)
		switch {
		case serr != nil && opErr == nil:
			return zero, serr
		case serr != nil:
			return out, opErr
		case !saved:
			continue
		}
		d.commit(snap, bookingID, outcomesBefore)
		return out, opErr
	}
	return zero, ErrIntentsConflict
}

// CreateIntent implements Checkout, keeping the intent for other instances.
func (d *DevFake) CreateIntent(ctx context.Context, in IntentInput) (Intent, error) {
	return withIntents(ctx, d, in.BookingID, func(f *Fake) (Intent, error) { return f.CreateIntent(ctx, in) })
}

// RetrieveIntent implements Checkout, reading what other instances saved.
func (d *DevFake) RetrieveIntent(ctx context.Context, id string) (Intent, error) {
	snap, _, err := d.snapshot(ctx, bookingOfIntent(id))
	if err != nil {
		return Intent{}, err
	}
	return snap.RetrieveIntent(ctx, id)
}

// ListIntents implements Checkout, reading what other instances saved.
func (d *DevFake) ListIntents(ctx context.Context, customer string) ([]Intent, error) {
	snap, _, err := d.snapshot(ctx, bookingOfCustomer(customer))
	if err != nil {
		return nil, err
	}
	return snap.ListIntents(ctx, customer)
}

// CancelIntent implements Checkout, keeping the result for other instances.
func (d *DevFake) CancelIntent(ctx context.Context, id string) (Intent, error) {
	return withIntents(ctx, d, bookingOfIntent(id), func(f *Fake) (Intent, error) { return f.CancelIntent(ctx, id) })
}

// PayFakeIntent completes an on-session fake payment, keeping the result for other instances.
func (d *DevFake) PayFakeIntent(ctx context.Context, id string) (Intent, error) {
	return withIntents(ctx, d, bookingOfIntent(id), func(f *Fake) (Intent, error) { return f.PayFakeIntent(ctx, id) })
}

// CreateSession returns a dev session whose URL sends the customer directly to SuccessURL.
func (d *DevFake) CreateSession(_ context.Context, in SessionInput) (Session, error) {
	return Session{ID: "cs_dev_" + in.BookingID, URL: in.SuccessURL}, nil
}

// RetrieveSession reports a dev session as complete: the dev flow confirms the booking inline, so the customer
// never has an open page.
func (d *DevFake) RetrieveSession(_ context.Context, sessionID string) (Session, error) {
	return Session{ID: sessionID, Status: SessionComplete, PaymentStatus: "paid"}, nil
}

// ListSessions reports no open sessions: a dev session is complete the moment it is made.
func (d *DevFake) ListSessions(_ context.Context, _ time.Time) ([]Session, error) { return nil, nil }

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
		// The shared fake refunds against the intent's saved state, so lay it over the shared one first.
		if _, err := d.load(ctx, bookingOfIntent(in.PaymentIntentID)); err != nil {
			return RefundResult{}, err
		}
		return d.Fake.Refund(ctx, in)
	}
	return RefundResult{RefundID: "re_dev_" + in.PaymentIntentID, Status: RefundSucceeded}, nil
}

// ConfirmIntent exercises the customer fallback for balances on the fake provider.
func (d *DevFake) ConfirmIntent(ctx context.Context, in ConfirmIntentInput) (Intent, error) {
	return withIntents(ctx, d, bookingOfIntent(in.IntentID), func(f *Fake) (Intent, error) {
		pi, err := f.RetrieveIntent(ctx, in.IntentID)
		if err != nil {
			return Intent{}, err
		}
		fallback := ""
		if pi.Purpose == PurposeBalance {
			fallback = FakeAuthenticate
		}
		return f.confirmIntent(ctx, in, fallback, false)
	})
}

// ExpireSession is a no-op for DevFake.
func (d *DevFake) ExpireSession(_ context.Context, _ string) error {
	return nil
}
