package stock

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"

	"github.com/luke-king-0/ReadyBorrow/api/internal/calendar"
	"github.com/luke-king-0/ReadyBorrow/api/internal/schedule"
)

// Memory runs the stock transaction builder against an in-memory DynamoDB-shaped client.
type Memory struct {
	*AWS
	db *memoryDB
}

const (
	tableInventory    = "inventory"
	tableReservations = "reservations"
	tableHolds        = "holds"
	tableSchedule     = "schedule"
)

type rowKey struct{ table, partition, sort string }
type memoryDB struct {
	mu   sync.Mutex
	rows map[rowKey]item
}

// NewMemory is an in-memory store seeded with limits as owned counts.
func NewMemory(limits map[string]int) *Memory { return NewMemoryWithClock(limits, time.Now) }

// NewMemoryWithClock supplies the same clock for expiry, pruning and transaction deadlines.
func NewMemoryWithClock(limits map[string]int, now func() time.Time) *Memory {
	db := &memoryDB{rows: map[rowKey]item{}}
	for sku, n := range limits {
		db.rows[rowKey{tableInventory, sku, ""}] = initialRow(sku, n)
	}
	return &Memory{&AWS{
		c: db, inventory: tableInventory, reservations: tableReservations, holds: tableHolds, schedule: tableSchedule,
		skus: slices.Sorted(maps.Keys(limits)), stopsPerWindow: calendar.DefaultConfig().StopsPerWindow, now: now,
	}, db}
}

// CommitReschedule validates the prepared stock conditions under the stock lock, then calls applyBooking.
// The caller holds its booking lock through this call; its callback applies the booking and stops together,
// leaving them unchanged on error. After callback success the stock writes cannot fail.
func (m *Memory) CommitReschedule(ctx context.Context, items []types.TransactWriteItem, applyBooking func() error) error {
	if len(items) == 0 || applyBooking == nil {
		return ErrInvalid
	}
	err := m.db.transact(ctx, items, applyBooking)
	if cancelled(err) {
		return ErrConflict
	}
	return err
}

// ClaimForBooking is the memory counterpart of a booking Put + hold claim. Pass an empty predecessor for
// the first claim. The callback checks the failed predecessor (for replacement) and writes the new booking
// under the caller's booking lock. On callback error the hold is unchanged.
func (m *Memory) ClaimForBooking(ctx context.Context, holdID, predecessor, bookingID string, applyBooking func() error) error {
	if bookingID == "" || applyBooking == nil {
		return ErrInvalid
	}
	m.db.mu.Lock()
	defer m.db.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	k := rowKey{tableHolds, holdID, ""}
	h := m.db.rows[k]
	if h == nil {
		return ErrNotPending
	}
	if field(h, "bookingId") != predecessor {
		return ErrOwnerChanged
	}
	if field(h, "status") != StatusPending || field(h, "expiresAt") <= expiry(m.now()) {
		return ErrNotPending
	}
	trip := decodeTrip(h["trip"])
	if (Info{Trip: trip}).LegacyCheckout() && h["slotKeys"] == nil {
		return ErrNotPending
	}
	for day, windows := range tripBlockWindows(trip) {
		row := m.db.rows[memKey(tableSchedule, schedule.AvailabilityKey(day))]
		if schedule.IsBlocked(row, windows) {
			return ErrDateBlocked
		}
	}
	if err := applyBooking(); err != nil {
		return err
	}
	h = maps.Clone(h)
	h["bookingId"] = str(bookingID)
	m.db.rows[k] = h
	return nil
}

func memKey(table string, v item) rowKey {
	switch table {
	case tableHolds:
		return rowKey{table, field(v, "holdId"), ""}
	case tableSchedule:
		return rowKey{table, field(v, "serviceMonth"), field(v, "stopId")}
	default:
		return rowKey{table, field(v, "itemId"), field(v, "reservationId")}
	}
}

func (d *memoryDB) GetItem(ctx context.Context, in *dynamodb.GetItemInput, _ ...func(*dynamodb.Options)) (*dynamodb.GetItemOutput, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if in.ConsistentRead == nil || !*in.ConsistentRead {
		return nil, errors.New("stock memory: expected a consistent read")
	}
	return &dynamodb.GetItemOutput{Item: maps.Clone(d.rows[memKey(*in.TableName, in.Key)])}, ctx.Err()
}

func (d *memoryDB) Query(ctx context.Context, in *dynamodb.QueryInput, _ ...func(*dynamodb.Options)) (*dynamodb.QueryOutput, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	out := &dynamodb.QueryOutput{}
	v := in.ExpressionAttributeValues
	for k, row := range d.rows {
		if k.table != *in.TableName {
			continue
		}
		if in.IndexName != nil {
			if *in.IndexName != "pending-by-expiry" || field(row, "pendingQueue") != field(v, ":queue") || field(row, "expiresAt") > field(v, ":cutoff") {
				continue
			}
		} else if *in.TableName == tableSchedule {
			month := field(v, ":month")
			if month == "" {
				month = field(v, ":pk")
			}
			if k.partition != month || k.sort < field(v, ":lo") || k.sort > field(v, ":hi") {
				continue
			}
		} else if k.partition != field(v, ":sku") || k.sort < field(v, ":start") || field(row, "endsAt") <= field(v, ":start") || field(row, "startsAt") >= field(v, ":end") {
			continue
		}
		out.Items = append(out.Items, maps.Clone(row))
	}
	if in.IndexName == nil && *in.TableName == tableSchedule {
		slices.SortFunc(out.Items, func(a, b item) int {
			return strings.Compare(field(a, "stopId"), field(b, "stopId"))
		})
	}
	if in.IndexName != nil {
		slices.SortFunc(out.Items, func(a, b item) int {
			return strings.Compare(field(a, "expiresAt")+field(a, "holdId"), field(b, "expiresAt")+field(b, "holdId"))
		})
		if start := field(in.ExclusiveStartKey, "holdId"); start != "" {
			after := field(in.ExclusiveStartKey, "expiresAt") + start
			out.Items = slices.DeleteFunc(out.Items, func(r item) bool { return field(r, "expiresAt")+field(r, "holdId") <= after })
		}
		if in.Limit != nil && len(out.Items) > int(*in.Limit) {
			out.Items = out.Items[:*in.Limit]
			last := out.Items[len(out.Items)-1]
			out.LastEvaluatedKey = item{"holdId": last["holdId"], "pendingQueue": last["pendingQueue"], "expiresAt": last["expiresAt"]}
		}
	}
	return out, ctx.Err()
}

// conditions interprets the small expression subset emitted by the stock builder; unsupported clauses fail closed.
func conditions(row item, expr string, names map[string]string, values item) (bool, error) {
	for _, clause := range strings.Split(expr, " AND ") {
		if k, ok := strings.CutPrefix(clause, "attribute_not_exists("); ok {
			k = strings.TrimSuffix(k, ")")
			if strings.HasPrefix(k, "#") {
				k = names[k]
			}
			if row[k] != nil {
				return false, nil
			}
			continue
		}
		f := strings.Fields(clause)
		if len(f) != 3 {
			return false, fmt.Errorf("unsupported condition %q", clause)
		}
		k := f[0]
		if strings.HasPrefix(k, "#") {
			k = names[k]
		}
		switch f[1] {
		case "=":
			if row[k] == nil || !reflect.DeepEqual(row[k], values[f[2]]) {
				return false, nil
			}
		case "<=":
			if row[k] == nil || field(row, k) > field(values, f[2]) {
				return false, nil
			}
		case ">":
			if row[k] == nil || field(row, k) <= field(values, f[2]) {
				return false, nil
			}
		default:
			return false, fmt.Errorf("unsupported comparison %q", f[1])
		}
	}
	return true, nil
}

func (d *memoryDB) transact(ctx context.Context, items writes, apply func() error) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	changed := map[rowKey]item{}
	for _, action := range items {
		var key rowKey
		var row, values item
		var cond string
		var names map[string]string
		switch {
		case action.ConditionCheck != nil:
			c := action.ConditionCheck
			key = memKey(*c.TableName, c.Key)
			row = d.rows[key]
			cond = *c.ConditionExpression
			names = c.ExpressionAttributeNames
			values = c.ExpressionAttributeValues
		case action.Put != nil:
			p := action.Put
			key = memKey(*p.TableName, p.Item)
			row = maps.Clone(p.Item)
			cond = *p.ConditionExpression
			names = p.ExpressionAttributeNames
			values = p.ExpressionAttributeValues
		case action.Delete != nil:
			del := action.Delete
			key = memKey(*del.TableName, del.Key)
			cond = *del.ConditionExpression
			names = del.ExpressionAttributeNames
			values = del.ExpressionAttributeValues
		case action.Update != nil:
			u := action.Update
			key = memKey(*u.TableName, u.Key)
			cond = *u.ConditionExpression
			names = u.ExpressionAttributeNames
			values = u.ExpressionAttributeValues
			row = maps.Clone(d.rows[key])
			if row == nil {
				row = maps.Clone(u.Key)
			}
			set, remove, _ := strings.Cut(strings.TrimPrefix(*u.UpdateExpression, "SET "), " REMOVE ")
			for _, s := range strings.Split(set, ", ") {
				k, v, ok := strings.Cut(s, " = ")
				if !ok || names[k] == "" || values[v] == nil {
					return errors.New("invalid stock SET expression")
				}
				row[names[k]] = values[v]
			}
			if remove != "" {
				for _, s := range strings.Split(remove, ", ") {
					delete(row, names[s])
				}
			}
		default:
			return errors.New("unsupported stock transaction action")
		}
		if _, ok := changed[key]; ok {
			return errors.New("duplicate transaction key")
		}
		ok, err := conditions(d.rows[key], cond, names, values)
		if err != nil {
			return err
		}
		if !ok {
			return &types.TransactionCanceledException{CancellationReasons: []types.CancellationReason{{Code: ptr("ConditionalCheckFailed")}}}
		}
		changed[key] = row
	}
	if apply != nil {
		if err := apply(); err != nil {
			return err
		}
	}
	for k, row := range changed {
		if row == nil {
			delete(d.rows, k)
		} else {
			d.rows[k] = row
		}
	}
	return nil
}

func (d *memoryDB) TransactWriteItems(ctx context.Context, in *dynamodb.TransactWriteItemsInput, _ ...func(*dynamodb.Options)) (*dynamodb.TransactWriteItemsOutput, error) {
	return &dynamodb.TransactWriteItemsOutput{}, d.transact(ctx, in.TransactItems, nil)
}
