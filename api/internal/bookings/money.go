package bookings

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"strings"

	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"

	"github.com/luke-king-0/ReadyBorrow/api/internal/calendar"
)

// Balance refund states recorded independently of the deposit refund.
const (
	BalanceRefundOwed    = "owed"
	BalanceRefundFailed  = "failed"
	BalanceRefundPending = "pending"
	BalanceRefundDone    = "refunded"
)

// ErrMoneyChanged means the booking changed after the caller read its snapshot.
var ErrMoneyChanged = errors.New("booking payment state changed")

// MoneyState is the mutable part of a booking's balance and extras. A snapshot is published atomically.
type MoneyState struct {
	Status, IntentID, PaidAt, ErrorKind string
	RefundStatus, RefundID              string
	CheckedAt                           string
	Attempts, RefundAttempt             int
	LastAttemptDate                     calendar.Date
	IntentGeneration                    int
	Extras                              []ExtraCharge
}

// Money copies the balance and extra fields into a writable snapshot.
func (b Booking) Money() MoneyState {
	return MoneyState{
		Status: b.BalanceStatus, IntentID: b.BalancePaymentIntentID, PaidAt: b.BalancePaidAt, ErrorKind: b.BalanceErrorKind,
		RefundStatus: b.BalanceRefundStatus, RefundID: b.BalanceRefundID, CheckedAt: b.MoneyCheckedAt,
		Attempts: b.BalanceAttempts, RefundAttempt: b.BalanceRefundAttempt, Extras: slices.Clone(b.Extras),
		LastAttemptDate: b.BalanceLastAttemptDate, IntentGeneration: b.BalanceIntentGeneration,
	}
}

func (b *Booking) applyMoney(s MoneyState) {
	b.BalanceStatus, b.BalancePaymentIntentID, b.BalancePaidAt, b.BalanceErrorKind = s.Status, s.IntentID, s.PaidAt, s.ErrorKind
	b.BalanceRefundStatus, b.BalanceRefundID, b.MoneyCheckedAt = s.RefundStatus, s.RefundID, s.CheckedAt
	b.BalanceAttempts, b.Extras = s.Attempts, slices.Clone(s.Extras)
	b.BalanceRefundAttempt = s.RefundAttempt
	b.BalanceLastAttemptDate, b.BalanceIntentGeneration = s.LastAttemptDate, s.IntentGeneration
	b.MoneyVersion++
}

func checkMoney(before Booking, next MoneyState) error {
	// A caller that has verified a pinned intent is canceled can retire it and advance the creation key.
	retiring := before.BalancePaymentIntentID != "" && before.BalancePaidAt == "" &&
		BalanceChargeable(before.Status) && next.IntentID == "" && next.IntentGeneration == before.BalanceIntentGeneration+1
	if !retiring && (next.IntentGeneration != before.BalanceIntentGeneration ||
		(before.BalancePaymentIntentID != "" && next.IntentID != before.BalancePaymentIntentID)) {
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

// SaveMoney implements Store.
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

// SaveMoney implements Store.
func (a *AWS) SaveMoney(ctx context.Context, before Booking, next MoneyState) error {
	if err := checkMoney(before, next); err != nil {
		return err
	}
	names := map[string]string{"#s": "status", "#rev": "revision"}
	vals := map[string]types.AttributeValue{":beforeStatus": str(before.Status), ":beforeRev": num(int64(before.Revision))}
	cond := "#s = :beforeStatus AND #rev = :beforeRev"
	if before.Revision == 0 {
		cond = "#s = :beforeStatus AND (attribute_not_exists(#rev) OR #rev = :beforeRev)"
	}
	cond += moneyVersionGuard(before.MoneyVersion, vals)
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
	var removes []string
	if next.IntentID == "" && before.BalancePaymentIntentID != "" {
		removes = append(removes, "balancePaymentIntentId")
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
	put("balanceLastAttemptDate", str(string(next.LastAttemptDate)))
	put("balanceIntentGeneration", num(int64(next.IntentGeneration)))
	put("balanceRefundId", str(next.RefundID))
	put("balanceRefundStatus", str(next.RefundStatus))
	put("balanceRefundAttempt", num(int64(next.RefundAttempt)))
	checked := next.CheckedAt
	if checked == "" {
		checked = "0"
	}
	put("moneyCheckedAt", str(checked))
	put("moneyVersion", num(int64(before.MoneyVersion+1)))

	queue := pendingMoney(before.Status, next)
	if queue {
		put("moneyQueue", str("pending"))
	}
	expr := "SET " + strings.Join(sets, ", ")
	if !queue {
		removes = append(removes, "moneyQueue")
	}
	if len(removes) != 0 {
		expr += " REMOVE " + strings.Join(removes, ", ")
	}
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
	if t.ExpectedMoneyVersion != nil && b.MoneyVersion != *t.ExpectedMoneyVersion {
		return ErrMoneyChanged
	}
	if t.ExpectedBalanceIntent != nil && b.BalancePaymentIntentID != *t.ExpectedBalanceIntent {
		return ErrMoneyChanged
	}
	return nil
}

// depositTaken is true when t asks for OnlyIfNoDeposit and b already records another deposit PaymentIntent.
func depositTaken(b Booking, t Transition) bool {
	if !t.OnlyIfNoDeposit || b.DepositPaymentIntentID == "" {
		return false
	}
	return t.Payment == nil || t.Payment.DepositPaymentIntentID != b.DepositPaymentIntentID
}

func moneyVersionGuard(version int, vals map[string]types.AttributeValue) string {
	if version == 0 {
		return " AND attribute_not_exists(moneyVersion)"
	}
	vals[":beforeMoney"] = num(int64(version))
	return " AND moneyVersion = :beforeMoney"
}

func pendingMoney(status string, next MoneyState) bool {
	switch next.RefundStatus {
	case BalanceRefundOwed, BalanceRefundPending, BalanceRefundFailed:
		return true
	}
	for _, extra := range next.Extras {
		if extra.Status == ExtraCharging {
			return true
		}
	}
	if !BalanceChargeable(status) {
		return false
	}
	switch next.Status {
	case BalanceDue, BalanceCharging, BalanceActionRequired, BalanceFailed:
		return true
	default:
		return false
	}
}

// HasPendingMoney reports whether the booking belongs in the unsettled payment index.
func (b Booking) HasPendingMoney() bool { return pendingMoney(b.Status, b.Money()) }

func cancelUnpinnedExtras(b *Booking) bool {
	changed := false
	for i, extra := range b.Extras {
		if extra.Status == ExtraCharging && extra.PaymentIntentID == "" {
			if !changed {
				b.Extras = slices.Clone(b.Extras)
				changed = true
			}
			b.Extras[i].Status, b.Extras[i].ErrorKind = ExtraFailed, "canceled"
		}
	}
	return changed
}

// PendingMoney implements Store.
func (m *Memory) PendingMoney(ctx context.Context, _ int32) ([]string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var pending []Booking
	for _, b := range m.bookings {
		if b.HasPendingMoney() {
			pending = append(pending, b)
		}
	}
	slices.SortFunc(pending, func(a, b Booking) int {
		return cmp.Or(cmp.Compare(a.MoneyCheckedAt, b.MoneyCheckedAt), cmp.Compare(a.ID, b.ID))
	})
	ids := make([]string, 0, len(pending))
	for _, b := range pending {
		ids = append(ids, b.ID)
	}
	return ids, nil
}

// PendingMoney implements Store.
func (a *AWS) PendingMoney(ctx context.Context, pageSize int32) ([]string, error) {
	in := &dynamodb.QueryInput{
		TableName: &a.table, IndexName: ptr("pending-money"), Limit: &pageSize,
		KeyConditionExpression: ptr("moneyQueue = :q"), ProjectionExpression: ptr("bookingId"),
		ExpressionAttributeValues: map[string]types.AttributeValue{":q": str("pending")},
	}
	var ids []string
	for {
		res, err := a.c.Query(ctx, in)
		if err != nil {
			return ids, err
		}
		for _, row := range res.Items {
			ids = append(ids, strAttr(row, "bookingId"))
		}
		if len(res.LastEvaluatedKey) == 0 {
			return ids, nil
		}
		in.ExclusiveStartKey = res.LastEvaluatedKey
	}
}
