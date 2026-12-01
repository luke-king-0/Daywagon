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
	marker := StopKey{handoffReminderPartition, before.ID}.attrs()
	marker["reminderRevision"] = num(int64(before.Revision))
	err := a.transact(ctx, []types.TransactWriteItem{
		{Update: &types.Update{
			TableName: &a.table, Key: key(before.ID),
			UpdateExpression:         ptr("SET handoffReminder = :open"),
			ConditionExpression:      ptr("#s = :confirmed AND " + rev + " AND attribute_not_exists(handoffReminder)"),
			ExpressionAttributeNames: map[string]string{"#s": "status", "#rev": "revision"},
			ExpressionAttributeValues: map[string]types.AttributeValue{
				":open": str("open"), ":confirmed": str(StatusConfirmed), ":rev": num(int64(before.Revision)),
			},
		}},
		{Put: &types.Put{TableName: &a.scheduleTable, Item: marker}},
	})
	if cancelled(err) && !onlyConflicts(err) {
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

// Non-date partition: the availability and schedule readers only query YYYY-MM.
const handoffReminderPartition = "owner-handoff-reminders"

// HandoffReminders implements Store.
func (a *AWS) HandoffReminders(ctx context.Context) ([]Booking, error) {
	query := &dynamodb.QueryInput{
		TableName: &a.scheduleTable, ConsistentRead: ptr(true),
		KeyConditionExpression: ptr("serviceMonth = :partition"), ProjectionExpression: ptr("stopId, reminderRevision"),
		ExpressionAttributeValues: map[string]types.AttributeValue{":partition": str(handoffReminderPartition)},
	}
	var open []Booking
	for {
		page, err := a.c.Query(ctx, query)
		if err != nil {
			return nil, err
		}
		for _, row := range page.Items {
			id := strAttr(row, "stopId")
			b, err := a.Get(ctx, id)
			if err != nil && !errors.Is(err, ErrNotFound) {
				return nil, err
			}
			if err == nil && b.Status == StatusConfirmed && b.HandoffReminder {
				open = append(open, b)
			} else {
				a.pruneHandoffReminder(ctx, id, row["reminderRevision"])
			}
		}
		if len(page.LastEvaluatedKey) == 0 {
			return open, nil
		}
		query.ExclusiveStartKey = page.LastEvaluatedKey
	}
}

// Booking transitions clear the authoritative flag in their existing write; pruning
// an obsolete lookup row here avoids an extra item in a full stock reschedule transaction.
func (a *AWS) pruneHandoffReminder(ctx context.Context, id string, revision types.AttributeValue) {
	if revision == nil || id == "" {
		return
	}
	// A moved outbound stop may have opened a newer reminder since we read it.
	// Pruning is best effort. A failed delete never makes a closed task visible.
	_ = a.transact(ctx, []types.TransactWriteItem{{Delete: &types.Delete{
		TableName: &a.scheduleTable, Key: StopKey{handoffReminderPartition, id}.attrs(),
		ConditionExpression:       ptr("reminderRevision = :rev"),
		ExpressionAttributeValues: map[string]types.AttributeValue{":rev": revision},
	}}})
}
