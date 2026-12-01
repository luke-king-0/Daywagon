package demand

import (
	"context"
	"errors"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"

	"github.com/luke-king-0/ReadyBorrow/api/internal/attribution"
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
	loc, _ := time.LoadLocation("America/New_York")
	if loc == nil {
		loc = time.UTC
	}
	return &AWS{c: c, table: "tbl", loc: loc, randRead: func(b []byte) (int, error) {
		copy(b, []byte{0xde, 0xad, 0xbe, 0xef})
		return len(b), nil
	}}
}

func s(t *testing.T, item map[string]types.AttributeValue, k string) string {
	t.Helper()
	switch v := item[k].(type) {
	case *types.AttributeValueMemberS:
		return v.Value
	case *types.AttributeValueMemberN:
		return v.Value
	}
	t.Fatalf("attribute %q missing or wrong type: %v", k, item[k])
	return ""
}

func bl(t *testing.T, item map[string]types.AttributeValue, k string) bool {
	t.Helper()
	v, ok := item[k].(*types.AttributeValueMemberBOOL)
	if !ok {
		t.Fatalf("attribute %q missing or not BOOL: %v", k, item[k])
	}
	return v.Value
}

func TestRecordItemShape(t *testing.T) {
	fc := &fakeClient{}
	// 2026-12-01 03:00 UTC is still November in New York.
	at := time.Date(2026, 12, 1, 3, 0, 0, 123, time.UTC)
	pickup := 3.04
	err := newTestAWS(fc).Record(context.Background(), Entry{
		DropoffMiles:   3.349,
		PickupMiles:    &pickup,
		TripMiles:      6.389,
		NeedsReview:    true,
		SelfReturn:     true,
		Plan:           "2w",
		BigTotePacks:   2,
		SmallTotePacks: 3,
		DollyPacks:     4,
		Time:           at,
	})
	if err != nil {
		t.Fatal(err)
	}
	if *fc.in.TableName != "tbl" {
		t.Fatalf("table = %q", *fc.in.TableName)
	}
	it := fc.in.Item
	if got := s(t, it, "kind"); got != "demand#2026-11" {
		t.Fatalf("kind = %q", got)
	}
	if got, want := s(t, it, "id"), at.Format(time.RFC3339Nano)+"#deadbeef"; got != want {
		t.Fatalf("id = %q, want %q", got, want)
	}
	if s(t, it, "plan") != "2w" {
		t.Fatalf("item = %v", it)
	}
	if !bl(t, it, "needsReview") || !bl(t, it, "selfReturn") {
		t.Fatalf("bools = %v", it)
	}
	if got := s(t, it, "createdAt"); got != at.Format(time.RFC3339Nano) {
		t.Errorf("createdAt = %q", got)
	}
	for k, want := range map[string]string{
		"bigTotes": "2", "smallTotes": "3", "dollies": "4",
		"dropoffMiles": "3.3", "pickupMiles": "3.0", "tripMiles": "6.4",
	} {
		if got := s(t, it, k); got != want {
			t.Errorf("%s = %q, want %q", k, got, want)
		}
	}
	var got []string
	for k := range it {
		got = append(got, k)
	}
	sort.Strings(got)
	if g, want := strings.Join(got, " "), "bigTotes createdAt deleteAfter dollies dropoffMiles id kind needsReview pickupMiles plan selfPickup selfReturn smallTotes tripMiles"; g != want {
		t.Errorf("attributes = %s, want %s", g, want)
	}
	for _, k := range []string{"dropoffLat", "dropoffLng", "pickupLat", "pickupLng"} {
		if _, ok := it[k]; ok {
			t.Errorf("item has coordinate attribute %s", k)
		}
	}
}

func TestRecordPartyItemShape(t *testing.T) {
	fc := &fakeClient{}
	at := time.Date(2026, 12, 5, 15, 0, 0, 0, time.UTC)
	pickup := 5.2
	err := newTestAWS(fc).Record(context.Background(), Entry{
		Product:      "party",
		Items:        map[string]int{"chairs": 24, "tables6": 4, "coolers": 1},
		DropoffMiles: 5.2,
		PickupMiles:  &pickup,
		TripMiles:    10.4,
		Plan:         "party-weekend",
		Time:         at,
	})
	if err != nil {
		t.Fatal(err)
	}
	it := fc.in.Item
	for k, want := range map[string]string{
		"product": "party", "plan": "party-weekend",
		"chairs": "24", "tables6": "4", "coolers": "1",
	} {
		if got := s(t, it, k); got != want {
			t.Errorf("%s = %q, want %q", k, got, want)
		}
	}
}

func TestRecordTTL(t *testing.T) {
	fc := &fakeClient{}
	at := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	if err := newTestAWS(fc).Record(context.Background(), Entry{Time: at}); err != nil {
		t.Fatal(err)
	}
	ttl, err := strconv.ParseInt(s(t, fc.in.Item, "deleteAfter"), 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	if got := time.Unix(ttl, 0).Sub(at); got < 399*24*time.Hour || got > 401*24*time.Hour {
		t.Fatalf("deleteAfter is %v ahead, want about 400 days", got)
	}
}

func TestRecordSource(t *testing.T) {
	fc := &fakeClient{}
	src := attribution.Source{UTMSource: "flyer", Referrer: "example.org"}
	if err := newTestAWS(fc).Record(context.Background(), Entry{Source: src, Time: time.Now()}); err != nil {
		t.Fatal(err)
	}
	m, ok := fc.in.Item["source"].(*types.AttributeValueMemberM)
	if !ok || len(m.Value) != 2 || s(t, m.Value, "utmSource") != "flyer" || s(t, m.Value, "referrer") != "example.org" {
		t.Fatalf("source = %v", fc.in.Item["source"])
	}
	fc = &fakeClient{}
	if err := newTestAWS(fc).Record(context.Background(), Entry{Time: time.Now()}); err != nil {
		t.Fatal(err)
	}
	if _, ok := fc.in.Item["source"]; ok {
		t.Error("empty source stored")
	}
}

func TestRecordOmitsPickupWhenNil(t *testing.T) {
	fc := &fakeClient{}
	if err := newTestAWS(fc).Record(context.Background(), Entry{SelfReturn: true, Time: time.Now()}); err != nil {
		t.Fatal(err)
	}
	if _, ok := fc.in.Item["pickupMiles"]; ok {
		t.Fatal("pickupMiles set without a pickup")
	}
}

func TestRecordOmitsDropoffForSelfPickup(t *testing.T) {
	fc := &fakeClient{}
	if err := newTestAWS(fc).Record(context.Background(), Entry{SelfPickup: true, Time: time.Now()}); err != nil {
		t.Fatal(err)
	}
	if _, ok := fc.in.Item["dropoffMiles"]; ok {
		t.Fatal("dropoffMiles set for a self-pickup quote")
	}
	if !bl(t, fc.in.Item, "selfPickup") {
		t.Fatal("selfPickup not recorded")
	}
}

func TestRecordClientErrorPropagates(t *testing.T) {
	want := errors.New("boom")
	if err := newTestAWS(&fakeClient{err: want}).Record(context.Background(), Entry{Time: time.Now()}); !errors.Is(err, want) {
		t.Fatalf("err = %v", err)
	}
}

func TestRecordRandErrorSkipsPut(t *testing.T) {
	want := errors.New("no entropy")
	fc := &fakeClient{}
	a := newTestAWS(fc)
	a.randRead = func([]byte) (int, error) { return 0, want }
	if err := a.Record(context.Background(), Entry{Time: time.Now()}); !errors.Is(err, want) {
		t.Fatalf("err = %v", err)
	}
	if fc.in != nil {
		t.Fatal("PutItem called after rand failure")
	}
}
