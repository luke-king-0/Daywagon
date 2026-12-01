package payments

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"time"
)

// Outcomes the fake provider can simulate during confirmation.
const (
	FakeDecline      = "decline"
	FakeAuthenticate = "authenticate"
	FakeTimeout      = "timeout"
	FakeLostResponse = "lost_response"
	FakeProcessing   = "processing"
)

var errFakeTerminal = errors.New("payments: fake intent cannot change state")

type fakeIntentReply struct {
	Intent
	err error
	at  time.Time
}

// QueueIntentOutcomes controls future confirmations in the order accepted by the provider.
func (f *Fake) QueueIntentOutcomes(outcomes ...string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.outcomes = append(f.outcomes, outcomes...)
}

// Advance expires idempotency results after Stripe's minimum retention time.
func (f *Fake) Advance(d time.Duration) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.clock = f.clock.Add(d)
	for key, result := range f.intentBy {
		if f.clock.Sub(result.at) >= 24*time.Hour {
			delete(f.intentBy, key)
		}
	}
	for key, at := range f.refundAt {
		if f.clock.Sub(at) >= 24*time.Hour {
			delete(f.refundAt, key)
			delete(f.refundBy, key)
		}
	}
}

// CreateIntent implements Checkout.
func (f *Fake) CreateIntent(ctx context.Context, in IntentInput) (Intent, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return Intent{}, err
	}
	if r, ok := f.intentBy[in.IdempotencyKey]; ok {
		return r.Intent, r.err
	}
	if in.AmountCents <= 0 || in.CustomerID == "" || in.IdempotencyKey == "" {
		return Intent{}, errors.New("payments: fake intent needs an amount, customer and key")
	}
	if f.intents == nil {
		f.intents, f.intentBy = map[string]Intent{}, map[string]fakeIntentReply{}
	}
	id := fmt.Sprintf("pi_fake_%s_%d", in.BookingID, len(f.intents)+1)
	p := Intent{ID: id, ClientSecret: id + "_secret_fake", Status: IntentNeedsMethod, BookingID: in.BookingID,
		CustomerID: in.CustomerID, AmountCents: in.AmountCents, Purpose: in.Purpose, SubmissionID: in.SubmissionID, Currency: currency}
	if in.PaymentMethodID != "" {
		p.Status = IntentNeedsConfirm
	}
	f.intents[id] = p
	f.intentBy[in.IdempotencyKey] = fakeIntentReply{Intent: p, at: f.clock}
	return p, nil
}

// RetrieveIntent implements Checkout.
func (f *Fake) RetrieveIntent(ctx context.Context, id string) (Intent, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return Intent{}, err
	}
	p, ok := f.intents[id]
	if !ok {
		return Intent{}, errors.New("payments: fake intent not found")
	}
	return p, nil
}

// ListIntents implements Checkout.
func (f *Fake) ListIntents(ctx context.Context, customer string) ([]Intent, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var found []Intent
	for _, pi := range f.intents {
		if pi.CustomerID == customer {
			found = append(found, pi)
		}
	}
	slices.SortFunc(found, func(a, b Intent) int {
		return cmp.Compare(a.ID, b.ID)
	})
	return found, nil
}

// Confirmations returns the off-session requests, including idempotent retries.
func (f *Fake) Confirmations() []ConfirmIntentInput {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.confirmations)
}

// ConfirmIntent implements Checkout.
func (f *Fake) ConfirmIntent(ctx context.Context, in ConfirmIntentInput) (Intent, error) {
	return f.confirmIntent(ctx, in, "", false)
}

// PayFakeIntent completes an on-session fake payment, including authentication.
func (f *Fake) PayFakeIntent(ctx context.Context, id string) (Intent, error) {
	return f.confirmIntent(ctx, ConfirmIntentInput{IntentID: id}, "", true)
}

func (f *Fake) confirmIntent(ctx context.Context, in ConfirmIntentInput, fallback string, onSession bool) (Intent, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !onSession {
		f.confirmations = append(f.confirmations, in)
	}
	if err := ctx.Err(); err != nil {
		return Intent{}, err
	}
	if r, ok := f.intentBy[in.IdempotencyKey]; ok {
		return r.Intent, r.err
	}
	p, ok := f.intents[in.IntentID]
	if !ok || (p.Status != IntentNeedsMethod && p.Status != IntentNeedsConfirm && (!onSession || p.Status != IntentNeedsAction)) {
		return Intent{}, errFakeTerminal
	}
	if !onSession && (in.IdempotencyKey == "" || in.PaymentMethodID == "") {
		return Intent{}, errors.New("payments: fake off-session confirm needs a method and key")
	}
	outcome := fallback
	if len(f.outcomes) > 0 && !onSession {
		outcome, f.outcomes = f.outcomes[0], f.outcomes[1:]
	} else if !onSession {
		switch {
		case errors.Is(f.ChargeErr, ErrAuthenticationRequired):
			outcome = FakeAuthenticate
		case errors.Is(f.ChargeErr, ErrCardDeclined):
			outcome = FakeDecline
		case f.ChargeErr != nil:
			return Intent{}, f.ChargeErr
		}
	}
	var err error
	switch outcome {
	case FakeTimeout:
		return Intent{}, context.DeadlineExceeded
	case FakeDecline:
		p.Status, p.ErrorKind, err = IntentNeedsMethod, "card_declined", ErrCardDeclined
	case FakeAuthenticate:
		p.Status, p.ErrorKind, err = IntentNeedsAction, "authentication_required", ErrAuthenticationRequired
	case FakeProcessing:
		p.Status, p.ErrorKind = IntentProcessing, ""
	default:
		p.Status, p.ErrorKind, p.ReceivedCents = IntentSucceeded, "", p.AmountCents
		if outcome == FakeLostResponse {
			err = context.DeadlineExceeded
		}
	}
	f.intents[p.ID] = p
	reply := p
	if err != nil {
		reply = Intent{}
	}
	if in.IdempotencyKey != "" {
		f.intentBy[in.IdempotencyKey] = fakeIntentReply{Intent: reply, err: err, at: f.clock}
	}
	return reply, err
}

// FinishFakeProcessing settles an asynchronous provider operation.
func (f *Fake) FinishFakeProcessing(id string, success bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	p := f.intents[id]
	if p.Status != IntentProcessing {
		return
	}
	if success {
		p.Status, p.ReceivedCents = IntentSucceeded, p.AmountCents
	} else {
		p.Status, p.ErrorKind = IntentNeedsMethod, "card_declined"
	}
	f.intents[id] = p
}

// CancelIntent implements Checkout.
func (f *Fake) CancelIntent(ctx context.Context, id string) (Intent, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return Intent{}, err
	}
	p, ok := f.intents[id]
	if !ok || p.Status == IntentSucceeded || p.Status == IntentProcessing {
		return Intent{}, errFakeTerminal
	}
	p.Status, p.ErrorKind = IntentCanceled, ""
	f.intents[id] = p
	return p, nil
}

// ListRefunds implements Checkout.
func (f *Fake) ListRefunds(ctx context.Context, intentID string) ([]RefundResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.intentRefunds[intentID]), ctx.Err()
}

// LoseNextRefundResponse commits the refund before simulating a network timeout.
func (f *Fake) LoseNextRefundResponse() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.loseRefundReply = true
}
