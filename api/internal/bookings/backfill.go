package bookings

import (
	"context"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"
)

// BackfillClient is the slice of the DynamoDB client the backfill uses. Scan is not granted to the Lambda role: this
// runs only from the founder's CLI, with their own credentials.
type BackfillClient interface {
	Scan(ctx context.Context, in *dynamodb.ScanInput, optFns ...func(*dynamodb.Options)) (*dynamodb.ScanOutput, error)
	TransactWriteItems(ctx context.Context, in *dynamodb.TransactWriteItemsInput, optFns ...func(*dynamodb.Options)) (*dynamodb.TransactWriteItemsOutput, error)
}

// BackfillResult counts what a backfill saw. It holds no personal data.
type BackfillResult struct {
	// Bookings is every booking item scanned.
	Bookings int
	// Indexed is the bookings whose status belongs in the schedule index.
	Indexed int
	// Items is the schedule items written (apply) or that would be (dry run).
	Items int
	// Changed is bookings whose status moved after the scan read them, so they were skipped (apply only).
	Changed int
	// Malformed is booking items that could not be read and were skipped.
	Malformed int
	// Tokens is the manage tokens made (apply) or that would be (dry run), for bookings that want one and have none.
	Tokens int
	// TokensChanged is bookings that moved or got a token after the scan read them, so their token was skipped.
	TokensChanged int
	// TokensExpired is bookings skipped because their token would already be past its expiry.
	TokensExpired int
}

// Backfill scans the table for booking items and writes schedule items for those that belong in the index
// (see Indexed: confirmed, delivered, collected, needs_attention, awaiting_payment, and pending_review with a saved card).
// It also makes a manage token (see WantsToken) for each booking that wants one and has none: confirmed, delivered,
// awaiting_payment, and pending_review with a saved card. It writes only with apply; otherwise it just counts. Puts
// overwrite with the same keys, so running it twice is harmless, and a booking that has a token is left alone.
// Raw tokens are never printed or returned.
func Backfill(ctx context.Context, c BackfillClient, table string, apply bool) (BackfillResult, error) {
	var res BackfillResult
	var start map[string]types.AttributeValue
	for {
		out, err := c.Scan(ctx, &dynamodb.ScanInput{
			TableName:        &table,
			FilterExpression: ptr("begins_with(pk, :p) AND sk = :sk"),
			ExpressionAttributeValues: map[string]types.AttributeValue{
				":p": str(bookingPrefix), ":sk": str(bookingSK),
			},
			ExclusiveStartKey: start,
		})
		if err != nil {
			return res, err
		}
		for _, it := range out.Items {
			res.Bookings++
			b, err := decode(it)
			if err != nil {
				res.Malformed++
				continue
			}
			pk, _ := it["pk"].(*types.AttributeValueMemberS)
			if pk == nil || !strings.HasPrefix(pk.Value, bookingPrefix) {
				res.Malformed++
				continue
			}
			b.ID = strings.TrimPrefix(pk.Value, bookingPrefix)
			if b.ManageTokenHash == "" && WantsToken(b.Status, b.CardSaved) && !ManageExpiry(b, time.Now()).After(time.Now()) {
				res.TokensExpired++
			} else if b.ManageTokenHash == "" && WantsToken(b.Status, b.CardSaved) {
				made, err := backfillToken(ctx, c, table, b, apply)
				if err != nil {
					return res, err
				}
				if made {
					res.Tokens++
				} else {
					res.TokensChanged++
				}
			}
			items := ScheduleItems(b)
			if len(items) == 0 {
				continue
			}
			if apply {
				// The booking may have changed since the scan read it, so the Puts ride in a transaction with a
				// ConditionCheck on the scanned status (and the saved card). The CLI's admin credentials allow
				// it; the Lambda role never uses ConditionCheck.
				cond := "#s = :s"
				vals := map[string]types.AttributeValue{":s": str(b.Status)}
				if b.Status == StatusPendingReview {
					cond += " AND cardSaved = :t"
					vals[":t"] = &types.AttributeValueMemberBOOL{Value: true}
				}
				tx := []types.TransactWriteItem{{ConditionCheck: &types.ConditionCheck{
					TableName: &table, Key: key(b.ID), ConditionExpression: &cond,
					ExpressionAttributeNames: map[string]string{"#s": "status"}, ExpressionAttributeValues: vals,
				}}}
				for _, st := range items {
					tx = append(tx, types.TransactWriteItem{Put: &types.Put{TableName: &table, Item: scheduleAttrs(st)}})
				}
				if _, err := c.TransactWriteItems(ctx, &dynamodb.TransactWriteItemsInput{TransactItems: tx}); err != nil {
					if wrongStatus(err) == ErrWrongStatus {
						res.Changed++
						continue
					}
					return res, err
				}
			}
			res.Indexed++
			res.Items += len(items)
		}
		if len(out.LastEvaluatedKey) == 0 {
			return res, nil
		}
		start = out.LastEvaluatedKey
	}
}

// backfillToken makes b's manage token. The booking update is conditional on the scanned status, card state and on
// having no token, so a booking that changed or got a token since the scan is skipped (made is false). A dry run
// counts it as made.
func backfillToken(ctx context.Context, c BackfillClient, table string, b Booking, apply bool) (made bool, err error) {
	if !apply {
		return true, nil
	}
	token, hash, err := NewManageToken(defaultRand)
	if err != nil {
		return false, err
	}
	cond := "#s = :s AND attribute_not_exists(manageTokenHash)"
	vals := map[string]types.AttributeValue{":s": str(b.Status), ":mth": str(hash)}
	if b.Status == StatusPendingReview {
		cond += " AND cardSaved = :t"
		vals[":t"] = &types.AttributeValueMemberBOOL{Value: true}
	}
	tx := []types.TransactWriteItem{{Update: &types.Update{
		TableName: &table, Key: key(b.ID), UpdateExpression: ptr("SET manageTokenHash = :mth"), ConditionExpression: &cond,
		ExpressionAttributeNames: map[string]string{"#s": "status"}, ExpressionAttributeValues: vals,
	}}}
	tx = append(tx, tokenPuts(table, b, token, hash, ManageExpiry(b, time.Now()), time.Unix(0, 0))...) // issued at the epoch: never shown on the public status
	if _, err := c.TransactWriteItems(ctx, &dynamodb.TransactWriteItemsInput{TransactItems: tx}); err != nil {
		if wrongStatus(err) == ErrWrongStatus {
			return false, nil
		}
		return false, err
	}
	return true, nil
}
