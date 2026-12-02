package bookings

import (
	"context"
	"maps"
	"slices"
	"time"

	"github.com/luke-king-0/Daywagon/api/internal/pricing"
	"github.com/luke-king-0/Daywagon/api/internal/stock"
)

// ConfirmationSnapshot keeps what the receipt will say as of the paid transition, not the
// current trip after a reschedule. It carries no phone, customer notes, or access token.
type ConfirmationSnapshot struct {
	ID, Product                           string
	Items                                 map[string]int
	Trip                                  stock.Trip
	SelfPickup, SelfReturn                bool
	Handoff                               *Handoff
	DropoffLabel, PickupLabel             string
	AddOns                                pricing.AddOns
	Name, Email                           string
	Quote                                 pricing.Result
	DepositPaymentIntentID, DepositPaidAt string
}

func shouldQueueConfirmation(before, after Booking) bool {
	if before.confirmationQueued || after.Status != StatusConfirmed || after.DepositPaidAt == "" {
		return false
	}
	switch before.Status {
	case StatusPendingPayment, StatusPendingReview, StatusAwaitingPayment:
		return true
	default:
		return false
	}
}

func confirmationSnapshot(b Booking) ConfirmationSnapshot {
	s := ConfirmationSnapshot{
		ID: b.ID, Product: b.Product, Items: maps.Clone(b.Items), Trip: b.Trip,
		SelfPickup: b.SelfPickup, SelfReturn: b.SelfReturn, DropoffLabel: b.Dropoff.Label, AddOns: b.AddOns,
		Name: b.Contact.Name, Email: b.Contact.Email, Quote: b.Quote,
		DepositPaymentIntentID: b.DepositPaymentIntentID, DepositPaidAt: b.DepositPaidAt,
	}
	if b.Handoff != nil {
		h := *b.Handoff
		s.Handoff = &h
	}
	if b.Pickup != nil {
		s.PickupLabel = b.Pickup.Label
	}
	s.Quote.Trips = nil
	s.Quote.Lines = slices.Clone(s.Quote.Lines)
	return s
}

// Booking supplies just the receipt's facts to the template.
func (s ConfirmationSnapshot) Booking() Booking {
	b := Booking{
		ID: s.ID, Status: StatusConfirmed, Product: s.Product, Items: s.Items, Trip: s.Trip,
		SelfPickup: s.SelfPickup, SelfReturn: s.SelfReturn, Handoff: s.Handoff,
		Dropoff: Address{Label: s.DropoffLabel}, AddOns: s.AddOns, Contact: Contact{Name: s.Name, Email: s.Email},
		Quote: s.Quote, DepositPaymentIntentID: s.DepositPaymentIntentID, DepositPaidAt: s.DepositPaidAt,
	}
	if s.PickupLabel != "" {
		b.Pickup = &Address{Label: s.PickupLabel}
	}
	return b
}

// Confirmation states distinguish active attempts from durable delivery outcomes.
const (
	ConfirmationPending   = "pending"
	ConfirmationSending   = "sending"
	ConfirmationCaptured  = "captured"
	ConfirmationSent      = "sent"
	ConfirmationAttention = "needs_attention"
)

// ConfirmationDue names a queue item and, if it was in flight, the expired attempt.
type ConfirmationDue struct {
	BookingID string
	Attempt   int
	Sending   bool
}

// ConfirmationCapture is the private dev mailbox entry. No customer-facing API returns it.
type ConfirmationCapture struct {
	To      string `json:"to"`
	Subject string `json:"subject"`
	Body    string `json:"body"`
}

// ConfirmationResult is either a definitively safe retry or a terminal outcome.
// Failure is a fixed code, never an error or provider message.
type ConfirmationResult struct {
	State, Failure, MessageID string
	RetryAt                   time.Time
	Capture                   *ConfirmationCapture
}

// ConfirmationStore exposes only the narrow outbox operations needed by the scheduled delivery job.
type ConfirmationStore interface {
	DueConfirmations(ctx context.Context, at time.Time, limit int32) ([]ConfirmationDue, error)
	ClaimConfirmation(ctx context.Context, due ConfirmationDue, at, recoverAt time.Time) (ConfirmationSnapshot, bool, error)
	FinishConfirmation(ctx context.Context, id string, attempt int, at time.Time, result ConfirmationResult) (bool, error)
}
