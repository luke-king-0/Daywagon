package payments

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"strings"
	"sync"
	"time"
)

// Fake is an in-memory Checkout for other packages' tests. Set the exported fields before use. A zero Fake
// creates sessions with id "cs_fake_<BookingID>" and parses every payload to ParseEvent.
type Fake struct {
	// CreateErr, when set, is returned by CreateSession.
	CreateErr error
	// LoseCreateReply makes CreateSession create the session (recorded by its idempotency key) and still return an
	// ambiguous error, like a Stripe timeout after the session exists. A retry with the same key returns that session.
	LoseCreateReply bool
	// CreateErrDefaultKey fails CreateSession for a booking's default idempotency key ("checkout-<BookingID>"), like
	// Stripe replaying a cached 5xx under that key. Any other key works.
	CreateErrDefaultKey error
	// LoseReplyErr is the error a lost create reply returns. Nil means a plain timeout. Set it to a *stripe.Error with a
	// 5xx status to model Stripe's indeterminate 500: the session exists, and the caller never got its id.
	LoseReplyErr error
	// ListErr is returned by ListSessions.
	ListErr error
	// RetrieveErr is returned by RetrieveSession.
	RetrieveErr error
	// ParseEvent and ParseErr are the result of Parse. A nil ParseErr with a zero ParseEvent is a zero Event.
	ParseEvent Event
	ParseErr   error
	// ChargeErr, RefundErr, SetupPMErr, IntentPMErr and ExpireErr are returned by ChargeOffSession, Refund,
	// SetupPaymentMethod, IntentPaymentMethod and ExpireSession. Set ChargeErr to ErrAuthenticationRequired or
	// ErrCardDeclined to test the charge fallbacks, and clear it to test a retry.
	ChargeErr, RefundErr, SetupPMErr, IntentPMErr, ExpireErr error

	mu              sync.Mutex
	clock           time.Time
	outcomes        []string
	confirmations   []ConfirmIntentInput
	intents         map[string]Intent
	intentBy        map[string]fakeIntentReply
	refundAt        map[string]time.Time
	intentRefunds   map[string][]RefundResult
	loseRefundReply bool
	charges         []ChargeInput
	refunds         []RefundInput
	chargeBy        map[string]Charge       // by idempotency key, like Stripe's replay of a first result
	refundBy        map[string]RefundResult // by idempotency key
	refundedPI      map[string]bool         // PaymentIntents with a refund the fake created
	expired         []string
	sessionStatus   map[string]string
	retrieved       []string
	inputs          []SessionInput
	sessionBy       map[string]Session // by idempotency key, like Stripe's replay of a first result
	made            []madeSession      // every session ever created, in order
	payloads        [][]byte
	sigs            []string
}

var _ Checkout = (*Fake)(nil)

// madeSession is a session the fake created: what ListSessions reports.
type madeSession struct {
	Session
	mode, key string
}

// CreateSession records the input and returns a fake session.
func (f *Fake) CreateSession(_ context.Context, in SessionInput) (Session, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.inputs = append(f.inputs, in)
	if f.CreateErr != nil {
		return Session{}, f.CreateErr
	}
	key := in.IdempotencyKey
	if key == "" {
		key = "checkout-" + in.BookingID
	}
	if f.CreateErrDefaultKey != nil && key == "checkout-"+in.BookingID {
		return Session{}, f.CreateErrDefaultKey
	}
	sess, ok := f.sessionBy[key]
	if !ok {
		id := "cs_fake_" + in.BookingID
		// A rotated key ("checkout-<booking>-<n>") makes a different session, as on Stripe. Every other key keeps the
		// booking's one fake id.
		if suffix, ok := strings.CutPrefix(key, "checkout-"+in.BookingID+"-"); ok {
			id += "-" + suffix
		}
		sess = Session{ID: id, URL: "https://checkout.example.test/" + id}
		if f.sessionBy == nil {
			f.sessionBy = map[string]Session{}
		}
		f.sessionBy[key] = sess
		listed := sess
		listed.BookingID, listed.Mode, listed.Created = in.BookingID, string(in.Mode), time.Now().UTC()
		f.made = append(f.made, madeSession{Session: listed, mode: string(in.Mode), key: key})
	}
	if f.LoseCreateReply {
		if f.LoseReplyErr != nil {
			return Session{}, f.LoseReplyErr
		}
		return Session{}, errors.New("payments: stripe timeout")
	}
	return sess, nil
}

// ListSessions lists every session the fake made at or after createdFrom, with the status SetSessionStatus gave it
// (open by default), or ListErr.
func (f *Fake) ListSessions(_ context.Context, createdFrom time.Time) ([]Session, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.ListErr != nil {
		return nil, f.ListErr
	}
	var out []Session
	for _, m := range f.made {
		if m.Created.Before(createdFrom) {
			continue
		}
		sess := m.Session
		sess.Status = f.sessionStatus[sess.ID]
		if sess.Status == "" {
			sess.Status = SessionOpen
		}
		if sess.Status == SessionComplete {
			sess.PaymentStatus = "paid"
			sess.PaymentIntentID = "pi_" + sess.ID
		}
		out = append(out, sess)
	}
	return out, nil
}

// OpenSessions returns the ids of the booking's sessions that are still open, so a test can assert that never more
// than one is payable.
func (f *Fake) OpenSessions(bookingID string) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, m := range f.made {
		if m.BookingID == bookingID && (f.sessionStatus[m.ID] == "" || f.sessionStatus[m.ID] == SessionOpen) {
			out = append(out, m.ID)
		}
	}
	return out
}

// SetSessionStatus sets the status RetrieveSession reports for a session (open when never set).
func (f *Fake) SetSessionStatus(id, status string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.sessionStatus == nil {
		f.sessionStatus = map[string]string{}
	}
	f.sessionStatus[id] = status
}

// RetrieveSession returns the session's configured state, open by default, or RetrieveErr.
func (f *Fake) RetrieveSession(_ context.Context, sessionID string) (Session, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.retrieved = append(f.retrieved, sessionID)
	if f.RetrieveErr != nil {
		return Session{}, f.RetrieveErr
	}
	st := f.sessionStatus[sessionID]
	if st == "" {
		st = SessionOpen
	}
	sess := Session{ID: sessionID, URL: "https://checkout.example.test/" + sessionID, Status: st}
	if st == SessionComplete {
		sess.PaymentStatus = "paid"
	}
	return sess, nil
}

// RetrievedSessions returns the session ids RetrieveSession received, in order.
func (f *Fake) RetrievedSessions() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.retrieved...)
}

// SessionsCreated returns how many distinct sessions exist, one per idempotency key.
func (f *Fake) SessionsCreated() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.sessionBy)
}

// Parse records the call and returns the configured result.
func (f *Fake) Parse(payload []byte, sigHeader string) (Event, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.payloads = append(f.payloads, payload)
	f.sigs = append(f.sigs, sigHeader)
	return f.ParseEvent, f.ParseErr
}

// Inputs returns the SessionInputs received, in order.
func (f *Fake) Inputs() []SessionInput {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]SessionInput(nil), f.inputs...)
}

// ParseCalls returns how many times Parse was called.
func (f *Fake) ParseCalls() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.payloads)
}

// SetupPaymentMethod returns "pm_fake_<setupIntentID>" unless SetupPMErr is set.
func (f *Fake) SetupPaymentMethod(_ context.Context, setupIntentID string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.SetupPMErr != nil {
		return "", f.SetupPMErr
	}
	return "pm_fake_" + setupIntentID, nil
}

// ChargeOffSession records the input. Like Stripe, a repeated idempotency key returns the first success. It returns
// ChargeErr when set, and otherwise a charge with id "pi_fake_<BookingID>".
func (f *Fake) ChargeOffSession(_ context.Context, in ChargeInput) (Charge, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.charges = append(f.charges, in)
	if c, ok := f.chargeBy[in.IdempotencyKey]; ok {
		return c, nil
	}
	if f.ChargeErr != nil {
		return Charge{}, f.ChargeErr
	}
	c := Charge{PaymentIntentID: "pi_fake_" + in.BookingID}
	if f.chargeBy == nil {
		f.chargeBy = map[string]Charge{}
	}
	f.chargeBy[in.IdempotencyKey] = c
	return c, nil
}

// Refund records the input. A repeated idempotency key returns the first success. It returns RefundErr when set, and
// otherwise a refund with id "re_fake_<PaymentIntentID>".
func (f *Fake) Refund(_ context.Context, in RefundInput) (RefundResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.refunds = append(f.refunds, in)
	if r, ok := f.refundBy[in.IdempotencyKey]; ok {
		return r, nil
	}
	if f.RefundErr != nil {
		return RefundResult{}, f.RefundErr
	}
	r := RefundResult{RefundID: "re_fake_" + in.PaymentIntentID, Status: RefundSucceeded, AmountCents: in.AmountCents}
	if pi, ok := f.intents[in.PaymentIntentID]; ok {
		var refunded int64
		for _, refund := range f.intentRefunds[pi.ID] {
			refunded += refund.AmountCents
		}
		if r.AmountCents == 0 {
			r.AmountCents = pi.ReceivedCents - refunded
		}
		if pi.Status != IntentSucceeded || r.AmountCents <= 0 || r.AmountCents+refunded > pi.ReceivedCents {
			return RefundResult{}, errors.New("payments: fake intent has no refundable balance")
		}
		if f.intentRefunds == nil {
			f.intentRefunds = map[string][]RefundResult{}
		}
		if refunded > 0 {
			r.RefundID += "_" + fmt.Sprint(len(f.intentRefunds[pi.ID])+1)
		}
		f.intentRefunds[pi.ID] = append(f.intentRefunds[pi.ID], r)
	}
	if f.refundBy == nil {
		f.refundBy, f.refundAt = map[string]RefundResult{}, map[string]time.Time{}
	}
	f.refundBy[in.IdempotencyKey], f.refundAt[in.IdempotencyKey] = r, f.clock
	if f.refundedPI == nil {
		f.refundedPI = map[string]bool{}
	}
	f.refundedPI[in.PaymentIntentID] = true
	if f.loseRefundReply {
		f.loseRefundReply = false
		return RefundResult{}, context.DeadlineExceeded
	}
	return r, nil
}

// Charges returns the ChargeInputs received, in order, including replays.
func (f *Fake) Charges() []ChargeInput {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]ChargeInput(nil), f.charges...)
}

// Refunds returns the RefundInputs received, in order, including replays.
func (f *Fake) Refunds() []RefundInput {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]RefundInput(nil), f.refunds...)
}

// RefundedIntents returns the PaymentIntent ids the fake created a refund for, even when the reply was lost.
func (f *Fake) RefundedIntents() map[string]bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return maps.Clone(f.refundedPI)
}

// CreatedRefunds returns how many distinct refunds exist (replays of a key count once).
func (f *Fake) CreatedRefunds() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.refundBy)
}

// IntentPaymentMethod returns "pm_fake_<paymentIntentID>" unless IntentPMErr is set.
func (f *Fake) IntentPaymentMethod(_ context.Context, paymentIntentID string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.IntentPMErr != nil {
		return "", f.IntentPMErr
	}
	return "pm_fake_" + paymentIntentID, nil
}

// ExpireSession records the session id and returns ExpireErr.
func (f *Fake) ExpireSession(_ context.Context, sessionID string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.expired = append(f.expired, sessionID)
	if f.ExpireErr != nil {
		return f.ExpireErr
	}
	// Like Stripe, only an open session can be expired.
	if st := f.sessionStatus[sessionID]; st == SessionComplete {
		return errors.New("payments: session is complete")
	}
	if f.sessionStatus == nil {
		f.sessionStatus = map[string]string{}
	}
	f.sessionStatus[sessionID] = SessionExpired
	return nil
}

// ExpiredSessions returns the session ids ExpireSession received, in order.
func (f *Fake) ExpiredSessions() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.expired...)
}

// CreatedCharges returns how many distinct charges exist (replays of a key count once).
func (f *Fake) CreatedCharges() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := len(f.chargeBy)
	for _, pi := range f.intents {
		if pi.Status == IntentSucceeded {
			n++
		}
	}
	return n
}
