package bookings

import (
	"context"
	"errors"
	"maps"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"

	"github.com/luke-king-0/ReadyBorrow/api/internal/attribution"
	"github.com/luke-king-0/ReadyBorrow/api/internal/calendar"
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
	qrys  []*dynamodb.QueryInput
	ops   []string
	// pageSize makes Query and Scan return at most this many items per call; zero means no limit.
	pageSize int
	// afterScan runs after a Scan page is read, to change the table mid-run.
	afterScan func(f *fakeDDB)
	// beforeTx runs once at the start of the next TransactWriteItems, to change the table as a racing writer would.
	beforeTx func(f *fakeDDB)
	// txErrs fail the next TransactWriteItems calls, one error each, before anything is evaluated.
	txErrs []error
	// txErr fails every TransactWriteItems that has a ConditionCheck with this error.
	txErr error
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
	if _, ok := f.items[k]; ok && in.ConditionExpression != nil {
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
	if strings.Contains(*in.UpdateExpression, ":p_") {
		applyPaymentVals(it, in.ExpressionAttributeNames, in.ExpressionAttributeValues)
		return &dynamodb.UpdateItemOutput{}, nil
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

// applyPaymentVals stores the payment attributes an update sets: a value ":p_<attr>" is written to the attribute
// that "#p_<attr>" names.
func applyPaymentVals(it map[string]types.AttributeValue, names map[string]string, vals map[string]types.AttributeValue) {
	for v, av := range vals {
		if attr, ok := strings.CutPrefix(v, ":p_"); ok {
			it[names["#p_"+attr]] = av
		}
	}
}

// TransactWriteItems is all or nothing. It evaluates only the conditions the store uses: a Put's attribute_not_exists
// (and the hold claim's takeover by bookingId); on an Update the status (:from, :cur, :s or :confirmed/:awaiting),
// attribute_not_exists(refundId) and (manageTokenHash), the dates pinned by Apply and SetStatus (:xd, :xp) and by
// Reschedule (:od and the rest), and the item existing; a ConditionCheck's status and cardSaved. A Delete is
// unconditional. beforeTx and txErrs inject a racing writer or a failure. Every operation is recorded in ops.
func (f *fakeDDB) TransactWriteItems(_ context.Context, in *dynamodb.TransactWriteItemsInput, _ ...func(*dynamodb.Options)) (*dynamodb.TransactWriteItemsOutput, error) {
	if h := f.beforeTx; h != nil {
		f.beforeTx = nil
		h(f)
	}
	f.txs = append(f.txs, in)
	f.ops = append(f.ops, "TransactWriteItems")
	if len(f.txErrs) > 0 {
		err := f.txErrs[0]
		f.txErrs = f.txErrs[1:]
		return nil, err
	}
	if f.txErr != nil {
		for _, it := range in.TransactItems {
			if it.ConditionCheck != nil {
				return nil, f.txErr
			}
		}
	}
	if f.items == nil {
		f.items = map[string]map[string]types.AttributeValue{}
	}
	reasons := make([]types.CancellationReason, len(in.TransactItems))
	failed := false
	for i, it := range in.TransactItems {
		reasons[i] = types.CancellationReason{Code: ptr("None")}
		ok := true
		switch {
		case it.Put != nil:
			f.ops = append(f.ops, "tx:Put")
			cur, exists := f.items[f.k(it.Put.Item)]
			if it.Put.ConditionExpression != nil {
				ok = !exists
				if prev, has := it.Put.ExpressionAttributeValues[":prev"]; has && exists {
					ok = cur["bookingId"].(*types.AttributeValueMemberS).Value == prev.(*types.AttributeValueMemberS).Value
				}
			}
		case it.Update != nil:
			f.ops = append(f.ops, "tx:Update")
			cur, exists := f.items[f.k(it.Update.Key)]
			ok = exists
			if exists && it.Update.ConditionExpression != nil && strings.Contains(*it.Update.ConditionExpression, "attribute_not_exists(refundId)") {
				_, has := cur["refundId"]
				ok = !has
			}
			if exists && it.Update.ConditionExpression != nil && strings.Contains(*it.Update.ConditionExpression, "attribute_not_exists(manageTokenHash)") {
				_, has := cur["manageTokenHash"]
				ok = ok && !has
			}
			if want, has := it.Update.ExpressionAttributeValues[":xd"]; has && exists {
				// The dates the schedule writes were built from.
				ok = ok && cur["dropoffDate"].(*types.AttributeValueMemberS).Value == want.(*types.AttributeValueMemberS).Value &&
					cur["pickupDate"].(*types.AttributeValueMemberS).Value == it.Update.ExpressionAttributeValues[":xp"].(*types.AttributeValueMemberS).Value
			}
			if want, has := it.Update.ExpressionAttributeValues[":od"]; has && exists {
				// Reschedule: the status is one of two and the dates are the ones read.
				ev := it.Update.ExpressionAttributeValues
				st := cur["status"].(*types.AttributeValueMemberS).Value
				ok = (st == ev[":confirmed"].(*types.AttributeValueMemberS).Value || st == ev[":awaiting"].(*types.AttributeValueMemberS).Value) &&
					cur["dropoffDate"].(*types.AttributeValueMemberS).Value == want.(*types.AttributeValueMemberS).Value &&
					cur["dropoffWindow"].(*types.AttributeValueMemberS).Value == ev[":ow"].(*types.AttributeValueMemberS).Value &&
					cur["pickupDate"].(*types.AttributeValueMemberS).Value == ev[":op"].(*types.AttributeValueMemberS).Value &&
					cur["pickupWindow"].(*types.AttributeValueMemberS).Value == ev[":opw"].(*types.AttributeValueMemberS).Value
			}
			if exists {
				for _, name := range []string{":from", ":cur", ":s"} {
					if want, has := it.Update.ExpressionAttributeValues[name]; has {
						ok = ok && cur["status"].(*types.AttributeValueMemberS).Value == want.(*types.AttributeValueMemberS).Value
					}
				}
			}
		case it.Delete != nil:
			f.ops = append(f.ops, "tx:Delete")
		case it.ConditionCheck != nil:
			f.ops = append(f.ops, "tx:ConditionCheck")
			cc := it.ConditionCheck
			cur, exists := f.items[f.k(cc.Key)]
			ok = exists && cur["status"].(*types.AttributeValueMemberS).Value == cc.ExpressionAttributeValues[":s"].(*types.AttributeValueMemberS).Value
			if want, has := cc.ExpressionAttributeValues[":t"]; has {
				got, _ := cur["cardSaved"].(*types.AttributeValueMemberBOOL)
				ok = ok && got != nil && got.Value == want.(*types.AttributeValueMemberBOOL).Value
			}
		default:
			f.ops = append(f.ops, "tx:other")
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
		switch {
		case it.Put != nil:
			f.items[f.k(it.Put.Item)] = it.Put.Item
		case it.Update != nil:
			cur := f.items[f.k(it.Update.Key)]
			vals := it.Update.ExpressionAttributeValues
			if *it.Update.UpdateExpression == "SET manageIssuedAt = :mia" {
				cur["manageIssuedAt"] = vals[":mia"]
				continue
			}
			if strings.HasPrefix(*it.Update.UpdateExpression, "SET dropoffDate = :nd") {
				cur["dropoffDate"], cur["dropoffWindow"] = vals[":nd"], vals[":nw"]
				cur["pickupDate"], cur["pickupWindow"] = vals[":np"], vals[":npw"]
				hist, _ := cur["history"].(*types.AttributeValueMemberL)
				var l []types.AttributeValue
				if hist != nil {
					l = hist.Value
				}
				cur["history"] = &types.AttributeValueMemberL{Value: append(append([]types.AttributeValue(nil), l...), vals[":entry"].(*types.AttributeValueMemberL).Value...)}
				continue
			}
			if *it.Update.UpdateExpression == "SET #ttl = :ttl" {
				cur["ttl"] = vals[":ttl"]
				continue
			}
			if h, has := vals[":mth"]; has {
				cur["manageTokenHash"] = h
			}
			expr := strings.TrimSuffix(*it.Update.UpdateExpression, ", manageTokenHash = :mth")
			if strings.HasPrefix(*it.Update.UpdateExpression, "SET #s = :to, #h = list_append") {
				cur["status"] = vals[":to"]
				hist, _ := cur["history"].(*types.AttributeValueMemberL)
				var l []types.AttributeValue
				if hist != nil {
					l = hist.Value
				}
				cur["history"] = &types.AttributeValueMemberL{Value: append(append([]types.AttributeValue(nil), l...), vals[":entry"].(*types.AttributeValueMemberL).Value...)}
				applyPaymentVals(cur, it.Update.ExpressionAttributeNames, vals)
				for attr, name := range map[string]string{"countsOut": ":co", "countsReturned": ":cr", "missingItems": ":mi"} {
					if v, ok := vals[name]; ok {
						cur[attr] = v
					}
				}
				continue
			}
			switch expr {
			case "SET #s = :to":
				cur["status"] = it.Update.ExpressionAttributeValues[":to"]
			case "SET cardSaved = :t":
				cur["cardSaved"] = it.Update.ExpressionAttributeValues[":t"]
			}
		case it.Delete != nil:
			delete(f.items, f.k(it.Delete.Key))
		}
	}
	return &dynamodb.TransactWriteItemsOutput{}, nil
}

// page sorts items by key, drops those up to the ExclusiveStartKey and cuts the rest to pageSize (0 means one page),
// returning the page and the LastEvaluatedKey when more remain, as DynamoDB paginates.
func (f *fakeDDB) page(items []map[string]types.AttributeValue, start map[string]types.AttributeValue) ([]map[string]types.AttributeValue, map[string]types.AttributeValue) {
	sort.Slice(items, func(i, j int) bool { return f.k(items[i]) < f.k(items[j]) })
	if len(start) > 0 {
		i := sort.Search(len(items), func(i int) bool { return f.k(items[i]) > f.k(start) })
		items = items[i:]
	}
	if f.pageSize > 0 && len(items) > f.pageSize {
		last := items[f.pageSize-1]
		return items[:f.pageSize], map[string]types.AttributeValue{"pk": last["pk"], "sk": last["sk"]}
	}
	return items, nil
}

// Query serves the schedule query: pk equal and sk BETWEEN :lo AND :hi, with pagination.
func (f *fakeDDB) Query(_ context.Context, in *dynamodb.QueryInput, _ ...func(*dynamodb.Options)) (*dynamodb.QueryOutput, error) {
	f.ops = append(f.ops, "Query")
	f.qrys = append(f.qrys, in)
	pk := in.ExpressionAttributeValues[":pk"].(*types.AttributeValueMemberS).Value
	lo := in.ExpressionAttributeValues[":lo"].(*types.AttributeValueMemberS).Value
	hi := in.ExpressionAttributeValues[":hi"].(*types.AttributeValueMemberS).Value
	var out []map[string]types.AttributeValue
	for _, it := range f.items {
		sk := it["sk"].(*types.AttributeValueMemberS).Value
		if it["pk"].(*types.AttributeValueMemberS).Value == pk && sk >= lo && sk <= hi {
			out = append(out, it)
		}
	}
	items, last := f.page(out, in.ExclusiveStartKey)
	return &dynamodb.QueryOutput{Items: items, LastEvaluatedKey: last}, nil
}

// Scan returns the booking items (pk starting BOOKING# with sk BOOKING, which is what the backfill's filter
// expresses; the filter text itself is not evaluated), as copies so a test can change the table afterwards, with
// pagination. afterScan runs after each page is read.
func (f *fakeDDB) Scan(_ context.Context, in *dynamodb.ScanInput, _ ...func(*dynamodb.Options)) (*dynamodb.ScanOutput, error) {
	f.ops = append(f.ops, "Scan")
	var all []map[string]types.AttributeValue
	for _, it := range f.items {
		if strings.HasPrefix(it["pk"].(*types.AttributeValueMemberS).Value, "BOOKING#") && it["sk"].(*types.AttributeValueMemberS).Value == "BOOKING" {
			all = append(all, it)
		}
	}
	items, last := f.page(all, in.ExclusiveStartKey)
	out := make([]map[string]types.AttributeValue, len(items))
	for i, it := range items {
		out[i] = maps.Clone(it)
	}
	if f.afterScan != nil {
		f.afterScan(f)
	}
	return &dynamodb.ScanOutput{Items: out, LastEvaluatedKey: last}, nil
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
	for k, want := range map[string]string{"recordType": "bookingHoldClaim", "holdId": sample().HoldID} {
		if got, ok := claim.Item[k].(*types.AttributeValueMemberS); !ok || got.Value != want {
			t.Errorf("%s = %v, want %s", k, claim.Item[k], want)
		}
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
	for k, v := range map[string]string{
		"pk": "BOOKING#" + want, "sk": "BOOKING", "recordType": "booking", "bookingId": want,
		"status": "pending_payment", "mode": "payment", "createdAt": "2026-12-01T09:30:00Z",
	} {
		if got, ok := p.Item[k].(*types.AttributeValueMemberS); !ok || got.Value != v {
			t.Errorf("%s = %v, want %q", k, p.Item[k], v)
		}
	}
	if n := p.Item["depositCents"].(*types.AttributeValueMemberN).Value; n != "2500" {
		t.Errorf("depositCents = %s", n)
	}
	delete(p.Item, "recordType")
	delete(p.Item, "bookingId")
	if b, err := a.Get(ctx, id); err != nil || b.ID != id {
		t.Fatalf("read legacy booking: id = %q, err = %v", b.ID, err)
	}
	if !*f.gets[0].ConsistentRead || f.gets[0].Key["pk"].(*types.AttributeValueMemberS).Value != "BOOKING#"+want {
		t.Errorf("get = %+v", f.gets[0])
	}
	if err := a.SetStatus(ctx, id, StatusPendingPayment, StatusConfirmed); err != nil {
		t.Fatal(err)
	}
	// Becoming confirmed is one transaction: the conditional status update (which also sets the manage token hash),
	// the two manage token items, and a Put per stop.
	last := f.txs[len(f.txs)-1].TransactItems
	if len(f.ups) != 0 || len(last) != 5 || last[0].Update == nil || last[1].Put == nil || last[2].Put == nil || last[3].Put == nil || last[4].Put == nil {
		t.Fatalf("confirm wrote %d plain updates, transaction %+v", len(f.ups), last)
	}
	u := last[0].Update
	if *u.ConditionExpression != "#s = :from AND attribute_not_exists(manageTokenHash) AND dropoffDate = :xd AND pickupDate = :xp" || u.ExpressionAttributeNames["#s"] != "status" {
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
	if rt, _ := p.Item["recordType"].(*types.AttributeValueMemberS); rt == nil || rt.Value != "webhookEvent" {
		t.Errorf("recordType = %v, want webhookEvent", p.Item["recordType"])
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

func (e errClient) Query(context.Context, *dynamodb.QueryInput, ...func(*dynamodb.Options)) (*dynamodb.QueryOutput, error) {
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

func (f *fakeDDB) sched() []string {
	const pk = "SCHEDULE#2026-12"
	var out []string
	for _, it := range f.items {
		if it["pk"].(*types.AttributeValueMemberS).Value == pk {
			out = append(out, it["sk"].(*types.AttributeValueMemberS).Value+"="+it["status"].(*types.AttributeValueMemberS).Value)
		}
	}
	sort.Strings(out)
	return out
}

func scheduleOf(t *testing.T, s Store) []ScheduleItem {
	t.Helper()
	items, err := s.Schedule(ctx, "2026-12-01", "2026-12-31")
	if err != nil {
		t.Fatal(err)
	}
	sort.Slice(items, func(i, j int) bool { return items[i].SK() < items[j].SK() })
	return items
}

func newBooking(t *testing.T, s Store, holdID string, mut func(*Booking)) string {
	t.Helper()
	b := sample()
	b.HoldID = holdID
	if mut != nil {
		mut(&b)
	}
	id, err := s.Create(ctx, b, "")
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func TestScheduleIndexBothStores(t *testing.T) {
	for name, mk := range map[string]func() Store{"memory": func() Store { return NewMemory() }, "aws": func() Store { return newAWS(&fakeDDB{}, "tbl") }} {
		t.Run(name, func(t *testing.T) {
			s := mk()
			id := newBooking(t, s, "a0000000000000000000000000000001", nil)
			if got := scheduleOf(t, s); len(got) != 0 {
				t.Fatalf("pending booking indexed: %+v", got)
			}
			if err := s.SetStatus(ctx, id, StatusPendingPayment, StatusConfirmed); err != nil {
				t.Fatal(err)
			}
			want := []ScheduleItem{
				{Date: "2026-12-05", Leg: "dropoff", Kind: "dropoff", WindowID: "sat-am", Status: "confirmed", BookingID: id},
				{Date: "2026-12-12", Leg: "pickup", Kind: "pickup", WindowID: "sat-pm", Status: "confirmed", BookingID: id},
			}
			if got := scheduleOf(t, s); !reflect.DeepEqual(got, want) {
				t.Fatalf("after confirm:\n got %+v\nwant %+v", got, want)
			}
			// A repeated confirm is refused as a wrong status and leaves the items alone.
			if err := s.SetStatus(ctx, id, StatusPendingPayment, StatusConfirmed); !errors.Is(err, ErrWrongStatus) {
				t.Fatalf("repeat = %v", err)
			}
			if got := scheduleOf(t, s); !reflect.DeepEqual(got, want) {
				t.Fatalf("after repeat: %+v", got)
			}
			// Moving to needs_attention keeps the stops, with the new status.
			if err := s.SetStatus(ctx, id, StatusConfirmed, StatusNeedsAttention); err != nil {
				t.Fatal(err)
			}
			got := scheduleOf(t, s)
			if len(got) != 2 || got[0].Status != StatusNeedsAttention || got[1].Status != StatusNeedsAttention {
				t.Fatalf("needs_attention = %+v", got)
			}
			// Leaving the indexed statuses removes them.
			if err := s.SetStatus(ctx, id, StatusNeedsAttention, StatusFailed); err != nil {
				t.Fatal(err)
			}
			if got := scheduleOf(t, s); len(got) != 0 {
				t.Fatalf("after failed: %+v", got)
			}

			// Self-pickup and self-return kinds.
			sp := newBooking(t, s, "a0000000000000000000000000000002", func(b *Booking) {
				b.SelfPickup, b.Trip.SelfPickup, b.SelfReturn, b.Pickup = true, true, true, nil
				b.Handoff, b.Dropoff = &Handoff{Label: "Spot"}, Address{}
				b.Trip.DropoffWindow = "pickup-sat-am"
			})
			if err := s.SetStatus(ctx, sp, StatusPendingPayment, StatusConfirmed); err != nil {
				t.Fatal(err)
			}
			got = scheduleOf(t, s)
			if len(got) != 2 || got[0].Kind != KindHandoffPickup || got[0].WindowID != "pickup-sat-am" || got[1].Kind != KindSelfReturn {
				t.Fatalf("kinds = %+v", got)
			}

			// A setup-mode booking enters the index when its card is saved, as pending_review, and repeats are fine.
			rv := newBooking(t, s, "a0000000000000000000000000000003", func(b *Booking) {
				b.Status, b.Mode = StatusPendingReview, ModeSetup
				b.Trip.DropoffDate, b.Trip.PickupDate = "2027-01-02", "2027-01-09"
			})
			if items, _ := s.Schedule(ctx, "2027-01-01", "2027-01-31"); len(items) != 0 {
				t.Fatalf("unsaved review indexed: %+v", items)
			}
			for range 2 {
				if err := s.MarkCardSaved(ctx, rv); err != nil {
					t.Fatal(err)
				}
			}
			items, err := s.Schedule(ctx, "2027-01-01", "2027-01-31")
			if err != nil || len(items) != 2 || items[0].Status != StatusPendingReview {
				t.Fatalf("review items = %+v %v", items, err)
			}
			// An expired review booking never confirmed past the card save: expiry would clear it.
			if err := s.SetStatus(ctx, rv, StatusPendingReview, StatusExpired); err != nil {
				t.Fatal(err)
			}
			if items, _ := s.Schedule(ctx, "2027-01-01", "2027-01-31"); len(items) != 0 {
				t.Fatalf("expired review still indexed: %+v", items)
			}
			// Range edges: whole days, across a month boundary.
			cross := newBooking(t, s, "a0000000000000000000000000000004", func(b *Booking) {
				b.Trip.DropoffDate, b.Trip.PickupDate = "2026-12-31", "2027-01-02"
			})
			_ = s.SetStatus(ctx, cross, StatusPendingPayment, StatusConfirmed)
			items, _ = s.Schedule(ctx, "2026-12-31", "2027-01-02")
			if len(items) != 2 {
				t.Fatalf("cross-month = %+v", items)
			}
			if items, _ = s.Schedule(ctx, "2027-01-01", "2027-01-01"); len(items) != 0 {
				t.Fatalf("single day = %+v", items)
			}
		})
	}
}

func TestAWSScheduleShapeAndGrantedActions(t *testing.T) {
	f := &fakeDDB{}
	a := newTestAWS(f)
	a.randRead = defaultRand
	id := newBooking(t, a, "a0000000000000000000000000000001", nil)
	_ = a.SetStatus(ctx, id, StatusPendingPayment, StatusConfirmed)
	if got := f.sched(); !reflect.DeepEqual(got, []string{"2026-12-05#dropoff#" + id + "=confirmed", "2026-12-12#pickup#" + id + "=confirmed"}) {
		t.Fatalf("items = %v", got)
	}
	it := f.items["SCHEDULE#2026-12|2026-12-05#dropoff#"+id]
	for k, v := range map[string]string{
		"recordType": "scheduleStop", "serviceDate": "2026-12-05", "date": "2026-12-05",
		"kind": "dropoff", "windowId": "sat-am", "serviceWindowId": "sat-am", "status": "confirmed", "bookingId": id,
	} {
		if got, ok := it[k].(*types.AttributeValueMemberS); !ok || got.Value != v {
			t.Errorf("%s = %v, want %s", k, it[k], v)
		}
	}
	_ = a.SetStatus(ctx, id, StatusConfirmed, StatusExpired)
	if got := f.sched(); len(got) != 0 {
		t.Fatalf("stale items: %v", got)
	}
	rv := newBooking(t, a, "a0000000000000000000000000000003", func(b *Booking) { b.Status, b.Mode = StatusPendingReview, ModeSetup })
	_ = a.MarkCardSaved(ctx, rv)
	_ = a.SetStatus(ctx, rv, StatusPendingReview, StatusNeedsAttention)
	_ = a.SetSession(ctx, rv, "cs", "")
	_ = a.Apply(ctx, rv, Transition{From: StatusNeedsAttention, To: StatusDeclined, Entry: HistoryEntry{Action: "declined"}})
	_ = a.Apply(ctx, id, Transition{From: StatusExpired, To: StatusDelivered})
	_, _ = a.HasEvent(ctx, "e")
	_, _ = a.MarkEvent(ctx, "e")
	_, _ = a.Schedule(ctx, "2026-12-01", "2027-02-28")
	for _, op := range f.ops {
		switch op {
		case "GetItem", "PutItem", "UpdateItem", "DeleteItem", "Query", "TransactWriteItems", "tx:Put", "tx:Update", "tx:Delete":
		default:
			t.Errorf("op %s is not granted", op)
		}
	}
	if len(f.qrys) != 3 {
		t.Errorf("a Dec to Feb range ran %d queries, want one per month", len(f.qrys))
	}
	for _, tx := range f.txs {
		for _, it := range tx.TransactItems {
			if it.ConditionCheck != nil {
				t.Error("ConditionCheck is not granted")
			}
		}
	}
}

func TestBackfillDryRunAndApply(t *testing.T) {
	f := &fakeDDB{}
	a := newTestAWS(f)
	a.randRead = defaultRand
	conf := newBooking(t, a, "a0000000000000000000000000000001", nil)
	_ = a.SetStatus(ctx, conf, StatusPendingPayment, StatusConfirmed)
	rv := newBooking(t, a, "a0000000000000000000000000000002", func(b *Booking) { b.Status, b.Mode = StatusPendingReview, ModeSetup })
	_ = a.MarkCardSaved(ctx, rv)
	_ = newBooking(t, a, "a0000000000000000000000000000003", nil)                                                    // pending_payment
	_ = newBooking(t, a, "a0000000000000000000000000000004", func(b *Booking) { b.Status = StatusPendingReview })    // review, no card
	_ = newBooking(t, a, "a0000000000000000000000000000005", func(b *Booking) { b.Status = StatusExpired })          // expired
	f.items["BOOKING#bad|BOOKING"] = map[string]types.AttributeValue{"pk": str("BOOKING#bad"), "sk": str("BOOKING")} // unreadable
	// Simulate bookings that confirmed before the index existed.
	for k := range f.items {
		if strings.HasPrefix(k, "SCHEDULE#") {
			delete(f.items, k)
		}
	}
	for _, id := range []string{conf, rv} {
		f.items["BOOKING#"+id+"|BOOKING"]["x"] = str("keep")
	}
	before := len(f.items)
	want := BackfillResult{Bookings: 6, Indexed: 2, Items: 4, Malformed: 1}
	res, err := Backfill(ctx, f, "tbl", false)
	if err != nil || res != want {
		t.Fatalf("dry run = %+v %v, want %+v", res, err, want)
	}
	if len(f.items) != before || len(f.puts) != 0 {
		t.Fatalf("dry run wrote: %d items, %d puts", len(f.items)-before, len(f.puts))
	}
	res, err = Backfill(ctx, f, "tbl", true)
	if err != nil || res != want {
		t.Fatalf("apply = %+v %v", res, err)
	}
	if got := f.sched(); len(got) != 4 {
		t.Fatalf("applied items = %v", got)
	}
	if _, err := Backfill(ctx, f, "tbl", true); err != nil || len(f.sched()) != 4 {
		t.Fatalf("second apply duplicated: %v", err)
	}
}

// confirmedBookings makes n confirmed booking items on one table, without schedule items, as before the index.
func confirmedBookings(t *testing.T, f *fakeDDB, n int) []string {
	t.Helper()
	a := newTestAWS(f)
	a.randRead = defaultRand
	var ids []string
	for i := range n {
		id := newBooking(t, a, "a000000000000000000000000000010"+strconv.Itoa(i), nil)
		if err := a.SetStatus(ctx, id, StatusPendingPayment, StatusConfirmed); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	for k := range f.items {
		if strings.HasPrefix(k, "SCHEDULE#") {
			delete(f.items, k)
		}
	}
	return ids
}

// A booking whose status changes after the scan read it is skipped, not overwritten.
func TestBackfillSkipsBookingChangedMidRun(t *testing.T) {
	f := &fakeDDB{}
	ids := confirmedBookings(t, f, 2)
	moved := ids[0]
	f.afterScan = func(f *fakeDDB) { f.items["BOOKING#"+moved+"|BOOKING"]["status"] = str(StatusNeedsAttention) }
	res, err := Backfill(ctx, f, "tbl", true)
	if err != nil {
		t.Fatal(err)
	}
	if res.Bookings != 2 || res.Changed != 1 || res.Indexed != 1 || res.Items != 2 {
		t.Fatalf("result = %+v", res)
	}
	got := f.sched()
	if len(got) != 2 {
		t.Fatalf("items = %v", got)
	}
	for _, s := range got {
		if strings.Contains(s, moved) {
			t.Errorf("changed booking was written: %s", s)
		}
	}
}

// pending_review is indexed only with a saved card, so its check carries cardSaved, and a booking whose card flag
// is not set fails the check.
func TestBackfillPendingReviewChecksCardSaved(t *testing.T) {
	f := &fakeDDB{}
	a := newTestAWS(f)
	a.randRead = defaultRand
	rv := newBooking(t, a, "a0000000000000000000000000000002", func(b *Booking) { b.Status, b.Mode = StatusPendingReview, ModeSetup })
	_ = a.MarkCardSaved(ctx, rv)
	for k := range f.items {
		if strings.HasPrefix(k, "SCHEDULE#") {
			delete(f.items, k)
		}
	}
	f.txs = nil
	if res, err := Backfill(ctx, f, "tbl", true); err != nil || res.Indexed != 1 || res.Changed != 0 {
		t.Fatalf("result = %+v %v", res, err)
	}
	cc := f.txs[0].TransactItems[0].ConditionCheck
	if cc == nil || !strings.Contains(*cc.ConditionExpression, "cardSaved") ||
		!cc.ExpressionAttributeValues[":t"].(*types.AttributeValueMemberBOOL).Value ||
		cc.ExpressionAttributeValues[":s"].(*types.AttributeValueMemberS).Value != StatusPendingReview {
		t.Fatalf("check = %+v", cc)
	}
	// The card flag cleared after the scan: the check fails and the booking is counted as changed.
	for k := range f.items {
		if strings.HasPrefix(k, "SCHEDULE#") {
			delete(f.items, k)
		}
	}
	f.afterScan = func(f *fakeDDB) {
		f.items["BOOKING#"+rv+"|BOOKING"]["cardSaved"] = &types.AttributeValueMemberBOOL{Value: false}
	}
	if res, err := Backfill(ctx, f, "tbl", true); err != nil || res.Changed != 1 || res.Items != 0 || len(f.sched()) != 0 {
		t.Fatalf("result = %+v %v", res, err)
	}
}

func TestBackfillReturnsOtherTransactErrorsWithCounts(t *testing.T) {
	f := &fakeDDB{}
	confirmedBookings(t, f, 3)
	boom := errors.New("throttled")
	f.txErr = boom
	res, err := Backfill(ctx, f, "tbl", true)
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v", err)
	}
	if res.Bookings != 1 || res.Indexed != 0 || res.Items != 0 || res.Changed != 0 {
		t.Fatalf("counts so far = %+v", res)
	}
	// Only the backfill uses ConditionCheck: the Lambda paths never do.
	for _, op := range f.ops {
		if op == "tx:ConditionCheck" {
			t.Error("a ConditionCheck was sent by a non-backfill path")
		}
	}
}

func TestPaginationAcrossPages(t *testing.T) {
	f := &fakeDDB{}
	ids := confirmedBookings(t, f, 5)
	f.pageSize = 2
	res, err := Backfill(ctx, f, "tbl", true)
	if err != nil || res.Bookings != 5 || res.Indexed != 5 || res.Items != 10 {
		t.Fatalf("backfill = %+v %v", res, err)
	}
	if len(f.sched()) != 10 {
		t.Fatalf("items = %d", len(f.sched()))
	}
	f.qrys = nil
	items, err := newAWS(f, "tbl").Schedule(ctx, "2026-12-01", "2026-12-31")
	if err != nil || len(items) != 10 {
		t.Fatalf("schedule = %d %v", len(items), err)
	}
	if len(f.qrys) != 5 {
		t.Errorf("queries = %d, want 5 pages of 2", len(f.qrys))
	}
	seen := map[string]int{}
	for _, it := range items {
		seen[it.BookingID]++
	}
	for _, id := range ids {
		if seen[id] != 2 {
			t.Errorf("booking %s has %d stops", id, seen[id])
		}
	}
}

// racyDDB changes the table right after a GetItem, so the transaction that follows sees a different status.
type racyDDB struct {
	*fakeDDB
	onGet func()
}

func (r *racyDDB) GetItem(ctx context.Context, in *dynamodb.GetItemInput, o ...func(*dynamodb.Options)) (*dynamodb.GetItemOutput, error) {
	out, err := r.fakeDDB.GetItem(ctx, in, o...)
	if err == nil && out.Item != nil {
		out.Item = maps.Clone(out.Item) // the caller keeps what it read, as with a real read
	}
	if r.onGet != nil {
		r.onGet()
	}
	return out, err
}

func TestStatusMovedBetweenReadAndTransact(t *testing.T) {
	f := &fakeDDB{}
	a := newAWS(&racyDDB{fakeDDB: f, onGet: func() {
		for k, it := range f.items {
			if strings.HasPrefix(k, "BOOKING#") {
				it["status"] = str(StatusExpired)
			}
		}
	}}, "tbl")
	id := newBooking(t, a, "a0000000000000000000000000000001", nil)
	if err := a.SetStatus(ctx, id, StatusPendingPayment, StatusConfirmed); !errors.Is(err, ErrWrongStatus) {
		t.Fatalf("SetStatus = %v", err)
	}
	if len(f.sched()) != 0 {
		t.Fatalf("items written: %v", f.sched())
	}
	rv := newBooking(t, a, "a0000000000000000000000000000003", func(b *Booking) { b.Status, b.Mode = StatusPendingReview, ModeSetup })
	f.items["BOOKING#"+rv+"|BOOKING"]["status"] = str(StatusPendingReview) // the racer expires it on the next read
	if err := a.MarkCardSaved(ctx, rv); !errors.Is(err, ErrWrongStatus) {
		t.Fatalf("MarkCardSaved = %v", err)
	}
	if len(f.sched()) != 0 {
		t.Fatalf("items written: %v", f.sched())
	}
	if _, ok := f.items["BOOKING#"+rv+"|BOOKING"]["cardSaved"]; ok {
		t.Error("cardSaved was set although the transaction was cancelled")
	}
}

func TestScheduleInvalidRangeMakesNoQueries(t *testing.T) {
	f := &fakeDDB{}
	a := newAWS(f, "tbl")
	for _, r := range [][2]calendar.Date{{"2026-12-10", "2026-12-01"}, {"nope", "2026-12-01"}, {"2026-12-01", "2026-13-40"}, {"", ""}} {
		items, err := a.Schedule(ctx, r[0], r[1])
		if err != nil || len(items) != 0 {
			t.Errorf("%v = %v %v", r, items, err)
		}
	}
	if len(f.qrys) != 0 {
		t.Errorf("queries = %d", len(f.qrys))
	}
	if items, err := NewMemory().Schedule(ctx, "2026-12-10", "2026-12-01"); err != nil || len(items) != 0 {
		t.Errorf("memory reversed = %v %v", items, err)
	}
}

func TestScheduleSkipsMalformedItems(t *testing.T) {
	f := &fakeDDB{}
	ids := confirmedBookings(t, f, 1)
	a := newAWS(f, "tbl")
	_ = a.SetStatus(ctx, ids[0], StatusConfirmed, StatusNeedsAttention)
	for _, it := range f.items {
		delete(it, "serviceDate")
	}
	for name, it := range map[string]map[string]types.AttributeValue{
		"no booking": {"pk": str("SCHEDULE#2026-12"), "sk": str("2026-12-05#dropoff#x"), "date": str("2026-12-05"), "kind": str("dropoff")},
		"bad date":   {"pk": str("SCHEDULE#2026-12"), "sk": str("2026-12-06#dropoff#y"), "date": str("garbage"), "kind": str("dropoff"), "bookingId": str("y")},
		"no kind":    {"pk": str("SCHEDULE#2026-12"), "sk": str("2026-12-07#dropoff#z"), "date": str("2026-12-07"), "bookingId": str("z")},
	} {
		f.items[f.k(it)] = it
		_ = name
	}
	items, err := a.Schedule(ctx, "2026-12-01", "2026-12-31")
	if err != nil || len(items) != 2 {
		t.Fatalf("items = %+v %v", items, err)
	}
}

func TestApplyBothStores(t *testing.T) {
	for name, mk := range map[string]func() Store{"memory": func() Store { return NewMemory() }, "aws": func() Store { return newAWS(&fakeDDB{}, "tbl") }} {
		t.Run(name, func(t *testing.T) {
			s := mk()
			id := newBooking(t, s, "a0000000000000000000000000000001", nil)
			_ = s.SetStatus(ctx, id, StatusPendingPayment, StatusConfirmed)

			// A wrong status or unknown booking changes nothing.
			e1 := HistoryEntry{Action: "delivered", At: "2026-12-05T10:00:00Z"}
			if err := s.Apply(ctx, id, Transition{From: StatusPendingReview, To: StatusDelivered, Entry: e1}); !errors.Is(err, ErrWrongStatus) {
				t.Fatalf("wrong from = %v", err)
			}
			if err := s.Apply(ctx, "ffffffffffffffffffffffffffffffff", Transition{From: StatusConfirmed, To: StatusDelivered, Entry: e1}); !errors.Is(err, ErrWrongStatus) {
				t.Fatalf("unknown = %v", err)
			}
			if b, _ := s.Get(ctx, id); b.Status != StatusConfirmed || len(b.History) != 0 {
				t.Fatalf("refused apply changed the booking: %+v", b)
			}

			if err := s.Apply(ctx, id, Transition{From: StatusConfirmed, To: StatusDelivered, Entry: e1}); err != nil {
				t.Fatal(err)
			}
			if got := scheduleOf(t, s); len(got) != 2 || got[0].Status != StatusDelivered || got[1].Status != StatusDelivered {
				t.Fatalf("schedule after delivered = %+v", got)
			}
			out, back := Counts{BigTotes: 21, SmallTotes: 5, Dollies: 1}, Counts{BigTotes: 20, SmallTotes: 5, Dollies: 1}
			e2 := HistoryEntry{Action: "collected", At: "2026-12-12T10:00:00Z", Details: HistoryDetails{Counts: &back}}
			if err := s.Apply(ctx, id, Transition{From: StatusDelivered, To: StatusCollected, Entry: e2, CountsOut: &out, CountsReturned: &back, MissingItems: true}); err != nil {
				t.Fatal(err)
			}
			b, _ := s.Get(ctx, id)
			if b.Status != StatusCollected || !b.MissingItems || !reflect.DeepEqual(b.CountsOut, &out) || !reflect.DeepEqual(b.CountsReturned, &back) ||
				!reflect.DeepEqual(b.History, []HistoryEntry{e1, e2}) {
				t.Fatalf("booking = %+v", b)
			}
			if got := scheduleOf(t, s); len(got) != 2 || got[0].Status != StatusCollected {
				t.Fatalf("schedule after collected = %+v", got)
			}

			// Declining a review booking deletes its stops and records the reason.
			rv := newBooking(t, s, "a0000000000000000000000000000002", func(b *Booking) { b.Status, b.Mode = StatusPendingReview, ModeSetup })
			_ = s.MarkCardSaved(ctx, rv)
			yes := true
			e3 := HistoryEntry{Action: "declined", At: "2026-12-06T10:00:00Z", Details: HistoryDetails{Reason: "Out of area", Refund: &yes}}
			if err := s.Apply(ctx, rv, Transition{From: StatusPendingReview, To: StatusDeclined, Entry: e3}); err != nil {
				t.Fatal(err)
			}
			if got := scheduleOf(t, s); len(got) != 2 {
				t.Fatalf("schedule after decline = %+v", got)
			}
			if b, _ := s.Get(ctx, rv); b.Status != StatusDeclined || !reflect.DeepEqual(b.History, []HistoryEntry{e3}) || b.CountsOut != nil {
				t.Fatalf("declined = %+v", b)
			}
		})
	}
}

func TestIndexedIncludesFulfilmentStatuses(t *testing.T) {
	for status, want := range map[string]bool{
		StatusDelivered: true, StatusCollected: true, StatusConfirmed: true, StatusDeclined: false,
		StatusExpired: false, StatusPendingPayment: false, StatusAwaitingPayment: true, StatusCancelled: false,
	} {
		if got := Indexed(status, false); got != want {
			t.Errorf("Indexed(%s) = %v, want %v", status, got, want)
		}
	}
	if !Indexed(StatusPendingReview, true) || Indexed(StatusPendingReview, false) {
		t.Error("review indexing rule changed")
	}
	if !Settled(StatusDelivered) || !Settled(StatusCollected) || !Settled(StatusDeclined) || !Settled(StatusCancelled) || Settled(StatusConfirmed) || Settled(StatusAwaitingPayment) {
		t.Error("Settled")
	}
}

// Apply is one transaction: the booking update comes first, then only Put and Delete of schedule items.
func TestApplyTransactionShape(t *testing.T) {
	f := &fakeDDB{}
	a := newTestAWS(f)
	a.randRead = defaultRand
	id := newBooking(t, a, "a0000000000000000000000000000001", nil)
	_ = a.SetStatus(ctx, id, StatusPendingPayment, StatusConfirmed)
	before := len(f.txs)
	if err := a.Apply(ctx, id, Transition{From: StatusConfirmed, To: StatusDelivered, Entry: HistoryEntry{Action: "delivered"}}); err != nil {
		t.Fatal(err)
	}
	items := f.txs[before].TransactItems
	if len(items) != 3 || items[0].Update == nil || items[1].Put == nil || items[2].Put == nil {
		t.Fatalf("items = %+v", items)
	}
	u := items[0].Update
	if *u.ConditionExpression != "#s = :from AND dropoffDate = :xd AND pickupDate = :xp" || !strings.Contains(*u.UpdateExpression, "list_append(if_not_exists(#h, :empty), :entry)") {
		t.Errorf("update = %q / %q", *u.UpdateExpression, *u.ConditionExpression)
	}
}

func TestMalformedBookingErrorsNameTheItem(t *testing.T) {
	f := &fakeDDB{}
	a := newTestAWS(f)
	a.randRead = defaultRand
	id := newBooking(t, a, "a0000000000000000000000000000001", nil)
	item := f.items["BOOKING#"+id+"|BOOKING"]
	item["history"] = &types.AttributeValueMemberL{Value: []types.AttributeValue{
		&types.AttributeValueMemberM{Value: map[string]types.AttributeValue{"action": str("delivered"), "at": str("x"), "details": str("{}")}},
		&types.AttributeValueMemberM{Value: map[string]types.AttributeValue{"action": str("collected"), "at": str("x"), "details": str("{nope")}},
	}}
	_, err := a.Get(ctx, id)
	if err == nil || !strings.Contains(err.Error(), "malformed booking "+id) || !strings.Contains(err.Error(), "history[1]") {
		t.Errorf("err = %v", err)
	}
	item["history"] = &types.AttributeValueMemberL{Value: []types.AttributeValue{str("x")}}
	if _, err := a.Get(ctx, id); err == nil || !strings.Contains(err.Error(), "history[0]") {
		t.Errorf("err = %v", err)
	}
}

func TestPaymentFieldsBothStores(t *testing.T) {
	for name, mk := range map[string]func() Store{"memory": func() Store { return NewMemory() }, "aws": func() Store { return newAWS(&fakeDDB{}, "tbl") }} {
		t.Run(name, func(t *testing.T) {
			s := mk()
			id := newBooking(t, s, "a0000000000000000000000000000001", func(b *Booking) { b.Status, b.Mode = StatusPendingReview, ModeSetup })
			if err := s.SetPayment(ctx, "ffffffffffffffffffffffffffffffff", PaymentFields{StripeCustomerID: "cus_1"}); !errors.Is(err, ErrNotFound) {
				t.Fatalf("unknown = %v", err)
			}
			if err := s.SetPayment(ctx, id, PaymentFields{StripeCustomerID: "cus_1", PaymentMethodID: "pm_1"}); err != nil {
				t.Fatal(err)
			}
			if err := s.SetPayment(ctx, id, PaymentFields{}); err != nil { // nothing to set
				t.Fatal(err)
			}
			if err := s.MarkCardSaved(ctx, id); err != nil {
				t.Fatal(err)
			}
			b, _ := s.Get(ctx, id)
			if b.StripeCustomerID != "cus_1" || b.PaymentMethodID != "pm_1" || b.Status != StatusPendingReview {
				t.Fatalf("booking = %+v", b)
			}

			// Approve into awaiting_payment: the stops stay indexed with the new status, and the link is stored.
			e1 := HistoryEntry{Action: "approved_pay_link", At: "2026-12-01T10:00:00Z"}
			if err := s.Apply(ctx, id, Transition{From: StatusPendingReview, To: StatusAwaitingPayment, Entry: e1, Payment: &PaymentFields{CheckoutURL: "https://pay.test/1"}}); err != nil {
				t.Fatal(err)
			}
			if got := scheduleOf(t, s); len(got) != 2 || got[0].Status != StatusAwaitingPayment {
				t.Fatalf("schedule = %+v", got)
			}
			// Paid: confirmed with the deposit.
			e2 := HistoryEntry{Action: "paid", At: "2026-12-01T11:00:00Z"}
			if err := s.Apply(ctx, id, Transition{From: StatusAwaitingPayment, To: StatusConfirmed, Entry: e2,
				Payment: &PaymentFields{DepositPaymentIntentID: "pi_1", DepositPaidAt: "2026-12-01T11:00:00Z"}}); err != nil {
				t.Fatal(err)
			}
			// Cancelled deletes the stops; a refund failure then success are same-status writes.
			yes, no := true, false
			e3 := HistoryEntry{Action: "cancelled", At: "2026-12-02T10:00:00Z", Details: HistoryDetails{Refund: &yes}}
			if err := s.Apply(ctx, id, Transition{From: StatusConfirmed, To: StatusCancelled, Entry: e3,
				Payment: &PaymentFields{PaySessionID: "cs_pay_1", RefundAttempt: "2", PayLinkAttempt: "0-r1", PayLinkExpiresAt: "2026-12-02T10:00:00Z"}}); err != nil {
				t.Fatal(err)
			}
			if got := scheduleOf(t, s); len(got) != 0 {
				t.Fatalf("schedule after cancel = %+v", got)
			}
			e4 := HistoryEntry{Action: "refund_failed", At: "2026-12-02T10:00:01Z"}
			if err := s.Apply(ctx, id, Transition{From: StatusCancelled, To: StatusCancelled, Entry: e4, Payment: &PaymentFields{RefundFailed: &yes}}); err != nil {
				t.Fatal(err)
			}
			if b, _ := s.Get(ctx, id); !b.RefundFailed || b.RefundID != "" {
				t.Fatalf("booking = %+v", b)
			}
			e5 := HistoryEntry{Action: "refunded", At: "2026-12-02T10:05:00Z"}
			if err := s.Apply(ctx, id, Transition{From: StatusCancelled, To: StatusCancelled, Entry: e5,
				Payment: &PaymentFields{RefundID: "re_1", RefundedAt: "2026-12-02T10:05:00Z", RefundFailed: &no}}); err != nil {
				t.Fatal(err)
			}
			b, _ = s.Get(ctx, id)
			if b.Status != StatusCancelled || b.StripeCustomerID != "cus_1" || b.PaymentMethodID != "pm_1" || b.CheckoutURL != "https://pay.test/1" ||
				b.DepositPaymentIntentID != "pi_1" || b.DepositPaidAt != "2026-12-01T11:00:00Z" || b.RefundID != "re_1" ||
				b.RefundedAt != "2026-12-02T10:05:00Z" || b.RefundFailed ||
				b.PaySessionID != "cs_pay_1" || b.RefundAttempt != "2" || b.PayLinkAttempt != "0-r1" || b.PayLinkExpiresAt != "2026-12-02T10:00:00Z" ||
				!reflect.DeepEqual(b.History, []HistoryEntry{e1, e2, e3, e4, e5}) {
				t.Fatalf("booking = %+v", b)
			}
			if err := s.Apply(ctx, id, Transition{From: StatusConfirmed, To: StatusCancelled, Entry: e3}); !errors.Is(err, ErrWrongStatus) {
				t.Errorf("a second cancel = %v", err)
			}
		})
	}
}

func TestApplyOnlyIfNoRefundBothStores(t *testing.T) {
	for name, mk := range map[string]func() Store{"memory": func() Store { return NewMemory() }, "aws": func() Store { return newAWS(&fakeDDB{}, "tbl") }} {
		t.Run(name, func(t *testing.T) {
			s := mk()
			id := newBooking(t, s, "a0000000000000000000000000000001", nil)
			_ = s.SetStatus(ctx, id, StatusPendingPayment, StatusCancelled)
			rec := func(refund string) error {
				return s.Apply(ctx, id, Transition{From: StatusCancelled, To: StatusCancelled, OnlyIfNoRefund: true,
					Entry: HistoryEntry{Action: "refunded"}, Payment: &PaymentFields{RefundID: refund}})
			}
			if err := rec("re_1"); err != nil {
				t.Fatal(err)
			}
			if err := rec("re_1"); !errors.Is(err, ErrRefundRecorded) {
				t.Fatalf("second = %v", err)
			}
			if b, _ := s.Get(ctx, id); len(b.History) != 1 || b.RefundID != "re_1" {
				t.Errorf("booking = %+v", b)
			}
		})
	}
}

type racyRefundDDB struct {
	*fakeDDB
	onGet func(it map[string]types.AttributeValue)
}

func (r *racyRefundDDB) GetItem(ctx context.Context, in *dynamodb.GetItemInput, opts ...func(*dynamodb.Options)) (*dynamodb.GetItemOutput, error) {
	out, err := r.fakeDDB.GetItem(ctx, in, opts...)
	if err == nil && out.Item != nil && r.onGet != nil {
		// Copy the returned item so the caller sees the pre-race state while the table gets refundId.
		snap := make(map[string]types.AttributeValue, len(out.Item))
		for k, v := range out.Item {
			snap[k] = v
		}
		r.onGet(out.Item)
		out.Item = snap
	}
	return out, err
}

func TestAWSApplyOnlyIfNoRefundRaceCondition(t *testing.T) {
	f := &fakeDDB{}
	r := &racyRefundDDB{fakeDDB: f}
	a := newAWS(r, "tbl")
	id := newBooking(t, a, "a0000000000000000000000000000001", nil)
	_ = a.SetStatus(ctx, id, StatusPendingPayment, StatusCancelled)
	r.onGet = func(it map[string]types.AttributeValue) {
		it["refundId"] = str("re_other")
		r.onGet = nil
	}
	err := a.Apply(ctx, id, Transition{
		From: StatusCancelled, To: StatusCancelled, OnlyIfNoRefund: true,
		Entry: HistoryEntry{Action: "refunded"}, Payment: &PaymentFields{RefundID: "re_mine"},
	})
	if !errors.Is(err, ErrRefundRecorded) {
		t.Fatalf("err = %v, want ErrRefundRecorded", err)
	}
	lastTx := f.txs[len(f.txs)-1]
	cond := *lastTx.TransactItems[0].Update.ConditionExpression
	if !strings.Contains(cond, "attribute_not_exists(refundId)") {
		t.Errorf("ConditionExpression = %q", cond)
	}
	if b, _ := a.Get(ctx, id); len(b.History) != 0 {
		t.Errorf("history modified on race = %+v", b.History)
	}
}

func TestCountsShort(t *testing.T) {
	out := Counts{BigTotes: 20, SmallTotes: 5, Dollies: 1}
	for _, tc := range []struct {
		back Counts
		want bool
	}{
		{Counts{19, 5, 1}, true},
		{Counts{20, 4, 1}, true},
		{Counts{20, 5, 0}, true},
		{Counts{20, 5, 1}, false},
		{Counts{21, 6, 2}, false},
	} {
		if got := tc.back.Short(out); got != tc.want {
			t.Errorf("(%+v).Short(%+v) = %v, want %v", tc.back, out, got, tc.want)
		}
	}
}
