package bookings

import (
	"context"
	"errors"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"

	"github.com/luke-king-0/ReadyBorrow/api/internal/attribution"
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
		Dropoff:      Address{PlaceID: "p1", Label: "1 Main St", Lat: 39.03, Lng: -84.22},
		TermsVersion: "2026-11-29.draft", AgreedAt: "2026-12-01T09:29:00Z",
		Source: attribution.Source{UTMSource: "flyer", Referrer: "example.org"},
		Pickup: &Address{PlaceID: "p2", Label: "2 Oak Ave", Lat: 39.04, Lng: -84.23},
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
	id, err := s.Create(ctx, want, "")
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
	sr.HoldID = "11111111111111111111111111111111"
	sr.SelfReturn, sr.Pickup = true, nil
	id2, _ := s.Create(ctx, sr, "")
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

	if err := s.SetSession(ctx, id, "cs_1", "https://pay.example/1"); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Get(ctx, id); got.SessionID != "cs_1" || got.CheckoutURL != "https://pay.example/1" || got.Status != StatusFailed {
		t.Errorf("after session = %+v", got)
	}
	// An empty URL leaves the saved one alone.
	if err := s.SetSession(ctx, id, "cs_1", ""); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Get(ctx, id); got.CheckoutURL != "https://pay.example/1" {
		t.Errorf("url after empty set = %q", got.CheckoutURL)
	}
	if err := s.SetSession(ctx, "ffffffffffffffffffffffffffffffff", "cs_2", ""); !errors.Is(err, ErrNotFound) {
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

	if has, err := s.HasEvent(ctx, "evt_1"); err != nil || has {
		t.Fatalf("has before mark = %v %v", has, err)
	}
	first, err := s.MarkEvent(ctx, "evt_1")
	if err != nil || !first {
		t.Fatalf("first mark = %v %v", first, err)
	}
	if first, err = s.MarkEvent(ctx, "evt_1"); err != nil || first {
		t.Fatalf("duplicate mark = %v %v", first, err)
	}
	if has, err := s.HasEvent(ctx, "evt_1"); err != nil || !has {
		t.Fatalf("has after mark = %v %v", has, err)
	}

	// One live booking per hold: the claim is held by the first booking, and only a replacement of that very
	// booking may take it over.
	if owner, err := s.HoldOwner(ctx, want.HoldID); err != nil || owner != id {
		t.Fatalf("owner = %q %v, want %q", owner, err, id)
	}
	if _, err := s.HoldOwner(ctx, "22222222222222222222222222222222"); !errors.Is(err, ErrNotFound) {
		t.Errorf("unclaimed owner = %v", err)
	}
	if _, err := s.Create(ctx, want, ""); !errors.Is(err, ErrHoldClaimed) {
		t.Errorf("second create = %v", err)
	}
	if _, err := s.Create(ctx, want, id2); !errors.Is(err, ErrHoldClaimed) {
		t.Errorf("create replacing the wrong booking = %v", err)
	}
	id3, err := s.Create(ctx, want, id)
	if err != nil {
		t.Fatalf("takeover = %v", err)
	}
	if owner, _ := s.HoldOwner(ctx, want.HoldID); owner != id3 {
		t.Errorf("owner after takeover = %q, want %q", owner, id3)
	}
	if _, err := s.Create(ctx, want, id); !errors.Is(err, ErrHoldClaimed) {
		t.Errorf("create replacing a replaced booking = %v", err)
	}
}

func TestMemory(t *testing.T) { testStore(t, func(*testing.T) Store { return NewMemory() }) }

// fakeDDB is a tiny single-table DynamoDB that evaluates only the conditions the store uses.
type fakeDDB struct {
	items map[string]map[string]types.AttributeValue
	puts  []*dynamodb.PutItemInput
	ups   []*dynamodb.UpdateItemInput
	gets  []*dynamodb.GetItemInput
	txs   []*dynamodb.TransactWriteItemsInput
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
	case "SET sessionId = :s", "SET sessionId = :s, checkoutUrl = :u":
		it["sessionId"] = in.ExpressionAttributeValues[":s"]
		if u, ok := in.ExpressionAttributeValues[":u"]; ok {
			it["checkoutUrl"] = u
		}
	case "SET cardSaved = :t":
		it["cardSaved"] = in.ExpressionAttributeValues[":t"]
	}
	return &dynamodb.UpdateItemOutput{}, nil
}

// TransactWriteItems applies Put items all or nothing, with the two conditions Create uses.
func (f *fakeDDB) TransactWriteItems(_ context.Context, in *dynamodb.TransactWriteItemsInput, _ ...func(*dynamodb.Options)) (*dynamodb.TransactWriteItemsOutput, error) {
	f.txs = append(f.txs, in)
	if f.items == nil {
		f.items = map[string]map[string]types.AttributeValue{}
	}
	reasons := make([]types.CancellationReason, len(in.TransactItems))
	failed := false
	for i, it := range in.TransactItems {
		reasons[i] = types.CancellationReason{Code: ptr("None")}
		cur, exists := f.items[f.k(it.Put.Item)]
		ok := !exists
		if prev, has := it.Put.ExpressionAttributeValues[":prev"]; has && exists {
			ok = cur["bookingId"].(*types.AttributeValueMemberS).Value == prev.(*types.AttributeValueMemberS).Value
		}
		if !ok {
			reasons[i].Code = ptr("ConditionalCheckFailed")
			failed = true
		}
	}
	if failed {
		return nil, &types.TransactionCanceledException{CancellationReasons: reasons}
	}
	for _, it := range in.TransactItems {
		f.items[f.k(it.Put.Item)] = it.Put.Item
	}
	return &dynamodb.TransactWriteItemsOutput{}, nil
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
	const want = "abababababababababababababababab"
	id, err := a.Create(ctx, sample(), "")
	if err != nil {
		t.Fatal(err)
	}
	if id != want {
		t.Fatalf("id = %q", id)
	}
	if len(f.txs) != 1 || len(f.txs[0].TransactItems) != 2 {
		t.Fatalf("transactions = %+v", f.txs)
	}
	p := f.txs[0].TransactItems[0].Put
	if *p.TableName != "tbl" || *p.ConditionExpression != "attribute_not_exists(pk)" {
		t.Errorf("put = %v %v", *p.TableName, *p.ConditionExpression)
	}
	claim := f.txs[0].TransactItems[1].Put
	if *claim.ConditionExpression != "attribute_not_exists(pk)" || claim.Item["pk"].(*types.AttributeValueMemberS).Value != "HOLDBOOKING#"+sample().HoldID ||
		claim.Item["sk"].(*types.AttributeValueMemberS).Value != "HOLDBOOKING" || claim.Item["bookingId"].(*types.AttributeValueMemberS).Value != want {
		t.Errorf("claim = %+v", claim)
	}
	if n := claim.Item["ttl"].(*types.AttributeValueMemberN).Value; n != strconv.FormatInt(time.Date(2026, 12, 2, 9, 30, 0, 0, time.UTC).Unix(), 10) {
		t.Errorf("claim ttl = %s", n)
	}
	a.randRead = func(b []byte) (int, error) {
		for i := range b {
			b[i] = 0xcd
		}
		return len(b), nil
	}
	if _, err := a.Create(ctx, sample(), want); err != nil {
		t.Fatal(err)
	}
	if c := f.txs[1].TransactItems[1].Put; *c.ConditionExpression != "attribute_not_exists(pk) OR bookingId = :prev" {
		t.Errorf("takeover condition = %q", *c.ConditionExpression)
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

func TestTermsAndSourceRoundTrip(t *testing.T) {
	for name, s := range map[string]Store{"memory": NewMemory(), "aws": newAWS(&fakeDDB{}, "tbl")} {
		t.Run(name, func(t *testing.T) {
			id, err := s.Create(ctx, sample(), "")
			if err != nil {
				t.Fatal(err)
			}
			got, err := s.Get(ctx, id)
			if err != nil {
				t.Fatal(err)
			}
			if got.TermsVersion != "2026-11-29.draft" || got.AgreedAt != "2026-12-01T09:29:00Z" || got.Source != sample().Source {
				t.Errorf("terms/source = %q %q %+v", got.TermsVersion, got.AgreedAt, got.Source)
			}
		})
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
}

func TestAWSErrors(t *testing.T) {
	boom := errors.New("boom")
	a := newAWS(errClient{boom}, "tbl")
	if _, err := a.Create(ctx, sample(), ""); !errors.Is(err, boom) {
		t.Errorf("create = %v", err)
	}
	if _, err := a.Get(ctx, "x"); !errors.Is(err, boom) {
		t.Errorf("get = %v", err)
	}
	if err := a.SetStatus(ctx, "x", "a", "b"); !errors.Is(err, boom) {
		t.Errorf("set status = %v", err)
	}
	if err := a.SetSession(ctx, "x", "s", ""); !errors.Is(err, boom) {
		t.Errorf("set session = %v", err)
	}
	if err := a.MarkCardSaved(ctx, "x"); !errors.Is(err, boom) {
		t.Errorf("mark card saved = %v", err)
	}
	if _, err := a.MarkEvent(ctx, "e"); !errors.Is(err, boom) {
		t.Errorf("mark event = %v", err)
	}
	if _, err := a.HasEvent(ctx, "e"); !errors.Is(err, boom) {
		t.Errorf("has event = %v", err)
	}
	if _, err := a.HoldOwner(ctx, "h"); !errors.Is(err, boom) {
		t.Errorf("hold owner = %v", err)
	}
	rerr := errors.New("rand")
	a = newAWS(&fakeDDB{}, "tbl")
	a.randRead = func([]byte) (int, error) { return 0, rerr }
	if _, err := a.Create(ctx, sample(), ""); !errors.Is(err, rerr) {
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

func (e errClient) TransactWriteItems(context.Context, *dynamodb.TransactWriteItemsInput, ...func(*dynamodb.Options)) (*dynamodb.TransactWriteItemsOutput, error) {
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

func TestSelfPickupRoundTripAndLegacy(t *testing.T) {
	for name, s := range map[string]Store{"memory": NewMemory(), "aws": newAWS(&fakeDDB{}, "tbl")} {
		t.Run(name, func(t *testing.T) {
			b := sample()
			b.SelfPickup, b.Trip.SelfPickup, b.Handoff, b.Dropoff = true, true, &Handoff{Label: "Spot", Address: "1 Spot St", Instructions: "Text on arrival"}, Address{}
			id, err := s.Create(ctx, b, "")
			if err != nil {
				t.Fatal(err)
			}
			got, err := s.Get(ctx, id)
			if err != nil {
				t.Fatal(err)
			}
			if !got.Trip.SelfPickup || !got.SelfPickup || got.Handoff == nil || *got.Handoff != *b.Handoff || got.Dropoff != (Address{}) {
				t.Errorf("self-pickup booking = %+v handoff %+v", got, got.Handoff)
			}
			// A booking without the field reads as a doorstep booking.
			old := sample()
			old.HoldID = "fedcba9876543210fedcba9876543210"
			id, _ = s.Create(ctx, old, "")
			got, _ = s.Get(ctx, id)
			if got.SelfPickup || got.Trip.SelfPickup || got.Handoff != nil || got.Dropoff.PlaceID != "p1" {
				t.Errorf("legacy booking = %+v", got)
			}
		})
	}
}

func TestAWSSelfPickupStoresNoDropoff(t *testing.T) {
	f := &fakeDDB{}
	b := sample()
	b.SelfPickup, b.Handoff, b.Dropoff = true, &Handoff{Label: "Spot"}, Address{}
	if _, err := newTestAWS(f).Create(ctx, b, ""); err != nil {
		t.Fatal(err)
	}
	item := f.txs[0].TransactItems[0].Put.Item
	if _, ok := item["dropoff"]; ok {
		t.Error("dropoff stored for a self-pickup booking")
	}
	if v, _ := item["selfPickup"].(*types.AttributeValueMemberBOOL); v == nil || !v.Value {
		t.Error("selfPickup flag not stored")
	}
	// A doorstep booking stores neither new attribute.
	f = &fakeDDB{}
	_, _ = newTestAWS(f).Create(ctx, sample(), "")
	item = f.txs[0].TransactItems[0].Put.Item
	if _, ok := item["selfPickup"]; ok {
		t.Error("selfPickup stored for a doorstep booking")
	}
	if _, ok := item["handoff"]; ok {
		t.Error("handoff stored for a doorstep booking")
	}
}

func TestDecodeCorruptHandoff(t *testing.T) {
	f := &fakeDDB{}
	b := sample()
	b.SelfPickup, b.Handoff, b.Dropoff = true, &Handoff{Label: "Spot"}, Address{}
	if _, err := newTestAWS(f).Create(ctx, b, ""); err != nil {
		t.Fatal(err)
	}
	item := f.txs[0].TransactItems[0].Put.Item
	item["handoff"] = &types.AttributeValueMemberS{Value: "{not json"}
	_, err := decode(item)
	if err == nil || !strings.HasPrefix(err.Error(), "handoff:") {
		t.Errorf("err = %v", err)
	}
}
