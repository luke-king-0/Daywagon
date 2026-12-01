package stock

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	randv2 "math/rand/v2"
	"slices"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"
	"github.com/aws/smithy-go"

	"github.com/luke-king-0/ReadyBorrow/api/internal/calendar"
)

type item = map[string]types.AttributeValue
type writes = []types.TransactWriteItem
type client interface {
	GetItem(context.Context, *dynamodb.GetItemInput, ...func(*dynamodb.Options)) (*dynamodb.GetItemOutput, error)
	Query(context.Context, *dynamodb.QueryInput, ...func(*dynamodb.Options)) (*dynamodb.QueryOutput, error)
	TransactWriteItems(context.Context, *dynamodb.TransactWriteItemsInput, ...func(*dynamodb.Options)) (*dynamodb.TransactWriteItemsOutput, error)
}

// AWS stores the capacity map, its reservation mirror, checkout holds and per-window crew slot counters in
// separate tables (slot counters share the schedule table with whole-day blocks).
type AWS struct {
	c                                        client
	inventory, reservations, holds, schedule string
	skus                                     []string
	stopsPerWindow                           int
	now                                      func() time.Time
}

// NewAWS wires the stock store to its inventory, reservations, holds and schedule tables.
func NewAWS(c *dynamodb.Client, inventory, reservations, holds, schedule string) *AWS {
	return &AWS{
		c: c, inventory: inventory, reservations: reservations, holds: holds, schedule: schedule,
		skus: slices.Clone(Types), stopsPerWindow: calendar.DefaultConfig().StopsPerWindow, now: time.Now,
	}
}

func id() string { var b [16]byte; _, _ = rand.Read(b[:]); return hex.EncodeToString(b[:]) }
func asMap(v types.AttributeValue) item {
	if m, ok := v.(*types.AttributeValueMemberM); ok {
		return m.Value
	}
	return nil
}
func object(m item) types.AttributeValue { return &types.AttributeValueMemberM{Value: m} }
func field(m item, k string) string      { return stringAttr(m, k) }
func holdKey(id string) item             { return item{"holdId": str(id)} }
func inventoryKey(sku string) item       { return item{"itemId": str(sku)} }
func mirrorKey(sku, key string) item     { return item{"itemId": str(sku), "reservationId": str(key)} }

// Expiry is a string GSI sort key. Fixed UTC precision keeps lexical and chronological order identical.
func expiry(t time.Time) string { return t.UTC().Format("2006-01-02T15:04:05.000000000Z") }
func today(t time.Time) string  { return t.In(calendar.NewYork()).Format("2006-01-02") + "T00:00" }

func (a *AWS) read(ctx context.Context, table string, key item) (item, error) {
	r, err := a.c.GetItem(ctx, &dynamodb.GetItemInput{TableName: &table, Key: key, ConsistentRead: ptr(true)})
	if err != nil {
		return nil, err
	}
	return r.Item, nil
}

func create(table, pk string, row item) types.TransactWriteItem {
	return types.TransactWriteItem{Put: &types.Put{TableName: &table, Item: row, ConditionExpression: ptr("attribute_not_exists(" + pk + ")")}}
}

// update changes top-level attributes only. Each entire map comes from the version-checked read.
func update(table string, key, fields item, remove []string, condition string, values item) types.TransactWriteItem {
	names := map[string]string{}
	var set, del []string
	for _, k := range slices.Sorted(maps.Keys(fields)) {
		names["#"+k] = k
		values[":set"+k] = fields[k]
		set = append(set, "#"+k+" = :set"+k)
	}
	for _, k := range remove {
		names["#"+k] = k
		del = append(del, "#"+k)
	}
	expr := "SET " + strings.Join(set, ", ")
	if len(del) > 0 {
		expr += " REMOVE " + strings.Join(del, ", ")
	}
	for _, k := range []string{"status", "version", "revision", "trip", "count"} {
		if strings.Contains(condition, "#"+k) {
			names["#"+k] = k
		}
	}
	return types.TransactWriteItem{Update: &types.Update{TableName: &table, Key: key, UpdateExpression: &expr, ConditionExpression: &condition, ExpressionAttributeNames: names, ExpressionAttributeValues: values}}
}

type mutation struct {
	items    writes
	deadline time.Time
	// deadlineError overrides ErrNotPending for pre-cutover confirmation, which
	// must settle legacy checkout separately when it expires during a send.
	deadlineError error
	// committed strongly checks the operation ID or its terminal state after an ambiguous outcome.
	committed func(context.Context) (bool, error)
}

const (
	maxRunPasses = 6
	// tokenWindow is how long DynamoDB honours a ClientRequestToken for an identical replay.
	tokenWindow = 10 * time.Minute
	// maxThrottleReplays bounds same-token resends of a throttled transaction.
	maxThrottleReplays = 3
)

func cancelled(err error) bool {
	var e *types.TransactionCanceledException
	if !errors.As(err, &e) {
		return false
	}
	retry := false
	for _, r := range e.CancellationReasons {
		if r.Code == nil {
			continue
		}
		switch *r.Code {
		case "None":
		case "TransactionConflict", "ConditionalCheckFailed", "ThrottlingError":
			retry = true
		default:
			return false
		}
	}
	return retry
}

func ambiguous(err error) bool {
	var api smithy.APIError
	if errors.As(err, &api) {
		return api.ErrorFault() == smithy.FaultServer || api.ErrorCode() == "TransactionInProgressException"
	}
	return !errors.Is(err, context.Canceled)
}

// throttled is a rejection before the write was attempted, so the same token is safe to resend.
func throttled(err error) bool {
	var api smithy.APIError
	if !errors.As(err, &api) {
		return false
	}
	switch api.ErrorCode() {
	case "ThrottlingException", "ProvisionedThroughputExceededException", "RequestLimitExceeded":
		return true
	}
	return false
}

func retryDelay(ctx context.Context, i int) error {
	// Jitter only spreads contenders. It does not generate identifiers.
	d := time.Duration(1<<i) * 10 * time.Millisecond
	t := time.NewTimer(d + time.Duration(randv2.Int64N(int64(d)))) // #nosec G404 -- contention jitter
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// run rebuilds on a known CAS cancellation. A lost response can replay only the identical payload/token.
func (a *AWS) run(ctx context.Context, build func() (mutation, error)) (bool, error) {
	for i := 0; i < maxRunPasses; i++ {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		m, err := build()
		if errors.Is(err, ErrConflict) && i < maxRunPasses-1 {
			if err := retryDelay(ctx, i); err != nil {
				return false, err
			}
			continue
		}
		if err != nil || len(m.items) == 0 {
			return false, err
		}
		expired := m.deadlineError
		if expired == nil {
			expired = ErrNotPending
		}
		started := a.now()
		input := &dynamodb.TransactWriteItemsInput{TransactItems: m.items, ClientRequestToken: ptr(id())}
		for send := 0; ; send++ {
			now := a.now()
			if (!m.deadline.IsZero() && !now.Before(m.deadline)) || !now.Before(started.Add(tokenWindow)) {
				if send == 0 {
					return false, expired
				}
				break
			}
			// SDK retries would bypass the deadline check on the next transmission.
			_, err = a.c.TransactWriteItems(ctx, input, func(o *dynamodb.Options) { o.RetryMaxAttempts = 1 })
			if err == nil {
				return true, nil
			}
			if throttled(err) {
				if send >= maxThrottleReplays {
					break
				}
				if delayErr := retryDelay(ctx, send); delayErr != nil {
					return false, delayErr
				}
				continue
			}
			if cancelled(err) || !ambiguous(err) {
				break
			}
			if send >= 1 || ctx.Err() != nil {
				break
			}
		}
		if cancelled(err) {
			if i < maxRunPasses-1 {
				if err := retryDelay(ctx, i); err != nil {
					return false, err
				}
			}
			continue
		}
		if (ambiguous(err) || errors.Is(err, context.Canceled)) && m.committed != nil {
			// A cancelled transport may have delivered the write, so skip replay but still reconcile. Give the
			// strong read its own bounded context.
			readCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
			ok, readErr := m.committed(readCtx)
			cancel()
			if readErr != nil {
				return false, errors.Join(err, readErr)
			}
			if ok {
				return true, nil
			}
			if !m.deadline.IsZero() && !a.now().Before(m.deadline) {
				return false, expired
			}
		}
		return false, err
	}
	return false, ErrConflict
}

// Get reads a hold strongly; ErrNotFound if absent.
func (a *AWS) Get(ctx context.Context, id string) (Info, error) {
	row, err := a.read(ctx, a.holds, holdKey(id))
	if err != nil {
		return Info{}, err
	}
	if row == nil {
		return Info{}, ErrNotFound
	}
	h, err := decodeHold(row)
	if err != nil {
		return Info{}, fmt.Errorf("stock: malformed hold %s: %w", id, err)
	}
	return h, nil
}

func decodeHold(row item) (Info, error) {
	h := Info{Status: field(row, "status"), BookingID: field(row, "bookingId"), OperationID: field(row, "operationId"), StartsAt: field(row, "startsAt"), EndsAt: field(row, "endsAt"), Trip: decodeTrip(row["trip"]), Need: Need{}, ReservationKeys: map[string]string{}}
	var err error
	if h.ExpiresAt, err = time.Parse(time.RFC3339Nano, field(row, "expiresAt")); err != nil {
		return Info{}, err
	}
	if h.Revision, err = intAttr(row, "revision"); err != nil {
		return Info{}, err
	}
	lines, keys := asMap(row["lines"]), asMap(row["reservationKeys"])
	if len(lines) == 0 || len(lines) > maxLines || keys == nil {
		return Info{}, fmt.Errorf("stock: malformed hold lines or keys")
	}
	for sku := range lines {
		q, err := intAttr(lines, sku)
		if err != nil || q <= 0 {
			return Info{}, fmt.Errorf("stock: invalid hold quantity for %s", sku)
		}
		h.Need[sku] = q
		if k := field(keys, sku); k != "" {
			h.ReservationKeys[sku] = k
		}
	}
	h.LegacySlotClaim = field(row, "legacySlotClaim") == "yes"
	h.LegacyRejected = field(row, "legacyRejected") == "yes"
	h.HasSlotKeys = row["slotKeys"] != nil
	h.Slots, err = decodeSlotKeys(row["slotKeys"])
	if err != nil {
		return Info{}, err
	}
	start, _, ok := strings.Cut(h.StartsAt, "T")
	end, _, endOK := strings.Cut(h.EndsAt, "T")
	first, last := calendar.Date(start), calendar.Date(end)
	if !ok || !endOK || !first.Valid() || !last.Valid() || first > last {
		return Info{}, fmt.Errorf("stock: malformed hold range")
	}
	for d := first; d < last; d = d.AddDays(1) {
		h.Days = append(h.Days, d)
	}
	return h, nil
}

func keyMap(keys map[string]string) types.AttributeValue {
	m := item{}
	for sku, k := range keys {
		m[sku] = str(k)
	}
	return object(m)
}

func (a *AWS) applied(id, op string, target func(Info) bool) func(context.Context) (bool, error) {
	return func(ctx context.Context) (bool, error) {
		h, err := a.Get(ctx, id)
		if errors.Is(err, ErrNotFound) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		return h.OperationID == op || (target != nil && target(h)), nil
	}
}

// Hold reserves every line over the days range, claims the trip's window slots in the schedule table, and writes
// the pending hold in one transaction (2n + 1 + service dates; at most 2n + 3 actions).
func (a *AWS) Hold(ctx context.Context, req HoldReq) (string, error) {
	if err := validate(req); err != nil {
		return "", err
	}
	start, end, err := dateRange(req.Days)
	if err != nil {
		return "", err
	}
	hid, op := id(), id()
	slots := TripSlots(req.Trip)
	h := Info{Need: Need{}, Status: StatusPending, Trip: req.Trip, StartsAt: start, EndsAt: end, ReservationKeys: map[string]string{}, Slots: slots}
	lines := item{}
	for sku, q := range req.Need {
		if q > 0 {
			h.Need[sku] = q
			lines[sku] = numInt(q)
		}
	}
	_, err = a.run(ctx, func() (mutation, error) {
		items, keys, err := a.allocations(ctx, hid, Info{}, h)
		if err != nil {
			return mutation{}, err
		}
		sItems, err := a.slotWrites(ctx, nil, slots, req.Trip, "", false, false)
		if err != nil {
			return mutation{}, err
		}
		items = append(items, sItems...)
		row := item{"holdId": str(hid), "revision": numInt(1), "operationId": str(op), "startsAt": str(start), "endsAt": str(end), "status": str(StatusPending), "pendingQueue": str(StatusPending), "expiresAt": str(expiry(req.ExpiresAt)), "trip": encodeTrip(req.Trip), "lines": object(lines), "reservationKeys": keyMap(keys)}
		if len(slots) > 0 {
			row["slotKeys"] = slotKeyMap(slots)
		}
		return mutation{items: append(items, create(a.holds, "holdId", row)), deadline: req.ExpiresAt, committed: a.applied(hid, op, func(Info) bool { return true })}, nil
	})
	if err != nil {
		return "", err
	}
	return hid, nil
}
