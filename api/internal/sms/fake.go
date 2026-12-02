package sms

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"math/big"
	"strings"
	"sync"
	"time"
)

// DevOTP simulates the managed send and validate operations without any network calls.
// The only copy of its code is in the private, short-lived fake outbox.
type DevOTP struct {
	store Store
	now   func() time.Time
}

// NewDevOTP keeps local/dev codes in the private fake outbox across Lambda instances.
func NewDevOTP(store Store, now func() time.Time) *DevOTP {
	if now == nil {
		now = time.Now
	}
	return &DevOTP{store: store, now: now}
}

const fakeCodePrefix = "Daywagon test verification code: "

// Start stores a freshly generated fake code under the same opaque reference used by Check.
func (d *DevOTP) Start(ctx context.Context, to, reference string) error {
	value, err := rand.Int(rand.Reader, big.NewInt(1_000_000))
	if err != nil {
		return err
	}
	now := d.now()
	return d.store.RecordDevSMS(ctx, DevRecord{
		ID: reference, To: to, Body: fmt.Sprintf("%s%06d", fakeCodePrefix, value),
		SentAt: now.UTC().Format(time.RFC3339),
	}, now.Add(DevOutboxTTL))
}

// Check matches a submitted test code against the test reference and destination.
func (d *DevOTP) Check(ctx context.Context, to, reference, code string) (bool, error) {
	record, err := d.store.GetDevSMS(ctx, reference, d.now())
	if errors.Is(err, ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	stored, ok := strings.CutPrefix(record.Body, fakeCodePrefix)
	if !ok {
		stored, ok = strings.CutPrefix(record.Body, "ReadyBorrow test verification code: ")
	}
	return ok && equal(to, record.To) && equal(code, stored), nil
}

// FakeOTP wraps a local provider with delivery capture and failure controls for automated tests.
type FakeOTP struct {
	*DevOTP
	mu      sync.Mutex
	sent    []DevRecord
	failN   int
	failErr error
}

// NewFake returns a new independent in-memory OTP provider.
func NewFake() *FakeOTP { return &FakeOTP{DevOTP: NewDevOTP(NewMemory(), nil)} }

// Start sends a fake OTP and captures it for tests.
func (f *FakeOTP) Start(ctx context.Context, to, reference string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failN > 0 {
		f.failN--
		return f.failErr
	}
	if err := f.DevOTP.Start(ctx, to, reference); err != nil {
		return err
	}
	record, err := f.store.GetDevSMS(ctx, reference, f.now())
	if err != nil {
		return err
	}
	f.sent = append(f.sent, record)
	return nil
}

// FailNext makes the next n starts fail before recording any code.
func (f *FakeOTP) FailNext(n int, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.failN, f.failErr = n, err
}

// Sent returns a copy of all fake messages sent by this test provider.
func (f *FakeOTP) Sent() []DevRecord {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]DevRecord(nil), f.sent...)
}

// Last is the most recent test message.
func (f *FakeOTP) Last() (DevRecord, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if n := len(f.sent); n > 0 {
		return f.sent[n-1], true
	}
	return DevRecord{}, false
}
