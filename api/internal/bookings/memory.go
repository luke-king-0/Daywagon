package bookings

import (
	"context"
	"sync"
	"time"
)

// Memory is an in-memory Store with the same conditional semantics as AWS. Used by tests.
type Memory struct {
	mu       sync.Mutex
	bookings map[string]Booking
	now      func() time.Time
}

// NewMemory returns an empty store.
func NewMemory() *Memory {
	return &Memory{bookings: map[string]Booking{}, now: time.Now}
}

// Create implements Store.
func (m *Memory) Create(_ context.Context, b Booking) (string, error) {
	id, err := newID(defaultRand)
	if err != nil {
		return "", err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	b.ID = id
	b.CreatedAt = m.now().UTC().Format(time.RFC3339)
	b.SessionID = ""
	m.bookings[id] = b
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
	return nil
}

// SetSession implements Store.
func (m *Memory) SetSession(_ context.Context, id, sessionID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	b, ok := m.bookings[id]
	if !ok {
		return ErrNotFound
	}
	b.SessionID = sessionID
	m.bookings[id] = b
	return nil
}
