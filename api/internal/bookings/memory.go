package bookings

import (
	"context"
	"errors"
	"sort"
	"sync"
	"time"

	"github.com/luke-king-0/Daywagon/api/internal/calendar"
	"github.com/luke-king-0/Daywagon/api/internal/stock"
)

// Memory is an in-memory Store with the same conditional semantics as AWS. Used by tests. With a stock.Memory it claims
// and moves the real hold through that store's own transaction conditions; without one it keeps a plain claim map.
type Memory struct {
	mu            sync.Mutex
	bookings      map[string]Booking
	events        map[string]struct{}
	claims        map[string]string // holdID to bookingID, only without a stock store
	schedule      map[StopKey]ScheduleItem
	confirmations map[string]memoryConfirmation
	stock         *stock.Memory
	now           func() time.Time
}

// NewMemory returns an empty store with no stock store.
func NewMemory() *Memory {
	return &Memory{bookings: map[string]Booking{}, events: map[string]struct{}{}, claims: map[string]string{}, schedule: map[StopKey]ScheduleItem{}, confirmations: map[string]memoryConfirmation{}, now: time.Now}
}

// NewMemoryWithStock returns an empty store whose claims and reschedules run against the stock store's holds.
func NewMemoryWithStock(s *stock.Memory) *Memory {
	m := NewMemory()
	m.stock = s
	return m
}

// SetNow replaces the clock the store uses to stamp bookings and to expire manage tokens. For tests.
func (m *Memory) SetNow(now func() time.Time) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.now = now
}

// Create implements Store.
func (m *Memory) Create(ctx context.Context, b Booking, replaces string) (string, error) {
	id, err := newID(defaultRand)
	if err != nil {
		return "", err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	b.ID = id
	b.Trip.SelfPickup = b.SelfPickup
	b.Trip.SelfReturn = b.SelfReturn
	b.CreatedAt = m.now().UTC().Format(time.RFC3339)
	b.SessionID, b.CheckoutURL = "", ""
	b.Revision, b.StopKeys, b.OperationID = 0, nil, id
	b.ManageTokenHash, b.manageToken, b.ManageIssuedAt, b.ManageExpiresAt = "", "", time.Time{}, time.Time{}
	store := func() error {
		if replaces != "" {
			if prev, ok := m.bookings[replaces]; !ok || prev.Status != StatusFailed {
				return ErrHoldClaimed
			}
		}
		m.bookings[id] = b
		return nil
	}
	if m.stock == nil {
		if owner, ok := m.claims[b.HoldID]; ok != (replaces != "") || (ok && owner != replaces) {
			return "", ErrHoldClaimed
		}
		if err := store(); err != nil {
			return "", err
		}
		m.claims[b.HoldID] = id
		return id, nil
	}
	switch err := m.stock.ClaimForBooking(ctx, b.HoldID, replaces, id, store); {
	case errors.Is(err, stock.ErrNotPending):
		return "", ErrHoldNotPending
	case errors.Is(err, stock.ErrOwnerChanged):
		return "", ErrHoldClaimed
	case err != nil:
		return "", err
	}
	return id, nil
}

// HoldOwner implements Store.
func (m *Memory) HoldOwner(ctx context.Context, holdID string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.stock != nil {
		h, err := m.stock.Get(ctx, holdID)
		if errors.Is(err, stock.ErrNotFound) || (err == nil && h.BookingID == "") {
			return "", ErrNotFound
		}
		return h.BookingID, err
	}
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

// put stores the next state of a booking: it moves the stop rows exactly as AWS does (deletes of old-only keys, puts of
// the current stops), records the keys and bumps the revision. Callers hold the lock.
func (m *Memory) put(prev, next Booking) {
	sched := ScheduleItems(next)
	fresh := map[StopKey]bool{}
	for _, k := range StopKeys(sched) {
		fresh[k] = true
	}
	for _, k := range prev.StopKeys {
		if !fresh[k] {
			delete(m.schedule, k)
		}
	}
	for _, s := range sched {
		m.schedule[StopKey{s.PK(), s.SK()}] = s
	}
	if clearHandoffReminder(prev, next) {
		next.HandoffReminder = false
	}
	next.StopKeys = StopKeys(sched)
	next.Revision = prev.Revision + 1
	if shouldQueueConfirmation(prev, next) {
		next.confirmationQueued = true
		m.confirmations[next.ID] = memoryConfirmation{snapshot: confirmationSnapshot(next), due: m.now()}
	}
	m.bookings[next.ID] = next
}

// SetStatus implements Store.
func (m *Memory) SetStatus(_ context.Context, id, from, to string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	b, ok := m.bookings[id]
	if !ok || b.Status != from {
		return ErrWrongStatus
	}
	next := b
	next.Status = to
	initBalance(&next)
	m.ensureToken(&next)
	m.put(b, next)
	return nil
}

// initBalance gives a booking that was just confirmed its balance status, once.
func initBalance(b *Booking) {
	if b.Status == StatusConfirmed && b.BalanceStatus == "" {
		b.BalanceStatus = InitialBalanceStatus(*b)
		if b.BalanceStatus == BalanceDue {
			b.MoneyCheckedAt = string(b.Trip.DropoffDate)
		}
	}
}

// Apply implements Store.
func (m *Memory) Apply(_ context.Context, id string, t Transition) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	b, ok := m.bookings[id]
	if !ok || b.Status != t.From {
		return ErrWrongStatus
	}
	if err := checkTransition(b, t); err != nil {
		return err
	}
	if t.OnlyIfNoRefund && b.DepositRefundID != "" {
		return ErrRefundRecorded
	}
	if depositTaken(b, t) {
		return ErrDepositRecorded
	}
	next := b
	if t.From == StatusAwaitingPayment && t.To == StatusConfirmed && b.ManageTokenHash != "" {
		// Paying the link starts the public manage window anew, as the AWS store does in its update.
		next.ManageIssuedAt = m.now()
	}
	next.Status = t.To
	next.History = append(append([]HistoryEntry(nil), b.History...), t.Entry)
	if t.CountsOut != nil {
		c := t.CountsOut.Clone()
		next.CountsOut = &c
	}
	if t.CountsReturned != nil {
		c := t.CountsReturned.Clone()
		next.CountsReturned = &c
		next.MissingItems = t.MissingItems
	}
	if t.Payment != nil {
		applyPayment(&next, *t.Payment)
	}
	if t.To == StatusCancelled && cancelUnpinnedExtras(&next) {
		next.MoneyVersion++
	}
	initBalance(&next)
	m.ensureToken(&next)
	m.put(b, next)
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
	set(&b.DepositRefundID, p.DepositRefundID)
	set(&b.DepositRefundedAt, p.DepositRefundedAt)
	set(&b.PaySessionID, p.PaySessionID)
	set(&b.DepositRefundAttempt, p.DepositRefundAttempt)
	set(&b.PayLinkAttempt, p.PayLinkAttempt)
	set(&b.PayLinkExpiresAt, p.PayLinkExpiresAt)
	set(&b.BalanceRefundStatus, p.BalanceRefundStatus)
	if p.CheckoutKeysBurned > 0 {
		b.CheckoutKeysBurned = p.CheckoutKeysBurned
	}
	if p.DepositRefundFailed != nil {
		b.DepositRefundFailed = *p.DepositRefundFailed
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
	if b.CardSaved {
		return nil
	}
	next := b
	next.CardSaved = true
	m.ensureToken(&next)
	m.put(b, next)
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

// ensureToken gives b a manage token when its status wants one and it has none, as the AWS store does in its update.
// Callers hold the lock.
func (m *Memory) ensureToken(b *Booking) {
	if b.ManageTokenHash != "" || !WantsToken(b.Status, b.CardSaved) {
		return
	}
	token, hash, err := NewManageToken(defaultRand, b.ID)
	if err != nil {
		return
	}
	b.ManageTokenHash, b.manageToken = hash, token
	b.ManageIssuedAt, b.ManageExpiresAt = m.now(), ManageExpiry(*b, m.now())
}

// ManageToken implements Store.
func (m *Memory) ManageToken(_ context.Context, id string) (string, time.Time, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	b, ok := m.bookings[id]
	if !ok || b.manageToken == "" || !b.ManageExpiresAt.After(m.now()) {
		return "", time.Time{}, ErrNotFound
	}
	return b.manageToken, b.ManageIssuedAt, nil
}

// ListByPhone implements Store, returning matching bookings newest first.
func (m *Memory) ListByPhone(_ context.Context, phoneHash string) ([]Booking, error) {
	if phoneHash == "" {
		return nil, nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []Booking
	for _, b := range m.bookings {
		if HashPhone(b.Contact.Phone) == phoneHash {
			out = append(out, b)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].CreatedAt != out[j].CreatedAt {
			return out[i].CreatedAt > out[j].CreatedAt
		}
		return out[i].ID > out[j].ID
	})
	if len(out) > phoneLookupMax {
		out = out[:phoneLookupMax]
	}
	return out, nil
}

// Reschedule implements Store. With a stock store the hold moves through its own commit, and the booking and stops
// change in the callback it runs under the stock lock, so both land or neither does.
func (m *Memory) Reschedule(ctx context.Context, id string, r Reschedule) error {
	op, err := newID(defaultRand)
	if err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for pass := 0; pass < reschedulePasses; pass++ {
		b, ok := m.bookings[id]
		if !ok || (b.Status != StatusConfirmed && b.Status != StatusAwaitingPayment) {
			return ErrWrongStatus
		}
		if DatesOf(b.Trip) != r.From {
			return ErrTripChanged
		}
		next := b
		next.Trip.PartyDate = r.To.PartyDate
		next.Trip.DropoffDate, next.Trip.DropoffWindow = r.To.DropoffDate, r.To.DropoffWindow
		next.Trip.PickupDate, next.Trip.PickupWindow = r.To.PickupDate, r.To.PickupWindow
		next.History = append(append([]HistoryEntry(nil), b.History...), r.Entry)
		next.OperationID = op
		if b.ManageTokenHash != "" {
			next.ManageExpiresAt = ManageExpiry(next, m.now())
		}
		apply := func() error { m.put(b, next); return nil }
		if m.stock == nil {
			return apply()
		}
		items, err := m.stock.BuildReschedule(ctx, b.HoldID, id, op, b.Trip, next.Trip, r.Days)
		if err == nil {
			err = m.stock.CommitReschedule(ctx, items, apply)
		}
		if !errors.Is(err, stock.ErrConflict) {
			return err
		}
	}
	return stock.ErrConflict
}
