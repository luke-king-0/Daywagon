package waitlist

import (
	"context"
	"errors"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"
)

type fakeClient struct {
	in  *dynamodb.PutItemInput
	err error
}

func (f *fakeClient) PutItem(_ context.Context, in *dynamodb.PutItemInput, _ ...func(*dynamodb.Options)) (*dynamodb.PutItemOutput, error) {
	f.in = in
	return &dynamodb.PutItemOutput{}, f.err
}

func newTestAWS(c client) *AWS {
	return &AWS{c: c, table: "tbl", randRead: func(b []byte) (int, error) {
		copy(b, []byte{0xde, 0xad, 0xbe, 0xef})
		return len(b), nil
	}}
}

func sv(t *testing.T, it map[string]types.AttributeValue, k string) string {
	t.Helper()
	switch v := it[k].(type) {
	case *types.AttributeValueMemberS:
		return v.Value
	case *types.AttributeValueMemberN:
		return v.Value
	}
	t.Fatalf("attribute %q missing: %v", k, it[k])
	return ""
}

func TestAWSItemShape(t *testing.T) {
	fc := &fakeClient{}
	at := time.Date(2026, 11, 29, 15, 4, 5, 6, time.UTC)
	err := newTestAWS(fc).Add(context.Background(), Entry{Email: "pat@example.com", Product: ProductSeating, EventMonth: "2027-06", Guests: 40, Notes: "Backyard", CreatedAt: at})
	if err != nil {
		t.Fatal(err)
	}
	it := fc.in.Item
	created := at.Format(time.RFC3339Nano)
	if *fc.in.TableName != "tbl" || sv(t, it, "kind") != "waitlist#seating" || sv(t, it, "id") != created+"#deadbeef" {
		t.Fatalf("keys = %v %v", it["kind"], it["id"])
	}
	for k, want := range map[string]string{"email": "pat@example.com", "eventMonth": "2027-06", "guests": "40", "notes": "Backyard", "product": "seating", "createdAt": created} {
		if got := sv(t, it, k); got != want {
			t.Errorf("%s = %q, want %q", k, got, want)
		}
	}
	var names []string
	for k := range it {
		names = append(names, k)
	}
	sort.Strings(names)
	if got, want := strings.Join(names, " "), "createdAt email eventMonth guests id kind notes product"; got != want {
		t.Errorf("attributes = %s, want %s", got, want)
	}
}

func TestAWSOmitsOptional(t *testing.T) {
	fc := &fakeClient{}
	if err := newTestAWS(fc).Add(context.Background(), Entry{Email: "a@b.co", Product: ProductSeating, CreatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"eventMonth", "guests", "notes"} {
		if _, ok := fc.in.Item[k]; ok {
			t.Errorf("%s set", k)
		}
	}
}

func TestAWSErrorPropagates(t *testing.T) {
	want := errors.New("boom")
	if err := newTestAWS(&fakeClient{err: want}).Add(context.Background(), Entry{Product: ProductSeating, CreatedAt: time.Now()}); !errors.Is(err, want) {
		t.Fatalf("err = %v", err)
	}
}

func TestMemoryKeepsRepeats(t *testing.T) {
	m := NewMemory()
	e := Entry{Email: "a@b.co", Product: ProductSeating}
	_ = m.Add(context.Background(), e)
	_ = m.Add(context.Background(), e)
	if len(m.Entries()) != 2 {
		t.Errorf("entries = %d", len(m.Entries()))
	}
}
