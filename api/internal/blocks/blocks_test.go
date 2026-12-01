package blocks

import (
	"context"
	"errors"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"

	"github.com/luke-king-0/ReadyBorrow/api/internal/calendar"
	"github.com/luke-king-0/ReadyBorrow/api/internal/schedule"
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
	return it["serviceMonth"].(*types.AttributeValueMemberS).Value + "|" + it["stopId"].(*types.AttributeValueMemberS).Value
}

// UpdateItem evaluates the one expression shape Put sends: createdAt if absent, the block's key-forming fields and
// times, and reason set or removed.
func (f *fakeDDB) UpdateItem(_ context.Context, in *dynamodb.UpdateItemInput, _ ...func(*dynamodb.Options)) (*dynamodb.UpdateItemOutput, error) {
	f.ops = append(f.ops, "UpdateItem")
	f.ups = append(f.ups, in)
	if f.items == nil {
		f.items = map[string]map[string]types.AttributeValue{}
	}
	key := sk(in.Key)
	it, ok := f.items[key]
	if !ok {
		it = map[string]types.AttributeValue{"serviceMonth": in.Key["serviceMonth"], "stopId": in.Key["stopId"]}
		f.items[key] = it
	}
	expr := *in.UpdateExpression
	if strings.HasPrefix(expr, "REMOVE ") {
		for _, k := range strings.Split(strings.TrimPrefix(expr, "REMOVE "), ", ") {
			if strings.HasPrefix(k, "#") {
				k = in.ExpressionAttributeNames[k]
			}
			delete(it, k)
		}
		return &dynamodb.UpdateItemOutput{Attributes: it}, nil
	}
	if expr == "SET #win = :blocked" {
		it[in.ExpressionAttributeNames["#win"]] = in.ExpressionAttributeValues[":blocked"]
		return &dynamodb.UpdateItemOutput{Attributes: it}, nil
	}
	if _, has := it["createdAt"]; !has {
		it["createdAt"] = in.ExpressionAttributeValues[":now"]
	}
	it["kind"] = in.ExpressionAttributeValues[":t"]
	it["date"] = in.ExpressionAttributeValues[":date"]
	it["startsAt"] = in.ExpressionAttributeValues[":start"]
	it["endsAt"] = in.ExpressionAttributeValues[":end"]
	it["fullDay"] = in.ExpressionAttributeValues[":full"]
	if w, has := in.ExpressionAttributeValues[":win"]; has {
		it["windowId"] = w
	}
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

func (f *fakeDDB) GetItem(_ context.Context, in *dynamodb.GetItemInput, _ ...func(*dynamodb.Options)) (*dynamodb.GetItemOutput, error) {
	f.ops = append(f.ops, "GetItem")
	if in.ConsistentRead == nil || !*in.ConsistentRead {
		return nil, errors.New("expected strong read")
	}
	return &dynamodb.GetItemOutput{Item: f.items[sk(in.Key)]}, nil
}

func (f *fakeDDB) TransactWriteItems(ctx context.Context, in *dynamodb.TransactWriteItemsInput, _ ...func(*dynamodb.Options)) (*dynamodb.TransactWriteItemsOutput, error) {
	f.ops = append(f.ops, "TransactWriteItems")
	seen := map[string]bool{}
	for _, action := range in.TransactItems {
		var key map[string]types.AttributeValue
		switch {
		case action.Update != nil:
			key = action.Update.Key
		case action.Delete != nil:
			key = action.Delete.Key
		default:
			return nil, errors.New("unexpected transaction item")
		}
		if seen[sk(key)] {
			return nil, errors.New("duplicate transaction item")
		}
		seen[sk(key)] = true
	}
	for _, action := range in.TransactItems {
		if u := action.Update; u != nil {
			_, _ = f.UpdateItem(ctx, &dynamodb.UpdateItemInput{Key: u.Key, UpdateExpression: u.UpdateExpression, ExpressionAttributeNames: u.ExpressionAttributeNames, ExpressionAttributeValues: u.ExpressionAttributeValues})
		} else {
			_, _ = f.DeleteItem(ctx, &dynamodb.DeleteItemInput{Key: action.Delete.Key})
		}
	}
	return &dynamodb.TransactWriteItemsOutput{}, nil
}

// Query serves serviceMonth = :pk AND stopId BETWEEN :lo AND :hi. A page is cut before the FilterExpression drops
// rows, as DynamoDB does, so a page of stops comes back empty with a LastEvaluatedKey.
func (f *fakeDDB) Query(_ context.Context, in *dynamodb.QueryInput, _ ...func(*dynamodb.Options)) (*dynamodb.QueryOutput, error) {
	f.ops = append(f.ops, "Query")
	f.qrys = append(f.qrys, in)
	pk := in.ExpressionAttributeValues[":pk"].(*types.AttributeValueMemberS).Value
	lo, hi := in.ExpressionAttributeValues[":lo"].(*types.AttributeValueMemberS).Value, in.ExpressionAttributeValues[":hi"].(*types.AttributeValueMemberS).Value
	var all []map[string]types.AttributeValue
	for _, it := range f.items {
		id := it["stopId"].(*types.AttributeValueMemberS).Value
		if it["serviceMonth"].(*types.AttributeValueMemberS).Value == pk && id >= lo && id <= hi && (in.ExclusiveStartKey == nil || sk(it) > sk(in.ExclusiveStartKey)) {
			all = append(all, it)
		}
	}
	sort.Slice(all, func(i, j int) bool { return sk(all[i]) < sk(all[j]) })
	var last map[string]types.AttributeValue
	if f.page > 0 && len(all) > f.page {
		all = all[:f.page]
		last = map[string]types.AttributeValue{"serviceMonth": all[f.page-1]["serviceMonth"], "stopId": all[f.page-1]["stopId"]}
	}
	var kept []map[string]types.AttributeValue
	for _, it := range all {
		kind, _ := it["kind"].(*types.AttributeValueMemberS)
		if kind != nil && kind.Value == "block" && *in.FilterExpression == "#kind = :block" {
			kept = append(kept, it)
		}
	}
	return &dynamodb.QueryOutput{Items: kept, LastEvaluatedKey: last}, nil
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
		if err := s.Delete(ctx, "2026-12-12", ""); err != nil {
			t.Fatal(err)
		}
	}
	if got, _ := s.List(ctx, "2026-12-01", "2027-12-31"); len(got) != 2 {
		t.Errorf("after delete = %+v", got)
	}
	if set := Set(got2(s)); !set["2026-12-05"] || set["2026-12-12"] {
		t.Errorf("set = %v", set)
	}
	// Single-window blocks live alongside whole-day blocks and delete independently.
	wb, err := s.Put(ctx, Block{Date: "2026-12-07", WindowID: "wkd-1700", Reason: "Dentist"})
	if err != nil || wb.WindowID != "wkd-1700" || wb.CreatedAt == "" {
		t.Fatalf("put window block = %+v, %v", wb, err)
	}
	ix := NewIndex(got2(s))
	if ix.DayBlocked("2026-12-07") || !ix.WindowBlocked("2026-12-07", "wkd-1700") || ix.WindowBlocked("2026-12-07", "wkd-1900") {
		t.Errorf("index mismatch for single-window block")
	}
	if !ix.DayBlocked("2026-12-05") || !ix.WindowBlocked("2026-12-05", "wke-0800") {
		t.Errorf("index mismatch for whole-day block")
	}
	if err := s.Delete(ctx, "2026-12-07", "wkd-1700"); err != nil {
		t.Fatal(err)
	}
	if NewIndex(got2(s)).WindowBlocked("2026-12-07", "wkd-1700") {
		t.Error("window block still present after delete")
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
	a := newAWS(f, "sched")
	a.now = func() time.Time { return time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC) }
	exercise(t, a)
	for _, op := range f.ops {
		if op != "UpdateItem" && op != "DeleteItem" && op != "Query" && op != "GetItem" && op != "TransactWriteItems" {
			t.Errorf("op %s is not granted", op)
		}
	}
	it := f.items["2026-12|2026-12-05#block#day"]
	for k, want := range map[string]string{
		"kind": "block", "date": "2026-12-05", "startsAt": "2026-12-05T00:00", "endsAt": "2026-12-06T00:00", "createdAt": "2026-12-01T09:00:00Z",
	} {
		if got, _ := it[k].(*types.AttributeValueMemberS); got == nil || got.Value != want {
			t.Errorf("%s = %v, want %s", k, it[k], want)
		}
	}
	if full, _ := it["fullDay"].(*types.AttributeValueMemberBOOL); full == nil || !full.Value {
		t.Errorf("fullDay = %v", it["fullDay"])
	}
	if _, has := it["reason"]; has {
		t.Error("empty reason stored")
	}
	if len(f.ups) < 5 {
		t.Fatalf("updates = %d", len(f.ups))
	}
	withReason, clearedReason := f.ups[0], f.ups[4]
	const base = "SET createdAt = if_not_exists(createdAt, :now), #kind = :t, #date = :date, startsAt = :start, endsAt = :end, fullDay = :full"
	if *withReason.UpdateExpression != base+", reason = :r" || withReason.ReturnValues != types.ReturnValueAllNew {
		t.Errorf("withReason update = %q, return = %v", *withReason.UpdateExpression, withReason.ReturnValues)
	}
	if *clearedReason.UpdateExpression != base+" REMOVE reason" || clearedReason.ReturnValues != types.ReturnValueAllNew {
		t.Errorf("clearedReason update = %q, return = %v", *clearedReason.UpdateExpression, clearedReason.ReturnValues)
	}
	q := f.qrys[0]
	if *q.KeyConditionExpression != "serviceMonth = :pk AND stopId BETWEEN :lo AND :hi" || *q.FilterExpression != "#kind = :block" || q.ConsistentRead == nil || !*q.ConsistentRead {
		t.Errorf("query = %+v", q)
	}
	// One Query per month for a range that fits a page.
	f.page = 0
	n := len(f.qrys)
	_, _ = a.List(ctx, calendar.Date("2026-12-01"), "2027-03-01")
	if len(f.qrys)-n != 4 {
		t.Errorf("queries = %d, want one per month", len(f.qrys)-n)
	}
}

// Stops sort ahead of the block on the same day, and a page of nothing but stops is filtered empty yet still has a
// LastEvaluatedKey; List must keep paging to the block.
func TestAWSListPagesPastStops(t *testing.T) {
	f := &fakeDDB{page: 2, items: map[string]map[string]types.AttributeValue{}}
	for _, id := range []string{"2026-12-05#08:00#dropoff#a", "2026-12-05#08:00#dropoff#b", "2026-12-05#13:00#pickup#c", "2026-12-05#13:00#pickup#d"} {
		f.items["2026-12|"+id] = map[string]types.AttributeValue{"serviceMonth": str("2026-12"), "stopId": str(id), "kind": str("dropoff")}
	}
	a := newAWS(f, "sched")
	if _, err := a.Put(ctx, Block{Date: "2026-12-05", Reason: "Away"}); err != nil {
		t.Fatal(err)
	}
	got, err := a.List(ctx, "2026-12-05", "2026-12-05")
	if err != nil || len(got) != 1 || got[0].Reason != "Away" || got[0].Date != "2026-12-05" {
		t.Fatalf("list = %+v, %v", got, err)
	}
	if len(f.qrys) != 3 {
		t.Errorf("queries = %d, want 3 pages", len(f.qrys))
	}
}

func TestInvalidDatesDoNotPanic(t *testing.T) {
	a := newAWS(&fakeDDB{}, "sched")
	for _, d := range []calendar.Date{"", "2026", "2026-1", "garbage-in", "2026-13-45"} {
		if _, err := a.Put(ctx, Block{Date: d}); !errors.Is(err, ErrInvalidDate) {
			t.Errorf("Put(%q) = %v", d, err)
		}
		if _, err := NewMemory().Put(ctx, Block{Date: d}); !errors.Is(err, ErrInvalidDate) {
			t.Errorf("memory Put(%q) = %v", d, err)
		}
		if err := a.Delete(ctx, d, ""); err != nil {
			t.Errorf("Delete(%q) = %v", d, err)
		}
	}
	if got, err := a.List(ctx, "bad", "worse"); err != nil || len(got) != 0 {
		t.Errorf("list = %v %v", got, err)
	}
}

func TestWindowFlagsAndWholeDayDeletePreserveCrewState(t *testing.T) {
	f := &fakeDDB{items: map[string]map[string]types.AttributeValue{}}
	a := newAWS(f, "sched")
	d := calendar.Date("2026-12-07")
	key := schedule.AvailabilityKey(d)
	crew := &types.AttributeValueMemberM{Value: map[string]types.AttributeValue{"wkd-1700": &types.AttributeValueMemberN{Value: "1"}}}
	key["slotCounts"] = crew
	f.items[sk(key)] = key
	if _, err := a.Put(ctx, Block{Date: d, WindowID: "wkd-1700"}); err != nil {
		t.Fatal(err)
	}
	if !schedule.IsBlocked(f.items[sk(key)], []string{"wkd-1700"}) || schedule.IsBlocked(f.items[sk(key)], []string{"wkd-1900"}) {
		t.Fatal("window Put failed to fence just its window")
	}
	if _, err := a.Put(ctx, Block{Date: d}); err != nil {
		t.Fatal(err)
	}
	if err := a.Delete(ctx, d, ""); err != nil {
		t.Fatal(err)
	}
	row := f.items[sk(key)]
	if schedule.IsBlocked(row, nil) || !schedule.IsBlocked(row, []string{"wkd-1700"}) || row["slotCounts"] != crew {
		t.Fatalf("whole-day Delete corrupted window or crew state: %v", row)
	}
	if err := a.Delete(ctx, d, "wkd-1700"); err != nil {
		t.Fatal(err)
	}
	row = f.items[sk(key)]
	if schedule.IsBlocked(row, []string{"wkd-1700"}) || row["slotCounts"] != crew {
		t.Fatalf("window Delete corrupted crew state: %v", row)
	}
}
