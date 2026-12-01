//go:build integration

// Run from api with TABLE_PREFIX=readyborrow-dev go test -tags integration ./internal/stock -run Integration -v.
package stock

import (
	"context"
	"errors"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"

	"github.com/luke-king-0/ReadyBorrow/api/internal/calendar"
)

type liveStock struct {
	*AWS
	ddb *dynamodb.Client
	sku string
	ids []string
}

func newLiveStock(t *testing.T) *liveStock {
	t.Helper()
	prefix := os.Getenv("TABLE_PREFIX")
	if prefix == "" {
		t.Fatal("TABLE_PREFIX is required for a live stock integration test")
	}
	ctx := t.Context()
	cfg, err := config.LoadDefaultConfig(ctx)
	must(t, err)
	ddb := dynamodb.NewFromConfig(cfg)
	s := &liveStock{AWS: NewAWS(ddb, prefix+"-inventory", prefix+"-reservations", prefix+"-holds", prefix+"-schedule"), ddb: ddb, sku: "ztest-" + id()}
	s.skus = []string{s.sku}
	_, err = ddb.PutItem(ctx, &dynamodb.PutItemInput{TableName: &s.inventory, Item: initialRow(s.sku, 3), ConditionExpression: ptr("attribute_not_exists(itemId)")})
	must(t, err)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		remove := func(table string, key item) {
			_, err := ddb.DeleteItem(ctx, &dynamodb.DeleteItemInput{TableName: &table, Key: key})
			if err != nil {
				t.Errorf("cleanup %s %v", table, err)
				return
			}
			row, err := s.read(ctx, table, key)
			if err != nil || len(row) != 0 {
				t.Errorf("cleanup verification %s row present=%v err=%v", table, len(row) > 0, err)
			}
		}
		q := &dynamodb.QueryInput{TableName: &s.reservations, ConsistentRead: ptr(true), KeyConditionExpression: ptr("itemId = :sku"), ExpressionAttributeValues: item{":sku": str(s.sku)}}
		ids := map[string]bool{}
		for _, hid := range s.ids {
			ids[hid] = true
		}
		var keys []item
		for {
			out, err := ddb.Query(ctx, q)
			if err != nil {
				t.Errorf("cleanup reservation query %v", err)
				break
			}
			for _, row := range out.Items {
				ids[field(row, "holdId")] = true
				keys = append(keys, mirrorKey(s.sku, field(row, "reservationId")))
			}
			if len(out.LastEvaluatedKey) == 0 {
				break
			}
			q.ExclusiveStartKey = out.LastEvaluatedKey
		}
		for _, key := range keys {
			remove(s.reservations, key)
		}
		for hid := range ids {
			remove(s.holds, holdKey(hid))
		}
		remove(s.inventory, inventoryKey(s.sku))
		q.ExclusiveStartKey = nil
		out, err := ddb.Query(ctx, q)
		if err != nil || len(out.Items) != 0 {
			t.Errorf("reservation partition not empty or unreadable: %v", err)
		}
	})
	return s
}

func TestIntegrationConcurrentHolds(t *testing.T) {
	s := newLiveStock(t)
	ctx := t.Context()
	base := calendar.Date("2099-04-03")
	days := calendar.HeldDays(base, base.AddDays(2), 0)
	type result struct {
		hid string
		err error
	}
	const callers = 15
	results := make(chan result, callers)
	var workers sync.WaitGroup
	for range callers {
		workers.Go(func() {
			hid, err := s.Hold(ctx, HoldReq{Days: days, Need: Need{s.sku: 1}, ExpiresAt: time.Now().Add(10 * time.Minute)})
			results <- result{hid, err}
		})
	}
	workers.Wait()
	close(results)
	for r := range results {
		if r.err == nil {
			s.ids = append(s.ids, r.hid)
		} else if !errors.Is(r.err, ErrSoldOut) {
			t.Errorf("hold: %v", r.err)
		}
	}
	if len(s.ids) != 3 {
		t.Fatalf("winners %d, owned 3", len(s.ids))
	}
	used, err := s.Used(ctx, days[0], days[2])
	must(t, err)
	for _, d := range days {
		if used[d][s.sku] != 3 {
			t.Fatal(used)
		}
	}
	for _, hid := range s.ids {
		must(t, s.Release(ctx, hid))
	}
	used, err = s.Used(ctx, days[0], days[2])
	must(t, err)
	if len(used) != 0 {
		t.Fatal(used)
	}
}

func TestIntegrationRescheduleOptimisticLock(t *testing.T) {
	s := newLiveStock(t)
	ctx := t.Context()
	days := []calendar.Date{"2099-04-03", "2099-04-04"}
	hid, err := s.Hold(ctx, HoldReq{Days: days, Need: Need{s.sku: 1}, ExpiresAt: time.Now().Add(time.Hour)})
	must(t, err)
	s.ids = append(s.ids, hid)
	owner := id()
	_, err = s.ddb.UpdateItem(ctx, &dynamodb.UpdateItemInput{TableName: &s.holds, Key: holdKey(hid), UpdateExpression: ptr("SET bookingId = :owner"), ConditionExpression: ptr("attribute_not_exists(bookingId)"), ExpressionAttributeValues: item{":owner": str(owner)}})
	must(t, err)
	must(t, s.ConfirmForBooking(ctx, hid, owner))
	next := Trip{DropoffDate: days[1], PickupDate: days[1].AddDays(1)}
	newDays := calendar.HeldDays(next.DropoffDate, next.PickupDate, 0)
	build := func() []types.TransactWriteItem {
		actions, err := s.BuildReschedule(ctx, hid, owner, id(), Trip{}, next, newDays)
		must(t, err)
		return actions
	}
	commit := func(items []types.TransactWriteItem) error {
		_, err := s.ddb.TransactWriteItems(ctx, &dynamodb.TransactWriteItemsInput{TransactItems: items, ClientRequestToken: ptr(id())})
		return err
	}
	stale := build()
	must(t, s.SetOwned(ctx, s.sku, 4))
	if err := commit(stale); !cancelled(err) {
		t.Fatalf("stale inventory accepted or unexpected error: %v", err)
	}
	actions := build()
	must(t, commit(actions))
	if err := commit(actions); !cancelled(err) {
		t.Fatalf("stale hold accepted or unexpected error: %v", err)
	}
	used, err := s.Used(ctx, days[0], next.PickupDate)
	must(t, err)
	if len(used) != 2 || used[days[1]][s.sku] != 1 || used[next.PickupDate][s.sku] != 1 {
		t.Fatal(used)
	}
	must(t, s.ReleaseConfirmedForBooking(ctx, hid, owner))
}
