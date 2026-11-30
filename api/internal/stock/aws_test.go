package stock

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"

	"github.com/luke-king-0/ReadyBorrow/api/internal/calendar"
)

type fakeDDB struct {
	transacts []*dynamodb.TransactWriteItemsInput
	// transactErrs is consumed one per TransactWriteItems call; nil or exhausted means success.
	transactErrs []error
	getItem      map[string]types.AttributeValue
	getItems     []map[string]types.AttributeValue // consumed first when set
	queries      []*dynamodb.QueryInput
	queryOut     []*dynamodb.QueryOutput
	getErr       error
	queryErr     error
}

func (f *fakeDDB) GetItem(_ context.Context, _ *dynamodb.GetItemInput, _ ...func(*dynamodb.Options)) (*dynamodb.GetItemOutput, error) {
	if f.getErr != nil {
		return nil, f.getErr
	}
	if len(f.getItems) > 0 {
		it := f.getItems[0]
		f.getItems = f.getItems[1:]
		return &dynamodb.GetItemOutput{Item: it}, nil
	}
	return &dynamodb.GetItemOutput{Item: f.getItem}, nil
}

func (f *fakeDDB) Query(_ context.Context, in *dynamodb.QueryInput, _ ...func(*dynamodb.Options)) (*dynamodb.QueryOutput, error) {
	f.queries = append(f.queries, in)
	if f.queryErr != nil {
		return nil, f.queryErr
	}
	if len(f.queryOut) == 0 {
		return &dynamodb.QueryOutput{}, nil
	}
	o := f.queryOut[0]
	f.queryOut = f.queryOut[1:]
	return o, nil
}

func (f *fakeDDB) TransactWriteItems(_ context.Context, in *dynamodb.TransactWriteItemsInput, _ ...func(*dynamodb.Options)) (*dynamodb.TransactWriteItemsOutput, error) {
	f.transacts = append(f.transacts, in)
	if len(f.transactErrs) > 0 {
		err := f.transactErrs[0]
		f.transactErrs = f.transactErrs[1:]
		return nil, err
	}
	return &dynamodb.TransactWriteItemsOutput{}, nil
}

func newTestAWS(f *fakeDDB) *AWS {
	a := newAWS(f, "tbl", DefaultConfig().Limits)
	a.sleep = func(context.Context, time.Duration) error { return nil }
	a.now = func() time.Time { return time.Date(2026, 12, 1, 9, 30, 0, 0, time.UTC) }
	a.randRead = func(b []byte) (int, error) {
		for i := range b {
			b[i] = 0xab
		}
		return len(b), nil
	}
	return a
}

const testID = "abababababababababababababababab"

func sv(t *testing.T, m map[string]types.AttributeValue, k string) string {
	t.Helper()
	switch v := m[k].(type) {
	case *types.AttributeValueMemberS:
		return v.Value
	case *types.AttributeValueMemberN:
		return v.Value
	}
	t.Fatalf("attribute %q missing: %v", k, m[k])
	return ""
}

func canceled(codes ...string) error {
	var rs []types.CancellationReason
	for _, c := range codes {
		rs = append(rs, types.CancellationReason{Code: ptr(c)})
	}
	return &types.TransactionCanceledException{CancellationReasons: rs}
}

func holdItem(status string) map[string]types.AttributeValue {
	return map[string]types.AttributeValue{
		"pk":        str("HOLD#" + testID),
		"sk":        str("HOLD"),
		"status":    str(status),
		"expiresAt": str("2026-12-01T10:00:00Z"),
		"items":     encodeItems([]calendar.Date{"2026-12-05", "2026-12-06"}, Need{BigTotes: 20, Dollies: 1}),
	}
}

func checkInventoryAttrs(t *testing.T, u *types.Update, sku, date string) {
	t.Helper()
	if *u.UpdateExpression != "SET #type = :type, #sku = :sku, #date = :date ADD #h :q" {
		t.Errorf("counter update = %q", *u.UpdateExpression)
	}
	for alias, name := range map[string]string{"#type": "recordType", "#sku": "equipmentSku", "#date": "inventoryDate"} {
		if got := u.ExpressionAttributeNames[alias]; got != name {
			t.Errorf("attribute name %s = %s, want %s", alias, got, name)
		}
	}
	for alias, value := range map[string]string{":type": "inventoryDay", ":sku": sku, ":date": date} {
		if got := sv(t, u.ExpressionAttributeValues, alias); got != value {
			t.Errorf("attribute value %s = %s, want %s", alias, got, value)
		}
	}
}

func TestAWSHoldShape(t *testing.T) {
	f := &fakeDDB{}
	exp := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	id, err := newTestAWS(f).Hold(ctx, HoldReq{
		Days:      []calendar.Date{"2026-12-05", "2026-12-06"},
		Need:      Need{BigTotes: 20, SmallTotes: 0, Dollies: 1},
		ExpiresAt: exp,
	})
	if err != nil {
		t.Fatal(err)
	}
	if id != testID {
		t.Fatalf("id = %q", id)
	}
	items := f.transacts[0].TransactItems
	// 2 days x 2 types with need > 0, plus hold and pending index.
	if len(items) != 6 {
		t.Fatalf("items = %d, want 6", len(items))
	}
	u := items[0].Update
	if sv(t, u.Key, "pk") != "STOCK#bigTotes" || sv(t, u.Key, "sk") != "DAY#2026-12-05" {
		t.Errorf("key = %v", u.Key)
	}
	checkInventoryAttrs(t, u, "bigTotes", "2026-12-05")
	if *u.ConditionExpression != "attribute_not_exists(#h) OR #h <= :lim" {
		t.Errorf("condition = %q", *u.ConditionExpression)
	}
	if u.ExpressionAttributeNames["#h"] != "held" || sv(t, u.ExpressionAttributeValues, ":q") != "20" || sv(t, u.ExpressionAttributeValues, ":lim") != "10" {
		t.Errorf("values = %v %v", u.ExpressionAttributeNames, u.ExpressionAttributeValues)
	}
	d := items[1].Update
	if sv(t, d.Key, "pk") != "STOCK#dollies" || sv(t, d.ExpressionAttributeValues, ":lim") != "1" {
		t.Errorf("dolly update = %v", d)
	}
	if sv(t, items[2].Update.Key, "sk") != "DAY#2026-12-06" {
		t.Errorf("third key = %v", items[2].Update.Key)
	}
	h := items[4].Put
	if *h.ConditionExpression != "attribute_not_exists(pk)" {
		t.Errorf("hold condition = %q", *h.ConditionExpression)
	}
	want := map[string]string{
		"pk": "HOLD#" + testID, "sk": "HOLD", "recordType": "checkoutHold", "holdId": testID,
		"status": "pending", "expiresAt": "2026-12-01T10:00:00Z",
		"createdAt": "2026-12-01T09:30:00Z",
	}
	if _, ok := h.Item["ttl"]; ok {
		t.Error("pending hold must retain its allocations until release")
	}
	for k, w := range want {
		if got := sv(t, h.Item, k); got != w {
			t.Errorf("%s = %q, want %q", k, got, w)
		}
	}
	days, need, err := decodeItems(h.Item["items"])
	if err != nil || len(days) != 2 || need[BigTotes] != 20 || need[Dollies] != 1 || len(need) != 2 {
		t.Errorf("items = %v %v %v", days, need, err)
	}
	p := items[5].Put
	if sv(t, p.Item, "pk") != "PENDING" || sv(t, p.Item, "sk") != "2026-12-01T10:00:00Z#"+testID {
		t.Errorf("pending = %v", p.Item)
	}
	if sv(t, p.Item, "recordType") != "holdExpiry" || sv(t, p.Item, "expiresAt") != "2026-12-01T10:00:00Z" || sv(t, p.Item, "holdId") != testID {
		t.Errorf("pending attributes = %v", p.Item)
	}
	if p.ConditionExpression != nil {
		t.Errorf("pending index should be unconditional")
	}
}

func TestAWSHoldMaxItems(t *testing.T) {
	f := &fakeDDB{}
	ds := calendar.HeldDays("2026-12-05", "2026-12-19", 1)
	if _, err := newTestAWS(f).Hold(ctx, HoldReq{Days: ds, Need: DefaultConfig().Kit, ExpiresAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	if n := len(f.transacts[0].TransactItems); n != 16*3+2 {
		t.Errorf("items = %d", n)
	}
}

func TestAWSHoldSoldOutMapping(t *testing.T) {
	r := HoldReq{Days: []calendar.Date{"2026-12-05"}, Need: Need{BigTotes: 20, Dollies: 1}, ExpiresAt: time.Now()}
	f := &fakeDDB{transactErrs: []error{canceled("None", "ConditionalCheckFailed", "None", "None")}}
	if _, err := newTestAWS(f).Hold(ctx, r); !errors.Is(err, ErrSoldOut) {
		t.Errorf("conditional failure = %v", err)
	}
	// A conflict is retried, and persistent conflict is not sold out.
	var conflicts []error
	for range maxAttempts {
		conflicts = append(conflicts, canceled("TransactionConflict", "None", "None", "None"))
	}
	f = &fakeDDB{transactErrs: conflicts}
	if _, err := newTestAWS(f).Hold(ctx, r); !errors.Is(err, ErrConflict) {
		t.Errorf("conflict = %v", err)
	}
	// An id collision on the hold item is not sold out either.
	f = &fakeDDB{transactErrs: []error{canceled("None", "None", "ConditionalCheckFailed", "None")}}
	if _, err := newTestAWS(f).Hold(ctx, r); err == nil || errors.Is(err, ErrSoldOut) {
		t.Errorf("collision = %v", err)
	}
	boom := errors.New("boom")
	f = &fakeDDB{transactErrs: []error{boom}}
	if _, err := newTestAWS(f).Hold(ctx, r); !errors.Is(err, boom) {
		t.Errorf("other = %v", err)
	}
	// A need above the limit never reaches DynamoDB.
	f = &fakeDDB{}
	if _, err := newTestAWS(f).Hold(ctx, HoldReq{Days: r.Days, Need: Need{Dollies: 3}, ExpiresAt: time.Now()}); !errors.Is(err, ErrSoldOut) || len(f.transacts) != 0 {
		t.Errorf("over limit = %v, calls = %d", err, len(f.transacts))
	}
	if _, err := newTestAWS(f).Hold(ctx, HoldReq{}); !errors.Is(err, ErrInvalid) {
		t.Errorf("invalid = %v", err)
	}
}

func TestAWSReleaseShape(t *testing.T) {
	f := &fakeDDB{getItem: holdItem("pending")}
	if err := newTestAWS(f).Release(ctx, testID); err != nil {
		t.Fatal(err)
	}
	items := f.transacts[0].TransactItems
	// hold update, 2 days x 2 types, index delete.
	if len(items) != 6 {
		t.Fatalf("items = %d", len(items))
	}
	h := items[0].Update
	if *h.UpdateExpression != "SET #s = :released, #ttl = :ttl" || *h.ConditionExpression != "#s = :pending AND expiresAt = :old" {
		t.Errorf("hold update = %q / %q", *h.UpdateExpression, *h.ConditionExpression)
	}
	if sv(t, h.Key, "pk") != "HOLD#"+testID || sv(t, h.Key, "sk") != "HOLD" || h.ExpressionAttributeNames["#s"] != "status" {
		t.Errorf("hold key/names = %v %v", h.Key, h.ExpressionAttributeNames)
	}
	wantTTL := strconv.FormatInt(time.Date(2026, 12, 31, 9, 30, 0, 0, time.UTC).Unix(), 10)
	if sv(t, h.ExpressionAttributeValues, ":old") != "2026-12-01T10:00:00Z" || h.ExpressionAttributeNames["#ttl"] != "ttl" ||
		sv(t, h.ExpressionAttributeValues, ":ttl") != wantTTL {
		t.Errorf("expiry condition or release TTL = %v", h.ExpressionAttributeValues)
	}
	big := items[1].Update
	checkInventoryAttrs(t, big, "bigTotes", "2026-12-05")
	if sv(t, big.Key, "pk") != "STOCK#bigTotes" || sv(t, big.Key, "sk") != "DAY#2026-12-05" || sv(t, big.ExpressionAttributeValues, ":q") != "-20" {
		t.Errorf("big = %v", big)
	}
	if big.ConditionExpression != nil {
		t.Errorf("counter decrement should be unconditional")
	}
	if sv(t, items[2].Update.ExpressionAttributeValues, ":q") != "-1" || sv(t, items[2].Update.Key, "pk") != "STOCK#dollies" {
		t.Errorf("dolly = %v", items[2].Update)
	}
	del := items[5].Delete
	if del == nil || sv(t, del.Key, "pk") != "PENDING" || sv(t, del.Key, "sk") != "2026-12-01T10:00:00Z#"+testID {
		t.Errorf("delete = %v", items[5])
	}
}

func TestAWSReleaseIdempotent(t *testing.T) {
	for _, status := range []string{"released", "confirmed"} {
		f := &fakeDDB{getItem: holdItem(status)}
		if err := newTestAWS(f).Release(ctx, testID); err != nil || len(f.transacts) != 0 {
			t.Errorf("%s: err = %v, calls = %d", status, err, len(f.transacts))
		}
	}
	f := &fakeDDB{}
	if err := newTestAWS(f).Release(ctx, "nope"); err != nil || len(f.transacts) != 0 {
		t.Errorf("unknown: %v", err)
	}
	// Lost the race: the condition fails inside the transaction.
	f = &fakeDDB{
		getItems:     []map[string]types.AttributeValue{holdItem("pending"), holdItem("released")},
		transactErrs: []error{canceled("ConditionalCheckFailed", "None", "None", "None", "None", "None")},
	}
	if err := newTestAWS(f).Release(ctx, testID); err != nil || len(f.transacts) != 1 {
		t.Errorf("raced release = %v, transactions = %d", err, len(f.transacts))
	}
	boom := errors.New("boom")
	f = &fakeDDB{getItem: holdItem("pending"), transactErrs: []error{boom}}
	if err := newTestAWS(f).Release(ctx, testID); !errors.Is(err, boom) {
		t.Errorf("other error = %v", err)
	}
}

func TestAWSReleaseRetriesExtendedHold(t *testing.T) {
	extended := holdItem("pending")
	extended["expiresAt"] = str("2026-12-01T10:30:00Z")
	f := &fakeDDB{
		getItems:     []map[string]types.AttributeValue{holdItem("pending"), extended, holdItem("released")},
		transactErrs: []error{canceled("ConditionalCheckFailed")},
	}
	a := newTestAWS(f)
	for range 2 {
		if err := a.Release(ctx, testID); err != nil {
			t.Fatal(err)
		}
	}
	if len(f.transacts) != 2 {
		t.Fatalf("transactions = %d, want 2", len(f.transacts))
	}
	items := f.transacts[1].TransactItems
	if sv(t, items[0].Update.ExpressionAttributeValues, ":old") != "2026-12-01T10:30:00Z" ||
		sv(t, items[len(items)-1].Delete.Key, "sk") != "2026-12-01T10:30:00Z#"+testID {
		t.Fatalf("releasing an extended hold did not target its current expiry")
	}
}

func TestAWSConfirm(t *testing.T) {
	f := &fakeDDB{getItem: holdItem("pending")}
	if err := newTestAWS(f).Confirm(ctx, testID); err != nil {
		t.Fatal(err)
	}
	items := f.transacts[0].TransactItems
	if len(items) != 2 {
		t.Fatalf("items = %d", len(items))
	}
	u := items[0].Update
	if *u.UpdateExpression != "SET #s = :confirmed REMOVE #ttl" ||
		*u.ConditionExpression != "#s = :pending AND expiresAt = :old AND expiresAt > :now" || u.ExpressionAttributeNames["#ttl"] != "ttl" {
		t.Errorf("update = %q / %q / %v", *u.UpdateExpression, *u.ConditionExpression, u.ExpressionAttributeNames)
	}
	if sv(t, u.ExpressionAttributeValues, ":old") != "2026-12-01T10:00:00Z" ||
		sv(t, u.ExpressionAttributeValues, ":now") != "2026-12-01T09:30:00Z" {
		t.Errorf("confirmation expiry condition = %v", u.ExpressionAttributeValues)
	}
	if sv(t, items[1].Delete.Key, "sk") != "2026-12-01T10:00:00Z#"+testID {
		t.Errorf("delete = %v", items[1].Delete.Key)
	}

	f = &fakeDDB{getItem: holdItem("confirmed")}
	if err := newTestAWS(f).Confirm(ctx, testID); err != nil || len(f.transacts) != 0 {
		t.Errorf("confirmed again = %v", err)
	}
	f = &fakeDDB{getItem: holdItem("released")}
	if err := newTestAWS(f).Confirm(ctx, testID); !errors.Is(err, ErrNotPending) {
		t.Errorf("released = %v", err)
	}
	if err := newTestAWS(&fakeDDB{}).Confirm(ctx, "nope"); !errors.Is(err, ErrNotPending) {
		t.Errorf("unknown = %v", err)
	}
	// Lost a race to Release, then to Confirm.
	f = &fakeDDB{getItems: []map[string]types.AttributeValue{holdItem("pending"), holdItem("released")}, transactErrs: []error{canceled("ConditionalCheckFailed", "None")}}
	if err := newTestAWS(f).Confirm(ctx, testID); !errors.Is(err, ErrNotPending) {
		t.Errorf("raced release = %v", err)
	}
	f = &fakeDDB{getItems: []map[string]types.AttributeValue{holdItem("pending"), holdItem("confirmed")}, transactErrs: []error{canceled("ConditionalCheckFailed", "None")}}
	if err := newTestAWS(f).Confirm(ctx, testID); err != nil {
		t.Errorf("raced confirm = %v", err)
	}
}

func TestAWSConfirmRetriesExtendedHold(t *testing.T) {
	extended := holdItem("pending")
	extended["expiresAt"] = str("2026-12-01T10:30:00Z")
	f := &fakeDDB{
		getItems:     []map[string]types.AttributeValue{holdItem("pending"), extended},
		transactErrs: []error{canceled("ConditionalCheckFailed")},
	}
	if err := newTestAWS(f).Confirm(ctx, testID); err != nil || len(f.transacts) != 2 {
		t.Fatalf("confirmation = %v, transactions = %d", err, len(f.transacts))
	}
	items := f.transacts[1].TransactItems
	if sv(t, items[0].Update.ExpressionAttributeValues, ":old") != "2026-12-01T10:30:00Z" ||
		sv(t, items[1].Delete.Key, "sk") != "2026-12-01T10:30:00Z#"+testID {
		t.Fatalf("confirming an extended hold did not target its current expiry")
	}
}

func TestAWSUnexpiredActionsAtDeadline(t *testing.T) {
	expiry := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	for name, action := range map[string]func(*AWS) error{
		"confirm": func(a *AWS) error { return a.Confirm(ctx, testID) },
		"extend":  func(a *AWS) error { return a.Extend(ctx, testID, expiry.Add(time.Hour)) },
	} {
		t.Run(name, func(t *testing.T) {
			f := &fakeDDB{getItem: holdItem("pending")}
			a := newTestAWS(f)
			a.now = func() time.Time { return expiry }
			if err := action(a); !errors.Is(err, ErrNotPending) || len(f.transacts) != 0 {
				t.Fatalf("at deadline = %v, transactions = %d", err, len(f.transacts))
			}
			now := expiry.Add(-time.Second)
			a.now = func() time.Time { return now }
			a.sleep = func(context.Context, time.Duration) error {
				now = expiry
				return nil
			}
			f.transactErrs = []error{canceled("TransactionConflict")}
			if err := action(a); !errors.Is(err, ErrNotPending) || len(f.transacts) != 1 {
				t.Fatalf("retry at deadline = %v, transactions = %d", err, len(f.transacts))
			}
		})
	}
}

func TestAWSConflictCrossingExpiryReReadsLatestHold(t *testing.T) {
	expiry := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)

	t.Run("confirm succeeds when concurrent writer confirmed", func(t *testing.T) {
		f := &fakeDDB{
			getItems:     []map[string]types.AttributeValue{holdItem("pending"), holdItem("confirmed")},
			transactErrs: []error{canceled("TransactionConflict")},
		}
		now := expiry.Add(-time.Second)
		a := newTestAWS(f)
		a.now = func() time.Time { return now }
		a.sleep = func(context.Context, time.Duration) error {
			now = expiry
			return nil
		}
		if err := a.Confirm(ctx, testID); err != nil || len(f.transacts) != 1 {
			t.Fatalf("confirm = %v, transactions = %d", err, len(f.transacts))
		}
	})

	t.Run("extend succeeds when concurrent writer extended", func(t *testing.T) {
		extended := holdItem("pending")
		extended["expiresAt"] = str(expiry.Add(30 * time.Minute).Format(time.RFC3339))
		f := &fakeDDB{
			getItems:     []map[string]types.AttributeValue{holdItem("pending"), extended},
			transactErrs: []error{canceled("TransactionConflict")},
		}
		now := expiry.Add(-time.Second)
		a := newTestAWS(f)
		a.now = func() time.Time { return now }
		a.sleep = func(context.Context, time.Duration) error {
			now = expiry
			return nil
		}
		if err := a.Extend(ctx, testID, expiry.Add(time.Hour)); err != nil || len(f.transacts) != 2 {
			t.Fatalf("extend = %v, transactions = %d", err, len(f.transacts))
		}
	})
}

func TestAWSUsed(t *testing.T) {
	day := func(d string, n int) map[string]types.AttributeValue {
		return map[string]types.AttributeValue{"pk": str("x"), "sk": str("DAY#" + d), "held": numInt(n)}
	}
	f := &fakeDDB{queryOut: []*dynamodb.QueryOutput{
		{Items: []map[string]types.AttributeValue{day("2026-12-05", 20)}, LastEvaluatedKey: map[string]types.AttributeValue{"pk": str("k")}},
		{Items: []map[string]types.AttributeValue{day("2026-12-06", 25)}},
		{Items: []map[string]types.AttributeValue{day("2026-12-05", 5)}},
		{Items: []map[string]types.AttributeValue{day("2026-12-05", 1)}},
	}}
	got, err := newTestAWS(f).Used(ctx, "2026-12-05", "2026-12-07")
	if err != nil {
		t.Fatal(err)
	}
	if got["2026-12-05"][BigTotes] != 20 || got["2026-12-06"][BigTotes] != 25 || got["2026-12-05"][SmallTotes] != 5 || got["2026-12-05"][Dollies] != 1 {
		t.Errorf("used = %v", got)
	}
	if len(f.queries) != 4 {
		t.Fatalf("queries = %d", len(f.queries))
	}
	q := f.queries[0]
	if *q.KeyConditionExpression != "pk = :pk AND sk BETWEEN :from AND :to" ||
		sv(t, q.ExpressionAttributeValues, ":pk") != "STOCK#bigTotes" ||
		sv(t, q.ExpressionAttributeValues, ":from") != "DAY#2026-12-05" ||
		sv(t, q.ExpressionAttributeValues, ":to") != "DAY#2026-12-07" {
		t.Errorf("query = %v", q)
	}
	if f.queries[1].ExclusiveStartKey == nil {
		t.Errorf("second page should carry the start key")
	}
	if sv(t, f.queries[3].ExpressionAttributeValues, ":pk") != "STOCK#dollies" {
		t.Errorf("last type = %v", f.queries[3].ExpressionAttributeValues)
	}
}

func TestAWSSweep(t *testing.T) {
	idx := func(sk string) map[string]types.AttributeValue {
		return map[string]types.AttributeValue{"pk": str("PENDING"), "sk": str(sk)}
	}
	const firstID = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	items := []map[string]types.AttributeValue{idx("2026-12-01T10:00:00Z#" + firstID), idx("2026-12-01T10:00:00Z#" + testID)}
	f := &fakeDDB{getItem: holdItem("pending"), queryOut: []*dynamodb.QueryOutput{{Items: items}}}
	now := time.Date(2026, 12, 1, 10, 5, 0, 0, time.UTC)
	n, err := newTestAWS(f).Sweep(ctx, now, 25)
	if err != nil || n != 2 {
		t.Fatalf("n = %d, err = %v", n, err)
	}
	q := f.queries[0]
	if *q.KeyConditionExpression != "pk = :pk AND sk <= :max" || *q.Limit != 25 ||
		sv(t, q.ExpressionAttributeValues, ":pk") != "PENDING" ||
		sv(t, q.ExpressionAttributeValues, ":max") != "2026-12-01T10:05:00Z#~" {
		t.Errorf("query = %v", q)
	}
	if len(f.transacts) != 2 {
		t.Errorf("releases = %d", len(f.transacts))
	}

	boom := errors.New("boom")
	f = &fakeDDB{
		getItem:      holdItem("pending"),
		transactErrs: []error{boom},
		queryOut:     []*dynamodb.QueryOutput{{Items: items}},
	}
	n, err = newTestAWS(f).Sweep(ctx, now, 25)
	if n != 1 || !errors.Is(err, boom) {
		t.Errorf("failed sweep n = %d err = %v", n, err)
	}
}

func TestAWSSweepCannotReleaseExtendedHold(t *testing.T) {
	now := time.Date(2026, 12, 1, 10, 5, 0, 0, time.UTC)
	due := func() []*dynamodb.QueryOutput {
		return []*dynamodb.QueryOutput{{Items: []map[string]types.AttributeValue{pendingAttrs("2026-12-01T10:00:00Z", testID)}}}
	}
	extended := holdItem("pending")
	extended["expiresAt"] = str("2026-12-01T10:30:00Z")
	f := &fakeDDB{getItem: extended, queryOut: due()}
	if n, err := newTestAWS(f).Sweep(ctx, now, 25); n != 0 || err != nil || len(f.transacts) != 0 {
		t.Fatalf("extension before hold read: n = %d, err = %v, transactions = %d", n, err, len(f.transacts))
	}
	f = &fakeDDB{
		getItem:      holdItem("pending"),
		queryOut:     due(),
		transactErrs: []error{canceled("ConditionalCheckFailed")},
	}
	if n, err := newTestAWS(f).Sweep(ctx, now, 25); n != 0 || err != nil || len(f.transacts) != 1 {
		t.Fatalf("extension after hold read: n = %d, err = %v, transactions = %d", n, err, len(f.transacts))
	}
	items := f.transacts[0].TransactItems
	u := items[0].Update
	if *u.ConditionExpression != "#s = :pending AND expiresAt = :old" ||
		sv(t, u.ExpressionAttributeValues, ":old") != "2026-12-01T10:00:00Z" ||
		sv(t, items[len(items)-1].Delete.Key, "sk") != "2026-12-01T10:00:00Z#"+testID {
		t.Fatalf("sweep must condition release on the due expiry and remove only that lookup")
	}
}

func TestAWSHoldRetriesConflict(t *testing.T) {
	f := &fakeDDB{transactErrs: []error{canceled("TransactionConflict", "None", "TransactionConflict"), canceled("TransactionConflict")}}
	id, err := newTestAWS(f).Hold(ctx, HoldReq{Days: []calendar.Date{"2026-12-05"}, Need: Need{BigTotes: 1}, ExpiresAt: time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)})
	if err != nil || id != testID {
		t.Fatalf("id %q err %v", id, err)
	}
	if len(f.transacts) != 3 {
		t.Errorf("attempts = %d, want 3", len(f.transacts))
	}
}

func TestAWSHoldPersistentConflict(t *testing.T) {
	var errs []error
	for range 10 {
		errs = append(errs, canceled("TransactionConflict"))
	}
	f := &fakeDDB{transactErrs: errs}
	_, err := newTestAWS(f).Hold(ctx, HoldReq{Days: []calendar.Date{"2026-12-05"}, Need: Need{BigTotes: 1}, ExpiresAt: time.Now()})
	if !errors.Is(err, ErrConflict) {
		t.Fatalf("err = %v, want ErrConflict", err)
	}
	if len(f.transacts) != 6 {
		t.Errorf("attempts = %d, want 6", len(f.transacts))
	}
}

func TestAWSNoRetryOnConditionFailure(t *testing.T) {
	f := &fakeDDB{transactErrs: []error{canceled("ConditionalCheckFailed", "TransactionConflict"), canceled("None")}}
	_, err := newTestAWS(f).Hold(ctx, HoldReq{Days: []calendar.Date{"2026-12-05"}, Need: Need{BigTotes: 1}, ExpiresAt: time.Now()})
	if !errors.Is(err, ErrSoldOut) {
		t.Fatalf("err = %v, want ErrSoldOut", err)
	}
	if len(f.transacts) != 1 {
		t.Errorf("attempts = %d, want 1", len(f.transacts))
	}
}

func TestAWSRetryStopsOnContextCancel(t *testing.T) {
	f := &fakeDDB{transactErrs: []error{canceled("TransactionConflict"), canceled("TransactionConflict")}}
	a := newTestAWS(f)
	a.sleep = func(context.Context, time.Duration) error { return context.Canceled }
	_, err := a.Hold(ctx, HoldReq{Days: []calendar.Date{"2026-12-05"}, Need: Need{BigTotes: 1}, ExpiresAt: time.Now()})
	if !errors.Is(err, context.Canceled) || len(f.transacts) != 1 {
		t.Errorf("err = %v attempts = %d", err, len(f.transacts))
	}
}

func TestAWSReleaseRetriesConflict(t *testing.T) {
	f := &fakeDDB{getItem: holdItem("pending"), transactErrs: []error{canceled("TransactionConflict")}}
	if err := newTestAWS(f).Release(ctx, testID); err != nil {
		t.Fatal(err)
	}
	if len(f.transacts) != 2 {
		t.Errorf("attempts = %d, want 2", len(f.transacts))
	}
}

func TestAWSSweepDropsOrphanIndex(t *testing.T) {
	idx := func(sk string) map[string]types.AttributeValue {
		return map[string]types.AttributeValue{"pk": str("PENDING"), "sk": str(sk)}
	}
	now := time.Date(2026, 12, 1, 10, 5, 0, 0, time.UTC)
	cases := map[string]map[string]types.AttributeValue{
		"missing hold":   nil,
		"released hold":  holdItem("released"),
		"confirmed hold": holdItem("confirmed"),
	}
	for name, item := range cases {
		f := &fakeDDB{
			getItem:  item,
			queryOut: []*dynamodb.QueryOutput{{Items: []map[string]types.AttributeValue{idx("2026-12-01T10:00:00Z#" + testID)}}},
		}
		n, err := newTestAWS(f).Sweep(ctx, now, 25)
		if err != nil || n != 0 {
			t.Errorf("%s: n = %d, err = %v", name, n, err)
		}
		if len(f.transacts) != 1 || len(f.transacts[0].TransactItems) != 1 {
			t.Fatalf("%s: want one transaction with one item, got %d", name, len(f.transacts))
		}
		del := f.transacts[0].TransactItems[0].Delete
		if del == nil || sv(t, del.Key, "pk") != "PENDING" || sv(t, del.Key, "sk") != "2026-12-01T10:00:00Z#"+testID {
			t.Errorf("%s: transaction = %v, want a delete of the index item", name, f.transacts[0].TransactItems[0])
		}
	}
}

func TestAWSUsedErrors(t *testing.T) {
	boom := errors.New("boom")
	if _, err := newTestAWS(&fakeDDB{queryErr: boom}).Used(ctx, "2026-12-05", "2026-12-07"); !errors.Is(err, boom) {
		t.Errorf("query error = %v", err)
	}
	for name, it := range map[string]map[string]types.AttributeValue{
		"no sk prefix": {"pk": str("x"), "sk": str("2026-12-05"), "held": numInt(1)},
		"no sk":        {"pk": str("x"), "held": numInt(1)},
		"no held":      {"pk": str("x"), "sk": str("DAY#2026-12-05")},
	} {
		f := &fakeDDB{queryOut: []*dynamodb.QueryOutput{{Items: []map[string]types.AttributeValue{it}}}}
		if got, err := newTestAWS(f).Used(ctx, "2026-12-05", "2026-12-07"); err == nil {
			t.Errorf("%s: used = %v, want an error", name, got)
		}
	}
}

func TestAWSSweepErrors(t *testing.T) {
	boom := errors.New("boom")
	now := time.Date(2026, 12, 1, 10, 5, 0, 0, time.UTC)
	idx := func(sk string) map[string]types.AttributeValue {
		return map[string]types.AttributeValue{"pk": str("PENDING"), "sk": str(sk)}
	}
	if n, err := newTestAWS(&fakeDDB{queryErr: boom}).Sweep(ctx, now, 25); n != 0 || !errors.Is(err, boom) {
		t.Errorf("query error: n = %d err = %v", n, err)
	}
	// A malformed key is reported, and the sweep goes on to the next item.
	f := &fakeDDB{
		getItem:  holdItem("pending"),
		queryOut: []*dynamodb.QueryOutput{{Items: []map[string]types.AttributeValue{idx("garbage"), idx("2026-12-01T10:00:00Z#" + testID)}}},
	}
	n, err := newTestAWS(f).Sweep(ctx, now, 25)
	if n != 1 || err == nil || len(f.transacts) != 1 {
		t.Errorf("malformed key: n = %d err = %v transacts = %d, want 1 released and an error", n, err, len(f.transacts))
	}
	// A failed GetItem is reported and nothing is written for that item.
	f = &fakeDDB{
		getErr:   boom,
		queryOut: []*dynamodb.QueryOutput{{Items: []map[string]types.AttributeValue{idx("2026-12-01T10:00:00Z#" + testID)}}},
	}
	n, err = newTestAWS(f).Sweep(ctx, now, 25)
	if n != 0 || !errors.Is(err, boom) || len(f.transacts) != 0 {
		t.Errorf("get error: n = %d err = %v transacts = %d", n, err, len(f.transacts))
	}
}

func TestAWSSweepBoundariesAndMalformedKeys(t *testing.T) {
	now := time.Date(2026, 12, 1, 10, 5, 0, 0, time.UTC)
	idx := func(sk string) map[string]types.AttributeValue {
		return map[string]types.AttributeValue{"pk": str("PENDING"), "sk": str(sk)}
	}
	for name, sk := range map[string]string{
		"empty expiry": "#" + testID,
		"empty id":     "2026-12-01T10:00:00Z#",
	} {
		t.Run("malformed "+name, func(t *testing.T) {
			f := &fakeDDB{
				getItem:  holdItem("pending"),
				queryOut: []*dynamodb.QueryOutput{{Items: []map[string]types.AttributeValue{idx(sk)}}},
			}
			n, err := newTestAWS(f).Sweep(ctx, now, 25)
			if n != 0 || err == nil || len(f.transacts) != 0 {
				t.Fatalf("%s: n = %d, err = %v, transacts = %d", name, n, err, len(f.transacts))
			}
		})
	}
	t.Run("exact deadline", func(t *testing.T) {
		it := holdItem("pending")
		it["expiresAt"] = str("2026-12-01T10:05:00Z")
		f := &fakeDDB{
			getItem:  it,
			queryOut: []*dynamodb.QueryOutput{{Items: []map[string]types.AttributeValue{idx("2026-12-01T10:05:00Z#" + testID)}}},
		}
		n, err := newTestAWS(f).Sweep(ctx, now, 25)
		if n != 1 || err != nil || len(f.transacts) != 1 {
			t.Fatalf("exact deadline: n = %d, err = %v, transacts = %d", n, err, len(f.transacts))
		}
	})
	t.Run("future expiry skipped", func(t *testing.T) {
		f := &fakeDDB{
			getItem:  holdItem("pending"),
			queryOut: []*dynamodb.QueryOutput{{Items: []map[string]types.AttributeValue{idx("2026-12-01T10:05:01Z#" + testID)}}},
		}
		n, err := newTestAWS(f).Sweep(ctx, now, 25)
		if n != 0 || err != nil || len(f.transacts) != 0 {
			t.Fatalf("future expiry: n = %d, err = %v, transacts = %d", n, err, len(f.transacts))
		}
	})
}

func TestAWSSweepLimit(t *testing.T) {
	now := time.Date(2026, 12, 1, 10, 5, 0, 0, time.UTC)
	for limit, want := range map[int]int32{1: 1, maxSweep: maxSweep, maxSweep + 400: maxSweep} {
		f := &fakeDDB{}
		if _, err := newTestAWS(f).Sweep(ctx, now, limit); err != nil {
			t.Fatal(err)
		}
		if f.queries[0].Limit == nil || *f.queries[0].Limit != want {
			t.Errorf("limit %d: query limit = %v, want %d", limit, f.queries[0].Limit, want)
		}
	}
	// A limit of zero or less sets no query limit, so one query reads up to a page of due holds.
	for _, limit := range []int{0, -1} {
		f := &fakeDDB{}
		if _, err := newTestAWS(f).Sweep(ctx, now, limit); err != nil {
			t.Fatal(err)
		}
		if f.queries[0].Limit != nil {
			t.Errorf("limit %d: query limit = %d, want unset", limit, *f.queries[0].Limit)
		}
	}
}

func TestAWSConfirmRetriesConflict(t *testing.T) {
	f := &fakeDDB{getItem: holdItem("pending"), transactErrs: []error{canceled("TransactionConflict", "None")}}
	if err := newTestAWS(f).Confirm(ctx, testID); err != nil {
		t.Fatal(err)
	}
	if len(f.transacts) != 2 {
		t.Errorf("attempts = %d, want 2", len(f.transacts))
	}
}

func TestAWSReleaseAndConfirmConflictExhaustion(t *testing.T) {
	cc := canceled("ConditionalCheckFailed")
	for name, action := range map[string]func(*AWS) error{
		"release": func(a *AWS) error { return a.Release(ctx, testID) },
		"confirm": func(a *AWS) error { return a.Confirm(ctx, testID) },
	} {
		t.Run(name, func(t *testing.T) {
			f := &fakeDDB{getItem: holdItem("pending"), transactErrs: []error{cc, cc, cc}}
			if err := action(newTestAWS(f)); !errors.Is(err, ErrConflict) || len(f.transacts) != 3 {
				t.Fatalf("%s: err = %v, transacts = %d", name, err, len(f.transacts))
			}
		})
	}
}

func TestAWSHoldStoresTrip(t *testing.T) {
	f := &fakeDDB{}
	trip := Trip{DropoffDate: "2026-12-05", DropoffWindow: "sat-am", PickupDate: "2026-12-06", PickupWindow: "sun-pm", Plan: "1w"}
	_, err := newTestAWS(f).Hold(ctx, HoldReq{Days: []calendar.Date{"2026-12-05"}, Need: Need{Dollies: 1}, ExpiresAt: time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC), Trip: trip})
	if err != nil {
		t.Fatal(err)
	}
	items := f.transacts[0].TransactItems
	item := items[len(items)-2].Put.Item
	if got := decodeTrip(item["trip"]); got != trip {
		t.Errorf("stored trip = %+v", got)
	}
	// A hold without a trip stores no attribute.
	f = &fakeDDB{}
	_, _ = newTestAWS(f).Hold(ctx, HoldReq{Days: []calendar.Date{"2026-12-05"}, Need: Need{Dollies: 1}, ExpiresAt: time.Now()})
	items = f.transacts[0].TransactItems
	if _, ok := items[len(items)-2].Put.Item["trip"]; ok {
		t.Error("zero trip was stored")
	}
}

func TestAWSGet(t *testing.T) {
	trip := Trip{DropoffDate: "2026-12-05", DropoffWindow: "sat-am", PickupDate: "2026-12-06", PickupWindow: "sun-pm", Plan: "1w"}
	it := holdItem("pending")
	it["trip"] = encodeTrip(trip)
	got, err := newTestAWS(&fakeDDB{getItem: it}).Get(ctx, testID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != "pending" || !got.ExpiresAt.Equal(time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)) || got.Trip != trip || got.Need[BigTotes] != 20 || len(got.Days) != 2 {
		t.Errorf("info = %+v", got)
	}
	// An older hold has no trip.
	got, err = newTestAWS(&fakeDDB{getItem: holdItem("pending")}).Get(ctx, testID)
	if err != nil || got.Trip != (Trip{}) {
		t.Errorf("old hold = %+v, %v", got, err)
	}
	if _, err := newTestAWS(&fakeDDB{}).Get(ctx, testID); !errors.Is(err, ErrNotFound) {
		t.Errorf("unknown = %v", err)
	}
	boom := errors.New("boom")
	if _, err := newTestAWS(&fakeDDB{getErr: boom}).Get(ctx, testID); !errors.Is(err, boom) {
		t.Errorf("get error = %v", err)
	}
}

func TestAWSExtendShape(t *testing.T) {
	f := &fakeDDB{getItem: holdItem("pending")}
	until := time.Date(2026, 12, 1, 10, 41, 0, 0, time.UTC)
	if err := newTestAWS(f).Extend(ctx, testID, until); err != nil {
		t.Fatal(err)
	}
	if len(f.transacts) != 1 {
		t.Fatalf("transactions = %d", len(f.transacts))
	}
	items := f.transacts[0].TransactItems
	if len(items) != 3 {
		t.Fatalf("items = %d, want 3", len(items))
	}
	u := items[0].Update
	if *u.UpdateExpression != "SET expiresAt = :new REMOVE #ttl" ||
		*u.ConditionExpression != "#s = :pending AND expiresAt = :old AND expiresAt > :now" || u.ExpressionAttributeNames["#ttl"] != "ttl" {
		t.Errorf("update = %q / %q", *u.UpdateExpression, *u.ConditionExpression)
	}
	v := u.ExpressionAttributeValues
	if sv(t, v, ":new") != "2026-12-01T10:41:00Z" || sv(t, v, ":old") != "2026-12-01T10:00:00Z" ||
		sv(t, v, ":pending") != "pending" || sv(t, v, ":now") != "2026-12-01T09:30:00Z" {
		t.Errorf("values = %v", v)
	}
	if sv(t, items[1].Delete.Key, "pk") != "PENDING" || sv(t, items[1].Delete.Key, "sk") != "2026-12-01T10:00:00Z#"+testID {
		t.Errorf("delete = %v", items[1].Delete.Key)
	}
	p := items[2].Put.Item
	if sv(t, p, "pk") != "PENDING" || sv(t, p, "sk") != "2026-12-01T10:41:00Z#"+testID || sv(t, p, "holdId") != testID {
		t.Errorf("put = %v", p)
	}
	if sv(t, p, "recordType") != "holdExpiry" || sv(t, p, "expiresAt") != "2026-12-01T10:41:00Z" {
		t.Errorf("pending attributes = %v", p)
	}
}

func TestAWSExtendSameExpiryDoesNotRewriteIndex(t *testing.T) {
	f := &fakeDDB{getItem: holdItem("pending")}
	until := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	if err := newTestAWS(f).Extend(ctx, testID, until); err != nil || len(f.transacts) != 1 {
		t.Fatalf("extend = %v, transactions = %d", err, len(f.transacts))
	}
	items := f.transacts[0].TransactItems
	if len(items) != 1 || items[0].Update == nil || !strings.Contains(*items[0].Update.UpdateExpression, "REMOVE #ttl") {
		t.Fatalf("same expiry must clear legacy TTL without writing the index: %v", items)
	}
}

func TestAWSExtendNotPending(t *testing.T) {
	for _, status := range []string{"confirmed", "released"} {
		f := &fakeDDB{getItem: holdItem(status)}
		if err := newTestAWS(f).Extend(ctx, testID, time.Now()); !errors.Is(err, ErrNotPending) || len(f.transacts) != 0 {
			t.Errorf("%s = %v, transacts %d", status, err, len(f.transacts))
		}
	}
	if err := newTestAWS(&fakeDDB{}).Extend(ctx, testID, time.Now()); !errors.Is(err, ErrNotPending) {
		t.Errorf("unknown = %v", err)
	}
	// Lost a race to Release.
	f := &fakeDDB{getItems: []map[string]types.AttributeValue{holdItem("pending"), holdItem("released")}, transactErrs: []error{canceled("ConditionalCheckFailed", "None", "None")}}
	if err := newTestAWS(f).Extend(ctx, testID, time.Now()); !errors.Is(err, ErrNotPending) {
		t.Errorf("raced release = %v", err)
	}
}

func TestAWSExtendRetries(t *testing.T) {
	// A conflict is retried by transact.
	f := &fakeDDB{getItem: holdItem("pending"), transactErrs: []error{canceled("TransactionConflict", "None", "None")}}
	if err := newTestAWS(f).Extend(ctx, testID, time.Now()); err != nil || len(f.transacts) != 2 {
		t.Errorf("conflict: err %v, attempts %d", err, len(f.transacts))
	}
	// A changed expiresAt re-reads and retries; persistent change gives ErrConflict.
	f = &fakeDDB{getItem: holdItem("pending"), transactErrs: []error{canceled("ConditionalCheckFailed", "None", "None")}}
	if err := newTestAWS(f).Extend(ctx, testID, time.Now()); err != nil || len(f.transacts) != 2 {
		t.Errorf("stale expiry: err %v, attempts %d", err, len(f.transacts))
	}
	cc := canceled("ConditionalCheckFailed", "None", "None")
	f = &fakeDDB{getItem: holdItem("pending"), transactErrs: []error{cc, cc, cc}}
	if err := newTestAWS(f).Extend(ctx, testID, time.Now()); !errors.Is(err, ErrConflict) {
		t.Errorf("persistent = %v", err)
	}
	boom := errors.New("boom")
	f = &fakeDDB{getItem: holdItem("pending"), transactErrs: []error{boom}}
	if err := newTestAWS(f).Extend(ctx, testID, time.Now()); !errors.Is(err, boom) {
		t.Errorf("other error = %v", err)
	}
}

func TestAWSTripSelfPickup(t *testing.T) {
	trip := Trip{DropoffDate: "2026-12-05", DropoffWindow: "pickup-sat-am", PickupDate: "2026-12-06", PickupWindow: "sun-pm", Plan: "1w", SelfPickup: true}
	if got := decodeTrip(encodeTrip(trip)); got != trip {
		t.Errorf("round trip = %+v", got)
	}
	// A hold without the flag stores no attribute, and a stored trip without it reads as false.
	trip.SelfPickup = false
	m := encodeTrip(trip).(*types.AttributeValueMemberM)
	if _, ok := m.Value["selfPickup"]; ok {
		t.Error("selfPickup stored when false")
	}
	if got := decodeTrip(m); got != trip || got.SelfPickup {
		t.Errorf("legacy trip = %+v", got)
	}
}

func TestAWSFreeDaysShape(t *testing.T) {
	f := &fakeDDB{getItem: holdItem("confirmed")}
	if err := newTestAWS(f).FreeDays(ctx, testID, []calendar.Date{"2026-12-06", "2026-12-09"}); err != nil {
		t.Fatal(err)
	}
	if len(f.transacts) != 1 {
		t.Fatalf("transactions = %d", len(f.transacts))
	}
	items := f.transacts[0].TransactItems
	// The hold update, then one decrement per type for the one day that belongs to the hold (12-09 does not).
	if len(items) != 3 {
		t.Fatalf("items = %d", len(items))
	}
	h := items[0].Update
	if *h.UpdateExpression != "SET #f = list_append(if_not_exists(#f, :empty), :days)" ||
		*h.ConditionExpression != "#s = :confirmed AND (attribute_not_exists(#f) OR NOT contains(#f, :first))" ||
		sv(t, h.Key, "pk") != "HOLD#"+testID || sv(t, h.ExpressionAttributeValues, ":first") != "2026-12-06" {
		t.Errorf("hold update = %q / %q / %v", *h.UpdateExpression, *h.ConditionExpression, h.ExpressionAttributeValues)
	}
	if l := h.ExpressionAttributeValues[":days"].(*types.AttributeValueMemberL).Value; len(l) != 1 {
		t.Errorf("days = %v", l)
	}
	for i, sku := range []string{"bigTotes", "dollies"} {
		u := items[i+1].Update
		checkInventoryAttrs(t, u, sku, "2026-12-06")
		if sv(t, u.Key, "sk") != "DAY#2026-12-06" || u.ConditionExpression != nil {
			t.Errorf("counter update = %v", u)
		}
	}
	if sv(t, items[1].Update.ExpressionAttributeValues, ":q") != "-20" || sv(t, items[2].Update.ExpressionAttributeValues, ":q") != "-1" {
		t.Errorf("quantities = %v %v", items[1].Update.ExpressionAttributeValues, items[2].Update.ExpressionAttributeValues)
	}
}

func TestAWSFreeDaysSkipsFreedAndRefusesOtherStatuses(t *testing.T) {
	it := holdItem("confirmed")
	it["freed"] = &types.AttributeValueMemberL{Value: []types.AttributeValue{str("2026-12-06")}}
	f := &fakeDDB{getItem: it}
	if err := newTestAWS(f).FreeDays(ctx, testID, []calendar.Date{"2026-12-06"}); err != nil || len(f.transacts) != 0 {
		t.Errorf("already freed: err %v, calls %d", err, len(f.transacts))
	}
	for _, status := range []string{"pending", "released"} {
		f = &fakeDDB{getItem: holdItem(status)}
		if err := newTestAWS(f).FreeDays(ctx, testID, []calendar.Date{"2026-12-06"}); !errors.Is(err, ErrNotConfirmed) || len(f.transacts) != 0 {
			t.Errorf("%s: err %v, calls %d", status, err, len(f.transacts))
		}
	}
	if err := newTestAWS(&fakeDDB{}).FreeDays(ctx, testID, nil); !errors.Is(err, ErrNotFound) {
		t.Errorf("unknown = %v", err)
	}
}

// A long stay is written in several transactions, each under the 100 item limit, each recording its own days.
func TestAWSFreeDaysChunksUnderTheItemLimit(t *testing.T) {
	days := calendar.HeldDays("2026-12-01", "2027-02-15", 1) // 78 days
	it := holdItem("confirmed")
	it["items"] = encodeItems(days, Need{BigTotes: 20, SmallTotes: 5, Dollies: 1})
	f := &fakeDDB{getItem: it}
	if err := newTestAWS(f).ReleaseConfirmed(ctx, testID); err != nil {
		t.Fatal(err)
	}
	if len(f.transacts) != 3 {
		t.Fatalf("transactions = %d, want 3", len(f.transacts))
	}
	total := 0
	for i, tx := range f.transacts {
		if n := len(tx.TransactItems); n > 100 {
			t.Errorf("tx %d has %d items", i, n)
		}
		total += len(tx.TransactItems) - 1
		h := tx.TransactItems[0].Update
		last := i == len(f.transacts)-1
		if _, flips := h.ExpressionAttributeValues[":released"]; flips != last {
			t.Errorf("tx %d flips status = %v, want only the last", i, flips)
		}
	}
	if total != len(days)*3 {
		t.Errorf("decrements = %d, want %d", total, len(days)*3)
	}
	// The full 16-day stay is one transaction: 16 x 3 + 1.
	it["items"] = encodeItems(calendar.HeldDays("2026-12-05", "2026-12-19", 1), Need{BigTotes: 20, SmallTotes: 5, Dollies: 1})
	f = &fakeDDB{getItem: it}
	if err := newTestAWS(f).ReleaseConfirmed(ctx, testID); err != nil || len(f.transacts) != 1 || len(f.transacts[0].TransactItems) != 49 {
		t.Errorf("one stay: err %v, txs %d", err, len(f.transacts))
	}
}

func TestAWSReleaseConfirmedShapeAndIdempotence(t *testing.T) {
	f := &fakeDDB{getItem: holdItem("confirmed")}
	if err := newTestAWS(f).ReleaseConfirmed(ctx, testID); err != nil {
		t.Fatal(err)
	}
	items := f.transacts[0].TransactItems
	h := items[0].Update
	if len(items) != 5 || !strings.Contains(*h.UpdateExpression, "#s = :released") || sv(t, h.ExpressionAttributeValues, ":released") != "released" {
		t.Errorf("items = %d, update = %q", len(items), *h.UpdateExpression)
	}
	for _, it := range items {
		if it.ConditionCheck != nil || it.Put != nil {
			t.Errorf("unexpected item %+v", it)
		}
	}
	// A released hold is a no-op; a pending one is refused; unknown is not found.
	f = &fakeDDB{getItem: holdItem("released")}
	if err := newTestAWS(f).ReleaseConfirmed(ctx, testID); err != nil || len(f.transacts) != 0 {
		t.Errorf("released: err %v, calls %d", err, len(f.transacts))
	}
	f = &fakeDDB{getItem: holdItem("pending")}
	if err := newTestAWS(f).ReleaseConfirmed(ctx, testID); !errors.Is(err, ErrNotConfirmed) || len(f.transacts) != 0 {
		t.Errorf("pending: err %v", err)
	}
	if err := newTestAWS(&fakeDDB{}).ReleaseConfirmed(ctx, testID); !errors.Is(err, ErrNotFound) {
		t.Errorf("unknown = %v", err)
	}
	// Only the days not freed are given back: one day left, then the flip.
	it := holdItem("confirmed")
	it["freed"] = &types.AttributeValueMemberL{Value: []types.AttributeValue{str("2026-12-05")}}
	f = &fakeDDB{getItem: it}
	if err := newTestAWS(f).ReleaseConfirmed(ctx, testID); err != nil || len(f.transacts[0].TransactItems) != 3 {
		t.Errorf("partly freed: err %v, items %d", err, len(f.transacts[0].TransactItems))
	}
	// A hold with everything freed only flips.
	it["freed"] = &types.AttributeValueMemberL{Value: []types.AttributeValue{str("2026-12-05"), str("2026-12-06")}}
	f = &fakeDDB{getItem: it}
	if err := newTestAWS(f).ReleaseConfirmed(ctx, testID); err != nil || len(f.transacts[0].TransactItems) != 1 {
		t.Errorf("all freed: err %v", err)
	}
	// Only Update items are used: nothing beyond the granted actions.
	for _, tx := range f.transacts {
		for _, it := range tx.TransactItems {
			if it.Update == nil {
				t.Errorf("item = %+v", it)
			}
		}
	}
}

func TestAWSFreeAndReleaseRaceRecovery(t *testing.T) {
	// FreeDays retries remaining unfreed days after a ConditionalCheckFailed race.
	partial := holdItem("confirmed")
	partial["freed"] = &types.AttributeValueMemberL{Value: []types.AttributeValue{str("2026-12-05")}}
	f := &fakeDDB{
		getItems:     []map[string]types.AttributeValue{holdItem("confirmed"), partial},
		transactErrs: []error{canceled("ConditionalCheckFailed"), nil},
	}
	if err := newTestAWS(f).FreeDays(ctx, testID, []calendar.Date{"2026-12-05", "2026-12-06"}); err != nil {
		t.Fatalf("FreeDays retry: %v", err)
	}
	if len(f.transacts) != 2 || len(f.transacts[1].TransactItems) != 3 { // 1 hold + 2 types for 2026-12-06 only
		t.Errorf("retry transacts = %d (items in 2nd = %d)", len(f.transacts), len(f.transacts[1].TransactItems))
	}

	// FreeDays returns ErrNotConfirmed if the concurrent caller released the hold.
	f = &fakeDDB{
		getItems:     []map[string]types.AttributeValue{holdItem("confirmed"), holdItem("released")},
		transactErrs: []error{canceled("ConditionalCheckFailed")},
	}
	if err := newTestAWS(f).FreeDays(ctx, testID, []calendar.Date{"2026-12-05"}); !errors.Is(err, ErrNotConfirmed) {
		t.Errorf("FreeDays released race = %v, want ErrNotConfirmed", err)
	}

	// ReleaseConfirmed returns nil if a concurrent caller released the hold mid-chunk or on final flip.
	for _, tc := range []struct {
		name  string
		first map[string]types.AttributeValue
	}{
		{"mid-chunk", holdItem("confirmed")},
		{"all-freed-flip", func() map[string]types.AttributeValue {
			it := holdItem("confirmed")
			it["freed"] = &types.AttributeValueMemberL{Value: []types.AttributeValue{str("2026-12-05"), str("2026-12-06")}}
			return it
		}()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := &fakeDDB{
				getItems:     []map[string]types.AttributeValue{tc.first, holdItem("released")},
				transactErrs: []error{canceled("ConditionalCheckFailed")},
			}
			if err := newTestAWS(f).ReleaseConfirmed(ctx, testID); err != nil {
				t.Errorf("ReleaseConfirmed race = %v", err)
			}
		})
	}
}

func confirmedHoldItem(days ...calendar.Date) map[string]types.AttributeValue {
	it := holdItem("confirmed")
	it["items"] = encodeItems(days, Need{BigTotes: 20, Dollies: 1})
	return it
}

func TestAWSRescheduleShape(t *testing.T) {
	// Held 12-05 and 12-06; the new trip is 12-06 to 12-08, so only 12-07 and 12-08 are taken.
	f := &fakeDDB{getItem: confirmedHoldItem("2026-12-05", "2026-12-06")}
	trip := Trip{DropoffDate: "2026-12-06", DropoffWindow: "sat-am", PickupDate: "2026-12-08", PickupWindow: "sun-pm", Plan: "1w"}
	if err := newTestAWS(f).Reschedule(ctx, testID, []calendar.Date{"2026-12-06", "2026-12-07", "2026-12-08"}, trip); err != nil {
		t.Fatal(err)
	}
	if len(f.transacts) != 1 {
		t.Fatalf("transactions = %d", len(f.transacts))
	}
	items := f.transacts[0].TransactItems
	// 2 extra days x 2 types, then the hold update last.
	if len(items) != 5 {
		t.Fatalf("items = %d", len(items))
	}
	for i, d := range []string{"DAY#2026-12-07", "DAY#2026-12-07", "DAY#2026-12-08", "DAY#2026-12-08"} {
		u := items[i].Update
		if sv(t, u.Key, "sk") != d || *u.ConditionExpression != "attribute_not_exists(#h) OR #h <= :lim" {
			t.Errorf("counter %d = %v / %v", i, u.Key, *u.ConditionExpression)
		}
	}
	checkInventoryAttrs(t, items[0].Update, "bigTotes", "2026-12-07")
	h := items[4].Update
	if sv(t, h.Key, "pk") != "HOLD#"+testID ||
		*h.UpdateExpression != "SET #i = :items, #t = :trip REMOVE #f" ||
		*h.ConditionExpression != "#s = :confirmed AND #i = :olditems AND attribute_not_exists(#f)" {
		t.Errorf("hold update = %q / %q", *h.UpdateExpression, *h.ConditionExpression)
	}
	days, _, err := decodeItems(h.ExpressionAttributeValues[":items"])
	if err != nil || len(days) != 4 || days[0] != "2026-12-05" || days[3] != "2026-12-08" {
		t.Errorf("days = %v, %v", days, err)
	}
	if got := decodeTrip(h.ExpressionAttributeValues[":trip"]); got != trip {
		t.Errorf("trip = %+v", got)
	}
}

func TestAWSRescheduleKeepsFreedListAndRetakesFreedDays(t *testing.T) {
	it := confirmedHoldItem("2026-12-05", "2026-12-06", "2026-12-07")
	it["freed"] = &types.AttributeValueMemberL{Value: []types.AttributeValue{str("2026-12-05"), str("2026-12-06")}}
	f := &fakeDDB{getItem: it}
	// 12-06 was freed and is wanted again: it is taken, and leaves the freed list. 12-05 stays freed.
	if err := newTestAWS(f).Reschedule(ctx, testID, []calendar.Date{"2026-12-06", "2026-12-07"}, Trip{}); err != nil {
		t.Fatal(err)
	}
	items := f.transacts[0].TransactItems
	if len(items) != 3 || sv(t, items[0].Update.Key, "sk") != "DAY#2026-12-06" {
		t.Fatalf("items = %v", items)
	}
	h := items[2].Update
	if *h.UpdateExpression != "SET #i = :items, #t = :trip, #f = :freed" || *h.ConditionExpression != "#s = :confirmed AND #i = :olditems AND #f = :oldfreed" {
		t.Errorf("hold update = %q / %q", *h.UpdateExpression, *h.ConditionExpression)
	}
	if l := h.ExpressionAttributeValues[":freed"].(*types.AttributeValueMemberL).Value; len(l) != 1 || l[0].(*types.AttributeValueMemberS).Value != "2026-12-05" {
		t.Errorf("freed = %v", l)
	}
}

func TestAWSRescheduleErrors(t *testing.T) {
	days := []calendar.Date{"2026-12-07"}
	// A capacity condition failing on a counter (any item before the hold update) is sold out.
	f := &fakeDDB{getItem: confirmedHoldItem("2026-12-05"), transactErrs: []error{canceled(condFailed, "None", "None")}}
	if err := newTestAWS(f).Reschedule(ctx, testID, days, Trip{}); !errors.Is(err, ErrSoldOut) || len(f.transacts) != 1 {
		t.Errorf("sold out = %v, tx %d", err, len(f.transacts))
	}
	// Only the hold update failing means another writer changed the hold: re-read and try again, then give up.
	f = &fakeDDB{getItem: confirmedHoldItem("2026-12-05"), transactErrs: []error{canceled("None", "None", condFailed), nil}}
	if err := newTestAWS(f).Reschedule(ctx, testID, days, Trip{}); err != nil || len(f.transacts) != 2 {
		t.Errorf("retry = %v, tx %d", err, len(f.transacts))
	}
	f = &fakeDDB{getItem: confirmedHoldItem("2026-12-05"), transactErrs: []error{
		canceled("None", "None", condFailed), canceled("None", "None", condFailed), canceled("None", "None", condFailed),
	}}
	if err := newTestAWS(f).Reschedule(ctx, testID, days, Trip{}); !errors.Is(err, ErrConflict) {
		t.Errorf("persistent = %v", err)
	}
	// Other states and arguments write nothing.
	for name, tc := range map[string]struct {
		f    *fakeDDB
		days []calendar.Date
		want error
	}{
		"pending":  {&fakeDDB{getItem: holdItem("pending")}, days, ErrNotConfirmed},
		"released": {&fakeDDB{getItem: holdItem("released")}, days, ErrNotConfirmed},
		"unknown":  {&fakeDDB{}, days, ErrNotFound},
		"no days":  {&fakeDDB{getItem: holdItem("confirmed")}, nil, ErrInvalid},
		"bad day":  {&fakeDDB{getItem: holdItem("confirmed")}, []calendar.Date{"nope"}, ErrInvalid},
		"too many": {&fakeDDB{getItem: holdItem("confirmed")}, calendar.HeldDays("2026-12-20", "2027-02-20", 0), ErrInvalid},
	} {
		if err := newTestAWS(tc.f).Reschedule(ctx, testID, tc.days, Trip{}); !errors.Is(err, tc.want) || len(tc.f.transacts) != 0 {
			t.Errorf("%s: err %v, tx %d", name, err, len(tc.f.transacts))
		}
	}
	// The biggest allowed move stays under the 100 item limit: 30 days x 3 types would be 90, plus the hold update.
	it := holdItem("confirmed")
	it["items"] = encodeItems([]calendar.Date{"2026-11-01"}, Need{BigTotes: 20, SmallTotes: 5, Dollies: 1})
	f = &fakeDDB{getItem: it}
	if err := newTestAWS(f).Reschedule(ctx, testID, calendar.HeldDays("2026-12-01", "2026-12-30", 0), Trip{}); err != nil || len(f.transacts[0].TransactItems) != 91 {
		t.Errorf("max move: %v", err)
	}
}
