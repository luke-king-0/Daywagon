package stock

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"
	"github.com/aws/smithy-go"

	"github.com/luke-king-0/ReadyBorrow/api/internal/calendar"
	"github.com/luke-king-0/ReadyBorrow/api/internal/reqlog"
)

func canceledTx(code string) error {
	return &types.TransactionCanceledException{CancellationReasons: []types.CancellationReason{{Code: ptr(code)}}}
}

// sendFake replaces the write path and records each call's token.
func sendFake(m *Memory, tokens *[]string, fn func(call int, in *dynamodb.TransactWriteItemsInput) (bool, error)) {
	m.c = intercept{client: m.db, write: func(c context.Context, in *dynamodb.TransactWriteItemsInput, o ...func(*dynamodb.Options)) (*dynamodb.TransactWriteItemsOutput, error) {
		*tokens = append(*tokens, *in.ClientRequestToken)
		apply, err := fn(len(*tokens), in)
		if apply {
			if _, applyErr := m.db.TransactWriteItems(context.WithoutCancel(c), in, o...); applyErr != nil {
				return nil, applyErr
			}
		}
		return &dynamodb.TransactWriteItemsOutput{}, err
	}}
}

func probe(committed func(context.Context) (bool, error)) func() (mutation, error) {
	return func() (mutation, error) {
		return mutation{items: writes{create(tableHolds, "holdId", item{"holdId": str("x")})}, committed: committed}, nil
	}
}

func TestRunConflictExhaustsPasses(t *testing.T) {
	m := testStock(Need{"a": 1})
	var tokens []string
	sendFake(m, &tokens, func(int, *dynamodb.TransactWriteItemsInput) (bool, error) {
		return false, canceledTx("TransactionConflict")
	})
	if _, err := m.run(ctx, probe(nil)); !errors.Is(err, ErrConflict) || len(tokens) != maxRunPasses {
		t.Fatalf("calls %d err %v", len(tokens), err)
	}
}

func TestRunNonRetryableReasonStopsAtOnce(t *testing.T) {
	m := testStock(Need{"a": 1})
	var tokens []string
	want := canceledTx("ValidationError")
	sendFake(m, &tokens, func(int, *dynamodb.TransactWriteItemsInput) (bool, error) { return false, want })
	if _, err := m.run(ctx, probe(nil)); err != want || len(tokens) != 1 {
		t.Fatalf("calls %d err %v", len(tokens), err)
	}
}

func TestCancelledRetriesThrottlingErrorOnly(t *testing.T) {
	if !cancelled(canceledTx("ThrottlingError")) {
		t.Fatal("ThrottlingError should rebuild")
	}
	mixed := &types.TransactionCanceledException{CancellationReasons: []types.CancellationReason{{Code: ptr("ThrottlingError")}, {Code: ptr("ValidationError")}}}
	if cancelled(mixed) {
		t.Fatal("a validation reason must not rebuild")
	}
}

func TestRunContextCancelledDuringRetryDelay(t *testing.T) {
	m := testStock(Need{"a": 1})
	cctx, cancel := context.WithCancel(ctx)
	calls := 0
	_, err := m.run(cctx, func() (mutation, error) {
		calls++
		cancel()
		return mutation{}, ErrConflict
	})
	if !errors.Is(err, context.Canceled) || calls != 1 {
		t.Fatalf("calls %d err %v", calls, err)
	}
}

func TestRunReplaysTransientFailuresWithSameToken(t *testing.T) {
	for name, first := range map[string]error{
		"server fault":   &smithy.GenericAPIError{Code: "InternalServerError", Fault: smithy.FaultServer},
		"throttling":     &smithy.GenericAPIError{Code: "ThrottlingException", Fault: smithy.FaultClient},
		"provisioned":    &smithy.GenericAPIError{Code: "ProvisionedThroughputExceededException", Fault: smithy.FaultClient},
		"request limit":  &smithy.GenericAPIError{Code: "RequestLimitExceeded", Fault: smithy.FaultClient},
		"unexpected eof": io.ErrUnexpectedEOF,
	} {
		t.Run(name, func(t *testing.T) {
			m := testStock(Need{"a": 1})
			var tokens []string
			sendFake(m, &tokens, func(call int, _ *dynamodb.TransactWriteItemsInput) (bool, error) {
				if call == 1 {
					return false, first
				}
				return true, nil
			})
			mustHold(t, m, Need{"a": 1}, days3...)
			if len(tokens) != 2 || tokens[0] != tokens[1] {
				t.Fatalf("tokens %v", tokens)
			}
		})
	}
}

func TestRunThrottleReplaysAreBounded(t *testing.T) {
	m := testStock(Need{"a": 1})
	var tokens []string
	throttle := &smithy.GenericAPIError{Code: "ThrottlingException", Fault: smithy.FaultClient}
	sendFake(m, &tokens, func(int, *dynamodb.TransactWriteItemsInput) (bool, error) { return false, throttle })
	_, err := m.Hold(ctx, req(Need{"a": 1}, clockBase.Add(time.Hour)))
	if !errors.Is(err, throttle) || len(tokens) != 1+maxThrottleReplays {
		t.Fatalf("calls %d err %v", len(tokens), err)
	}
}

func TestRunCommittedReadFailureJoinsBoth(t *testing.T) {
	m := testStock(Need{"a": 1})
	var tokens []string
	sendFake(m, &tokens, func(int, *dynamodb.TransactWriteItemsInput) (bool, error) { return false, io.ErrUnexpectedEOF })
	readErr := errors.New("strong read failed")
	_, err := m.run(ctx, probe(func(context.Context) (bool, error) { return false, readErr }))
	if !errors.Is(err, io.ErrUnexpectedEOF) || !errors.Is(err, readErr) {
		t.Fatal(err)
	}
}

func TestRunCancelledAfterSendReconciles(t *testing.T) {
	for _, landed := range []bool{true, false} {
		t.Run(fmt.Sprintf("landed=%v", landed), func(t *testing.T) {
			m := testStock(Need{"a": 1})
			cctx, cancel := context.WithCancel(ctx)
			var tokens []string
			sendFake(m, &tokens, func(int, *dynamodb.TransactWriteItemsInput) (bool, error) {
				cancel()
				return landed, fmt.Errorf("send: %w", context.Canceled)
			})
			hid, err := m.Hold(cctx, req(Need{"a": 1}, clockBase.Add(time.Hour)))
			if len(tokens) != 1 {
				t.Fatalf("replayed after cancel: %v", tokens)
			}
			if landed && (err != nil || hid == "") || !landed && !errors.Is(err, context.Canceled) {
				t.Fatalf("hold %q err %v", hid, err)
			}
		})
	}
}

func TestRunCancelledBeforeSendIsUnchanged(t *testing.T) {
	m := testStock(Need{"a": 1})
	cctx, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := m.Hold(cctx, req(Need{"a": 1}, clockBase.Add(time.Hour))); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

func TestBuildChangeBranches(t *testing.T) {
	m := testStock(Need{"a": 2})
	hid := mustHold(t, m, Need{"a": 1}, days3...)
	if err := m.ReleaseConfirmed(ctx, hid); !errors.Is(err, ErrNotConfirmed) {
		t.Fatalf("release confirmed on pending: %v", err)
	}
	if err := m.ShortenTo(ctx, hid, "2026-12-06", "2026-12-06"); !errors.Is(err, ErrNotConfirmed) {
		t.Fatalf("shorten pending: %v", err)
	}
	h, err := m.Get(ctx, hid)
	must(t, err)
	must(t, m.Extend(ctx, hid, h.ExpiresAt))
	if after, err := m.Get(ctx, hid); err != nil || after.Revision != h.Revision {
		t.Fatalf("identical extend changed revision %d -> %d (%v)", h.Revision, after.Revision, err)
	}
	must(t, m.Confirm(ctx, hid))
	if err := m.ShortenTo(ctx, hid, "", ""); !errors.Is(err, ErrInvalid) {
		t.Fatalf("shorten with invalid lastHeld: %v", err)
	}
}

func TestCapacityAndUsedRejectInvalidRanges(t *testing.T) {
	m := testStock(Need{"a": 1})
	for name, r := range map[string][2]calendar.Date{
		"invalid":  {"nope", "2026-12-05"},
		"reversed": {"2026-12-07", "2026-12-05"},
	} {
		if _, _, err := m.Capacity(ctx, Need{"a": 1}, r[0], r[1]); !errors.Is(err, ErrInvalid) {
			t.Errorf("capacity %s: %v", name, err)
		}
		if _, err := m.Used(ctx, r[0], r[1]); !errors.Is(err, ErrInvalid) {
			t.Errorf("used %s: %v", name, err)
		}
	}
}

func TestSweepClampsLimit(t *testing.T) {
	for _, limit := range []int{0, 100} {
		m := testStock(Need{"a": 1})
		var got []int32
		m.c = intercept{client: m.db, query: func(c context.Context, in *dynamodb.QueryInput, o ...func(*dynamodb.Options)) (*dynamodb.QueryOutput, error) {
			got = append(got, *in.Limit)
			return m.db.Query(c, in, o...)
		}}
		_, err := m.Sweep(ctx, clockBase, limit)
		must(t, err)
		if len(got) != 1 || got[0] != maxSweep {
			t.Fatalf("limit %d queried with %v", limit, got)
		}
	}
}

func TestSweepPagesPastFailingRows(t *testing.T) {
	m := testStock(Need{"a": 4})
	var broken []string
	for i := 1; i <= 2; i++ {
		hid, err := m.Hold(ctx, req(Need{"a": 1}, clockBase.Add(time.Duration(i)*time.Minute)))
		must(t, err)
		delete(m.db.rows[rowKey{tableHolds, hid, ""}], "lines")
		broken = append(broken, hid)
	}
	var healthy []string
	for i := 3; i <= 4; i++ {
		hid, err := m.Hold(ctx, req(Need{"a": 1}, clockBase.Add(time.Duration(i)*time.Minute)))
		must(t, err)
		healthy = append(healthy, hid)
	}
	queries := 0
	m.c = intercept{client: m.db, query: func(c context.Context, in *dynamodb.QueryInput, o ...func(*dynamodb.Options)) (*dynamodb.QueryOutput, error) {
		queries++
		return m.db.Query(c, in, o...)
	}}
	released, err := m.Sweep(ctx, clockBase.Add(time.Hour), 2)
	if released != 2 || queries != 2 {
		t.Fatalf("released %d in %d queries", released, queries)
	}
	for _, hid := range broken {
		if err == nil || !strings.Contains(err.Error(), hid) {
			t.Fatalf("error does not name %s: %v", hid, err)
		}
	}
	for _, hid := range healthy {
		if h, getErr := m.Get(ctx, hid); getErr != nil || h.Status != StatusReleased {
			t.Fatalf("%s not released: %v %v", hid, h.Status, getErr)
		}
	}
}

func TestGetNamesMalformedHold(t *testing.T) {
	for name, damage := range map[string]func(row item){
		"no lines":       func(r item) { delete(r, "lines") },
		"zero quantity":  func(r item) { r["lines"] = object(item{"a": numInt(0)}) },
		"reversed range": func(r item) { r["endsAt"] = str("2026-12-01T00:00") },
	} {
		t.Run(name, func(t *testing.T) {
			m := testStock(Need{"a": 1})
			hid := mustHold(t, m, Need{"a": 1}, days3...)
			damage(m.db.rows[rowKey{tableHolds, hid, ""}])
			_, err := m.Get(ctx, hid)
			if err == nil || !strings.Contains(err.Error(), hid) {
				t.Fatalf("error does not name hold: %v", err)
			}
			if name == "zero quantity" && !strings.Contains(err.Error(), "a") {
				t.Fatal(err)
			}
		})
	}
}

type failingSeed struct {
	calls int
	err   error
}

func (f *failingSeed) PutItem(context.Context, *dynamodb.PutItemInput, ...func(*dynamodb.Options)) (*dynamodb.PutItemOutput, error) {
	f.calls++
	return nil, f.err
}

func TestSeedStopsOnUnexpectedError(t *testing.T) {
	f := &failingSeed{err: errors.New("denied")}
	err := SeedInventory(ctx, f, "inventory", DefaultConfig())
	if !errors.Is(err, f.err) || !strings.Contains(err.Error(), BigTotes) || f.calls != 1 {
		t.Fatalf("calls %d err %v", f.calls, err)
	}
}

func TestMissingInventoryRowLogsWarning(t *testing.T) {
	m := testStock(Need{"a": 1})
	var logs bytes.Buffer
	lctx := reqlog.WithLogger(ctx, slog.New(slog.NewJSONHandler(&logs, nil)))
	if _, err := m.inventoryRow(lctx, "absent"); !errors.Is(err, ErrSoldOut) {
		t.Fatal(err)
	}
	for _, want := range []string{`"level":"WARN"`, `"event":"stock.inventory_missing"`, `"item_id":"absent"`} {
		if !strings.Contains(logs.String(), want) {
			t.Fatalf("missing %s in %s", want, logs.String())
		}
	}
}
