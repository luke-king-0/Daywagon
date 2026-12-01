package stock

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"

	"github.com/luke-king-0/ReadyBorrow/api/internal/calendar"
	"github.com/luke-king-0/ReadyBorrow/api/internal/pricing"
	"github.com/luke-king-0/ReadyBorrow/api/internal/reqlog"
)

const rowBudget = 100 * 1024

// itemBytes upper-bounds DynamoDB's stored item size (numbers, nesting and list/map element overhead).
func itemBytes(row item) int {
	size := 0
	for k, v := range row {
		size += len(k) + valueBytes(v)
	}
	return size
}
func valueBytes(v types.AttributeValue) int {
	switch a := v.(type) {
	case *types.AttributeValueMemberS:
		return len(a.Value)
	case *types.AttributeValueMemberN:
		return len(a.Value) + 2
	case *types.AttributeValueMemberBOOL, *types.AttributeValueMemberNULL:
		return 1
	case *types.AttributeValueMemberM:
		return 3 + len(a.Value) + itemBytes(a.Value)
	case *types.AttributeValueMemberL:
		n := 3 + len(a.Value)
		for _, v := range a.Value {
			n += valueBytes(v)
		}
		return n
	case *types.AttributeValueMemberB:
		return len(a.Value)
	case *types.AttributeValueMemberSS:
		n := 0
		for _, v := range a.Value {
			n += len(v)
		}
		return n
	case *types.AttributeValueMemberNS:
		n := 0
		for _, v := range a.Value {
			n += len(v) + 2
		}
		return n
	case *types.AttributeValueMemberBS:
		n := 0
		for _, v := range a.Value {
			n += len(v)
		}
		return n
	default:
		return rowBudget + 1
	}
}

// peak clips both endpoints before sorting. End deltas precede starts at the same wall time.
func peak(alloc item, start, end string) (int, error) {
	type point struct {
		at string
		q  int
	}
	var points []point
	for _, v := range alloc {
		a := asMap(v)
		s, e := field(a, "startsAt"), field(a, "endsAt")
		q, err := intAttr(a, "quantity")
		if err != nil || q <= 0 || s == "" || e <= s {
			return 0, errors.New("stock: invalid allocation")
		}
		if e <= start || s >= end {
			continue
		}
		points = append(points, point{max(s, start), q}, point{min(e, end), -q})
	}
	slices.SortFunc(points, func(a, b point) int {
		if a.at < b.at {
			return -1
		}
		if a.at > b.at {
			return 1
		}
		if a.q < b.q {
			return -1
		}
		if a.q > b.q {
			return 1
		}
		return 0
	})
	n, p := 0, 0
	for _, event := range points {
		n += event.q
		p = max(p, n)
	}
	return p, nil
}

type inventoryRow struct {
	raw, alloc     item
	owned, version int
}

func (a *AWS) inventoryRow(ctx context.Context, sku string) (inventoryRow, error) {
	row, err := a.read(ctx, a.inventory, inventoryKey(sku))
	if err != nil {
		return inventoryRow{}, err
	}
	if row == nil {
		reqlog.Logger(ctx).WarnContext(ctx, "inventory row missing", "event", "stock.inventory_missing", "item_id", sku)
		return inventoryRow{}, ErrSoldOut
	}
	r := inventoryRow{raw: row, alloc: maps.Clone(asMap(row["allocations"]))}
	r.owned, err = intAttr(row, "owned")
	if err != nil {
		return r, err
	}
	r.version, err = intAttr(row, "version")
	if r.alloc == nil || r.owned < 0 || r.version < 0 {
		return r, errors.New("stock: malformed inventory row")
	}
	return r, err
}

func (r *inventoryRow) prune(cutoff string) {
	for k, v := range r.alloc {
		if end := field(asMap(v), "endsAt"); end != "" && end <= cutoff {
			delete(r.alloc, k)
		}
	}
}

// inventoryBudgetBytes reserves room for stock changes and confirmation before admitting an allocation.
func inventoryBudgetBytes(row item) int {
	budgeted := maps.Clone(row)
	for _, name := range []string{"owned", "version"} {
		budgeted[name] = numInt(math.MaxInt)
	}
	if row["operationId"] == nil {
		budgeted["operationId"] = str("00000000000000000000000000000000")
	}
	size := itemBytes(budgeted)
	for _, v := range asMap(row["allocations"]) {
		m := asMap(v)
		if field(m, "status") == StatusPending {
			size += len(StatusConfirmed) - len(StatusPending)
			if m["bookingId"] == nil {
				size += len("bookingId") + 32 + 1
			}
		}
	}
	return size
}

func (a *AWS) inventoryUpdate(ctx context.Context, sku string, r inventoryRow, extra item) (types.TransactWriteItem, error) {
	fields := item{"allocations": object(r.alloc), "version": numInt(r.version + 1)}
	maps.Copy(fields, extra)
	row := maps.Clone(r.raw)
	maps.Copy(row, fields)
	if size := inventoryBudgetBytes(row); size > rowBudget {
		reqlog.Logger(ctx).WarnContext(ctx, "inventory row budget reached", "event", "stock.row_budget", "item_id", sku, "bytes", size)
		return types.TransactWriteItem{}, ErrSoldOut
	}
	return update(a.inventory, inventoryKey(sku), fields, nil, "#version = :seen", item{":seen": numInt(r.version)}), nil
}

// allocations replaces the hold's exact old keys. The mirror and inventory version always change together.
func (a *AWS) allocations(ctx context.Context, hid string, old, next Info) (writes, map[string]string, error) {
	var items writes
	keys := map[string]string{}
	cutoff := today(a.now())
	for _, sku := range slices.Sorted(maps.Keys(next.Need)) {
		r, err := a.inventoryRow(ctx, sku)
		if err != nil {
			return nil, nil, err
		}
		oldKey := old.ReservationKeys[sku]
		if oldKey != "" && old.EndsAt > cutoff && r.alloc[oldKey] == nil {
			// A newer hold revision may have committed between the hold and inventory reads.
			return nil, nil, ErrConflict
		}
		r.prune(cutoff)
		delete(r.alloc, oldKey)
		newKey := ""
		if next.Status != StatusReleased && next.EndsAt > next.StartsAt {
			newKey = next.EndsAt + "#" + hid
			keys[sku] = newKey
			alloc := item{"holdId": str(hid), "quantity": numInt(next.Need[sku]), "startsAt": str(next.StartsAt), "endsAt": str(next.EndsAt), "status": str(next.Status)}
			if next.BookingID != "" {
				alloc["bookingId"] = str(next.BookingID)
			}
			if next.EndsAt > cutoff {
				if old.StartsAt == "" || next.StartsAt < old.StartsAt || next.EndsAt > old.EndsAt {
					use, err := peak(r.alloc, max(next.StartsAt, cutoff), next.EndsAt)
					if err != nil {
						return nil, nil, err
					}
					if next.Need[sku] > r.owned-use {
						return nil, nil, ErrSoldOut
					}
				}
				r.alloc[newKey] = object(alloc)
			}
			if oldKey == newKey {
				items = append(items, update(a.reservations, mirrorKey(sku, newKey), alloc, nil, "holdId = :hold", item{":hold": str(hid)}))
			} else {
				row := mirrorKey(sku, newKey)
				maps.Copy(row, alloc)
				items = append(items, create(a.reservations, "itemId", row))
			}
		}
		// Once a reservation has ended, releasing it must leave the historical mirror intact.
		if oldKey != "" && oldKey != newKey && (next.Status != StatusReleased || old.EndsAt > cutoff) {
			items = append(items, types.TransactWriteItem{Delete: &types.Delete{TableName: &a.reservations, Key: mirrorKey(sku, oldKey), ConditionExpression: ptr("holdId = :hold"), ExpressionAttributeValues: item{":hold": str(hid)}}})
		}
		change, err := a.inventoryUpdate(ctx, sku, r, nil)
		if err != nil {
			return nil, nil, err
		}
		items = append(items, change)
	}
	return items, keys, nil
}

// SetOwned changes physical stock only if the peak from the effective local minute forward still fits.
func (a *AWS) SetOwned(ctx context.Context, sku string, owned int) error {
	if owned < 0 {
		return ErrInvalid
	}
	op := id()
	_, err := a.run(ctx, func() (mutation, error) {
		r, err := a.inventoryRow(ctx, sku)
		if err != nil {
			return mutation{}, err
		}
		now := a.now()
		r.prune(today(now))
		p, err := peak(r.alloc, now.In(calendar.NewYork()).Format("2006-01-02T15:04"), "~")
		if err != nil {
			return mutation{}, err
		}
		if p > owned {
			return mutation{}, ErrSoldOut
		}
		u, err := a.inventoryUpdate(ctx, sku, r, item{"owned": numInt(owned), "operationId": str(op)})
		if err != nil {
			return mutation{}, err
		}
		return mutation{items: writes{u}, committed: func(ctx context.Context) (bool, error) {
			r, err := a.inventoryRow(ctx, sku)
			return err == nil && (field(r.raw, "operationId") == op || r.owned == owned), err
		}}, nil
	})
	return err
}

// SeedClient is the slice of the DynamoDB client SeedInventory needs.
type SeedClient interface {
	PutItem(context.Context, *dynamodb.PutItemInput, ...func(*dynamodb.Options)) (*dynamodb.PutItemOutput, error)
}

func initialRow(sku string, owned int) item {
	names := map[string]string{BigTotes: "Big totes", SmallTotes: "Small totes", Dollies: "Dollies"}
	product := "moving-kit"
	name := names[sku]
	if item, ok := pricing.DefaultConfig().Party.Items[sku]; ok {
		product = pricing.Party
		name = item.Label
	}
	if name == "" {
		name = sku
	}
	return item{"itemId": str(sku), "kind": str("equipment"), "product": str(product), "name": str(name), "owned": numInt(owned), "version": numInt(0), "allocations": object(item{})}
}

// SeedInventory creates missing inventory rows. An existing row, including its owned count, is preserved.
func SeedInventory(ctx context.Context, c SeedClient, table string, cfg Config) error {
	for _, sku := range slices.Sorted(maps.Keys(cfg.Limits)) {
		_, err := c.PutItem(ctx, &dynamodb.PutItemInput{TableName: &table, Item: initialRow(sku, cfg.Limits[sku]), ConditionExpression: ptr("attribute_not_exists(itemId)")})
		var exists *types.ConditionalCheckFailedException
		if err != nil && !errors.As(err, &exists) {
			return fmt.Errorf("seed %s: %w", sku, err)
		}
	}
	return nil
}

// Capacity reads owned and current usage from the same consistent inventory image for each requested SKU.
func (a *AWS) Capacity(ctx context.Context, need Need, from, to calendar.Date) (map[calendar.Date]map[string]int, Need, error) {
	return a.CapacityForHold(ctx, need, from, to, Info{})
}

// CapacityForHold excludes the moving hold's precise allocation from each inventory snapshot.
func (a *AWS) CapacityForHold(ctx context.Context, need Need, from, to calendar.Date, hold Info) (map[calendar.Date]map[string]int, Need, error) {
	used := map[calendar.Date]map[string]int{}
	owned := Need{}
	if !from.Valid() || !to.Valid() || to < from {
		return nil, nil, ErrInvalid
	}
	for sku := range need {
		r, err := a.inventoryRow(ctx, sku)
		if errors.Is(err, ErrSoldOut) {
			continue
		}
		if err != nil {
			return nil, nil, err
		}
		delete(r.alloc, hold.ReservationKeys[sku])
		owned[sku] = r.owned
		if err := addDays(used, sku, r.alloc, from, to); err != nil {
			return nil, nil, err
		}
	}
	return used, owned, nil
}

func addDays(used map[calendar.Date]map[string]int, sku string, alloc item, from, to calendar.Date) error {
	for d := from; d <= to; d = d.AddDays(1) {
		n, err := peak(alloc, midnight(d), midnight(d.AddDays(1)))
		if err != nil {
			return err
		}
		if n > 0 {
			if used[d] == nil {
				used[d] = map[string]int{}
			}
			used[d][sku] = n
		}
	}
	return nil
}

// Used gets historical days from the paginated reservation mirror. Today and future days use inventory.
func (a *AWS) Used(ctx context.Context, from, to calendar.Date) (map[calendar.Date]map[string]int, error) {
	if !from.Valid() || !to.Valid() || to < from {
		return nil, ErrInvalid
	}
	td := calendar.Date(a.now().In(calendar.NewYork()).Format(time.DateOnly))
	used := map[calendar.Date]map[string]int{}
	if to >= td {
		need := Need{}
		for _, sku := range a.skus {
			need[sku] = 1
		}
		var err error
		used, _, err = a.Capacity(ctx, need, max(td, from), to)
		if err != nil {
			return nil, err
		}
	}
	if from >= td {
		return used, nil
	}
	last := min(to, td.AddDays(-1))
	for _, sku := range a.skus {
		q := &dynamodb.QueryInput{TableName: &a.reservations, ConsistentRead: ptr(true), KeyConditionExpression: ptr("itemId = :sku AND reservationId >= :start"), FilterExpression: ptr("startsAt < :end AND endsAt > :start"), ExpressionAttributeValues: item{":sku": str(sku), ":start": str(midnight(from)), ":end": str(midnight(last.AddDays(1)))}}
		history := item{}
		for {
			r, err := a.c.Query(ctx, q)
			if err != nil {
				return nil, err
			}
			for _, v := range r.Items {
				history[field(v, "reservationId")] = object(v)
			}
			if len(r.LastEvaluatedKey) == 0 {
				break
			}
			q.ExclusiveStartKey = r.LastEvaluatedKey
		}
		if err := addDays(used, sku, history, from, last); err != nil {
			return nil, err
		}
	}
	return used, nil
}
