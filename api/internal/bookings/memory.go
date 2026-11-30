package bookings

import (
	"context"
	"sync"
	"time"

	"github.com/luke-king-0/ReadyBorrow/api/internal/calendar"
)

// Memory is an in-memory Store with the same conditional semantics as AWS. Used by tests.
type Memory struct {
	mu       sync.Mutex
	bookings map[string]Booking
	events   map[string]struct{}
	claims   map[string]string       // holdID to bookingID
	schedule map[string]ScheduleItem // pk|sk to item
	now      func() time.Time
}

// NewMemory returns an empty store.
func NewMemory() *Memory {
	return &Memory{bookings: map[string]Booking{}, events: map[string]struct{}{}, claims: map[string]string{}, schedule: map[string]ScheduleItem{}, now: time.Now}
}

// Create implements Store.
func (m *Memory) Create(_ context.Context, b Booking, replaces string) (string, error) {
	id, err := newID(defaultRand)
	if err != nil {
		return "", err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if owner, ok := m.claims[b.HoldID]; ok && owner != replaces {
		return "", ErrHoldClaimed
	}
	m.claims[b.HoldID] = id
	b.ID = id
	b.CreatedAt = m.now().UTC().Format(time.RFC3339)
	b.SessionID, b.CheckoutURL = "", ""
	m.bookings[id] = b
	return id, nil
}

// HoldOwner implements Store.
func (m *Memory) HoldOwner(_ context.Context, holdID string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	id, ok := m.claims[holdID]
	if !ok {
		return "", ErrNotFound
	}
	return id, nil
}

// Get implements Store.
func (m *Memory) Get(_ context.Context, id string) (Booking, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	b, ok := m.bookings[id]
	if !ok {
		return Booking{}, ErrNotFound
	}
	return b, nil
}

// SetStatus implements Store.
func (m *Memory) SetStatus(_ context.Context, id, from, to string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	b, ok := m.bookings[id]
	if !ok || b.Status != from {
		return ErrWrongStatus
	}
	b.Status = to
	m.bookings[id] = b
	m.syncSchedule(b)
	return nil
}

// Apply implements Store.
func (m *Memory) Apply(_ context.Context, id string, t Transition) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	b, ok := m.bookings[id]
	if !ok || b.Status != t.From {
		return ErrWrongStatus
	}
	if t.OnlyIfNoRefund && b.RefundID != "" {
		return ErrRefundRecorded
	}
	b.Status = t.To
	b.History = append(append([]HistoryEntry(nil), b.History...), t.Entry)
	if t.CountsOut != nil {
		c := *t.CountsOut
		b.CountsOut = &c
	}
	if t.CountsReturned != nil {
		c := *t.CountsReturned
		b.CountsReturned = &c
		b.MissingItems = t.MissingItems
	}
	if t.Payment != nil {
		applyPayment(&b, *t.Payment)
	}
	m.bookings[id] = b
	m.syncSchedule(b)
	return nil
}

func applyPayment(b *Booking, p PaymentFields) {
	set := func(dst *string, v string) {
		if v != "" {
			*dst = v
		}
	}
	set(&b.StripeCustomerID, p.StripeCustomerID)
	set(&b.PaymentMethodID, p.PaymentMethodID)
	set(&b.DepositPaymentIntentID, p.DepositPaymentIntentID)
	set(&b.DepositPaidAt, p.DepositPaidAt)
	set(&b.CheckoutURL, p.CheckoutURL)
	set(&b.RefundID, p.RefundID)
	set(&b.RefundedAt, p.RefundedAt)
	set(&b.PaySessionID, p.PaySessionID)
	set(&b.RefundAttempt, p.RefundAttempt)
	set(&b.PayLinkAttempt, p.PayLinkAttempt)
	set(&b.PayLinkExpiresAt, p.PayLinkExpiresAt)
	if p.RefundFailed != nil {
		b.RefundFailed = *p.RefundFailed
	}
}

// SetPayment implements Store.
func (m *Memory) SetPayment(_ context.Context, id string, p PaymentFields) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	b, ok := m.bookings[id]
	if !ok {
		return ErrNotFound
	}
	applyPayment(&b, p)
	m.bookings[id] = b
	return nil
}

// syncSchedule rewrites the booking's schedule items to match its status, as AWS does in its transaction.
func (m *Memory) syncSchedule(b Booking) {
	for _, st := range Stops(b) {
		delete(m.schedule, st.PK()+"|"+st.SK())
	}
	for _, st := range ScheduleItems(b) {
		m.schedule[st.PK()+"|"+st.SK()] = st
	}
}

// Schedule implements Store.
func (m *Memory) Schedule(_ context.Context, from, to calendar.Date) ([]ScheduleItem, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []ScheduleItem
	for _, it := range m.schedule {
		if it.Date >= from && it.Date <= to {
			out = append(out, it)
		}
	}
	return out, nil
}

// SetSession implements Store.
func (m *Memory) SetSession(_ context.Context, id, sessionID, checkoutURL string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	b, ok := m.bookings[id]
	if !ok {
		return ErrNotFound
	}
	b.SessionID = sessionID
	if checkoutURL != "" {
		b.CheckoutURL = checkoutURL
	}
	m.bookings[id] = b
	return nil
}

// MarkCardSaved implements Store.
func (m *Memory) MarkCardSaved(_ context.Context, id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	b, ok := m.bookings[id]
	if !ok {
		return ErrNotFound
	}
	b.CardSaved = true
	m.bookings[id] = b
	m.syncSchedule(b)
	return nil
}

// MarkEvent implements Store.
func (m *Memory) MarkEvent(_ context.Context, eventID string) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.events[eventID]; ok {
		return false, nil
	}
	m.events[eventID] = struct{}{}
	return true, nil
}

// HasEvent implements Store.
func (m *Memory) HasEvent(_ context.Context, eventID string) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	_, ok := m.events[eventID]
	return ok, nil
}
