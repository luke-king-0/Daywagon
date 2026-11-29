package bookings

import (
	"context"
	"errors"
	"reflect"
	"strconv"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"

	"github.com/luke-king-0/ReadyBorrow/api/internal/pricing"
	"github.com/luke-king-0/ReadyBorrow/api/internal/stock"
)

var ctx = context.Background()

func sample() Booking {
	return Booking{
		Status: StatusPendingPayment,
		Mode:   ModePayment,
		HoldID: "0123456789abcdef0123456789abcdef",
		Trip:   stock.Trip{DropoffDate: "2026-12-05", DropoffWindow: "sat-am", PickupDate: "2026-12-12", PickupWindow: "sat-pm", Plan: "1w"},
		AddOns: pricing.AddOns{BigTotePacks: 1},
		Contact: Contact{
			Name: "Pat Doe", Phone: "5135550100", Email: "pat@example.com", Notes: "Gate code 1",
		},
		Dropoff: Address{PlaceID: "p1", Label: "1 Main St", Lat: 39.03, Lng: -84.22},
		Pickup:  &Address{PlaceID: "p2", Label: "2 Oak Ave", Lat: 39.04, Lng: -84.23},
		Quote: pricing.Result{
			Lines:        []pricing.Line{{Code: "kit", Label: "Starter kit", AmountCents: 9900}},
			TotalCents:   9900,
			DepositCents: 2500, PricingVersion: "v1",
		},
	}
}

type storeFactory func(t *testing.T) Store

func testStore(t *testing.T, mk storeFactory) {
	s := mk(t)
	want := sample()
	id, err := s.Create(ctx, want)
	if err != nil {
		t.Fatal(err)
	}
	if !ValidID(id) {
		t.Fatalf("id %q has the wrong shape", id)
	}
	got, err := s.Get(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if got.CreatedAt == "" || got.ID != id {
		t.Errorf("id/createdAt = %q / %q", got.ID, got.CreatedAt)
	}
	got.ID, got.CreatedAt = "", ""
	if !reflect.DeepEqual(got, want) {
		t.Errorf("round trip:\n got %+v\nwant %+v", got, want)
	}

	// A self-return booking has no pickup.
	sr := sample()
	sr.SelfReturn, sr.Pickup = true, nil
	id2, _ := s.Create(ctx, sr)
	if got, _ := s.Get(ctx, id2); got.Pickup != nil || !got.SelfReturn {
		t.Errorf("self return = %+v", got)
	}
	if id2 == id {
		t.Error("ids repeat")
	}

	if _, err := s.Get(ctx, "ffffffffffffffffffffffffffffffff"); !errors.Is(err, ErrNotFound) {
		t.Errorf("unknown get = %v", err)
	}

	if err := s.SetStatus(ctx, id, StatusConfirmed, StatusExpired); !errors.Is(err, ErrWrongStatus) {
		t.Errorf("wrong from = %v", err)
	}
	if err := s.SetStatus(ctx, id, StatusPendingPayment, StatusFailed); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Get(ctx, id); got.Status != StatusFailed {
		t.Errorf("status = %q", got.Status)
	}
	if err := s.SetStatus(ctx, "ffffffffffffffffffffffffffffffff", StatusPendingPayment, StatusFailed); !errors.Is(err, ErrWrongStatus) {
		t.Errorf("unknown set status = %v", err)
	}

	if err := s.SetSession(ctx, id, "cs_1"); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Get(ctx, id); got.SessionID != "cs_1" || got.Status != StatusFailed {
		t.Errorf("after session = %+v", got)
	}
	if err := s.SetSession(ctx, "ffffffffffffffffffffffffffffffff", "cs_2"); !errors.Is(err, ErrNotFound) {
		t.Errorf("unknown session = %v", err)
	}

	if got, _ := s.Get(ctx, id2); got.CardSaved {
		t.Error("cardSaved set before marking")
	}
	for range 2 { // idempotent
		if err := s.MarkCardSaved(ctx, id2); err != nil {
			t.Fatal(err)
		}
	}
	if got, _ := s.Get(ctx, id2); !got.CardSaved {
		t.Error("cardSaved not set")
	}
	if err := s.MarkCardSaved(ctx, "ffffffffffffffffffffffffffffffff"); !errors.Is(err, ErrNotFound) {
		t.Errorf("unknown card saved = %v", err)
	}

	first, err := s.MarkEvent(ctx, "evt_1")
	if err != nil || !first {
		t.Fatalf("first mark = %v %v", first, err)
	}
	if first, err = s.MarkEvent(ctx, "evt_1"); err != nil || first {
		t.Fatalf("duplicate mark = %v %v", first, err)
	}
	if err := s.UnmarkEvent(ctx, "evt_1"); err != nil {
		t.Fatal(err)
	}
	if err := s.UnmarkEvent(ctx, "evt_never"); err != nil {
		t.Fatal(err)
	}
	if first, err = s.MarkEvent(ctx, "evt_1"); err != nil || !first {
		t.Fatalf("mark after unmark = %v %v", first, err)
	}
}

func TestMemory(t *testing.T) { testStore(t, func(*testing.T) Store { return NewMemory() }) }

// fakeDDB is a tiny single-table DynamoDB that evaluates only the conditions the store uses.
type fakeDDB struct {
	items map[string]map[string]types.AttributeValue
	puts  []*dynamodb.PutItemInput
	ups   []*dynamodb.UpdateItemInput
	gets  []*dynamodb.GetItemInput
	dels  []*dynamodb.DeleteItemInput
}

func (f *fakeDDB) k(key map[string]types.AttributeValue) string {
	return key["pk"].(*types.AttributeValueMemberS).Value + "|" + key["sk"].(*types.AttributeValueMemberS).Value
}

func (f *fakeDDB) PutItem(_ context.Context, in *dynamodb.PutItemInput, _ ...func(*dynamodb.Options)) (*dynamodb.PutItemOutput, error) {
	f.puts = append(f.puts, in)
	if f.items == nil {
		f.items = map[string]map[string]types.AttributeValue{}
	}
	k := f.k(in.Item)
	if _, ok := f.items[k]; ok {
		return nil, &types.ConditionalCheckFailedException{}
	}
	f.items[k] = in.Item
	return &dynamodb.PutItemOutput{}, nil
}

func (f *fakeDDB) GetItem(_ context.Context, in *dynamodb.GetItemInput, _ ...func(*dynamodb.Options)) (*dynamodb.GetItemOutput, error) {
	f.gets = append(f.gets, in)
	return &dynamodb.GetItemOutput{Item: f.items[f.k(in.Key)]}, nil
}

func (f *fakeDDB) UpdateItem(_ context.Context, in *dynamodb.UpdateItemInput, _ ...func(*dynamodb.Options)) (*dynamodb.UpdateItemOutput, error) {
	f.ups = append(f.ups, in)
	it, ok := f.items[f.k(in.Key)]
	if !ok {
		return nil, &types.ConditionalCheckFailedException{}
	}
	switch *in.UpdateExpression {
	case "SET #s = :to":
		if it["status"].(*types.AttributeValueMemberS).Value != in.ExpressionAttributeValues[":from"].(*types.AttributeValueMemberS).Value {
			return nil, &types.ConditionalCheckFailedException{}
		}
		it["status"] = in.ExpressionAttributeValues[":to"]
	case "SET sessionId = :s":
		it["sessionId"] = in.ExpressionAttributeValues[":s"]
	case "SET cardSaved = :t":
		it["cardSaved"] = in.ExpressionAttributeValues[":t"]
	}
	return &dynamodb.UpdateItemOutput{}, nil
}

func (f *fakeDDB) DeleteItem(_ context.Context, in *dynamodb.DeleteItemInput, _ ...func(*dynamodb.Options)) (*dynamodb.DeleteItemOutput, error) {
	f.dels = append(f.dels, in)
	delete(f.items, f.k(in.Key))
	return &dynamodb.DeleteItemOutput{}, nil
}

func newTestAWS(f *fakeDDB) *AWS {
	a := newAWS(f, "tbl")
	a.now = func() time.Time { return time.Date(2026, 12, 1, 9, 30, 0, 0, time.UTC) }
	a.randRead = func(b []byte) (int, error) {
		for i := range b {
			b[i] = 0xab
		}
		return len(b), nil
	}
	return a
}

func TestAWS(t *testing.T) {
	testStore(t, func(*testing.T) Store {
		a := newAWS(&fakeDDB{}, "tbl")
		return a
	})
}

func TestAWSShape(t *testing.T) {
	f := &fakeDDB{}
	a := newTestAWS(f)
	id, err := a.Create(ctx, sample())
	if err != nil {
		t.Fatal(err)
	}
	const want = "abababababababababababababababab"
	if id != want {
		t.Fatalf("id = %q", id)
	}
	p := f.puts[0]
	if *p.TableName != "tbl" || *p.ConditionExpression != "attribute_not_exists(pk)" {
		t.Errorf("put = %v %v", *p.TableName, *p.ConditionExpression)
	}
	for k, v := range map[string]string{"pk": "BOOKING#" + want, "sk": "BOOKING", "status": "pending_payment", "mode": "payment", "createdAt": "2026-12-01T09:30:00Z"} {
		if got := p.Item[k].(*types.AttributeValueMemberS).Value; got != v {
			t.Errorf("%s = %q, want %q", k, got, v)
		}
	}
	if n := p.Item["depositCents"].(*types.AttributeValueMemberN).Value; n != "2500" {
		t.Errorf("depositCents = %s", n)
	}
	if _, err := a.Get(ctx, id); err != nil {
		t.Fatal(err)
	}
	if !*f.gets[0].ConsistentRead || f.gets[0].Key["pk"].(*types.AttributeValueMemberS).Value != "BOOKING#"+want {
		t.Errorf("get = %+v", f.gets[0])
	}
	if err := a.SetStatus(ctx, id, StatusPendingPayment, StatusConfirmed); err != nil {
		t.Fatal(err)
	}
	u := f.ups[0]
	if *u.ConditionExpression != "#s = :from" || u.ExpressionAttributeNames["#s"] != "status" {
		t.Errorf("update = %q %v", *u.ConditionExpression, u.ExpressionAttributeNames)
	}
}

func TestAWSEventShape(t *testing.T) {
	f := &fakeDDB{}
	a := newTestAWS(f)
	if _, err := a.MarkEvent(ctx, "evt_9"); err != nil {
		t.Fatal(err)
	}
	p := f.puts[0]
	if *p.ConditionExpression != "attribute_not_exists(pk)" || p.Item["pk"].(*types.AttributeValueMemberS).Value != "EVENT#evt_9" ||
		p.Item["sk"].(*types.AttributeValueMemberS).Value != "EVENT" {
		t.Errorf("put = %+v", p)
	}
	want := time.Date(2026, 12, 1, 9, 30, 0, 0, time.UTC).Add(30 * 24 * time.Hour).Unix()
	if got := p.Item["ttl"].(*types.AttributeValueMemberN).Value; got != strconv.FormatInt(want, 10) {
		t.Errorf("ttl = %s, want %d", got, want)
	}
	if err := a.UnmarkEvent(ctx, "evt_9"); err != nil {
		t.Fatal(err)
	}
	if k := f.dels[0].Key; k["pk"].(*types.AttributeValueMemberS).Value != "EVENT#evt_9" || k["sk"].(*types.AttributeValueMemberS).Value != "EVENT" {
		t.Errorf("delete key = %v", k)
	}
}

func TestAWSErrors(t *testing.T) {
	boom := errors.New("boom")
	a := newAWS(errClient{boom}, "tbl")
	if _, err := a.Create(ctx, sample()); !errors.Is(err, boom) {
		t.Errorf("create = %v", err)
	}
	if _, err := a.Get(ctx, "x"); !errors.Is(err, boom) {
		t.Errorf("get = %v", err)
	}
	if err := a.SetStatus(ctx, "x", "a", "b"); !errors.Is(err, boom) {
		t.Errorf("set status = %v", err)
	}
	if err := a.SetSession(ctx, "x", "s"); !errors.Is(err, boom) {
		t.Errorf("set session = %v", err)
	}
	if err := a.MarkCardSaved(ctx, "x"); !errors.Is(err, boom) {
		t.Errorf("mark card saved = %v", err)
	}
	if _, err := a.MarkEvent(ctx, "e"); !errors.Is(err, boom) {
		t.Errorf("mark event = %v", err)
	}
	if err := a.UnmarkEvent(ctx, "e"); !errors.Is(err, boom) {
		t.Errorf("unmark event = %v", err)
	}
	rerr := errors.New("rand")
	a = newAWS(&fakeDDB{}, "tbl")
	a.randRead = func([]byte) (int, error) { return 0, rerr }
	if _, err := a.Create(ctx, sample()); !errors.Is(err, rerr) {
		t.Errorf("rand = %v", err)
	}
	// A malformed item is an error, not a zero booking.
	f := &fakeDDB{items: map[string]map[string]types.AttributeValue{
		"BOOKING#x|BOOKING": {"pk": str("BOOKING#x"), "sk": str("BOOKING")},
	}}
	if _, err := newAWS(f, "tbl").Get(ctx, "x"); err == nil || errors.Is(err, ErrNotFound) {
		t.Errorf("malformed = %v", err)
	}
}

type errClient struct{ err error }

func (e errClient) DeleteItem(context.Context, *dynamodb.DeleteItemInput, ...func(*dynamodb.Options)) (*dynamodb.DeleteItemOutput, error) {
	return nil, e.err
}

func (e errClient) PutItem(context.Context, *dynamodb.PutItemInput, ...func(*dynamodb.Options)) (*dynamodb.PutItemOutput, error) {
	return nil, e.err
}

func (e errClient) GetItem(context.Context, *dynamodb.GetItemInput, ...func(*dynamodb.Options)) (*dynamodb.GetItemOutput, error) {
	return nil, e.err
}

func (e errClient) UpdateItem(context.Context, *dynamodb.UpdateItemInput, ...func(*dynamodb.Options)) (*dynamodb.UpdateItemOutput, error) {
	return nil, e.err
}

func TestValidID(t *testing.T) {
	for id, want := range map[string]bool{"0123456789abcdef0123456789abcdef": true, "": false, "ABCDEF0123456789abcdef0123456789": false, "short": false} {
		if ValidID(id) != want {
			t.Errorf("ValidID(%q) = %v", id, !want)
		}
	}
}
