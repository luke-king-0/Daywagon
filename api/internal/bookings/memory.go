package bookings

import (
	"context"
	"sort"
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
	// tokens maps a booking id to its raw manage token, and manage maps the token hash to its lookup record.
	tokens map[string]memToken
	manage map[string]manageRecord
	now    func() time.Time
}

type memToken struct {
	token  string
	issued time.Time
}

type manageRecord struct {
	bookingID string
	expires   time.Time
}

// NewMemory returns an empty store.
func NewMemory() *Memory {
	return &Memory{bookings: map[string]Booking{}, events: map[string]struct{}{}, claims: map[string]string{}, schedule: map[string]ScheduleItem{}, tokens: map[string]memToken{}, manage: map[string]manageRecord{}, now: time.Now}
}

// SetNow replaces the clock the store uses to stamp bookings and to expire manage tokens. For tests.
func (m *Memory) SetNow(now func() time.Time) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.now = now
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
	m.ensureToken(&b)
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
	if t.From == StatusAwaitingPayment && t.To == StatusConfirmed {
		// Paying the link starts the public manage window anew, as the AWS store does in its transaction.
		if tok, ok := m.tokens[id]; ok {
			tok.issued = m.now()
			m.tokens[id] = tok
		}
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
	m.ensureToken(&b)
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
	sort.Slice(out, func(i, j int) bool { return out[i].PK()+out[i].SK() < out[j].PK()+out[j].SK() })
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
	m.ensureToken(&b)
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

// ensureToken gives b a manage token when its status wants one and it has none, as the AWS store does in its
// transaction. Callers hold the lock.
func (m *Memory) ensureToken(b *Booking) {
	if b.ManageTokenHash != "" || !WantsToken(b.Status, b.CardSaved) {
		return
	}
	token, hash, err := NewManageToken(defaultRand)
	if err != nil {
		return
	}
	b.ManageTokenHash = hash
	m.tokens[b.ID] = memToken{token: token, issued: m.now()}
	m.manage[hash] = manageRecord{bookingID: b.ID, expires: ManageExpiry(*b, m.now())}
}

// ManageToken implements Store.
func (m *Memory) ManageToken(_ context.Context, id string) (string, time.Time, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	t, ok := m.tokens[id]
	if !ok {
		return "", time.Time{}, ErrNotFound
	}
	if rec, ok := m.manage[HashManageToken(t.token)]; ok && !rec.expires.After(m.now()) {
		return "", time.Time{}, ErrNotFound
	}
	return t.token, t.issued, nil
}

// LookupManage implements Store.
func (m *Memory) LookupManage(_ context.Context, hash string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	rec, ok := m.manage[hash]
	if !ok || !rec.expires.After(m.now()) {
		return "", ErrNotFound
	}
	return rec.bookingID, nil
}

// Reschedule implements Store.
func (m *Memory) Reschedule(_ context.Context, id string, r Reschedule) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	b, ok := m.bookings[id]
	if !ok || (b.Status != StatusConfirmed && b.Status != StatusAwaitingPayment) {
		return ErrWrongStatus
	}
	if DatesOf(b.Trip) != r.From {
		return ErrTripChanged
	}
	old := Stops(b)
	b.Trip.DropoffDate, b.Trip.DropoffWindow = r.To.DropoffDate, r.To.DropoffWindow
	b.Trip.PickupDate, b.Trip.PickupWindow = r.To.PickupDate, r.To.PickupWindow
	b.History = append(append([]HistoryEntry(nil), b.History...), r.Entry)
	for _, st := range old {
		delete(m.schedule, st.PK()+"|"+st.SK())
	}
	m.bookings[id] = b
	m.syncSchedule(b)
	if rec, ok := m.manage[b.ManageTokenHash]; ok {
		rec.expires = ManageExpiry(b, m.now())
		m.manage[b.ManageTokenHash] = rec
	}
	return nil
}
