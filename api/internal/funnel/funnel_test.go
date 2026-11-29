package funnel

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"
)

type fakeClient struct {
	in  *dynamodb.UpdateItemInput
	err error
}

func (f *fakeClient) UpdateItem(_ context.Context, in *dynamodb.UpdateItemInput, _ ...func(*dynamodb.Options)) (*dynamodb.UpdateItemOutput, error) {
	f.in = in
	return &dynamodb.UpdateItemOutput{}, f.err
}

func TestValid(t *testing.T) {
	for _, n := range Steps {
		if !Valid(n) {
			t.Errorf("%q invalid", n)
		}
	}
	for _, n := range []string{"", "PAGE_VIEW", "page_view ", "other", "email"} {
		if Valid(n) {
			t.Errorf("%q valid", n)
		}
	}
	if len(Steps) != 7 {
		t.Errorf("steps = %d", len(Steps))
	}
}

func TestAWSAddShape(t *testing.T) {
	loc, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	fc := &fakeClient{}
	a := &AWS{c: fc, table: "tbl", loc: loc}
	// 03:00 UTC on 1 Dec is still 30 Nov in New York.
	if err := a.Add(context.Background(), "quote_shown", time.Date(2026, 12, 1, 3, 0, 0, 0, time.UTC)); err != nil {
		t.Fatal(err)
	}
	in := fc.in
	if *in.TableName != "tbl" || *in.UpdateExpression != "ADD #n :one" || in.ExpressionAttributeNames["#n"] != "quote_shown" {
		t.Fatalf("input = %+v", in)
	}
	if in.Key["pk"].(*types.AttributeValueMemberS).Value != "FUNNEL#2026-11" || in.Key["sk"].(*types.AttributeValueMemberS).Value != "DAY#2026-11-30" {
		t.Errorf("key = %v", in.Key)
	}
	if in.ExpressionAttributeValues[":one"].(*types.AttributeValueMemberN).Value != "1" {
		t.Errorf("values = %v", in.ExpressionAttributeValues)
	}
	if in.ConditionExpression != nil || len(in.Key) != 2 {
		t.Error("unexpected condition or key")
	}
	want := errors.New("boom")
	if err := (&AWS{c: &fakeClient{err: want}, loc: loc}).Add(context.Background(), "page_view", time.Now()); !errors.Is(err, want) {
		t.Errorf("err = %v", err)
	}
}

func TestMemoryCounts(t *testing.T) {
	m := NewMemory()
	at := time.Date(2026, 11, 29, 15, 0, 0, 0, time.UTC)
	for range 3 {
		_ = m.Add(context.Background(), "page_view", at)
	}
	if got := m.Count("2026-11", "2026-11-29", "page_view"); got != 3 {
		t.Errorf("count = %d", got)
	}
	if got := m.Count("2026-11", "2026-11-29", "quote_shown"); got != 0 {
		t.Errorf("other step = %d", got)
	}
}
