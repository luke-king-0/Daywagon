package bookings

import (
	"cmp"
	"context"
	"slices"
	"time"
)

type memoryConfirmation struct {
	snapshot ConfirmationSnapshot
	due      time.Time
	attempt  int
	sending  bool
	result   ConfirmationResult
}

// DueConfirmations implements ConfirmationStore.
func (m *Memory) DueConfirmations(_ context.Context, at time.Time, limit int32) ([]ConfirmationDue, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if limit < 1 {
		return nil, nil
	}
	var jobs []ConfirmationDue
	for id, q := range m.confirmations {
		if !q.due.IsZero() && !q.due.After(at) {
			jobs = append(jobs, ConfirmationDue{BookingID: id, Attempt: q.attempt, Sending: q.sending})
		}
	}
	slices.SortFunc(jobs, func(a, b ConfirmationDue) int {
		return cmp.Compare(a.BookingID, b.BookingID)
	})
	return jobs[:min(int(limit), len(jobs))], nil
}

// ClaimConfirmation implements ConfirmationStore.
func (m *Memory) ClaimConfirmation(_ context.Context, due ConfirmationDue, at, recoverAt time.Time) (ConfirmationSnapshot, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	q, ok := m.confirmations[due.BookingID]
	if !ok || q.sending || q.due.IsZero() || q.due.After(at) || q.attempt != due.Attempt {
		return ConfirmationSnapshot{}, false, nil
	}
	q.sending, q.due, q.attempt = true, recoverAt, q.attempt+1
	m.confirmations[due.BookingID] = q
	return confirmationSnapshot(q.snapshot.Booking()), true, nil
}

// FinishConfirmation implements ConfirmationStore.
func (m *Memory) FinishConfirmation(_ context.Context, id string, attempt int, _ time.Time, result ConfirmationResult) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	q, ok := m.confirmations[id]
	if !ok || !q.sending || q.attempt != attempt {
		return false, nil
	}
	q.sending, q.due = false, time.Time{}
	if result.State == ConfirmationPending {
		q.due = result.RetryAt
	}
	if result.Capture != nil {
		captured := *result.Capture
		result.Capture = &captured
	}
	q.result = result
	m.confirmations[id] = q
	return true, nil
}

// ConfirmationResult reads the in-memory delivery record for tests.
func (m *Memory) ConfirmationResult(id string) ConfirmationResult {
	m.mu.Lock()
	defer m.mu.Unlock()
	result := m.confirmations[id].result
	if result.Capture != nil {
		captured := *result.Capture
		result.Capture = &captured
	}
	return result
}

var _ ConfirmationStore = (*Memory)(nil)
