//go:build integration

// Live concurrency check of the AWS store against a real DynamoDB table. It is not part of CI.
//
// Run it once against the dev table (needs AWS credentials in the default chain):
//
//	READYBORROW_TABLE=<dev table> go test -tags integration ./internal/stock -run Integration -v
//
// It uses a test-only stock type "ztest" (limit 3) on three days in 2099, so it never touches real stock types or
// real dates, and it deletes every item it created.
package stock

import (
	"context"
	"errors"
	"os"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"

	"github.com/luke-king-0/ReadyBorrow/api/internal/calendar"
)

func TestIntegrationConcurrentHolds(t *testing.T) {
	table := os.Getenv("READYBORROW_TABLE")
	if table == "" {
		t.Skip("READYBORROW_TABLE not set")
	}
	const (
		ztest   = "ztest"
		limit   = 3
		callers = 10
	)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	awsCfg, err := config.LoadDefaultConfig(ctx)
	if err != nil {
		t.Fatalf("aws config: %v", err)
	}
	ddb := dynamodb.NewFromConfig(awsCfg)
	s := NewAWS(ddb, table, map[string]int{ztest: limit})

	days := []calendar.Date{"2099-03-01", "2099-03-02", "2099-03-03"}
	var (
		mu  sync.Mutex
		ids []string
		// The expiry is fixed and truncated to the second so cleanup can find the index keys.
		exp = time.Now().Add(10 * time.Minute).UTC().Truncate(time.Second)
	)
	t.Cleanup(func() {
		// Best effort, with a fresh context in case the test context expired.
		cctx, ccancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer ccancel()
		for _, d := range days {
			if _, err := ddb.DeleteItem(cctx, &dynamodb.DeleteItemInput{TableName: &table, Key: dayKey(ztest, d)}); err != nil {
				t.Errorf("cleanup day %s: %v", d, err)
			}
		}
		mu.Lock()
		defer mu.Unlock()
		for _, id := range ids {
			if _, err := ddb.DeleteItem(cctx, &dynamodb.DeleteItemInput{TableName: &table, Key: holdKey(id)}); err != nil {
				t.Errorf("cleanup hold %s: %v", id, err)
			}
			// A failed run can leave the pending index item behind; find ours by its holdId and delete it.
			res, err := ddb.Query(cctx, &dynamodb.QueryInput{
				TableName:                 &table,
				KeyConditionExpression:    ptr("pk = :pk AND sk BETWEEN :a AND :b"),
				FilterExpression:          ptr("holdId = :id"),
				ExpressionAttributeValues: map[string]types.AttributeValue{":pk": str(pendingPK), ":a": str(exp.UTC().Format(time.RFC3339) + "#"), ":b": str(exp.UTC().Format(time.RFC3339) + sweepKeySuffix), ":id": str(id)},
				ConsistentRead:            ptr(true),
			})
			if err != nil {
				t.Errorf("cleanup index query %s: %v", id, err)
				continue
			}
			for _, it := range res.Items {
				if _, err := ddb.DeleteItem(cctx, &dynamodb.DeleteItemInput{TableName: &table, Key: map[string]types.AttributeValue{"pk": it["pk"], "sk": it["sk"]}}); err != nil {
					t.Errorf("cleanup index %s: %v", id, err)
				}
			}
		}
	})

	var (
		wg      sync.WaitGroup
		wins    int
		soldOut int
		other   []error
	)
	for range callers {
		wg.Go(func() {
			id, err := s.Hold(ctx, HoldReq{Days: days, Need: Need{ztest: 1}, ExpiresAt: exp})
			mu.Lock()
			defer mu.Unlock()
			switch {
			case err == nil:
				wins++
				ids = append(ids, id)
			case errors.Is(err, ErrSoldOut):
				soldOut++
			default:
				other = append(other, err)
			}
		})
	}
	wg.Wait()
	t.Logf("wins = %d, sold out = %d, other errors = %d", wins, soldOut, len(other))
	// Invariant first: never oversold, and the counters match the successes.
	if wins > limit {
		t.Fatalf("oversold: %d wins, limit %d", wins, limit)
	}
	used, err := s.Used(ctx, days[0], days[len(days)-1])
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range days {
		if got := used[d][ztest]; got != wins {
			t.Errorf("used on %s = %d, want %d (the successes)", d, got, wins)
		}
	}
	// With retries every call that is not sold out should land.
	if len(other) > 0 {
		t.Fatalf("unexpected errors: %v", other)
	}
	if wins != limit || soldOut != callers-limit {
		t.Fatalf("wins = %d, sold out = %d, want %d and %d", wins, soldOut, limit, callers-limit)
	}

	for _, id := range ids {
		if err := s.Release(ctx, id); err != nil {
			t.Errorf("release %s: %v", id, err)
		}
	}
	used, err = s.Used(ctx, days[0], days[len(days)-1])
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range days {
		if got := used[d][ztest]; got != 0 {
			t.Errorf("used on %s after release = %d, want 0", d, got)
		}
	}
}

// staleGet serves one stale copy of the hold on the first hold read, as a Reschedule that read just before another one
// committed would see it. Every other call goes to DynamoDB.
type staleGet struct {
	client
	stale map[string]types.AttributeValue
	used  bool
}

func (s *staleGet) GetItem(ctx context.Context, in *dynamodb.GetItemInput, opts ...func(*dynamodb.Options)) (*dynamodb.GetItemOutput, error) {
	if !s.used && s.stale != nil {
		s.used = true
		return &dynamodb.GetItemOutput{Item: s.stale}, nil
	}
	return s.client.GetItem(ctx, in, opts...)
}

// TestIntegrationRescheduleOptimisticLock checks the live DynamoDB expressions of Reschedule: the overlap move, and
// the hold condition (items and freed list equality) that must reject a Reschedule that read a stale hold, without
// applying any of its day counters.
//
//	READYBORROW_TABLE=<dev table> go test -tags integration ./internal/stock -run IntegrationRescheduleOptimisticLock -v
func TestIntegrationRescheduleOptimisticLock(t *testing.T) {
	table := os.Getenv("READYBORROW_TABLE")
	if table == "" {
		t.Skip("READYBORROW_TABLE not set")
	}
	const ztest = "ztest"
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	awsCfg, err := config.LoadDefaultConfig(ctx)
	if err != nil {
		t.Fatalf("aws config: %v", err)
	}
	ddb := dynamodb.NewFromConfig(awsCfg)
	s := NewAWS(ddb, table, map[string]int{ztest: 3})
	d := func(n int) calendar.Date { return calendar.Date("2099-04-0" + strconv.Itoa(n)) }
	all := []calendar.Date{d(1), d(2), d(3), d(4), d(5)}

	var id string
	t.Cleanup(func() {
		cctx, ccancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer ccancel()
		for _, day := range all {
			if _, err := ddb.DeleteItem(cctx, &dynamodb.DeleteItemInput{TableName: &table, Key: dayKey(ztest, day)}); err != nil {
				t.Errorf("cleanup day %s: %v", day, err)
			}
		}
		if id != "" {
			if _, err := ddb.DeleteItem(cctx, &dynamodb.DeleteItemInput{TableName: &table, Key: holdKey(id)}); err != nil {
				t.Errorf("cleanup hold %s: %v", id, err)
			}
		}
	})
	counters := func() map[calendar.Date]int {
		used, err := s.Used(ctx, all[0], all[len(all)-1])
		if err != nil {
			t.Fatal(err)
		}
		out := map[calendar.Date]int{}
		for _, day := range all {
			out[day] = used[day][ztest]
		}
		return out
	}
	expect := func(step string, held ...calendar.Date) {
		t.Helper()
		want := map[calendar.Date]int{}
		for _, day := range all {
			want[day] = 0
		}
		for _, day := range held {
			want[day] = 1
		}
		got := counters()
		for _, day := range all {
			if got[day] != want[day] {
				t.Errorf("%s: day %s held = %d, want %d", step, day, got[day], want[day])
			}
		}
	}

	id, err = s.Hold(ctx, HoldReq{Days: []calendar.Date{d(1), d(2), d(3)}, Need: Need{ztest: 1}, ExpiresAt: time.Now().Add(10 * time.Minute)})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Confirm(ctx, id); err != nil {
		t.Fatal(err)
	}
	expect("held", d(1), d(2), d(3))

	// Capture the hold as a second caller would have read it, before the first move.
	res, err := ddb.GetItem(ctx, &dynamodb.GetItemInput{TableName: &table, Key: holdKey(id), ConsistentRead: ptr(true)})
	if err != nil {
		t.Fatal(err)
	}

	// Move A overlaps: 02, 03 are shared, 04 is new. Only 04 is taken; 01 stays held until it is freed.
	if err := s.Reschedule(ctx, id, []calendar.Date{d(2), d(3), d(4)}, Trip{DropoffDate: d(2), PickupDate: d(4), Plan: "1w"}); err != nil {
		t.Fatalf("move A: %v", err)
	}
	expect("after A", d(1), d(2), d(3), d(4))

	// Move B read the hold before A. Its first transaction must fail the hold condition and apply NOTHING (04 would
	// be double counted otherwise); it then re-reads and succeeds, taking only 05.
	stale := newAWS(&staleGet{client: ddb, stale: res.Item}, table, map[string]int{ztest: 3})
	if err := stale.Reschedule(ctx, id, []calendar.Date{d(3), d(4), d(5)}, Trip{DropoffDate: d(3), PickupDate: d(5), Plan: "1w"}); err != nil {
		t.Fatalf("move B: %v", err)
	}
	expect("after B", d(1), d(2), d(3), d(4), d(5))

	// Settle: free what the final trip does not use.
	info, err := s.Get(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if info.Trip.DropoffDate != d(3) {
		t.Errorf("hold trip = %+v", info.Trip)
	}
	if err := s.FreeDays(ctx, id, Leftover(info, []calendar.Date{d(3), d(4), d(5)})); err != nil {
		t.Fatal(err)
	}
	expect("settled", d(3), d(4), d(5))

	// A day that was freed and is wanted again is taken again and leaves the freed list.
	if err := s.Reschedule(ctx, id, []calendar.Date{d(1), d(3)}, Trip{DropoffDate: d(1), PickupDate: d(3), Plan: "1w"}); err != nil {
		t.Fatalf("move C: %v", err)
	}
	expect("after C", d(1), d(3), d(4), d(5))
	info, _ = s.Get(ctx, id)
	if err := s.FreeDays(ctx, id, Leftover(info, []calendar.Date{d(1), d(3)})); err != nil {
		t.Fatal(err)
	}
	expect("settled C", d(1), d(3))
	if err := s.ReleaseConfirmed(ctx, id); err != nil {
		t.Fatal(err)
	}
	expect("released")
}
