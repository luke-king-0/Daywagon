package bookings

import (
	"context"
	"errors"
	"slices"
	"strconv"

	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"

	"github.com/luke-king-0/ReadyBorrow/api/internal/pricing"
)

// Balance statuses. The balance is the quote total minus the deposit. A booking gets due or none when it is confirmed.
const (
	BalanceNone           = "none"
	BalanceDue            = "due"
	BalanceCharging       = "charging"
	BalancePaid           = "paid"
	BalanceFailed         = "failed"
	BalanceActionRequired = "action_required"
)

// Extra charge kinds and statuses.
const (
	ExtraExtension = "extension"
	ExtraLate      = "late"
	ExtraDamage    = "damage"

	ExtraCharging       = "charging"
	ExtraPaid           = "paid"
	ExtraFailed         = "failed"
	ExtraActionRequired = "action_required"
)

// Errors of the balance store methods.
var (
	// ErrBalanceNotDue means the booking has no balance to charge: none, or already paid.
	ErrBalanceNotDue = errors.New("no balance is due")
	// ErrAttemptsExhausted means the automatic tries are used up.
	ErrAttemptsExhausted = errors.New("balance attempts exhausted")
)

// ExtraCharge is an extension, late or damage charge the owner made to the saved card. Note is the owner's text and is
// never logged.
type ExtraCharge struct {
	ID              string `json:"id"`
	Kind            string `json:"kind"`
	AmountCents     int64  `json:"amountCents"`
	Status          string `json:"status"`
	PaymentIntentID string `json:"paymentIntentId,omitempty"`
	ErrorKind       string `json:"errorKind,omitempty"`
	Note            string `json:"note,omitempty"`
	CreatedAt       string `json:"createdAt"`
}

// BalanceOutcome is how a claimed balance attempt ended. Status is paid, failed or action_required. ErrorKind is a
// short kind, never a Stripe message.
type BalanceOutcome struct {
	Status          string
	PaymentIntentID string
	PaidAt          string
	ErrorKind       string
}

// BalanceCents is the amount left after the deposit, never below zero.
func BalanceCents(q pricing.Result) int64 { return max(0, q.TotalCents-q.DepositCents) }

// InitialBalanceStatus is the balance status a booking gets when it is confirmed.
func InitialBalanceStatus(b Booking) string {
	if BalanceCents(b.Quote) > 0 {
		return BalanceDue
	}
	return BalanceNone
}

// EffectiveBalanceStatus is the stored status, or the initial one for a booking confirmed before balances existed.
func EffectiveBalanceStatus(b Booking) string {
	if b.BalanceStatus != "" {
		return b.BalanceStatus
	}
	return InitialBalanceStatus(b)
}

// BalanceChargeable is true for the statuses whose balance may be charged: the booking is confirmed or on its way
// through delivery and pickup. A cancelled, declined or unconfirmed booking never is.
func BalanceChargeable(status string) bool {
	return status == StatusConfirmed || status == StatusDelivered || status == StatusCollected
}

// planClaim decides a ClaimBalance from the booking as read. write is false when the status is already charging, so the
// same attempt (and idempotency key) is retried. limit 0 means no cap on tries (an owner-driven charge).
func planClaim(b Booking, limit int) (attempt int, write bool, err error) {
	if !BalanceChargeable(b.Status) {
		return 0, false, ErrWrongStatus
	}
	switch EffectiveBalanceStatus(b) {
	case BalanceDue, BalanceFailed, BalanceActionRequired:
		if limit > 0 && b.BalanceAttempts >= limit {
			return 0, false, ErrAttemptsExhausted
		}
		return b.BalanceAttempts + 1, true, nil
	case BalanceCharging:
		return max(b.BalanceAttempts, 1), false, nil
	}
	return 0, false, ErrBalanceNotDue
}

// planOutcome checks an outcome against the booking as read. A booking not charging that attempt gives ErrWrongStatus.
func planOutcome(b Booking, attempt int, o BalanceOutcome) error {
	if b.BalanceStatus != BalanceCharging || b.BalanceAttempts != attempt {
		return ErrWrongStatus
	}
	switch o.Status {
	case BalancePaid, BalanceFailed, BalanceActionRequired:
		return nil
	}
	return errors.New("bookings: invalid balance outcome status")
}

func applyOutcome(b *Booking, o BalanceOutcome) {
	b.BalanceStatus, b.BalanceErrorKind = o.Status, o.ErrorKind
	if o.Status == BalancePaid {
		b.BalancePaymentIntentID, b.BalancePaidAt, b.BalanceErrorKind = o.PaymentIntentID, o.PaidAt, ""
	}
}

func extraIndex(b Booking, id string) int {
	return slices.IndexFunc(b.Extras, func(e ExtraCharge) bool { return e.ID == id })
}

// ClaimBalance claims the next balance attempt before Stripe is called. A due, failed or action_required balance moves
// to charging with one more attempt; the new attempt number is returned and is the idempotency key's suffix. A balance
// already charging (an earlier call ended without an answer) returns the same attempt, so the retry replays the same
// charge. limit is the most automatic tries; 0 lifts it. Errors: ErrNotFound, ErrWrongStatus (the booking is not
// confirmed, delivered or collected), ErrBalanceNotDue, ErrAttemptsExhausted.
func (m *Memory) ClaimBalance(_ context.Context, id string, limit int) (int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	b, ok := m.bookings[id]
	if !ok {
		return 0, ErrNotFound
	}
	attempt, write, err := planClaim(b, limit)
	if err != nil || !write {
		return attempt, err
	}
	b.BalanceStatus, b.BalanceAttempts = BalanceCharging, attempt
	m.bookings[id] = b
	return attempt, nil
}

// SetBalanceOutcome records how the claimed attempt ended. It writes only while the balance is charging that same
// attempt, and returns ErrWrongStatus otherwise.
func (m *Memory) SetBalanceOutcome(_ context.Context, id string, attempt int, o BalanceOutcome) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	b, ok := m.bookings[id]
	if !ok {
		return ErrNotFound
	}
	if err := planOutcome(b, attempt, o); err != nil {
		return err
	}
	applyOutcome(&b, o)
	m.bookings[id] = b
	return nil
}

// MarkBalancePaid records a balance paid by Checkout. It is idempotent: an already paid balance is left alone.
func (m *Memory) MarkBalancePaid(_ context.Context, id, paymentIntentID, paidAt string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	b, ok := m.bookings[id]
	if !ok {
		return ErrNotFound
	}
	if b.BalanceStatus == BalancePaid {
		return nil
	}
	applyOutcome(&b, BalanceOutcome{Status: BalancePaid, PaymentIntentID: paymentIntentID, PaidAt: paidAt})
	m.bookings[id] = b
	return nil
}

// AddExtra appends an extra charge to the booking.
func (m *Memory) AddExtra(_ context.Context, id string, e ExtraCharge) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	b, ok := m.bookings[id]
	if !ok {
		return ErrNotFound
	}
	b.Extras = append(slices.Clone(b.Extras), e)
	m.bookings[id] = b
	return nil
}

// SetExtraOutcome records how an extra charge ended, only while it is charging. ErrWrongStatus when it is not.
func (m *Memory) SetExtraOutcome(_ context.Context, id, extraID, status, paymentIntentID, errorKind string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	b, ok := m.bookings[id]
	if !ok {
		return ErrNotFound
	}
	i := extraIndex(b, extraID)
	if i < 0 || b.Extras[i].Status != ExtraCharging {
		return ErrWrongStatus
	}
	b.Extras = slices.Clone(b.Extras)
	b.Extras[i].Status, b.Extras[i].PaymentIntentID, b.Extras[i].ErrorKind = status, paymentIntentID, errorKind
	m.bookings[id] = b
	return nil
}

// balanceInit adds the initial balance status to a booking update that confirms the booking. The attribute is kept if
// the booking already has one.
func balanceInit(b Booking, u *types.Update) {
	if b.Status != StatusConfirmed || b.BalanceStatus != "" {
		return
	}
	expr := *u.UpdateExpression + ", balanceStatus = :bal0"
	u.UpdateExpression = &expr
	u.ExpressionAttributeValues[":bal0"] = str(InitialBalanceStatus(b))
}

// balanceGuard is the condition that the balance fields are as they were read: absent attributes stay absent.
func balanceGuard(b Booking) (cond string, vals map[string]types.AttributeValue) {
	vals = map[string]types.AttributeValue{":bs": str(b.BalanceStatus), ":ba": num(int64(b.BalanceAttempts))}
	cond = "#bs = :bs"
	if b.BalanceStatus == "" {
		cond, vals = "attribute_not_exists(balanceStatus)", map[string]types.AttributeValue{":ba": vals[":ba"]}
	}
	if b.BalanceAttempts == 0 {
		return cond + " AND attribute_not_exists(balanceAttempts)", map[string]types.AttributeValue{":bs": vals[":bs"]}
	}
	return cond + " AND #ba = :ba", vals
}

// balanceUpdate runs a conditional update of the balance fields, re-reading on a lost race. edit gets the booking as
// read and returns the SET expression (without SET), its values, and the status the booking must still have.
func (a *AWS) balanceUpdate(ctx context.Context, id string, edit func(b Booking) (set string, vals map[string]types.AttributeValue, err error)) error {
	for pass := 0; pass <= maxPasses; pass++ {
		b, err := a.Get(ctx, id)
		if err != nil {
			return err
		}
		set, vals, err := edit(b)
		if err != nil || set == "" {
			return err
		}
		cond, gv := balanceGuard(b)
		for k, v := range gv {
			vals[k] = v
		}
		vals[":cur"] = str(b.Status)
		_, err = a.c.UpdateItem(ctx, &dynamodb.UpdateItemInput{
			TableName: &a.table, Key: key(id), UpdateExpression: ptr("SET " + set),
			ConditionExpression:       ptr("#s = :cur AND " + cond),
			ExpressionAttributeNames:  map[string]string{"#s": "status", "#bs": "balanceStatus", "#ba": "balanceAttempts"},
			ExpressionAttributeValues: vals,
		})
		var ccf *types.ConditionalCheckFailedException
		if errors.As(err, &ccf) {
			continue // the booking moved since the read: decide again
		}
		return err
	}
	return ErrWriteConflict
}

// ClaimBalance implements Store: the claim is a conditional update on the balance fields as read, so two runs cannot
// claim the same attempt.
func (a *AWS) ClaimBalance(ctx context.Context, id string, limit int) (int, error) {
	var attempt int
	err := a.balanceUpdate(ctx, id, func(b Booking) (string, map[string]types.AttributeValue, error) {
		n, write, err := planClaim(b, limit)
		attempt = n
		if err != nil || !write {
			return "", nil, err
		}
		return "#bs = :new, #ba = :n", map[string]types.AttributeValue{":new": str(BalanceCharging), ":n": num(int64(n))}, nil
	})
	if err != nil {
		return 0, err
	}
	return attempt, nil
}

// SetBalanceOutcome implements Store.
func (a *AWS) SetBalanceOutcome(ctx context.Context, id string, attempt int, o BalanceOutcome) error {
	return a.balanceUpdate(ctx, id, func(b Booking) (string, map[string]types.AttributeValue, error) {
		if err := planOutcome(b, attempt, o); err != nil {
			return "", nil, err
		}
		set := "#bs = :new, balanceErrorKind = :ek"
		vals := map[string]types.AttributeValue{":new": str(o.Status), ":ek": str(o.ErrorKind)}
		if o.Status == BalancePaid {
			set += ", balancePaymentIntentId = :pi, balancePaidAt = :pa"
			vals[":ek"], vals[":pi"], vals[":pa"] = str(""), str(o.PaymentIntentID), str(o.PaidAt)
		}
		return set, vals, nil
	})
}

// MarkBalancePaid implements Store.
func (a *AWS) MarkBalancePaid(ctx context.Context, id, paymentIntentID, paidAt string) error {
	return a.balanceUpdate(ctx, id, func(b Booking) (string, map[string]types.AttributeValue, error) {
		if b.BalanceStatus == BalancePaid {
			return "", nil, nil
		}
		return "#bs = :new, balanceErrorKind = :ek, balancePaymentIntentId = :pi, balancePaidAt = :pa",
			map[string]types.AttributeValue{":new": str(BalancePaid), ":ek": str(""), ":pi": str(paymentIntentID), ":pa": str(paidAt)}, nil
	})
}

// AddExtra implements Store.
func (a *AWS) AddExtra(ctx context.Context, id string, e ExtraCharge) error {
	av, err := toAV(e)
	if err != nil {
		return err
	}
	_, err = a.c.UpdateItem(ctx, &dynamodb.UpdateItemInput{
		TableName: &a.table, Key: key(id),
		UpdateExpression:    ptr("SET extras = list_append(if_not_exists(extras, :empty), :e)"),
		ConditionExpression: ptr("attribute_exists(bookingId)"),
		ExpressionAttributeValues: map[string]types.AttributeValue{
			":empty": &types.AttributeValueMemberL{Value: []types.AttributeValue{}},
			":e":     &types.AttributeValueMemberL{Value: []types.AttributeValue{av}},
		},
	})
	var ccf *types.ConditionalCheckFailedException
	if errors.As(err, &ccf) {
		return ErrNotFound
	}
	return err
}

// SetExtraOutcome implements Store. The update names the list position it read and is conditioned on that element's id
// and charging status, so a concurrent append (which only adds at the end) cannot misdirect it.
func (a *AWS) SetExtraOutcome(ctx context.Context, id, extraID, status, paymentIntentID, errorKind string) error {
	b, err := a.Get(ctx, id)
	if err != nil {
		return err
	}
	i := extraIndex(b, extraID)
	if i < 0 || b.Extras[i].Status != ExtraCharging {
		return ErrWrongStatus
	}
	p := "extras[" + strconv.Itoa(i) + "]"
	_, err = a.c.UpdateItem(ctx, &dynamodb.UpdateItemInput{
		TableName: &a.table, Key: key(id),
		UpdateExpression:         ptr("SET " + p + ".#st = :st, " + p + ".paymentIntentId = :pi, " + p + ".errorKind = :ek"),
		ConditionExpression:      ptr(p + ".id = :id AND " + p + ".#st = :charging"),
		ExpressionAttributeNames: map[string]string{"#st": "status"},
		ExpressionAttributeValues: map[string]types.AttributeValue{
			":st": str(status), ":pi": str(paymentIntentID), ":ek": str(errorKind), ":id": str(extraID), ":charging": str(ExtraCharging),
		},
	})
	var ccf *types.ConditionalCheckFailedException
	if errors.As(err, &ccf) {
		return ErrWrongStatus
	}
	return err
}
