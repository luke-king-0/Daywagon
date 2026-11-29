package demand

import (
	"context"
	"errors"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"

	"github.com/luke-king-0/ReadyBorrow/api/internal/pricing"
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

func TestRecordItemShape(t *testing.T) {
	fc := &fakeClient{}
	// 2026-12-01 03:00 UTC is still November in New York.
	at := time.Date(2026, 12, 1, 3, 0, 0, 123, time.UTC)
	err := newTestAWS(fc).Record(context.Background(), Entry{
		Dropoff:      pricing.Point{Lat: 39.03649, Lng: -84.23551},
		Pickup:       &pricing.Point{Lat: 39.07749, Lng: -84.17751},
		TripMiles:    6.349,
		Plan:         "2w",
		BigTotePacks: 2,
		Time:         at,
	})
	if err != nil {
		t.Fatal(err)
	}
	if *fc.in.TableName != "tbl" {
		t.Fatalf("table = %q", *fc.in.TableName)
	}
	it := fc.in.Item
	if got := s(t, it, "pk"); got != "DEMAND#2026-11" {
		t.Fatalf("pk = %q", got)
	}
	if got, want := s(t, it, "sk"), at.Format(time.RFC3339Nano)+"#deadbeef"; got != want {
		t.Fatalf("sk = %q, want %q", got, want)
	}
	if s(t, it, "type") != "demand" || s(t, it, "plan") != "2w" || s(t, it, "bigTotes") != "2" {
		t.Fatalf("item = %v", it)
	}
	for k, want := range map[string]string{
		"dropoffLat": "39.04", "dropoffLng": "-84.24", "pickupLat": "39.08", "pickupLng": "-84.18", "tripMiles": "6.3",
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
	ttl, err := strconv.ParseInt(s(t, fc.in.Item, "ttl"), 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	if got := time.Unix(ttl, 0).Sub(at); got < 399*24*time.Hour || got > 401*24*time.Hour {
		t.Fatalf("ttl is %v ahead, want about 400 days", got)
	}
}

func TestRecordLeaksNoPrecision(t *testing.T) {
	fc := &fakeClient{}
	e := Entry{
		Dropoff:   pricing.Point{Lat: 39.036491234, Lng: -84.235512345},
		Pickup:    &pricing.Point{Lat: 39.077491234, Lng: -84.177512345},
		TripMiles: 6.3491234,
		Time:      time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC),
	}
	if err := newTestAWS(fc).Record(context.Background(), e); err != nil {
		t.Fatal(err)
	}
	long := regexp.MustCompile(`\d+\.\d{3,}`)
	for k, v := range fc.in.Item {
		var val string
		switch v := v.(type) {
		case *types.AttributeValueMemberS:
			val = v.Value
		case *types.AttributeValueMemberN:
			val = v.Value
		}
		if long.MatchString(val) || strings.Contains(val, "036491") || strings.Contains(val, "235512") {
			t.Errorf("attribute %s = %q has extra precision", k, val)
		}
	}
	if _, ok := fc.in.Item["address"]; ok {
		t.Error("item has an address attribute")
	}
}

func TestRecordOmitsPickupWhenNil(t *testing.T) {
	fc := &fakeClient{}
	if err := newTestAWS(fc).Record(context.Background(), Entry{SelfReturn: true, Time: time.Now()}); err != nil {
		t.Fatal(err)
	}
	if _, ok := fc.in.Item["pickupLat"]; ok {
		t.Fatal("pickupLat set without a pickup")
	}
}

func TestRecordClientErrorPropagates(t *testing.T) {
	want := errors.New("boom")
	if err := newTestAWS(&fakeClient{err: want}).Record(context.Background(), Entry{Time: time.Now()}); !errors.Is(err, want) {
		t.Fatalf("err = %v", err)
	}
}
