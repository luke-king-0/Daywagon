package stock

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	mrand "math/rand/v2"
	"slices"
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
	conflictCode   = "TransactionConflict"
	maxAttempts    = 6
	backoffBase    = 20 * time.Millisecond
	backoffCap     = 300 * time.Millisecond
	holdAttempts   = 3
	sweepKeySuffix = "#~" // sorts after every hex id, so a hold expiring exactly at now is included
	pendingExpiry  = "#s = :pending AND expiresAt = :old"
)

var errExpiryDuringRetry = errors.New("stock: hold expiry crossed during conflict retry")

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
	sleep    func(ctx context.Context, d time.Duration) error
}

// NewAWS wraps a DynamoDB client.
func NewAWS(c *dynamodb.Client, table string, limits map[string]int) *AWS {
	return newAWS(c, table, limits)
}

func newAWS(c client, table string, limits map[string]int) *AWS {
	return &AWS{c: c, table: table, limits: limits, now: time.Now, randRead: rand.Read, sleep: sleepCtx}
}

// Hold writes every day counter, the hold and its pending index in one transaction. A failed limit condition on
// any counter cancels it all and returns ErrSoldOut. A TransactionConflict with other transactions is retried up to
// 6 times with backoff; if it persists, Hold returns ErrConflict and nothing is written.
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
		for _, t := range sortedKeys(req.Need) {
			q := req.Need[t]
			if q <= 0 {
				continue
			}
			items = append(items, a.dayCounterUpdate(t, d, q))
		}
	}
	days := len(items)

	hold := map[string]types.AttributeValue{
		"pk":         str("HOLD#" + id),
		"sk":         str(holdSK),
		"recordType": str("checkoutHold"),
		"holdId":     str(id),
		"status":     str(StatusPending),
		"expiresAt":  str(expStr),
		"items":      encodeItems(req.Days, req.Need),
		"createdAt":  str(a.now().UTC().Format(time.RFC3339)),
	}
	if t := req.Trip; t != (Trip{}) {
		hold["trip"] = encodeTrip(t)
	}
	items = append(items,
		types.TransactWriteItem{Put: &types.Put{
			TableName:           &a.table,
			Item:                hold,
			ConditionExpression: ptr("attribute_not_exists(pk)"),
		}},
		types.TransactWriteItem{Put: &types.Put{
			TableName: &a.table,
			Item:      pendingAttrs(expStr, id),
		}},
	)

	if err := a.transact(ctx, items); err != nil {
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
	for range holdAttempts {
		h, err := a.get(ctx, id)
		if err != nil || h == nil || h.status != StatusPending {
			return err
		}
		if err := a.releasePending(ctx, id, h); !conditionFailed(err) {
			return err
		}
	}
	return ErrConflict
}

// releasePending releases only the exact expiry that was read. An extension moves the expiry index atomically.
func (a *AWS) releasePending(ctx context.Context, id string, h *holdRecord) error {
	items := []types.TransactWriteItem{{Update: &types.Update{
		TableName:                &a.table,
		Key:                      holdKey(id),
		UpdateExpression:         ptr("SET #s = :released, #ttl = :ttl"),
		ConditionExpression:      ptr(pendingExpiry),
		ExpressionAttributeNames: map[string]string{"#s": "status", "#ttl": "ttl"},
		ExpressionAttributeValues: map[string]types.AttributeValue{
			":released": str(StatusReleased), ":pending": str(StatusPending), ":old": str(h.expiresAt),
			":ttl": numInt(int(a.now().UTC().AddDate(0, 0, holdTTLDays).Unix())),
		},
	}}}
	for _, d := range h.days {
		for _, t := range sortedKeys(h.need) {
			q := h.need[t]
			if q <= 0 {
				continue
			}
			items = append(items, a.dayCounterUpdate(t, d, -q))
		}
	}
	items = append(items, a.deleteIndex(h.expiresAt, id))
	return a.transact(ctx, items)
}

// Confirm marks a pending, unexpired hold confirmed and removes any legacy TTL.
func (a *AWS) Confirm(ctx context.Context, id string) error {
	for range holdAttempts {
		h, err := a.get(ctx, id)
		if err != nil {
			return err
		}
		if h == nil {
			return ErrNotPending
		}
		if h.status == StatusConfirmed {
			return nil
		}
		if h.status != StatusPending {
			return ErrNotPending
		}
		update := a.unexpiredUpdate(id, h.expiresAt, "SET #s = :confirmed REMOVE #ttl")
		update.ExpressionAttributeValues[":confirmed"] = str(StatusConfirmed)
		err = a.transactBeforeExpiry(ctx, h.expiresAt, update, a.deleteIndex(h.expiresAt, id))
		if !conditionFailed(err) && !errors.Is(err, errExpiryDuringRetry) {
			return err
		}
	}
	return ErrConflict
}

// Used queries each type's day items between from and to inclusive.
func (a *AWS) Used(ctx context.Context, from, to calendar.Date) (map[calendar.Date]map[string]int, error) {
	out := map[calendar.Date]map[string]int{}
	for _, t := range sortedKeys(a.limits) {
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
// and returns the failures joined. An index item whose hold is missing, confirmed or released is an orphan: Sweep
// deletes it rather than releasing, and does not count it.
func (a *AWS) Sweep(ctx context.Context, now time.Time, limit int) (int, error) {
	cutoff := now.UTC().Format(time.RFC3339)
	in := &dynamodb.QueryInput{
		TableName:              &a.table,
		KeyConditionExpression: ptr("pk = :pk AND sk <= :max"),
		ExpressionAttributeValues: map[string]types.AttributeValue{
			":pk":  str(pendingPK),
			":max": str(cutoff + sweepKeySuffix),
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
		exp, id, ok := strings.Cut(sk, "#")
		if !ok || exp == "" || id == "" {
			errs = append(errs, fmt.Errorf("stock: malformed pending key %q", sk))
			continue
		}
		if exp > cutoff {
			continue
		}
		h, err := a.get(ctx, id)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if h == nil || h.status != StatusPending {
			if err := a.transact(ctx, []types.TransactWriteItem{a.deleteIndex(exp, id)}); err != nil {
				errs = append(errs, err)
			}
			continue
		}
		// An extension moves the lookup. A stale query result must never release the current allocation.
		if h.expiresAt != exp {
			continue
		}
		if err := a.releasePending(ctx, id, h); conditionFailed(err) {
			continue
		} else if err != nil {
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
	trip      Trip
	freed     []calendar.Date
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
	// Holds made before trips were recorded have none.
	h.trip = decodeTrip(res.Item["trip"])
	h.freed = decodeDays(res.Item["freed"])
	return h, nil
}

// Get implements Store.
func (a *AWS) Get(ctx context.Context, id string) (Info, error) {
	h, err := a.get(ctx, id)
	if err != nil {
		return Info{}, err
	}
	if h == nil {
		return Info{}, ErrNotFound
	}
	exp, err := time.Parse(time.RFC3339, h.expiresAt)
	if err != nil {
		return Info{}, fmt.Errorf("stock: malformed hold %s: %w", id, err)
	}
	return Info{Status: h.status, ExpiresAt: exp, Days: h.days, Need: h.need, Trip: h.trip, Freed: h.freed}, nil
}

// Extend moves an unexpired pending hold's expiry and expiry index in one transaction, removing any legacy TTL.
func (a *AWS) Extend(ctx context.Context, id string, until time.Time) error {
	newExp := until.UTC().Format(time.RFC3339)
	for range holdAttempts {
		h, err := a.get(ctx, id)
		if err != nil {
			return err
		}
		if h == nil || h.status != StatusPending {
			return ErrNotPending
		}
		update := a.unexpiredUpdate(id, h.expiresAt, "SET expiresAt = :new REMOVE #ttl")
		update.ExpressionAttributeValues[":new"] = str(newExp)
		var indexWrites []types.TransactWriteItem
		if h.expiresAt != newExp {
			indexWrites = append(indexWrites, a.deleteIndex(h.expiresAt, id), types.TransactWriteItem{Put: &types.Put{
				TableName: &a.table,
				Item:      pendingAttrs(newExp, id),
			}})
		}
		err = a.transactBeforeExpiry(ctx, h.expiresAt, update, indexWrites...)
		if !conditionFailed(err) && !errors.Is(err, errExpiryDuringRetry) {
			return err
		}
	}
	return ErrConflict
}

func (a *AWS) unexpiredUpdate(id, expiry, expression string) *types.Update {
	return &types.Update{
		TableName:                &a.table,
		Key:                      holdKey(id),
		UpdateExpression:         ptr(expression),
		ConditionExpression:      ptr(pendingExpiry + " AND expiresAt > :now"),
		ExpressionAttributeNames: map[string]string{"#s": "status", "#ttl": "ttl"},
		ExpressionAttributeValues: map[string]types.AttributeValue{
			":pending": str(StatusPending), ":old": str(expiry),
		},
	}
}

func (a *AWS) transactBeforeExpiry(ctx context.Context, expiry string, update *types.Update, indexWrites ...types.TransactWriteItem) error {
	attempted := false
	return a.transactRetry(ctx, func() ([]types.TransactWriteItem, error) {
		// The time must be fresh on every attempt, including retries after a transaction conflict.
		now := a.now().UTC().Format(time.RFC3339)
		if expiry <= now {
			if attempted {
				return nil, errExpiryDuringRetry
			}
			return nil, ErrNotPending
		}
		attempted = true
		attempt := *update
		attempt.ExpressionAttributeValues = maps.Clone(update.ExpressionAttributeValues)
		attempt.ExpressionAttributeValues[":now"] = str(now)
		items := append([]types.TransactWriteItem{{Update: &attempt}}, indexWrites...)
		return items, nil
	})
}

// FreeDays subtracts the hold's per-day need on each requested day that belongs to the hold and is not freed yet. Days
// go in chunks of MaxFreeDaysPerTx (3 types per day plus one hold update, at most 91 items). Each chunk is one
// transaction that also appends its days to the hold's freed list, conditioned on the hold being confirmed and the
// chunk's first day not being freed already, so a crash or retry between chunks never subtracts a day twice.
func (a *AWS) FreeDays(ctx context.Context, id string, days []calendar.Date) error {
	h, err := a.get(ctx, id)
	if err != nil {
		return err
	}
	if h == nil {
		return ErrNotFound
	}
	if h.status != StatusConfirmed {
		return ErrNotConfirmed
	}
	return a.freeChunks(ctx, id, h, days, false)
}

// ReleaseConfirmed frees every day not yet freed and marks the hold released, the status flip riding in the last
// chunk's hold update. A hold with nothing left to free just gets the status flip.
func (a *AWS) ReleaseConfirmed(ctx context.Context, id string) error {
	h, err := a.get(ctx, id)
	if err != nil {
		return err
	}
	if h == nil {
		return ErrNotFound
	}
	switch h.status {
	case StatusReleased:
		return nil
	case StatusPending:
		return ErrNotConfirmed
	}
	err = a.freeChunks(ctx, id, h, h.days, true)
	if err != nil && conditionFailed(err) {
		cur, gerr := a.get(ctx, id)
		if gerr == nil && cur != nil && cur.status == StatusReleased {
			return nil
		}
	}
	return err
}

// freeChunks frees the days that are the hold's and not freed. With release set the last (or only) transaction also
// sets status released.
func (a *AWS) freeChunks(ctx context.Context, id string, h *holdRecord, days []calendar.Date, release bool) error {
	have := map[calendar.Date]bool{}
	for _, d := range h.days {
		have[d] = true
	}
	for _, d := range h.freed {
		have[d] = false
	}
	var todo []calendar.Date
	seen := map[calendar.Date]bool{}
	for _, d := range days {
		if have[d] && !seen[d] {
			seen[d] = true
			todo = append(todo, d)
		}
	}
	slices.Sort(todo)
	if len(todo) == 0 {
		if !release {
			return nil
		}
		return a.freeTx(ctx, id, nil, true)
	}
	for start := 0; start < len(todo); start += MaxFreeDaysPerTx {
		chunk := todo[start:min(start+MaxFreeDaysPerTx, len(todo))]
		last := start+MaxFreeDaysPerTx >= len(todo)
		if err := a.freeTx(ctx, id, h.need, release && last, chunk...); err != nil {
			if !conditionFailed(err) {
				return err
			}
			// Lost a race: another call freed this chunk or changed the hold. Re-read and finish what is left.
			cur, gerr := a.get(ctx, id)
			if gerr != nil {
				return gerr
			}
			if cur == nil || cur.status != StatusConfirmed {
				if release && cur != nil && cur.status == StatusReleased {
					return nil
				}
				return ErrNotConfirmed
			}
			return a.freeChunks(ctx, id, cur, days, release)
		}
	}
	return nil
}

// freeTx is one transaction: the hold update and a decrement per day and type.
func (a *AWS) freeTx(ctx context.Context, id string, need Need, release bool, chunk ...calendar.Date) error {
	names := map[string]string{"#s": "status"}
	vals := map[string]types.AttributeValue{":confirmed": str(StatusConfirmed)}
	expr := ""
	cond := "#s = :confirmed"
	if len(chunk) > 0 {
		ds := make([]types.AttributeValue, len(chunk))
		for i, d := range chunk {
			ds[i] = str(string(d))
		}
		names["#f"] = "freed"
		vals[":days"] = &types.AttributeValueMemberL{Value: ds}
		vals[":empty"] = &types.AttributeValueMemberL{Value: []types.AttributeValue{}}
		vals[":first"] = str(string(chunk[0]))
		expr = "SET #f = list_append(if_not_exists(#f, :empty), :days)"
		cond += " AND (attribute_not_exists(#f) OR NOT contains(#f, :first))"
	}
	if release {
		vals[":released"] = str(StatusReleased)
		if expr == "" {
			expr = "SET #s = :released"
		} else {
			expr += ", #s = :released"
		}
	}
	items := []types.TransactWriteItem{{Update: &types.Update{
		TableName:                 &a.table,
		Key:                       holdKey(id),
		UpdateExpression:          &expr,
		ConditionExpression:       &cond,
		ExpressionAttributeNames:  names,
		ExpressionAttributeValues: vals,
	}}}
	for _, d := range chunk {
		for _, t := range sortedKeys(need) {
			q := need[t]
			if q <= 0 {
				continue
			}
			items = append(items, a.dayCounterUpdate(t, d, -q))
		}
	}
	return a.transact(ctx, items)
}

// rescheduleAttempts is how often Reschedule re-reads a hold that another writer changed between its read and write.
const rescheduleAttempts = 3

// Reschedule takes the new trip's extra days and rewrites the hold's trip and day list in one transaction: an ADD
// per extra day and type, conditioned on capacity like Hold, and the hold update last, conditioned on the hold being
// confirmed with the day list and freed list that were read. A failed capacity condition is ErrSoldOut and nothing
// is written. A failed hold condition means another writer changed the hold, so Reschedule re-reads and tries again.
// The hold's days become the old days plus the new ones; the old days outside the new trip stay held and are given
// back by FreeDays (see Leftover), so the days between the two steps are over-held, never under-held.
func (a *AWS) Reschedule(ctx context.Context, id string, newDays []calendar.Date, trip Trip) error {
	if len(newDays) == 0 {
		return ErrInvalid
	}
	for _, d := range newDays {
		if !d.Valid() {
			return ErrInvalid
		}
	}
	for range rescheduleAttempts {
		h, err := a.get(ctx, id)
		if err != nil {
			return err
		}
		if h == nil {
			return ErrNotFound
		}
		if h.status != StatusConfirmed {
			return ErrNotConfirmed
		}
		if overLimit(a.limits, h.need) {
			return ErrSoldOut
		}
		all, stillFreed, extra := moveDays(h.days, h.freed, newDays)
		if len(extra) > MaxFreeDaysPerTx {
			return ErrInvalid
		}
		var items []types.TransactWriteItem
		for _, d := range extra {
			for _, t := range sortedKeys(h.need) {
				q := h.need[t]
				if q <= 0 {
					continue
				}
				items = append(items, a.dayCounterUpdate(t, d, q))
			}
		}
		counters := len(items)
		names := map[string]string{"#s": "status", "#i": "items", "#t": "trip", "#f": "freed"}
		vals := map[string]types.AttributeValue{
			":confirmed": str(StatusConfirmed), ":items": encodeItems(all, h.need), ":trip": encodeTrip(trip),
			":olditems": encodeItems(h.days, h.need),
		}
		expr := "SET #i = :items, #t = :trip"
		cond := "#s = :confirmed AND #i = :olditems"
		if len(stillFreed) > 0 {
			vals[":freed"] = encodeDays(stillFreed)
			expr += ", #f = :freed"
		} else {
			expr += " REMOVE #f"
		}
		if len(h.freed) > 0 {
			vals[":oldfreed"] = encodeDays(h.freed)
			cond += " AND #f = :oldfreed"
		} else {
			cond += " AND attribute_not_exists(#f)"
		}
		items = append(items, types.TransactWriteItem{Update: &types.Update{
			TableName:                 &a.table,
			Key:                       holdKey(id),
			UpdateExpression:          &expr,
			ConditionExpression:       &cond,
			ExpressionAttributeNames:  names,
			ExpressionAttributeValues: vals,
		}})
		err = a.transact(ctx, items)
		if err == nil {
			return nil
		}
		var tc *types.TransactionCanceledException
		if errors.As(err, &tc) {
			for i, r := range tc.CancellationReasons {
				if i < counters && r.Code != nil && *r.Code == condFailed {
					return ErrSoldOut
				}
			}
		}
		if !conditionFailed(err) {
			return err
		}
	}
	return ErrConflict
}

func encodeDays(days []calendar.Date) types.AttributeValue {
	ds := make([]types.AttributeValue, len(days))
	for i, d := range days {
		ds[i] = str(string(d))
	}
	return &types.AttributeValueMemberL{Value: ds}
}

func (a *AWS) deleteIndex(expiresAt, id string) types.TransactWriteItem {
	return types.TransactWriteItem{Delete: &types.Delete{
		TableName: &a.table,
		Key:       map[string]types.AttributeValue{"pk": str(pendingPK), "sk": str(pendingSK(expiresAt, id))},
	}}
}

// sortedKeys orders the known Types first, then any other type by name. Types come from the limits or need maps,
// not only the fixed list, so a test store can use its own stock type.
func sortedKeys[V any](m map[string]V) []string {
	var out []string
	for _, t := range Types {
		if _, ok := m[t]; ok {
			out = append(out, t)
		}
	}
	for _, t := range slices.Sorted(maps.Keys(m)) {
		if !slices.Contains(Types, t) {
			out = append(out, t)
		}
	}
	return out
}

// transact runs one transaction, retrying when DynamoDB cancels it only because another transaction touches the
// same items (TransactionConflict). Each attempt is whole, so a retry never leaves a partial write. Backoff is
// jittered and exponential. After maxAttempts it returns ErrConflict. Any other error returns at once.
func (a *AWS) transact(ctx context.Context, items []types.TransactWriteItem) error {
	return a.transactRetry(ctx, func() ([]types.TransactWriteItem, error) { return items, nil })
}

func (a *AWS) transactRetry(ctx context.Context, build func() ([]types.TransactWriteItem, error)) error {
	delay := backoffBase
	for attempt := 1; ; attempt++ {
		items, err := build()
		if err != nil {
			return err
		}
		_, err = a.c.TransactWriteItems(ctx, &dynamodb.TransactWriteItemsInput{TransactItems: items})
		if err == nil || !onlyConflicts(err) {
			return err
		}
		if attempt == maxAttempts {
			return ErrConflict
		}
		// Full jitter between half and all of the delay.
		wait := delay/2 + time.Duration(mrand.Int64N(int64(delay/2)+1)) // #nosec G404 -- jitter, not security
		if err := a.sleep(ctx, wait); err != nil {
			return err
		}
		delay = min(delay*2, backoffCap)
	}
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// onlyConflicts is true when the cancellation has at least one TransactionConflict reason and no other failure.
func onlyConflicts(err error) bool {
	var tc *types.TransactionCanceledException
	if !errors.As(err, &tc) {
		return false
	}
	found := false
	for _, r := range tc.CancellationReasons {
		switch {
		case r.Code == nil || *r.Code == "None":
		case *r.Code == conflictCode:
			found = true
		default:
			return false
		}
	}
	return found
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

func (a *AWS) dayCounterUpdate(t string, d calendar.Date, quantityDelta int) types.TransactWriteItem {
	u := &types.Update{
		TableName:        &a.table,
		Key:              dayKey(t, d),
		UpdateExpression: ptr("SET #type = :type, #sku = :sku, #date = :date ADD #h :q"),
		ExpressionAttributeNames: map[string]string{
			"#type": "recordType", "#sku": "equipmentSku", "#date": "inventoryDate", "#h": "held",
		},
		ExpressionAttributeValues: map[string]types.AttributeValue{
			":type": str("inventoryDay"), ":sku": str(t), ":date": str(string(d)), ":q": numInt(quantityDelta),
		},
	}
	if quantityDelta > 0 {
		u.ConditionExpression = ptr("attribute_not_exists(#h) OR #h <= :lim")
		u.ExpressionAttributeValues[":lim"] = numInt(a.limits[t] - quantityDelta)
	}
	return types.TransactWriteItem{Update: u}
}

func dayKey(t string, d calendar.Date) map[string]types.AttributeValue {
	return map[string]types.AttributeValue{"pk": str("STOCK#" + t), "sk": str(dayPrefix + string(d))}
}

func holdKey(id string) map[string]types.AttributeValue {
	return map[string]types.AttributeValue{"pk": str("HOLD#" + id), "sk": str(holdSK)}
}

func pendingSK(expiresAt, id string) string { return expiresAt + "#" + id }

func pendingAttrs(expiresAt, id string) map[string]types.AttributeValue {
	return map[string]types.AttributeValue{
		"pk": str(pendingPK), "sk": str(pendingSK(expiresAt, id)),
		"recordType": str("holdExpiry"), "expiresAt": str(expiresAt), "holdId": str(id),
	}
}

// encodeItems stores the exact days and per-type quantities so Release can reverse them.
func encodeItems(days []calendar.Date, need Need) types.AttributeValue {
	ds := make([]types.AttributeValue, len(days))
	for i, d := range days {
		ds[i] = str(string(d))
	}
	n := map[string]types.AttributeValue{}
	for t, q := range need {
		if q > 0 {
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

// decodeDays reads a list of date strings; a missing or malformed attribute is empty.
func decodeDays(av types.AttributeValue) []calendar.Date {
	l, ok := av.(*types.AttributeValueMemberL)
	if !ok {
		return nil
	}
	var out []calendar.Date
	for _, v := range l.Value {
		if s, ok := v.(*types.AttributeValueMemberS); ok {
			out = append(out, calendar.Date(s.Value))
		}
	}
	return out
}

func encodeTrip(t Trip) types.AttributeValue {
	m := map[string]types.AttributeValue{
		"dropoffDate":   str(string(t.DropoffDate)),
		"dropoffWindow": str(t.DropoffWindow),
		"pickupDate":    str(string(t.PickupDate)),
		"pickupWindow":  str(t.PickupWindow),
		"plan":          str(t.Plan),
	}
	// Written only when true, so a hold without self-pickup is stored exactly as before.
	if t.SelfPickup {
		m["selfPickup"] = &types.AttributeValueMemberBOOL{Value: true}
	}
	return &types.AttributeValueMemberM{Value: m}
}

// decodeTrip returns the zero Trip for a missing or malformed attribute.
func decodeTrip(av types.AttributeValue) Trip {
	m, ok := av.(*types.AttributeValueMemberM)
	if !ok {
		return Trip{}
	}
	get := func(k string) string { s, _ := stringAttr(m.Value, k); return s }
	selfPickup, _ := m.Value["selfPickup"].(*types.AttributeValueMemberBOOL)
	return Trip{
		SelfPickup:    selfPickup != nil && selfPickup.Value,
		DropoffDate:   calendar.Date(get("dropoffDate")),
		DropoffWindow: get("dropoffWindow"),
		PickupDate:    calendar.Date(get("pickupDate")),
		PickupWindow:  get("pickupWindow"),
		Plan:          get("plan"),
	}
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
