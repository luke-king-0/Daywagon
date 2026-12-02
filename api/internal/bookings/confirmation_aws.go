package bookings

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"
)

// The schedule table already has a private partition namespace. Neither key is a
// service month, so these records are never read by the calendar.
const (
	confirmationQueue     = "confirmation-email"
	confirmationAttention = "confirmation-email-attention"
)

func confirmationKey(partition, id string) map[string]types.AttributeValue {
	return map[string]types.AttributeValue{"serviceMonth": str(partition), "stopId": str(id)}
}

func (a *AWS) confirmationWrite(next Booking, u *types.Update) (types.TransactWriteItem, error) {
	snapshot, err := toAV(confirmationSnapshot(next))
	if err != nil {
		return types.TransactWriteItem{}, err
	}
	row := confirmationKey(confirmationQueue, next.ID)
	row["confirmationState"] = str(ConfirmationPending)
	row["confirmationDueAt"] = num(a.now().Unix())
	row["confirmationAttempt"] = num(0)
	row["confirmationSnapshot"] = snapshot
	expr, remove, hasRemove := strings.Cut(*u.UpdateExpression, " REMOVE ")
	expr += ", confirmationQueued = :confirmationQueued"
	if hasRemove {
		expr += " REMOVE " + remove
	}
	u.UpdateExpression = &expr
	u.ExpressionAttributeValues[":confirmationQueued"] = &types.AttributeValueMemberBOOL{Value: true}
	return types.TransactWriteItem{Put: &types.Put{
		TableName: &a.scheduleTable, Item: row, ConditionExpression: ptr("attribute_not_exists(stopId)"),
	}}, nil
}

// DueConfirmations walks only active jobs. It never scans ordinary bookings or service days.
func (a *AWS) DueConfirmations(ctx context.Context, at time.Time, limit int32) ([]ConfirmationDue, error) {
	if limit < 1 {
		return nil, nil
	}
	var result []ConfirmationDue
	in := &dynamodb.QueryInput{
		TableName: &a.scheduleTable, ConsistentRead: ptr(true),
		KeyConditionExpression: ptr("serviceMonth = :queue"),
		FilterExpression:       ptr("confirmationDueAt <= :at"),
		ProjectionExpression:   ptr("stopId, confirmationState, confirmationAttempt"),
		ExpressionAttributeValues: map[string]types.AttributeValue{
			":queue": str(confirmationQueue), ":at": num(at.Unix()),
		},
	}
	in.Limit = ptr(max(limit, 50))
	for {
		page, err := a.c.Query(ctx, in)
		if err != nil {
			return nil, err
		}
		for _, row := range page.Items {
			result = append(result, ConfirmationDue{
				BookingID: strAttr(row, "stopId"), Attempt: confirmationAttempt(row),
				Sending: strAttr(row, "confirmationState") == ConfirmationSending,
			})
			if len(result) == int(limit) {
				return result, nil
			}
		}
		if len(page.LastEvaluatedKey) == 0 {
			return result, nil
		}
		in.ExclusiveStartKey = page.LastEvaluatedKey
	}
}

func confirmationAttempt(row map[string]types.AttributeValue) int {
	n, _ := row["confirmationAttempt"].(*types.AttributeValueMemberN)
	if n == nil {
		return 0
	}
	v, _ := strconv.Atoi(n.Value)
	return v
}

// ClaimConfirmation pins one attempt before making the non-idempotent SES call.
func (a *AWS) ClaimConfirmation(ctx context.Context, due ConfirmationDue, at, recoverAt time.Time) (ConfirmationSnapshot, bool, error) {
	out, err := a.c.UpdateItem(ctx, &dynamodb.UpdateItemInput{
		TableName: &a.scheduleTable, Key: confirmationKey(confirmationQueue, due.BookingID),
		ConditionExpression: ptr("confirmationState = :pending AND confirmationDueAt <= :at AND confirmationAttempt = :attempt"),
		UpdateExpression:    ptr("SET confirmationState = :sending, confirmationDueAt = :recover, confirmationAttempt = :next"),
		ExpressionAttributeValues: map[string]types.AttributeValue{
			":pending": str(ConfirmationPending), ":sending": str(ConfirmationSending),
			":at": num(at.Unix()), ":recover": num(recoverAt.Unix()),
			":attempt": num(int64(due.Attempt)), ":next": num(int64(due.Attempt + 1)),
		},
		ReturnValues: types.ReturnValueAllNew,
	})
	if errors.Is(wrongStatus(err), ErrWrongStatus) {
		return ConfirmationSnapshot{}, false, nil
	}
	if err != nil {
		return ConfirmationSnapshot{}, false, err
	}
	var snapshot ConfirmationSnapshot
	if err := needMap(out.Attributes, "confirmationSnapshot", &snapshot); err != nil {
		return ConfirmationSnapshot{}, false, err
	}
	return snapshot, true, nil
}

// FinishConfirmation returns an explicit rejection to the queue at its next time, or atomically
// removes the active task and saves the terminal result on the booking. An uncertain or failed
// task retains its original receipt separately for an operator to inspect, not for another send.
func (a *AWS) FinishConfirmation(ctx context.Context, id string, attempt int, at time.Time, result ConfirmationResult) (bool, error) {
	rowKey := confirmationKey(confirmationQueue, id)
	cond := ptr("confirmationState = :sending AND confirmationAttempt = :attempt")
	vals := map[string]types.AttributeValue{":sending": str(ConfirmationSending), ":attempt": num(int64(attempt))}
	if result.State == ConfirmationPending {
		vals[":pending"], vals[":due"], vals[":failure"] = str(ConfirmationPending), num(result.RetryAt.Unix()), str(result.Failure)
		_, err := a.c.UpdateItem(ctx, &dynamodb.UpdateItemInput{
			TableName: &a.scheduleTable, Key: rowKey, ConditionExpression: cond,
			UpdateExpression:          ptr("SET confirmationState = :pending, confirmationDueAt = :due, confirmationFailure = :failure"),
			ExpressionAttributeValues: vals,
		})
		return confirmationChanged(err)
	}
	meta := map[string]types.AttributeValue{
		"state": str(result.State), "attempt": num(int64(attempt)), "at": str(at.UTC().Format(time.RFC3339)),
	}
	if result.Failure != "" {
		meta["failure"] = str(result.Failure)
	}
	if result.MessageID != "" {
		meta["messageId"] = str(result.MessageID)
	}
	update := &types.Update{
		TableName: &a.table, Key: key(id), ConditionExpression: ptr("attribute_exists(bookingId)"),
		UpdateExpression:          ptr("SET confirmationDelivery = :delivery"),
		ExpressionAttributeValues: map[string]types.AttributeValue{":delivery": &types.AttributeValueMemberM{Value: meta}},
	}
	if result.Capture != nil {
		capture, err := toAV(result.Capture)
		if err != nil {
			return false, err
		}
		update.UpdateExpression = ptr(*update.UpdateExpression + ", confirmationCapture = :capture")
		update.ExpressionAttributeValues[":capture"] = capture
	}
	items := []types.TransactWriteItem{{Delete: &types.Delete{
		TableName: &a.scheduleTable, Key: rowKey, ConditionExpression: cond, ExpressionAttributeValues: vals,
	}}, {Update: update}}
	if result.State == ConfirmationAttention {
		row, err := a.c.GetItem(ctx, &dynamodb.GetItemInput{TableName: &a.scheduleTable, Key: rowKey, ConsistentRead: ptr(true)})
		if err != nil {
			return false, err
		}
		if strAttr(row.Item, "confirmationState") != ConfirmationSending || confirmationAttempt(row.Item) != attempt {
			return false, nil
		}
		attention := confirmationKey(confirmationAttention, id)
		attention["confirmationDelivery"] = &types.AttributeValueMemberM{Value: meta}
		if snapshot := row.Item["confirmationSnapshot"]; snapshot != nil {
			attention["confirmationSnapshot"] = snapshot
		}
		items = append(items, types.TransactWriteItem{Put: &types.Put{TableName: &a.scheduleTable, Item: attention}})
	}
	return confirmationChanged(a.transact(ctx, items))
}

func confirmationChanged(err error) (bool, error) {
	if errors.Is(wrongStatus(err), ErrWrongStatus) {
		return false, nil
	}
	return err == nil, err
}

var _ ConfirmationStore = (*AWS)(nil)
