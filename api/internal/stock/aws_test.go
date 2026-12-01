package stock

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"math/rand"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"

	"github.com/luke-king-0/ReadyBorrow/api/internal/calendar"
	"github.com/luke-king-0/ReadyBorrow/api/internal/reqlog"
)

type intercept struct {
	client
	write func(context.Context, *dynamodb.TransactWriteItemsInput, ...func(*dynamodb.Options)) (*dynamodb.TransactWriteItemsOutput, error)
	query func(context.Context, *dynamodb.QueryInput, ...func(*dynamodb.Options)) (*dynamodb.QueryOutput, error)
}

func (i intercept) TransactWriteItems(c context.Context, in *dynamodb.TransactWriteItemsInput, o ...func(*dynamodb.Options)) (*dynamodb.TransactWriteItemsOutput, error) {
	if i.write != nil {
		return i.write(c, in, o...)
	}
	return i.client.TransactWriteItems(c, in, o...)
}

func (i intercept) Query(c context.Context, in *dynamodb.QueryInput, o ...func(*dynamodb.Options)) (*dynamodb.QueryOutput, error) {
	if i.query != nil {
		return i.query(c, in, o...)
	}
	return i.client.Query(c, in, o...)
}

var clockBase = time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)

func testStock(limits Need) *Memory {
	return NewMemoryWithClock(limits, func() time.Time { return clockBase })
}

func mustHold(t *testing.T, m *Memory, need Need, days ...calendar.Date) string {
	t.Helper()
	hid, err := m.Hold(ctx, HoldReq{Days: days, Need: need, ExpiresAt: m.now().Add(time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	return hid
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func noop() error { return nil }

func TestBarrierLastUnit(t *testing.T) {
	m := testStock(Need{Dollies: 1})
	const n = 20
	var ready sync.WaitGroup
	ready.Add(n)
	gate := make(chan struct{})
	var conflicts, wins atomic.Int32
	m.c = intercept{client: m.db, write: func(c context.Context, in *dynamodb.TransactWriteItemsInput, o ...func(*dynamodb.Options)) (*dynamodb.TransactWriteItemsOutput, error) {
		ready.Done()
		<-gate
		out, err := m.db.TransactWriteItems(c, in, o...)
		if cancelled(err) {
			conflicts.Add(1)
		}
		return out, err
	}}
	var group sync.WaitGroup
	for range n {
		group.Go(func() {
			_, err := m.Hold(ctx, req(Need{Dollies: 1}, clockBase.Add(time.Hour)))
			if err == nil {
				wins.Add(1)
			} else if !errors.Is(err, ErrSoldOut) {
				t.Errorf("hold: %v", err)
			}
		})
	}
	ready.Wait()
	close(gate)
	group.Wait()
	if wins.Load() != 1 || conflicts.Load() != 19 {
		t.Fatalf("wins %d conflicts %d", wins.Load(), conflicts.Load())
	}
}

func TestVersionRetryRebuildsWithNewToken(t *testing.T) {
	m := testStock(Need{"a": 2})
	var first *dynamodb.TransactWriteItemsInput
	m.c = intercept{client: m.db, write: func(c context.Context, in *dynamodb.TransactWriteItemsInput, o ...func(*dynamodb.Options)) (*dynamodb.TransactWriteItemsOutput, error) {
		if first == nil {
			first = in
			other := *m.AWS
			other.c = m.db
			if _, err := other.Hold(ctx, req(Need{"a": 1}, clockBase.Add(time.Hour))); err != nil {
				t.Fatal(err)
			}
		} else if *first.ClientRequestToken == *in.ClientRequestToken || field(first.TransactItems[2].Put.Item, "operationId") != field(in.TransactItems[2].Put.Item, "operationId") {
			t.Fatal("rebuilt write lost operation ID or reused token")
		}
		return m.db.TransactWriteItems(c, in, o...)
	}}
	mustHold(t, m, Need{"a": 1}, days3...)
	r, err := m.inventoryRow(ctx, "a")
	must(t, err)
	if len(r.alloc) != 2 {
		t.Fatal("missing allocation")
	}
}

func TestHalfOpenDifferentRangesAndMissingInventory(t *testing.T) {
	m := testStock(Need{"a": 2})
	d := days3[0]
	mustHold(t, m, Need{"a": 2}, d, d.AddDays(1))
	if _, err := m.Hold(ctx, HoldReq{Days: []calendar.Date{d.AddDays(1), d.AddDays(2)}, Need: Need{"a": 1}, ExpiresAt: clockBase.Add(time.Hour)}); !errors.Is(err, ErrSoldOut) {
		t.Fatal(err)
	}
	mustHold(t, m, Need{"a": 2}, d.AddDays(2))
	if _, err := m.Hold(ctx, req(Need{"absent": 1}, clockBase.Add(time.Hour))); !errors.Is(err, ErrSoldOut) {
		t.Fatal(err)
	}
	if _, owned, err := m.Capacity(ctx, Need{"absent": 1}, d, d); err != nil || owned["absent"] != 0 {
		t.Fatal(owned, err)
	}
}

func TestShortenAndHistoricalUsage(t *testing.T) {
	m := testStock(Need{"a": 1})
	now := clockBase
	m.now = func() time.Time { return now }
	hid := mustHold(t, m, Need{"a": 1}, days3...)
	must(t, m.Confirm(ctx, hid))
	must(t, m.ShortenTo(ctx, hid, days3[1], days3[1]))
	h, err := m.Get(ctx, hid)
	must(t, err)
	must(t, m.ShortenTo(ctx, hid, days3[1], days3[1]))
	again, err := m.Get(ctx, hid)
	must(t, err)
	if h.EndsAt != midnight(days3[2]) || h.Revision != again.Revision {
		t.Fatal(h, again)
	}
	used, err := m.Used(ctx, days3[0], days3[2])
	must(t, err)
	if len(used) != 2 {
		t.Fatal(used)
	}
	now = clockBase.AddDate(0, 0, 10)
	must(t, m.SetOwned(ctx, "a", 0))
	r, err := m.inventoryRow(ctx, "a")
	must(t, err)
	if len(r.alloc) != 0 {
		t.Fatal("ended line not pruned")
	}
	must(t, m.ReleaseConfirmed(ctx, hid))
	calls := 0
	m.c = intercept{client: m.db, query: func(c context.Context, in *dynamodb.QueryInput, o ...func(*dynamodb.Options)) (*dynamodb.QueryOutput, error) {
		calls++
		if calls == 1 {
			return &dynamodb.QueryOutput{LastEvaluatedKey: mirrorKey("a", "first")}, nil
		}
		if field(in.ExclusiveStartKey, "reservationId") != "first" || in.ConsistentRead == nil || !*in.ConsistentRead {
			t.Fatal(in)
		}
		return m.db.Query(c, in, o...)
	}}
	history, err := m.Used(ctx, days3[0], calendar.Date(now.Format(time.DateOnly)))
	must(t, err)
	if !reflect.DeepEqual(used, history) || calls != 2 {
		t.Fatal(history, calls)
	}
}

func TestLowerOwnedClipsAtEffectiveMinute(t *testing.T) {
	m := testStock(Need{"a": 5})
	r := m.db.rows[rowKey{"inventory", "a", ""}]
	alloc := asMap(r["allocations"])
	// In New York the decrease is effective at 05:00. A past peak of 5 cannot veto a decrease to the outstanding 2.
	for _, v := range []struct {
		k, start, end string
		q             int
	}{{"past", "01:00", "05:00", 3}, {"cross", "04:00", "08:00", 2}} {
		alloc[v.k] = object(item{"quantity": numInt(v.q), "startsAt": str("2026-12-01T" + v.start), "endsAt": str("2026-12-01T" + v.end), "status": str(StatusConfirmed)})
	}
	if err := m.SetOwned(ctx, "a", 1); !errors.Is(err, ErrSoldOut) {
		t.Fatal(err)
	}
	must(t, m.SetOwned(ctx, "a", 2))
	_, owned, err := m.Capacity(ctx, Need{"a": 1}, days3[0], days3[0])
	must(t, err)
	if owned["a"] != 2 {
		t.Fatal(owned)
	}
}

func TestLostRequestAndResponseAtDeadline(t *testing.T) {
	for _, op := range []string{"confirm", "extend"} {
		for _, delivered := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/delivered=%v", op, delivered), func(t *testing.T) {
				now := clockBase
				m := NewMemoryWithClock(Need{"a": 1}, func() time.Time { return now })
				hid := mustHold(t, m, Need{"a": 1}, days3...)
				calls := 0
				m.c = intercept{client: m.db, write: func(c context.Context, in *dynamodb.TransactWriteItemsInput, o ...func(*dynamodb.Options)) (*dynamodb.TransactWriteItemsOutput, error) {
					calls++
					if delivered {
						_, err := m.db.TransactWriteItems(c, in, o...)
						must(t, err)
					}
					now = clockBase.Add(time.Hour)
					return nil, io.ErrUnexpectedEOF
				}}
				var err error
				if op == "confirm" {
					err = m.Confirm(ctx, hid)
				} else {
					err = m.Extend(ctx, hid, clockBase.Add(3*time.Hour))
				}
				if calls != 1 || delivered && err != nil || !delivered && !errors.Is(err, ErrNotPending) {
					t.Fatalf("calls=%d err=%v", calls, err)
				}
				h, getErr := m.Get(ctx, hid)
				must(t, getErr)
				if !delivered && (h.Revision != 1 || h.Status != StatusPending) {
					t.Fatal(h)
				}
			})
		}
	}
}

func TestIdenticalRetryAndTenMinuteLimit(t *testing.T) {
	for _, delay := range []time.Duration{time.Second, 10 * time.Minute} {
		m := testStock(Need{"a": 1})
		now := clockBase
		m.now = func() time.Time { return now }
		var first *dynamodb.TransactWriteItemsInput
		calls := 0
		m.c = intercept{client: m.db, write: func(c context.Context, in *dynamodb.TransactWriteItemsInput, o ...func(*dynamodb.Options)) (*dynamodb.TransactWriteItemsOutput, error) {
			calls++
			if first == nil {
				first = in
				now = now.Add(delay)
				return nil, io.ErrUnexpectedEOF
			}
			if !reflect.DeepEqual(in, first) {
				t.Fatal("changed ambiguous request")
			}
			return m.db.TransactWriteItems(c, in, o...)
		}}
		_, err := m.Hold(ctx, req(Need{"a": 1}, clockBase.Add(2*time.Hour)))
		if delay == time.Second && (calls != 2 || err != nil) || delay == 10*time.Minute && (calls != 1 || !errors.Is(err, io.ErrUnexpectedEOF)) {
			t.Fatal(delay, calls, err)
		}
	}
}

func TestStaleSweepAndBookingOwner(t *testing.T) {
	m := testStock(Need{"a": 2})
	hid := mustHold(t, m, Need{"a": 1}, days3...)
	m.c = intercept{client: m.db, query: func(c context.Context, in *dynamodb.QueryInput, o ...func(*dynamodb.Options)) (*dynamodb.QueryOutput, error) {
		out, err := m.db.Query(c, in, o...)
		must(t, err)
		must(t, m.Extend(ctx, hid, clockBase.Add(2*time.Hour)))
		return out, nil
	}}
	n, err := m.Sweep(ctx, clockBase.Add(time.Hour), 25)
	must(t, err)
	if n != 0 {
		t.Fatal("stale sweep released extended hold")
	}
	old, owner := id(), id()
	must(t, m.ClaimForBooking(ctx, hid, "", old, noop))
	must(t, m.ClaimForBooking(ctx, hid, old, owner, noop))
	if err := m.ConfirmForBooking(ctx, hid, old); !errors.Is(err, ErrOwnerChanged) {
		t.Fatal(err)
	}
	if err := m.ReleaseForBooking(ctx, hid, old); !errors.Is(err, ErrOwnerChanged) {
		t.Fatal(err)
	}
	must(t, m.ConfirmForBooking(ctx, hid, owner))
	must(t, m.ConfirmForBooking(ctx, hid, owner))
	if err := m.ConfirmForBooking(ctx, hid, old); !errors.Is(err, ErrOwnerChanged) {
		t.Fatal(err)
	}
	if err := m.ReleaseConfirmedForBooking(ctx, hid, old); !errors.Is(err, ErrOwnerChanged) {
		t.Fatal(err)
	}
	must(t, m.ReleaseConfirmedForBooking(ctx, hid, owner))
}

func TestSweepContinuesAfterMalformedHold(t *testing.T) {
	m := testStock(Need{"a": 2})
	broken, err := m.Hold(ctx, req(Need{"a": 1}, clockBase.Add(time.Minute)))
	must(t, err)
	healthy, err := m.Hold(ctx, req(Need{"a": 1}, clockBase.Add(2*time.Minute)))
	must(t, err)
	delete(m.db.rows[rowKey{"holds", broken, ""}], "lines")
	released, err := m.Sweep(ctx, clockBase.Add(2*time.Minute), 25)
	if released != 1 || err == nil {
		t.Fatalf("released %d, err %v", released, err)
	}
	hold, err := m.Get(ctx, healthy)
	must(t, err)
	if hold.Status != StatusReleased {
		t.Fatalf("healthy hold has status %q", hold.Status)
	}
}

func TestPreparedRescheduleAtomicity(t *testing.T) {
	m := testStock(Need{"a": 1})
	hid := mustHold(t, m, Need{"a": 1}, days3...)
	owner, op := id(), id()
	must(t, m.ClaimForBooking(ctx, hid, "", owner, noop))
	must(t, m.ConfirmForBooking(ctx, hid, owner))
	next := Trip{DropoffDate: "2026-12-10", PickupDate: "2026-12-11"}
	build := func() writes {
		v, err := m.BuildReschedule(ctx, hid, owner, op, Trip{}, next, calendar.HeldDays(next.DropoffDate, next.PickupDate, 1))
		must(t, err)
		return v
	}
	actions := build()
	h, err := m.Get(ctx, hid)
	must(t, err)
	old := h
	if err := m.CommitReschedule(ctx, actions, func() error { return ErrNotConfirmed }); !errors.Is(err, ErrNotConfirmed) {
		t.Fatal(err)
	}
	h, err = m.Get(ctx, hid)
	must(t, err)
	if !reflect.DeepEqual(h, old) {
		t.Fatal("failed booking changed stock")
	}
	must(t, m.SetOwned(ctx, "a", 2))
	if err := m.CommitReschedule(ctx, actions, func() error { t.Fatal("stale stock committed booking"); return nil }); !errors.Is(err, ErrConflict) {
		t.Fatal(err)
	}
	must(t, m.CommitReschedule(ctx, build(), noop))
	h, err = m.Get(ctx, hid)
	must(t, err)
	if h.OperationID != op || h.Revision != old.Revision+1 || h.Trip != next {
		t.Fatal(h)
	}
	if _, err := m.BuildReschedule(ctx, hid, owner, id(), Trip{}, next, days3); !errors.Is(err, ErrConflict) {
		t.Fatal(err)
	}
	// A reused key (window-only move) must be one conditional update on the existing mirror, plus the inventory
	// update, the newly claimed pickup slot, a check for the unchanged drop-off day, and the hold update.
	w := next
	w.PickupWindow = "pm"
	same, err := m.BuildReschedule(ctx, hid, owner, id(), next, w, h.Days)
	must(t, err)
	if len(same) != 5 {
		t.Fatal(len(same))
	}
	must(t, m.CommitReschedule(ctx, same, noop))
}

func TestSeededOperationMix(t *testing.T) {
	m := testStock(Need{"a": 5, "b": 4})
	rng := rand.New(rand.NewSource(4281)) // #nosec G404 -- deterministic test
	var ids []string
	now := clockBase
	m.now = func() time.Time { return now }
	for step := 0; step < 800; step++ {
		d := days3[0].AddDays(rng.Intn(8))
		days := calendar.HeldDays(d, d.AddDays(rng.Intn(3)), 0)
		var err error
		op := rng.Intn(9)
		if len(ids) == 0 {
			op = 0
		}
		var hid string
		if len(ids) > 0 {
			hid = ids[rng.Intn(len(ids))]
		}
		switch op {
		case 0, 1:
			hid, err = m.Hold(ctx, HoldReq{Days: days, Need: Need{"a": 1 + rng.Intn(2), "b": 1}, ExpiresAt: now.Add(20 * time.Minute)})
			if err == nil {
				ids = append(ids, hid)
			}
		case 2:
			err = m.Extend(ctx, hid, now.Add(time.Hour))
		case 3:
			err = m.Confirm(ctx, hid)
		case 4:
			err = m.Release(ctx, hid)
		case 5:
			now = now.Add(time.Minute)
			_, err = m.Sweep(ctx, now, 25)
		case 6:
			err = m.change(ctx, hid, change{status: "move", trip: Trip{DropoffDate: d}, days: days})
		case 7:
			err = m.ShortenTo(ctx, hid, d, d)
		case 8:
			err = m.SetOwned(ctx, "a", 2+rng.Intn(5))
		}
		if err != nil && !errors.Is(err, ErrSoldOut) && !errors.Is(err, ErrNotPending) && !errors.Is(err, ErrNotConfirmed) {
			t.Fatalf("step %d: %v", step, err)
		}
		for _, sku := range m.skus {
			r, err := m.inventoryRow(ctx, sku)
			must(t, err)
			for day := days3[0]; day <= days3[0].AddDays(10); day = day.AddDays(1) {
				sum := 0
				for _, v := range r.alloc {
					a := asMap(v)
					if field(a, "startsAt") <= midnight(day) && midnight(day) < field(a, "endsAt") {
						n, err := intAttr(a, "quantity")
						must(t, err)
						sum += n
					}
				}
				if sum > r.owned {
					t.Fatalf("step %d SKU %s used %d owned %d", step, sku, sum, r.owned)
				}
			}
		}
		for _, hid := range ids {
			h, err := m.Get(ctx, hid)
			must(t, err)
			if h.Status != StatusConfirmed || h.StartsAt >= h.EndsAt {
				continue
			}
			for sku, q := range h.Need {
				r := m.db.rows[rowKey{"inventory", sku, ""}]
				key := h.EndsAt + "#" + hid
				alloc := asMap(asMap(r["allocations"])[key])
				n, err := intAttr(alloc, "quantity")
				if err != nil || n != q || h.ReservationKeys[sku] != key || field(alloc, "holdId") != hid || field(alloc, "startsAt") != h.StartsAt || field(alloc, "endsAt") != h.EndsAt || field(alloc, "status") != StatusConfirmed {
					t.Fatalf("step %d missing confirmed allocation %s/%s", step, hid, sku)
				}
			}
		}
	}
}

func TestThirtyLineBudgetAfterGrowth(t *testing.T) {
	limits := Need{}
	need := Need{}
	for i := 0; i < 30; i++ {
		sku := fmt.Sprintf("%04d", i) + strings.Repeat("x", 2044)
		limits[sku] = 10000
		need[sku] = 1
	}
	m := testStock(limits)
	hid := mustHold(t, m, need, days3...)
	owner := id()
	must(t, m.ClaimForBooking(ctx, hid, "", owner, noop))
	must(t, m.ConfirmForBooking(ctx, hid, owner))
	// Fill each inventory row with unrelated reservations up to the byte budget. Equal-length date changes must still fit.
	for sku := range limits {
		r := m.db.rows[rowKey{"inventory", sku, ""}]
		alloc := asMap(r["allocations"])
		for i := 0; ; i++ {
			h := fmt.Sprintf("%032x", i)
			key := "2027-01-02T00:00#" + h
			alloc[key] = object(item{"holdId": str(h), "bookingId": str(h), "startsAt": str("2027-01-01T00:00"), "endsAt": str("2027-01-02T00:00"), "quantity": numInt(1), "status": str(StatusConfirmed)})
			if inventoryBudgetBytes(r) > rowBudget {
				delete(alloc, key)
				break
			}
		}
	}
	if _, err := m.Hold(ctx, req(need, clockBase.Add(time.Hour))); !errors.Is(err, ErrSoldOut) {
		t.Fatalf("byte limit: %v", err)
	}
	next := Trip{DropoffDate: "2026-12-12", PickupDate: "2026-12-13"}
	days := calendar.HeldDays(next.DropoffDate, next.PickupDate, 1)
	actions, err := m.BuildReschedule(ctx, hid, owner, id(), Trip{}, next, days)
	must(t, err)
	// Add the largest legal booking (including history) and four stop actions, counting the actual stock rows/keys.
	if len(actions) != 93 || len(actions)+5 > 100 {
		t.Fatal(len(actions))
	}
	total := 400*1024 + 4*8*1024 // booking including history; generous allowance for each compact stop
	for _, a := range actions {
		switch {
		case a.Update != nil:
			u := a.Update
			r := maps.Clone(m.db.rows[memKey(*u.TableName, u.Key)])
			if r == nil {
				r = maps.Clone(u.Key)
			}
			for k, v := range u.ExpressionAttributeValues {
				if name, ok := strings.CutPrefix(k, ":set"); ok {
					r[name] = v
				}
			}
			total += itemBytes(r)
		case a.Put != nil:
			total += itemBytes(a.Put.Item)
		case a.Delete != nil:
			total += itemBytes(m.db.rows[memKey(*a.Delete.TableName, a.Delete.Key)])
		}
	}
	if total > 4*1024*1024 {
		t.Fatal(total)
	}
	must(t, m.CommitReschedule(ctx, actions, noop))
	must(t, m.ReleaseConfirmedForBooking(ctx, hid, owner))
	need["31st"] = 1
	if _, err := m.Hold(ctx, req(need, clockBase.Add(time.Hour))); !errors.Is(err, ErrInvalid) {
		t.Fatalf("31-SKU order admitted: %v", err)
	}
}

// The budget reserves room for metadata growth, so existing allocations can still move and release.
func TestRowBudgetReservesMetadataHeadroom(t *testing.T) {
	m := testStock(Need{"a": 1000})
	var logs bytes.Buffer
	lctx := reqlog.WithLogger(ctx, slog.New(slog.NewJSONHandler(&logs, nil)))
	hid := mustHold(t, m, Need{"a": 1}, days3...)
	owner := id()
	must(t, m.ClaimForBooking(ctx, hid, "", owner, noop))
	must(t, m.ConfirmForBooking(ctx, hid, owner))
	r := m.db.rows[rowKey{"inventory", "a", ""}]
	alloc := asMap(r["allocations"])
	// Fill to the budgeted ceiling while reserving the metadata bytes.
	for i := 0; ; i++ {
		h := fmt.Sprintf("%032x", i)
		key := "2027-01-02T00:00#" + h
		alloc[key] = object(item{"holdId": str(h), "bookingId": str(h), "startsAt": str("2027-01-01T00:00"), "endsAt": str("2027-01-02T00:00"), "quantity": numInt(1), "status": str(StatusConfirmed)})
		if inventoryBudgetBytes(r) > rowBudget {
			delete(alloc, key)
			break
		}
	}
	r["pad"] = str("")
	r["pad"] = str(strings.Repeat("x", rowBudget-inventoryBudgetBytes(r)))
	if inventoryBudgetBytes(r) != rowBudget {
		t.Fatal(inventoryBudgetBytes(r))
	}
	if _, err := m.Hold(lctx, req(Need{"a": 1}, clockBase.Add(time.Hour))); !errors.Is(err, ErrSoldOut) {
		t.Fatalf("new allocation at ceiling: %v", err)
	}
	for _, want := range []string{`"event":"stock.row_budget"`, `"item_id":"a"`} {
		if !strings.Contains(logs.String(), want) {
			t.Fatalf("missing %s in %s", want, logs.String())
		}
	}
	// A longer operationId and a version digit rollover must not push an admitted row over.
	r["version"] = numInt(99999)
	must(t, m.SetOwned(lctx, "a", 2000))
	if got := itemBytes(m.db.rows[rowKey{"inventory", "a", ""}]); got > rowBudget {
		t.Fatalf("inventory grew to %d bytes", got)
	}
	next := Trip{DropoffDate: "2026-12-12", PickupDate: "2026-12-13"}
	actions, err := m.BuildReschedule(lctx, hid, owner, id(), Trip{}, next, calendar.HeldDays(next.DropoffDate, next.PickupDate, 1))
	must(t, err)
	must(t, m.CommitReschedule(lctx, actions, noop))
	must(t, m.ReleaseConfirmedForBooking(lctx, hid, owner))
}

type seedFake struct{ rows map[string]item }

func (s seedFake) PutItem(_ context.Context, in *dynamodb.PutItemInput, _ ...func(*dynamodb.Options)) (*dynamodb.PutItemOutput, error) {
	if *in.ConditionExpression != "attribute_not_exists(itemId)" {
		return nil, errors.New("unconditional seed")
	}
	sku := field(in.Item, "itemId")
	if s.rows[sku] != nil {
		return nil, &types.ConditionalCheckFailedException{}
	}
	s.rows[sku] = in.Item
	return &dynamodb.PutItemOutput{}, nil
}

func TestSeedCreatesOnlyMissingRows(t *testing.T) {
	cfg := DefaultConfig()
	db := seedFake{map[string]item{}}
	must(t, SeedInventory(ctx, db, "inventory", cfg))
	db.rows[Dollies]["version"] = numInt(48)
	db.rows[Dollies]["owned"] = numInt(9)
	db.rows[Dollies]["allocations"] = object(item{"existing": object(item{})})
	must(t, SeedInventory(ctx, db, "inventory", cfg))
	if len(db.rows) != len(cfg.Limits) || !reflect.DeepEqual(db.rows[Dollies]["version"], numInt(48)) || !reflect.DeepEqual(db.rows[Dollies]["owned"], numInt(9)) || asMap(db.rows[Dollies]["allocations"])["existing"] == nil {
		t.Fatal(db.rows)
	}
	if !slices.Equal(slices.Sorted(maps.Keys(asMap(db.rows[BigTotes]["allocations"]))), []string{}) {
		t.Fatal("seeded non-empty map")
	}
}
