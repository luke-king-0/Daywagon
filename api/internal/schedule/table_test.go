package schedule

import (
	"context"
	"errors"
	"sort"
	"testing"

	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"

	"github.com/luke-king-0/ReadyBorrow/api/internal/calendar"
)

type row struct{ month, id, kind string }

// fake serves Query like DynamoDB: key range first, then page cut, then the filter, so a page can be empty yet continue.
type fake struct {
	rows []row
	page int
	qrys []*dynamodb.QueryInput
	err  error
}

func s(v string) types.AttributeValue { return &types.AttributeValueMemberS{Value: v} }

func (f *fake) Query(_ context.Context, in *dynamodb.QueryInput, _ ...func(*dynamodb.Options)) (*dynamodb.QueryOutput, error) {
	f.qrys = append(f.qrys, in)
	if f.err != nil {
		return nil, f.err
	}
	pk := in.ExpressionAttributeValues[":pk"].(*types.AttributeValueMemberS).Value
	lo := in.ExpressionAttributeValues[":lo"].(*types.AttributeValueMemberS).Value
	hi := in.ExpressionAttributeValues[":hi"].(*types.AttributeValueMemberS).Value
	var in2 []row
	for _, r := range f.rows {
		after := true
		if k := in.ExclusiveStartKey; k != nil {
			after = r.id > k["stopId"].(*types.AttributeValueMemberS).Value
		}
		if r.month == pk && r.id >= lo && r.id <= hi && after {
			in2 = append(in2, r)
		}
	}
	sort.Slice(in2, func(i, j int) bool { return in2[i].id < in2[j].id })
	var last map[string]types.AttributeValue
	if f.page > 0 && len(in2) > f.page {
		in2 = in2[:f.page]
		last = map[string]types.AttributeValue{"serviceMonth": s(pk), "stopId": s(in2[len(in2)-1].id)}
	}
	var out []map[string]types.AttributeValue
	for _, r := range in2 {
		if (r.kind == "block") == (*in.FilterExpression == "#kind = :block") {
			out = append(out, map[string]types.AttributeValue{"stopId": s(r.id)})
		}
	}
	return &dynamodb.QueryOutput{Items: out, LastEvaluatedKey: last}, nil
}

func read(t *testing.T, f *fake, from, to calendar.Date, blocks bool) []string {
	t.Helper()
	var ids []string
	err := Read(context.Background(), f, "sched", from, to, blocks, func(it map[string]types.AttributeValue) {
		ids = append(ids, it["stopId"].(*types.AttributeValueMemberS).Value)
	})
	if err != nil {
		t.Fatal(err)
	}
	return ids
}

func TestReadCrossesMonthsAndYearsIncludingFinalDay(t *testing.T) {
	f := &fake{rows: []row{
		{"2026-12", "2026-12-30#08:00#dropoff#a", "dropoff"},
		{"2026-12", "2026-12-31#13:00#pickup#b", "pickup"},
		{"2027-01", "2027-01-01#00:00#self_return#c", "self_return"},
		{"2027-01", "2027-01-31#23:59#pickup#d", "pickup"},
		{"2027-02", "2027-02-01#08:00#dropoff#e", "dropoff"},
	}}
	got := read(t, f, "2026-12-31", "2027-01-31", false)
	want := []string{"2026-12-31#13:00#pickup#b", "2027-01-01#00:00#self_return#c", "2027-01-31#23:59#pickup#d"}
	if len(got) != 3 || got[0] != want[0] || got[1] != want[1] || got[2] != want[2] {
		t.Fatalf("got %v", got)
	}
	if len(f.qrys) != 2 {
		t.Errorf("queries = %d, want one per month", len(f.qrys))
	}
	q := f.qrys[0]
	if *q.KeyConditionExpression != "serviceMonth = :pk AND stopId BETWEEN :lo AND :hi" || q.ConsistentRead == nil || !*q.ConsistentRead ||
		q.ExpressionAttributeValues[":lo"].(*types.AttributeValueMemberS).Value != "2026-12-31#" ||
		q.ExpressionAttributeValues[":hi"].(*types.AttributeValueMemberS).Value != "2027-01-31$" {
		t.Errorf("query = %+v", q)
	}
}

func TestReadSpansMoreThanTwoMonthsSkippingNone(t *testing.T) {
	f := &fake{}
	read(t, f, "2026-01-31", "2026-03-01", false)
	if len(f.qrys) != 3 {
		t.Errorf("Jan 31 to Mar 1 ran %d queries, want 3", len(f.qrys))
	}
}

func TestReadFollowsEmptyFilteredPages(t *testing.T) {
	f := &fake{page: 1, rows: []row{
		{"2026-12", "2026-12-05#08:00#dropoff#a", "dropoff"},
		{"2026-12", "2026-12-05#13:00#pickup#b", "pickup"},
		{"2026-12", "2026-12-05#block#day", "block"},
	}}
	if got := read(t, f, "2026-12-05", "2026-12-05", true); len(got) != 1 || got[0] != "2026-12-05#block#day" {
		t.Fatalf("blocks = %v", got)
	}
	if len(f.qrys) != 3 {
		t.Errorf("queries = %d, want 3", len(f.qrys))
	}
	f.qrys = nil
	if got := read(t, f, "2026-12-05", "2026-12-05", false); len(got) != 2 {
		t.Fatalf("stops = %v", got)
	}
	if *f.qrys[0].FilterExpression != "#kind <> :block" {
		t.Errorf("filter = %s", *f.qrys[0].FilterExpression)
	}
}

func TestReadInvalidRangeAndErrors(t *testing.T) {
	f := &fake{}
	for _, r := range [][2]calendar.Date{{"2026-12-10", "2026-12-01"}, {"x", "2026-12-01"}, {"2026-12-01", "2026-1"}, {"", ""}} {
		if got := read(t, f, r[0], r[1], false); len(got) != 0 {
			t.Errorf("%v = %v", r, got)
		}
	}
	if len(f.qrys) != 0 {
		t.Errorf("queries = %d", len(f.qrys))
	}
	boom := errors.New("boom")
	f.err = boom
	if err := Read(context.Background(), f, "sched", "2026-12-01", "2026-12-02", false, func(map[string]types.AttributeValue) {}); !errors.Is(err, boom) {
		t.Errorf("err = %v", err)
	}
}
