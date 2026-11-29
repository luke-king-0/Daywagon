package stock

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"

	"github.com/luke-king-0/ReadyBorrow/api/internal/calendar"
)

const (
	maxSweep       = 100
	holdTTLDays    = 30
	pendingPK      = "PENDING"
	condFailed     = "ConditionalCheckFailed"
	holdSK         = "HOLD"
	dayPrefix      = "DAY#"
	sweepKeySuffix = "#~" // sorts after every hex id, so a hold expiring exactly at now is included
)

// client is the slice of the DynamoDB client we use.
type client interface {
	GetItem(ctx context.Context, in *dynamodb.GetItemInput, optFns ...func(*dynamodb.Options)) (*dynamodb.GetItemOutput, error)
	Query(ctx context.Context, in *dynamodb.QueryInput, optFns ...func(*dynamodb.Options)) (*dynamodb.QueryOutput, error)
	TransactWriteItems(ctx context.Context, in *dynamodb.TransactWriteItemsInput, optFns ...func(*dynamodb.Options)) (*dynamodb.TransactWriteItemsOutput, error)
}

// AWS is a Store backed by DynamoDB transactions.
type AWS struct {
	c      client
	table  string
	limits map[string]int
	// now and randRead are swapped in tests.
	now      func() time.Time
	randRead func([]byte) (int, error)
}

// NewAWS wraps a DynamoDB client.
func NewAWS(c *dynamodb.Client, table string, limits map[string]int) *AWS {
	return newAWS(c, table, limits)
}

func newAWS(c client, table string, limits map[string]int) *AWS {
	return &AWS{c: c, table: table, limits: limits, now: time.Now, randRead: rand.Read}
}

// Hold writes every day counter, the hold and its pending index in one transaction. A failed limit condition on
// any counter cancels it all and returns ErrSoldOut.
func (a *AWS) Hold(ctx context.Context, req HoldReq) (string, error) {
	if err := validate(a.limits, req); err != nil {
		return "", err
	}
	// A need above the limit would pass attribute_not_exists on an empty day, so refuse it here.
	if overLimit(a.limits, req.Need) {
		return "", ErrSoldOut
	}
	raw := make([]byte, 16)
	if _, err := a.randRead(raw); err != nil {
		return "", err
	}
	id := hex.EncodeToString(raw)
	exp := req.ExpiresAt.UTC()
	expStr := exp.Format(time.RFC3339)

	var items []types.TransactWriteItem
	for _, d := range req.Days {
		for _, t := range Types {
			q := req.Need[t]
			if q <= 0 {
				continue
			}
			items = append(items, types.TransactWriteItem{Update: &types.Update{
				TableName:                 &a.table,
				Key:                       dayKey(t, d),
				UpdateExpression:          ptr("ADD #h :q"),
				ConditionExpression:       ptr("attribute_not_exists(#h) OR #h <= :lim"),
				ExpressionAttributeNames:  map[string]string{"#h": "held"},
				ExpressionAttributeValues: map[string]types.AttributeValue{":q": numInt(q), ":lim": numInt(a.limits[t] - q)},
			}})
		}
	}
	days := len(items)

	hold := map[string]types.AttributeValue{
		"pk":        str("HOLD#" + id),
		"sk":        str(holdSK),
		"status":    str(StatusPending),
		"expiresAt": str(expStr),
		"items":     encodeItems(req.Days, req.Need),
		"createdAt": str(a.now().UTC().Format(time.RFC3339)),
		"ttl":       numInt(int(exp.AddDate(0, 0, holdTTLDays).Unix())),
	}
	items = append(items,
		types.TransactWriteItem{Put: &types.Put{
			TableName:           &a.table,
			Item:                hold,
			ConditionExpression: ptr("attribute_not_exists(pk)"),
		}},
		types.TransactWriteItem{Put: &types.Put{
			TableName: &a.table,
			Item:      map[string]types.AttributeValue{"pk": str(pendingPK), "sk": str(pendingSK(expStr, id)), "holdId": str(id)},
		}},
	)

	if _, err := a.c.TransactWriteItems(ctx, &dynamodb.TransactWriteItemsInput{TransactItems: items}); err != nil {
		var tc *types.TransactionCanceledException
		if errors.As(err, &tc) {
			for i, r := range tc.CancellationReasons {
				if i < days && r.Code != nil && *r.Code == condFailed {
					return "", ErrSoldOut
				}
			}
		}
		return "", err
	}
	return id, nil
}

// Release reverses a pending hold in one transaction. A hold that is not pending, or unknown, is a no-op.
func (a *AWS) Release(ctx context.Context, id string) error {
	h, err := a.get(ctx, id)
	if err != nil || h == nil || h.status != StatusPending {
		return err
	}
	items := []types.TransactWriteItem{{Update: &types.Update{
		TableName:                 &a.table,
		Key:                       holdKey(id),
		UpdateExpression:          ptr("SET #s = :released"),
		ConditionExpression:       ptr("#s = :pending"),
		ExpressionAttributeNames:  map[string]string{"#s": "status"},
		ExpressionAttributeValues: map[string]types.AttributeValue{":released": str(StatusReleased), ":pending": str(StatusPending)},
	}}}
	for _, d := range h.days {
		for _, t := range Types {
			q := h.need[t]
			if q <= 0 {
				continue
			}
			items = append(items, types.TransactWriteItem{Update: &types.Update{
				TableName:                 &a.table,
				Key:                       dayKey(t, d),
				UpdateExpression:          ptr("ADD #h :q"),
				ExpressionAttributeNames:  map[string]string{"#h": "held"},
				ExpressionAttributeValues: map[string]types.AttributeValue{":q": numInt(-q)},
			}})
		}
	}
	items = append(items, a.deleteIndex(h.expiresAt, id))
	if _, err := a.c.TransactWriteItems(ctx, &dynamodb.TransactWriteItemsInput{TransactItems: items}); err != nil {
		if conditionFailed(err) {
			return nil
		}
		return err
	}
	return nil
}

// Confirm marks a pending hold confirmed and drops its ttl so it persists.
func (a *AWS) Confirm(ctx context.Context, id string) error {
	h, err := a.get(ctx, id)
	if err != nil {
		return err
	}
	if h == nil {
		return ErrNotPending
	}
	switch h.status {
	case StatusConfirmed:
		return nil
	case StatusReleased:
		return ErrNotPending
	}
	items := []types.TransactWriteItem{
		{Update: &types.Update{
			TableName:                 &a.table,
			Key:                       holdKey(id),
			UpdateExpression:          ptr("SET #s = :confirmed REMOVE #ttl"),
			ConditionExpression:       ptr("#s = :pending"),
			ExpressionAttributeNames:  map[string]string{"#s": "status", "#ttl": "ttl"},
			ExpressionAttributeValues: map[string]types.AttributeValue{":confirmed": str(StatusConfirmed), ":pending": str(StatusPending)},
		}},
		a.deleteIndex(h.expiresAt, id),
	}
	if _, err := a.c.TransactWriteItems(ctx, &dynamodb.TransactWriteItemsInput{TransactItems: items}); err != nil {
		if !conditionFailed(err) {
			return err
		}
		// Lost a race with Release or another Confirm: re-read to decide.
		cur, gerr := a.get(ctx, id)
		if gerr != nil {
			return gerr
		}
		if cur != nil && cur.status == StatusConfirmed {
			return nil
		}
		return ErrNotPending
	}
	return nil
}

// Used queries each type's day items between from and to inclusive.
func (a *AWS) Used(ctx context.Context, from, to calendar.Date) (map[calendar.Date]map[string]int, error) {
	out := map[calendar.Date]map[string]int{}
	for _, t := range Types {
		var start map[string]types.AttributeValue
		for {
			res, err := a.c.Query(ctx, &dynamodb.QueryInput{
				TableName:                 &a.table,
				KeyConditionExpression:    ptr("pk = :pk AND sk BETWEEN :from AND :to"),
				ExpressionAttributeValues: map[string]types.AttributeValue{":pk": str("STOCK#" + t), ":from": str(dayPrefix + string(from)), ":to": str(dayPrefix + string(to))},
				ConsistentRead:            ptr(true),
				ExclusiveStartKey:         start,
			})
			if err != nil {
				return nil, err
			}
			for _, it := range res.Items {
				sk, ok := stringAttr(it, "sk")
				if !ok || !strings.HasPrefix(sk, dayPrefix) {
					return nil, fmt.Errorf("stock: malformed day item for %s", t)
				}
				n, err := intAttr(it, "held")
				if err != nil {
					return nil, err
				}
				d := calendar.Date(strings.TrimPrefix(sk, dayPrefix))
				if out[d] == nil {
					out[d] = map[string]int{}
				}
				out[d][t] = n
			}
			if len(res.LastEvaluatedKey) == 0 {
				break
			}
			start = res.LastEvaluatedKey
		}
	}
	return out, nil
}

// Sweep releases up to limit pending holds that expire at or before now. It keeps going past a failed release
// and returns the failures joined.
func (a *AWS) Sweep(ctx context.Context, now time.Time, limit int) (int, error) {
	in := &dynamodb.QueryInput{
		TableName:              &a.table,
		KeyConditionExpression: ptr("pk = :pk AND sk <= :max"),
		ExpressionAttributeValues: map[string]types.AttributeValue{
			":pk":  str(pendingPK),
			":max": str(now.UTC().Format(time.RFC3339) + sweepKeySuffix),
		},
		ConsistentRead: ptr(true),
	}
	if limit > 0 {
		in.Limit = ptr(int32(min(limit, maxSweep))) // #nosec G115 -- capped
	}
	res, err := a.c.Query(ctx, in)
	if err != nil {
		return 0, err
	}
	var errs []error
	n := 0
	for _, it := range res.Items {
		sk, _ := stringAttr(it, "sk")
		_, id, ok := strings.Cut(sk, "#")
		if !ok {
			errs = append(errs, fmt.Errorf("stock: malformed pending key %q", sk))
			continue
		}
		if err := a.Release(ctx, id); err != nil {
			errs = append(errs, err)
			continue
		}
		n++
	}
	return n, errors.Join(errs...)
}

type holdRecord struct {
	status    string
	expiresAt string
	days      []calendar.Date
	need      Need
}

// get reads a hold strongly consistently. A missing hold returns nil.
func (a *AWS) get(ctx context.Context, id string) (*holdRecord, error) {
	res, err := a.c.GetItem(ctx, &dynamodb.GetItemInput{TableName: &a.table, Key: holdKey(id), ConsistentRead: ptr(true)})
	if err != nil {
		return nil, err
	}
	if len(res.Item) == 0 {
		return nil, nil
	}
	h := &holdRecord{}
	var ok1, ok2 bool
	h.status, ok1 = stringAttr(res.Item, "status")
	h.expiresAt, ok2 = stringAttr(res.Item, "expiresAt")
	if !ok1 || !ok2 {
		return nil, fmt.Errorf("stock: malformed hold %s", id)
	}
	h.days, h.need, err = decodeItems(res.Item["items"])
	if err != nil {
		return nil, fmt.Errorf("stock: malformed hold %s: %w", id, err)
	}
	return h, nil
}

func (a *AWS) deleteIndex(expiresAt, id string) types.TransactWriteItem {
	return types.TransactWriteItem{Delete: &types.Delete{
		TableName: &a.table,
		Key:       map[string]types.AttributeValue{"pk": str(pendingPK), "sk": str(pendingSK(expiresAt, id))},
	}}
}

func conditionFailed(err error) bool {
	var tc *types.TransactionCanceledException
	if !errors.As(err, &tc) {
		return false
	}
	for _, r := range tc.CancellationReasons {
		if r.Code != nil && *r.Code == condFailed {
			return true
		}
	}
	return false
}

func dayKey(t string, d calendar.Date) map[string]types.AttributeValue {
	return map[string]types.AttributeValue{"pk": str("STOCK#" + t), "sk": str(dayPrefix + string(d))}
}

func holdKey(id string) map[string]types.AttributeValue {
	return map[string]types.AttributeValue{"pk": str("HOLD#" + id), "sk": str(holdSK)}
}

func pendingSK(expiresAt, id string) string { return expiresAt + "#" + id }

// encodeItems stores the exact days and per-type quantities so Release can reverse them.
func encodeItems(days []calendar.Date, need Need) types.AttributeValue {
	ds := make([]types.AttributeValue, len(days))
	for i, d := range days {
		ds[i] = str(string(d))
	}
	n := map[string]types.AttributeValue{}
	for _, t := range Types {
		if q := need[t]; q > 0 {
			n[t] = numInt(q)
		}
	}
	return &types.AttributeValueMemberM{Value: map[string]types.AttributeValue{
		"days": &types.AttributeValueMemberL{Value: ds},
		"need": &types.AttributeValueMemberM{Value: n},
	}}
}

func decodeItems(av types.AttributeValue) ([]calendar.Date, Need, error) {
	m, ok := av.(*types.AttributeValueMemberM)
	if !ok {
		return nil, nil, errors.New("items missing")
	}
	dl, ok := m.Value["days"].(*types.AttributeValueMemberL)
	if !ok {
		return nil, nil, errors.New("days missing")
	}
	nm, ok := m.Value["need"].(*types.AttributeValueMemberM)
	if !ok {
		return nil, nil, errors.New("need missing")
	}
	var days []calendar.Date
	for _, v := range dl.Value {
		s, ok := v.(*types.AttributeValueMemberS)
		if !ok {
			return nil, nil, errors.New("bad day")
		}
		days = append(days, calendar.Date(s.Value))
	}
	need := Need{}
	for t, v := range nm.Value {
		n, ok := v.(*types.AttributeValueMemberN)
		if !ok {
			return nil, nil, errors.New("bad quantity")
		}
		q, err := strconv.Atoi(n.Value)
		if err != nil {
			return nil, nil, err
		}
		need[t] = q
	}
	return days, need, nil
}

func stringAttr(it map[string]types.AttributeValue, k string) (string, bool) {
	v, ok := it[k].(*types.AttributeValueMemberS)
	if !ok {
		return "", false
	}
	return v.Value, true
}

func intAttr(it map[string]types.AttributeValue, k string) (int, error) {
	v, ok := it[k].(*types.AttributeValueMemberN)
	if !ok {
		return 0, fmt.Errorf("stock: attribute %q missing or not a number", k)
	}
	return strconv.Atoi(v.Value)
}

func str(s string) types.AttributeValue { return &types.AttributeValueMemberS{Value: s} }
func numInt(n int) types.AttributeValue { return &types.AttributeValueMemberN{Value: strconv.Itoa(n)} }
func ptr[T any](v T) *T                 { return &v }
