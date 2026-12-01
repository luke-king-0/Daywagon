package sms

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"
)

// FakeSender captures outbound SMS in memory for tests and supports transient failure injection.
type FakeSender struct {
	mu      sync.Mutex
	sent    []Message
	err     error
	failN   int
	failErr error
}

// NewFake returns an empty FakeSender.
func NewFake() *FakeSender { return &FakeSender{} }

// Send records msg unless configured to fail.
func (f *FakeSender) Send(_ context.Context, msg Message) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failN > 0 {
		f.failN--
		return "", errors.Join(ErrSendNotAccepted, f.failErr)
	}
	if f.err != nil {
		return "", errors.Join(ErrSendNotAccepted, f.err)
	}
	f.sent = append(f.sent, msg)
	return fmt.Sprintf("fake_sms_%d", len(f.sent)), nil
}

// SetErr makes every Send fail with err until cleared with nil.
func (f *FakeSender) SetErr(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.err = err
}

// FailNext makes the next n Send calls fail with err, then succeed again.
func (f *FakeSender) FailNext(n int, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.failN = n
	f.failErr = err
}

// Sent returns a copy of all recorded messages.
func (f *FakeSender) Sent() []Message {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]Message, len(f.sent))
	copy(out, f.sent)
	return out
}

// Last returns the most recently sent message, or ok=false if none.
func (f *FakeSender) Last() (Message, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.sent) == 0 {
		return Message{}, false
	}
	return f.sent[len(f.sent)-1], true
}

// Reset clears recorded messages and errors.
func (f *FakeSender) Reset() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sent = nil
	f.err = nil
	f.failN = 0
	f.failErr = nil
}

// DevSender is a non-production Sender that stores fake SMS in the private Store outbox (TTL DevOutboxTTL)
// for authenticated admin inspection in dev/local. It never logs phone numbers, links, or codes.
type DevSender struct {
	store Store
	now   func() time.Time
}

// NewDevSender wraps store as a private dev-only fake sender.
func NewDevSender(store Store, now func() time.Time) *DevSender {
	if now == nil {
		now = time.Now
	}
	return &DevSender{store: store, now: now}
}

// Send records the fake SMS in the private dev outbox.
func (d *DevSender) Send(ctx context.Context, msg Message) (string, error) {
	if d.store == nil {
		return "", ErrUnavailable
	}
	now := d.now().UTC()
	tok, err := randomToken()
	if err != nil {
		return "", err
	}
	id := fmt.Sprintf("%020d-%s", now.UnixNano(), tok[:12])
	rec := DevRecord{
		ID:        id,
		To:        msg.To,
		Body:      msg.Body,
		Kind:      msg.Kind,
		BookingID: msg.BookingID,
		SentAt:    now.Format(time.RFC3339),
	}
	if err := d.store.RecordDevSMS(ctx, rec, now.Add(DevOutboxTTL)); err != nil {
		return "", err
	}
	return "dev_sms_" + id, nil
}
