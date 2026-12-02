package sms

import (
	"context"
	"errors"
	"strconv"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"
)

// Key kinds in the admin table (pk=kind, sk=id, TTL=deleteAfter). Uses only GetItem, PutItem, UpdateItem,
// DeleteItem and Query permissions, including the Put and Delete actions in the checkout exchange.
const (
	kindChallenge   = "sms-challenge"
	kindSession     = "sms-session"
	kindCooldown    = "sms-cooldown"
	kindAttempts    = "sms-attempts"
	kindCodeConsent = "sms-code-consent"
	kindDevOutbox   = "sms-dev-outbox"
)

type client interface {
	PutItem(ctx context.Context, in *dynamodb.PutItemInput, optFns ...func(*dynamodb.Options)) (*dynamodb.PutItemOutput, error)
	GetItem(ctx context.Context, in *dynamodb.GetItemInput, optFns ...func(*dynamodb.Options)) (*dynamodb.GetItemOutput, error)
	UpdateItem(ctx context.Context, in *dynamodb.UpdateItemInput, optFns ...func(*dynamodb.Options)) (*dynamodb.UpdateItemOutput, error)
	DeleteItem(ctx context.Context, in *dynamodb.DeleteItemInput, optFns ...func(*dynamodb.Options)) (*dynamodb.DeleteItemOutput, error)
	TransactWriteItems(ctx context.Context, in *dynamodb.TransactWriteItemsInput, optFns ...func(*dynamodb.Options)) (*dynamodb.TransactWriteItemsOutput, error)
	Query(ctx context.Context, in *dynamodb.QueryInput, optFns ...func(*dynamodb.Options)) (*dynamodb.QueryOutput, error)
}

// AWS is a Store backed by DynamoDB.
type AWS struct {
	c     client
	table string
}

// NewAWS wraps a DynamoDB client against the admin table.
func NewAWS(c *dynamodb.Client, table string) *AWS { return newAWS(c, table) }

func newAWS(c client, table string) *AWS { return &AWS{c: c, table: table} }

func ddbKey(kind, id string) map[string]types.AttributeValue {
	return map[string]types.AttributeValue{"kind": str(kind), "id": str(id)}
}

// PutChallenge writes or replaces the active challenge for key.
func (a *AWS) PutChallenge(ctx context.Context, key string, c Challenge) error {
	item := ddbKey(kindChallenge, key)
	item["challengeIdHash"] = str(c.ChallengeIDHash)
	item["bookingId"] = str(c.BookingID)
	item["tokenHash"] = str(c.TokenHash)
	item["phoneHash"] = str(c.PhoneHash)
	item["browserHash"] = str(c.BrowserHash)
	item["providerReference"] = str(c.ProviderReference)
	item["guesses"] = num(int64(c.Guesses))
	item["maxGuesses"] = num(int64(c.MaxGuesses))
	item["deleteAfter"] = num(c.ExpiresAt.Unix())
	_, err := a.c.PutItem(ctx, &dynamodb.PutItemInput{TableName: &a.table, Item: item})
	return err
}

// GetChallenge reads a live challenge strongly consistently.
func (a *AWS) GetChallenge(ctx context.Context, key string, now time.Time) (Challenge, error) {
	res, err := a.c.GetItem(ctx, &dynamodb.GetItemInput{
		TableName: &a.table, Key: ddbKey(kindChallenge, key), ConsistentRead: ptr(true),
	})
	if err != nil {
		return Challenge{}, err
	}
	if res.Item == nil || numVal(res.Item, "deleteAfter") <= now.Unix() {
		return Challenge{}, ErrNotFound
	}
	return Challenge{
		ChallengeIDHash:   strVal(res.Item, "challengeIdHash"),
		BookingID:         strVal(res.Item, "bookingId"),
		TokenHash:         strVal(res.Item, "tokenHash"),
		PhoneHash:         strVal(res.Item, "phoneHash"),
		BrowserHash:       strVal(res.Item, "browserHash"),
		ProviderReference: strVal(res.Item, "providerReference"),
		Guesses:           int(numVal(res.Item, "guesses")),
		MaxGuesses:        int(numVal(res.Item, "maxGuesses")),
		ExpiresAt:         time.Unix(numVal(res.Item, "deleteAfter"), 0),
	}, nil
}

// BumpChallengeGuess atomically increments guesses on a live matching challenge.
func (a *AWS) BumpChallengeGuess(ctx context.Context, key, challengeIDHash string, now time.Time) (int, error) {
	res, err := a.c.UpdateItem(ctx, &dynamodb.UpdateItemInput{
		TableName:                &a.table,
		Key:                      ddbKey(kindChallenge, key),
		UpdateExpression:         ptr("ADD guesses :one"),
		ConditionExpression:      ptr("attribute_exists(id) AND challengeIdHash = :cid AND #exp > :now AND guesses < maxGuesses"),
		ExpressionAttributeNames: map[string]string{"#exp": "deleteAfter"},
		ExpressionAttributeValues: map[string]types.AttributeValue{
			":one": num(1), ":cid": str(challengeIDHash), ":now": num(now.Unix()),
		},
		ReturnValues: types.ReturnValueAllNew,
	})
	if isConditional(err) {
		return 0, ErrNotFound
	}
	if err != nil {
		return 0, err
	}
	return int(numVal(res.Attributes, "guesses")), nil
}

// ConsumeChallenge atomically deletes a live challenge matching challengeIDHash after a successful reserved attempt.
func (a *AWS) ConsumeChallenge(ctx context.Context, key, challengeIDHash string, now time.Time) error {
	_, err := a.c.DeleteItem(ctx, &dynamodb.DeleteItemInput{
		TableName:                &a.table,
		Key:                      ddbKey(kindChallenge, key),
		ConditionExpression:      ptr("attribute_exists(id) AND challengeIdHash = :cid AND #exp > :now"),
		ExpressionAttributeNames: map[string]string{"#exp": "deleteAfter"},
		ExpressionAttributeValues: map[string]types.AttributeValue{
			":cid": str(challengeIDHash), ":now": num(now.Unix()),
		},
	})
	if isConditional(err) {
		return ErrNotFound
	}
	return err
}

// DeleteChallenge removes only the specified challenge, never a newer replacement.
func (a *AWS) DeleteChallenge(ctx context.Context, key, challengeIDHash string) error {
	_, err := a.c.DeleteItem(ctx, &dynamodb.DeleteItemInput{
		TableName: &a.table, Key: ddbKey(kindChallenge, key),
		ConditionExpression:       ptr("challengeIdHash = :cid"),
		ExpressionAttributeValues: map[string]types.AttributeValue{":cid": str(challengeIDHash)},
	})
	if isConditional(err) {
		return nil
	}
	return err
}

// PutSession writes a customer verification grant under sessionHash.
func (a *AWS) PutSession(ctx context.Context, sessionHash string, s Session) error {
	_, err := a.c.PutItem(ctx, &dynamodb.PutItemInput{TableName: &a.table, Item: sessionItem(sessionHash, s)})
	return err
}

func sessionItem(sessionHash string, s Session) map[string]types.AttributeValue {
	item := ddbKey(kindSession, sessionHash)
	item["bookingId"] = str(s.BookingID)
	item["tokenHash"] = str(s.TokenHash)
	item["phoneHash"] = str(s.PhoneHash)
	if s.BrowserHash != "" {
		item["browserHash"] = str(s.BrowserHash)
	}
	item["deleteAfter"] = num(s.ExpiresAt.Unix())
	return item
}

// GetSession reads a live session strongly consistently.
func (a *AWS) GetSession(ctx context.Context, sessionHash string, now time.Time) (Session, error) {
	res, err := a.c.GetItem(ctx, &dynamodb.GetItemInput{
		TableName: &a.table, Key: ddbKey(kindSession, sessionHash), ConsistentRead: ptr(true),
	})
	if err != nil {
		return Session{}, err
	}
	if res.Item == nil || numVal(res.Item, "deleteAfter") <= now.Unix() {
		return Session{}, ErrNotFound
	}
	return Session{
		BookingID:   strVal(res.Item, "bookingId"),
		TokenHash:   strVal(res.Item, "tokenHash"),
		PhoneHash:   strVal(res.Item, "phoneHash"),
		BrowserHash: strVal(res.Item, "browserHash"),
		ExpiresAt:   time.Unix(numVal(res.Item, "deleteAfter"), 0),
	}, nil
}

// DeleteSession removes a session item.
func (a *AWS) DeleteSession(ctx context.Context, sessionHash string) error {
	_, err := a.c.DeleteItem(ctx, &dynamodb.DeleteItemInput{
		TableName: &a.table, Key: ddbKey(kindSession, sessionHash),
	})
	return err
}

// ConsumeDirectory atomically redeems a live, directory-only grant.
func (a *AWS) ConsumeDirectory(ctx context.Context, sessionHash string, now time.Time) error {
	_, err := a.c.DeleteItem(ctx, &dynamodb.DeleteItemInput{
		TableName: &a.table, Key: ddbKey(kindSession, sessionHash),
		ConditionExpression:       ptr("attribute_exists(id) AND deleteAfter > :now AND bookingId = :empty AND tokenHash = :empty"),
		ExpressionAttributeValues: map[string]types.AttributeValue{":now": num(now.Unix()), ":empty": str("")},
	})
	if isConditional(err) {
		return ErrNotFound
	}
	return err
}

// ExchangeCheckout atomically consumes a scoped checkout grant and issues one booking session.
func (a *AWS) ExchangeCheckout(ctx context.Context, grantHash string, scope Session, now time.Time, sessionHash string, session Session) error {
	_, err := a.c.TransactWriteItems(ctx, &dynamodb.TransactWriteItemsInput{
		TransactItems: []types.TransactWriteItem{
			{Delete: &types.Delete{
				TableName: &a.table, Key: ddbKey(kindSession, grantHash),
				ConditionExpression: ptr("deleteAfter > :now AND bookingId = :empty AND tokenHash = :hold AND phoneHash = :phone AND browserHash = :browser"),
				ExpressionAttributeValues: map[string]types.AttributeValue{
					":now": num(now.Unix()), ":empty": str(""), ":hold": str(scope.TokenHash),
					":phone": str(scope.PhoneHash), ":browser": str(scope.BrowserHash),
				},
			}},
			{Put: &types.Put{
				TableName: &a.table, Item: sessionItem(sessionHash, session),
				ConditionExpression: ptr("attribute_not_exists(id)"),
			}},
		},
	})
	var cancelled *types.TransactionCanceledException
	if errors.As(err, &cancelled) && len(cancelled.CancellationReasons) != 0 &&
		cancelled.CancellationReasons[0].Code != nil && *cancelled.CancellationReasons[0].Code == "ConditionalCheckFailed" {
		return ErrNotFound
	}
	return err
}

// CooldownUntil returns the active cooldown expiry for scope, or zero time when none is live.
func (a *AWS) CooldownUntil(ctx context.Context, scope string, now time.Time) (time.Time, error) {
	res, err := a.c.GetItem(ctx, &dynamodb.GetItemInput{
		TableName: &a.table, Key: ddbKey(kindCooldown, scope), ConsistentRead: ptr(true),
	})
	if err != nil {
		return time.Time{}, err
	}
	exp := numVal(res.Item, "deleteAfter")
	if res.Item == nil || exp <= now.Unix() {
		return time.Time{}, nil
	}
	return time.Unix(exp, 0), nil
}

// ClaimCooldown atomically reserves one send for the browser and token.
func (a *AWS) ClaimCooldown(ctx context.Context, scope string, now, until time.Time) (bool, error) {
	item := ddbKey(kindCooldown, scope)
	item["deleteAfter"] = num(until.Unix())
	_, err := a.c.PutItem(ctx, &dynamodb.PutItemInput{
		TableName: &a.table, Item: item,
		ConditionExpression:       ptr("attribute_not_exists(id) OR deleteAfter <= :now"),
		ExpressionAttributeValues: map[string]types.AttributeValue{":now": num(now.Unix())},
	})
	if isConditional(err) {
		return false, nil
	}
	return err == nil, err
}

// Attempts returns the live attempt count for scope.
func (a *AWS) Attempts(ctx context.Context, scope string, now time.Time) (int, error) {
	res, err := a.c.GetItem(ctx, &dynamodb.GetItemInput{
		TableName: &a.table, Key: ddbKey(kindAttempts, scope), ConsistentRead: ptr(true),
	})
	if err != nil {
		return 0, err
	}
	if res.Item == nil || numVal(res.Item, "deleteAfter") <= now.Unix() {
		return 0, nil
	}
	return int(numVal(res.Item, "count")), nil
}

// RecordAttempt increments the counter for scope inside window.
func (a *AWS) RecordAttempt(ctx context.Context, scope string, now time.Time, window time.Duration) (int, error) {
	end := now.Add(window).Unix()
	for range 3 {
		res, err := a.c.UpdateItem(ctx, &dynamodb.UpdateItemInput{
			TableName: &a.table, Key: ddbKey(kindAttempts, scope),
			UpdateExpression:          ptr("SET #exp = if_not_exists(#exp, :end) ADD #n :one"),
			ConditionExpression:       ptr("attribute_not_exists(id) OR #exp > :now"),
			ExpressionAttributeNames:  map[string]string{"#n": "count", "#exp": "deleteAfter"},
			ExpressionAttributeValues: map[string]types.AttributeValue{":one": num(1), ":end": num(end), ":now": num(now.Unix())},
			ReturnValues:              types.ReturnValueAllNew,
		})
		if !isConditional(err) {
			if err != nil {
				return 0, err
			}
			return int(numVal(res.Attributes, "count")), nil
		}
		item := ddbKey(kindAttempts, scope)
		item["count"], item["deleteAfter"] = num(1), num(end)
		_, err = a.c.PutItem(ctx, &dynamodb.PutItemInput{
			TableName: &a.table, Item: item,
			ConditionExpression:       ptr("attribute_not_exists(id) OR deleteAfter <= :now"),
			ExpressionAttributeValues: map[string]types.AttributeValue{":now": num(now.Unix())},
		})
		if !isConditional(err) {
			return 1, err
		}
	}
	return 0, ErrUnavailable
}

// RecordCodeConsent keeps the code request evidence without storing the raw number or code.
func (a *AWS) RecordCodeConsent(ctx context.Context, c CodeConsent) error {
	item := ddbKey(kindCodeConsent, c.Reference)
	item["phoneHash"], item["version"] = str(c.PhoneHash), str(c.Version)
	item["requestedAt"], item["deleteAfter"] = num(c.RequestedAt.Unix()), num(c.ExpiresAt.Unix())
	_, err := a.c.PutItem(ctx, &dynamodb.PutItemInput{TableName: &a.table, Item: item})
	return err
}

// RecordDevSMS stores a dev-only fake SMS record with a short TTL.
func (a *AWS) RecordDevSMS(ctx context.Context, rec DevRecord, expires time.Time) error {
	item := ddbKey(kindDevOutbox, rec.ID)
	item["to"] = str(rec.To)
	item["body"] = str(rec.Body)
	item["sentAt"] = str(rec.SentAt)
	item["deleteAfter"] = num(expires.Unix())
	_, err := a.c.PutItem(ctx, &dynamodb.PutItemInput{TableName: &a.table, Item: item})
	return err
}

// GetDevSMS reads the unexpired, private fake message for the given verification reference.
func (a *AWS) GetDevSMS(ctx context.Context, reference string, now time.Time) (DevRecord, error) {
	res, err := a.c.GetItem(ctx, &dynamodb.GetItemInput{
		TableName: &a.table, Key: ddbKey(kindDevOutbox, reference), ConsistentRead: ptr(true),
	})
	if err != nil {
		return DevRecord{}, err
	}
	if res.Item == nil || numVal(res.Item, "deleteAfter") <= now.Unix() {
		return DevRecord{}, ErrNotFound
	}
	return devRecord(res.Item), nil
}

func devRecord(item map[string]types.AttributeValue) DevRecord {
	return DevRecord{ID: strVal(item, "id"), To: strVal(item, "to"), Body: strVal(item, "body"), SentAt: strVal(item, "sentAt")}
}

// ListDevSMS queries recent live dev fake SMS records, newest first.
func (a *AWS) ListDevSMS(ctx context.Context, now time.Time, limit int) ([]DevRecord, error) {
	if limit <= 0 || limit > 50 {
		limit = 20
	}
	lim := int32(limit) // #nosec G115 -- clamped to 1..50
	forward := false
	res, err := a.c.Query(ctx, &dynamodb.QueryInput{
		TableName:                 &a.table,
		KeyConditionExpression:    ptr("kind = :k"),
		ExpressionAttributeValues: map[string]types.AttributeValue{":k": str(kindDevOutbox)},
		ScanIndexForward:          &forward,
		Limit:                     &lim,
		ConsistentRead:            ptr(true),
	})
	if err != nil {
		return nil, err
	}
	out := make([]DevRecord, 0, len(res.Items))
	for _, it := range res.Items {
		if numVal(it, "deleteAfter") <= now.Unix() {
			continue
		}
		out = append(out, devRecord(it))
	}
	return out, nil
}

func isConditional(err error) bool {
	var ce *types.ConditionalCheckFailedException
	return errors.As(err, &ce)
}

func str(v string) types.AttributeValue { return &types.AttributeValueMemberS{Value: v} }
func num(v int64) types.AttributeValue {
	return &types.AttributeValueMemberN{Value: strconv.FormatInt(v, 10)}
}
func ptr[T any](v T) *T { return &v }

func strVal(it map[string]types.AttributeValue, k string) string {
	if v, ok := it[k].(*types.AttributeValueMemberS); ok {
		return v.Value
	}
	return ""
}

func numVal(it map[string]types.AttributeValue, k string) int64 {
	if v, ok := it[k].(*types.AttributeValueMemberN); ok {
		i, _ := strconv.ParseInt(v.Value, 10, 64)
		return i
	}
	return 0
}
