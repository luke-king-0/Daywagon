package blocks

import (
	"context"
	"sort"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"

	"github.com/luke-king-0/ReadyBorrow/api/internal/calendar"
)

var ctx = context.Background()

type fakeDDB struct {
	items map[string]map[string]types.AttributeValue
	ops   []string
	ups   []*dynamodb.UpdateItemInput
	qrys  []*dynamodb.QueryInput
	page  int
}

func sk(it map[string]types.AttributeValue) string {
	return it["sk"].(*types.AttributeValueMemberS).Value
}

// UpdateItem evaluates the one expression shape Put sends: createdAt if absent, recordType, reason set or removed.
func (f *fakeDDB) UpdateItem(_ context.Context, in *dynamodb.UpdateItemInput, _ ...func(*dynamodb.Options)) (*dynamodb.UpdateItemOutput, error) {
	f.ops = append(f.ops, "UpdateItem")
	f.ups = append(f.ups, in)
	if f.items == nil {
		f.items = map[string]map[string]types.AttributeValue{}
	}
	key := sk(in.Key)
	it, ok := f.items[key]
	if !ok {
		it = map[string]types.AttributeValue{"pk": in.Key["pk"], "sk": in.Key["sk"]}
		f.items[key] = it
	}
	if _, has := it["createdAt"]; !has {
		it["createdAt"] = in.ExpressionAttributeValues[":now"]
	}
	it["recordType"] = in.ExpressionAttributeValues[":t"]
	if r, has := in.ExpressionAttributeValues[":r"]; has {
		it["reason"] = r
	} else {
		delete(it, "reason")
	}
	return &dynamodb.UpdateItemOutput{Attributes: it}, nil
}

func (f *fakeDDB) DeleteItem(_ context.Context, in *dynamodb.DeleteItemInput, _ ...func(*dynamodb.Options)) (*dynamodb.DeleteItemOutput, error) {
	f.ops = append(f.ops, "DeleteItem")
	delete(f.items, sk(in.Key))
	return &dynamodb.DeleteItemOutput{}, nil
}

func (f *fakeDDB) Query(_ context.Context, in *dynamodb.QueryInput, _ ...func(*dynamodb.Options)) (*dynamodb.QueryOutput, error) {
	f.ops = append(f.ops, "Query")
	f.qrys = append(f.qrys, in)
	lo, hi := in.ExpressionAttributeValues[":from"].(*types.AttributeValueMemberS).Value, in.ExpressionAttributeValues[":to"].(*types.AttributeValueMemberS).Value
	var all []map[string]types.AttributeValue
	for _, it := range f.items {
		if s := sk(it); s >= lo && s <= hi && (in.ExclusiveStartKey == nil || s > sk(in.ExclusiveStartKey)) {
			all = append(all, it)
		}
	}
	sort.Slice(all, func(i, j int) bool { return sk(all[i]) < sk(all[j]) })
	if f.page > 0 && len(all) > f.page {
		return &dynamodb.QueryOutput{Items: all[:f.page], LastEvaluatedKey: map[string]types.AttributeValue{"sk": all[f.page-1]["sk"]}}, nil
	}
	return &dynamodb.QueryOutput{Items: all}, nil
}

func exercise(t *testing.T, s Store) {
	t.Helper()
	for _, b := range []Block{{Date: "2026-12-12", Reason: "Wedding"}, {Date: "2026-12-05"}, {Date: "2027-01-02", Reason: "x"}} {
		if _, err := s.Put(ctx, b); err != nil {
			t.Fatal(err)
		}
	}
	got, err := s.List(ctx, "2026-12-01", "2026-12-31")
	if err != nil || len(got) != 2 || got[0].Date != "2026-12-05" || got[1].Date != "2026-12-12" || got[1].Reason != "Wedding" || got[1].CreatedAt == "" {
		t.Fatalf("list = %+v, %v", got, err)
	}
	first, _ := s.List(ctx, "2026-12-12", "2026-12-12")
	if h, ok := s.(interface{ tick() }); ok {
		h.tick() // a later clock, so a rewritten createdAt would show
	}
	again, err := s.Put(ctx, Block{Date: "2026-12-12", Reason: "Changed"})
	if err != nil || again.CreatedAt != first[0].CreatedAt {
		t.Fatalf("re-block = %+v, %v; first createdAt %s", again, err, first[0].CreatedAt)
	}
	if got, _ := s.List(ctx, "2026-12-12", "2026-12-12"); len(got) != 1 || got[0].Reason != "Changed" || got[0].CreatedAt != first[0].CreatedAt {
		t.Errorf("replace = %+v", got)
	}
	cleared, err := s.Put(ctx, Block{Date: "2026-12-12", Reason: ""})
	if err != nil || cleared.CreatedAt != first[0].CreatedAt || cleared.Reason != "" {
		t.Fatalf("clear reason = %+v, %v", cleared, err)
	}
	if got, _ := s.List(ctx, "2026-12-12", "2026-12-12"); len(got) != 1 || got[0].Reason != "" || got[0].CreatedAt != first[0].CreatedAt {
		t.Errorf("after clear = %+v", got)
	}
	for range 2 {
		if err := s.Delete(ctx, "2026-12-12"); err != nil {
			t.Fatal(err)
		}
	}
	if got, _ := s.List(ctx, "2026-12-01", "2027-12-31"); len(got) != 2 {
		t.Errorf("after delete = %+v", got)
	}
	if set := Set(got2(s)); !set["2026-12-05"] || set["2026-12-12"] {
		t.Errorf("set = %v", set)
	}
}

func got2(s Store) []Block {
	b, _ := s.List(ctx, "2026-01-01", "2030-01-01")
	return b
}

func (s *Memory) tick() { n := s.Now(); s.Now = func() time.Time { return n.Add(time.Hour) } }

func (a *AWS) tick() { n := a.now(); a.now = func() time.Time { return n.Add(time.Hour) } }

func TestMemory(t *testing.T) { exercise(t, NewMemory()) }

func TestAWS(t *testing.T) {
	f := &fakeDDB{page: 1}
	a := newAWS(f, "tbl")
	a.now = func() time.Time { return time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC) }
	exercise(t, a)
	for _, op := range f.ops {
		if op != "UpdateItem" && op != "DeleteItem" && op != "Query" {
			t.Errorf("op %s is not granted", op)
		}
	}
	it := f.items["2026-12-05"]
	if it["pk"].(*types.AttributeValueMemberS).Value != "BLOCK" || it["createdAt"].(*types.AttributeValueMemberS).Value != "2026-12-01T09:00:00Z" {
		t.Errorf("item = %v", it)
	}
	if _, has := it["reason"]; has {
		t.Error("empty reason stored")
	}
	if rt, _ := it["recordType"].(*types.AttributeValueMemberS); rt == nil || rt.Value != "ownerBlock" {
		t.Errorf("recordType = %v, want ownerBlock", it["recordType"])
	}
	if len(f.ups) < 5 {
		t.Fatalf("updates = %d", len(f.ups))
	}
	withReason := f.ups[0]
	clearedReason := f.ups[4]
	if *withReason.UpdateExpression != "SET createdAt = if_not_exists(createdAt, :now), recordType = :t, reason = :r" || withReason.ReturnValues != types.ReturnValueAllNew {
		t.Errorf("withReason update = %q, return = %v", *withReason.UpdateExpression, withReason.ReturnValues)
	}
	if *clearedReason.UpdateExpression != "SET createdAt = if_not_exists(createdAt, :now), recordType = :t REMOVE reason" || clearedReason.ReturnValues != types.ReturnValueAllNew {
		t.Errorf("clearedReason update = %q, return = %v", *clearedReason.UpdateExpression, clearedReason.ReturnValues)
	}
	q := f.qrys[0]
	if *q.KeyConditionExpression != "pk = :pk AND sk BETWEEN :from AND :to" || q.ConsistentRead == nil || !*q.ConsistentRead {
		t.Errorf("query = %+v", q)
	}
	// One Query for a range that fits a page.
	f.page = 0
	n := len(f.qrys)
	_, _ = a.List(ctx, calendar.Date("2026-12-01"), "2027-03-01")
	if len(f.qrys) != n+1 {
		t.Errorf("queries = %d", len(f.qrys)-n)
	}
}
