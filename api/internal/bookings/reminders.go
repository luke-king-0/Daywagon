package bookings

import (
	"context"
	"errors"

	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"
)

func clearHandoffReminder(before, after Booking) bool {
	return before.Status == StatusConfirmed &&
		(after.Status != StatusConfirmed || before.Trip.DropoffDate != after.Trip.DropoffDate ||
			before.Trip.DropoffWindow != after.Trip.DropoffWindow || before.SelfPickup != after.SelfPickup)
}

// FlagHandoffReminder opens at most one owner task for the current outbound stop.
// The status and revision guard prevents a stale sweep from reopening a moved or completed stop.
func (m *Memory) FlagHandoffReminder(ctx context.Context, before Booking) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return false, err
	}
	b, ok := m.bookings[before.ID]
	if !ok || b.Status != StatusConfirmed || b.Revision != before.Revision || b.HandoffReminder {
		return false, nil
	}
	b.HandoffReminder = true
	m.bookings[b.ID] = b
	return true, nil
}

// FlagHandoffReminder implements Store.
func (a *AWS) FlagHandoffReminder(ctx context.Context, before Booking) (bool, error) {
	rev := "#rev = :rev"
	if before.Revision == 0 {
		rev = "(attribute_not_exists(#rev) OR #rev = :rev)"
	}
	_, err := a.c.UpdateItem(ctx, &dynamodb.UpdateItemInput{
		TableName: &a.table, Key: key(before.ID),
		UpdateExpression:         ptr("SET handoffReminder = :open"),
		ConditionExpression:      ptr("#s = :confirmed AND " + rev + " AND attribute_not_exists(handoffReminder)"),
		ExpressionAttributeNames: map[string]string{"#s": "status", "#rev": "revision"},
		ExpressionAttributeValues: map[string]types.AttributeValue{
			":open": str("open"), ":confirmed": str(StatusConfirmed), ":rev": num(int64(before.Revision)),
		},
	})
	var conflict *types.ConditionalCheckFailedException
	if errors.As(err, &conflict) {
		return false, nil
	}
	return err == nil, err
}

// HandoffReminders implements Store.
func (m *Memory) HandoffReminders(ctx context.Context) ([]Booking, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var open []Booking
	for _, b := range m.bookings {
		if b.Status == StatusConfirmed && b.HandoffReminder {
			open = append(open, b)
		}
	}
	return open, nil
}

// HandoffReminders implements Store.
func (a *AWS) HandoffReminders(ctx context.Context) ([]Booking, error) {
	query := &dynamodb.QueryInput{
		TableName: &a.table, IndexName: ptr("handoff-reminders"),
		KeyConditionExpression: ptr("handoffReminder = :open"), ProjectionExpression: ptr("bookingId"),
		ExpressionAttributeValues: map[string]types.AttributeValue{":open": str("open")},
	}
	var open []Booking
	for {
		page, err := a.c.Query(ctx, query)
		if err != nil {
			return nil, err
		}
		for _, row := range page.Items {
			// The index is eventually consistent. Don't return a resolved or moved stop.
			b, err := a.Get(ctx, strAttr(row, "bookingId"))
			if errors.Is(err, ErrNotFound) {
				continue
			}
			if err != nil {
				return nil, err
			}
			if b.Status == StatusConfirmed && b.HandoffReminder {
				open = append(open, b)
			}
		}
		if len(page.LastEvaluatedKey) == 0 {
			return open, nil
		}
		query.ExclusiveStartKey = page.LastEvaluatedKey
	}
}
