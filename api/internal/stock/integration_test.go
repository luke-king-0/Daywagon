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
