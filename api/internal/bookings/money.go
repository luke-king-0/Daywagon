package bookings

import (
	"context"
	"errors"
	"slices"
	"strings"

	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"
)

const (
	BalanceRefundOwed    = "owed"
	BalanceRefundFailed  = "failed"
	BalanceRefundPending = "pending"
	BalanceRefundDone    = "refunded"
)

var ErrMoneyChanged = errors.New("booking payment state changed")

// MoneyState is the mutable part of a booking's balance and extras. A snapshot is published atomically.
type MoneyState struct {
	Status, IntentID, PaidAt, ErrorKind string
	RefundStatus, RefundID              string
	CheckedAt                           string
	Attempts                            int
	Extras                              []ExtraCharge
}

func (b Booking) Money() MoneyState {
	return MoneyState{
		Status: b.BalanceStatus, IntentID: b.BalancePaymentIntentID, PaidAt: b.BalancePaidAt, ErrorKind: b.BalanceErrorKind,
		RefundStatus: b.BalanceRefundStatus, RefundID: b.BalanceRefundID, CheckedAt: b.MoneyCheckedAt,
		Attempts: b.BalanceAttempts, Extras: slices.Clone(b.Extras),
	}
}

func (b *Booking) applyMoney(s MoneyState) {
	b.BalanceStatus, b.BalancePaymentIntentID, b.BalancePaidAt, b.BalanceErrorKind = s.Status, s.IntentID, s.PaidAt, s.ErrorKind
	b.BalanceRefundStatus, b.BalanceRefundID, b.MoneyCheckedAt = s.RefundStatus, s.RefundID, s.CheckedAt
	b.BalanceAttempts, b.Extras = s.Attempts, slices.Clone(s.Extras)
	b.MoneyVersion++
}

func checkMoney(before Booking, next MoneyState) error {
	if before.BalancePaymentIntentID != "" && next.IntentID != before.BalancePaymentIntentID {
		return errors.New("bookings: cannot replace the balance payment intent")
	}
	for i, extra := range before.Extras {
		if i >= len(next.Extras) || extra.ID != next.Extras[i].ID ||
			(extra.PaymentIntentID != "" && extra.PaymentIntentID != next.Extras[i].PaymentIntentID) {
			return errors.New("bookings: cannot remove an extra or replace its payment intent")
		}
	}
	return nil
}

func (m *Memory) SaveMoney(ctx context.Context, before Booking, next MoneyState) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	b, ok := m.bookings[before.ID]
	if !ok {
		return ErrNotFound
	}
	if b.Status != before.Status || b.Revision != before.Revision || b.MoneyVersion != before.MoneyVersion {
		return ErrMoneyChanged
	}
	if err := checkMoney(b, next); err != nil {
		return err
	}
	b.applyMoney(next)
	m.bookings[b.ID] = b
	return nil
}

func (a *AWS) SaveMoney(ctx context.Context, before Booking, next MoneyState) error {
	if err := checkMoney(before, next); err != nil {
		return err
	}
	names := map[string]string{"#s": "status", "#rev": "revision"}
	vals := map[string]types.AttributeValue{":beforeStatus": str(before.Status), ":beforeRev": num(int64(before.Revision))}
	cond := "#s = :beforeStatus AND #rev = :beforeRev"
	if before.MoneyVersion == 0 {
		cond += " AND attribute_not_exists(moneyVersion)"
	} else {
		cond += " AND moneyVersion = :beforeMoney"
		vals[":beforeMoney"] = num(int64(before.MoneyVersion))
	}
	// Empty intent IDs are absent for older rows and are left absent until pinned.
	var sets []string
	put := func(k string, v types.AttributeValue) {
		value := ":" + k
		sets = append(sets, k+" = "+value)
		vals[value] = v
	}
	if next.IntentID != "" {
		put("balancePaymentIntentId", str(next.IntentID))
		if before.BalancePaymentIntentID == "" {
			cond += " AND attribute_not_exists(balancePaymentIntentId)"
		}
	}
	extras, err := toAV(next.Extras)
	if err != nil {
		return err
	}
	put("extras", extras)
	put("balanceStatus", str(next.Status))
	put("balancePaidAt", str(next.PaidAt))
	put("balanceErrorKind", str(next.ErrorKind))
	put("balanceAttempts", num(int64(next.Attempts)))
	put("balanceRefundId", str(next.RefundID))
	put("balanceRefundStatus", str(next.RefundStatus))
	put("moneyCheckedAt", str(next.CheckedAt))
	put("moneyVersion", num(int64(before.MoneyVersion+1)))

	expr := "SET " + strings.Join(sets, ", ")
	_, err = a.c.UpdateItem(ctx, &dynamodb.UpdateItemInput{
		TableName: &a.table, Key: key(before.ID), UpdateExpression: &expr, ConditionExpression: &cond,
		ExpressionAttributeNames: names, ExpressionAttributeValues: vals,
	})
	var conflict *types.ConditionalCheckFailedException
	if errors.As(err, &conflict) {
		return ErrMoneyChanged
	}
	return err
}

func checkTransition(b Booking, t Transition) error {
	if t.ExpectedRevision != nil && b.Revision != *t.ExpectedRevision {
		return ErrTripChanged
	}
	if t.ExpectedBalanceIntent != nil && b.BalancePaymentIntentID != *t.ExpectedBalanceIntent {
		return ErrMoneyChanged
	}
	return nil
}
