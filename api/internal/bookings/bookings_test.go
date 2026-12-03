package bookings

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"

	"github.com/luke-king-0/Daywagon/api/internal/attribution"
	"github.com/luke-king-0/Daywagon/api/internal/calendar"
	"github.com/luke-king-0/Daywagon/api/internal/pricing"
	"github.com/luke-king-0/Daywagon/api/internal/stock"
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

func seedHoldIfAWS(s Store, holdID string, trip stock.Trip) {
	a, ok := s.(*AWS)
	if !ok {
		return
	}
	f, ok := unwrapFake(a.c)
	if !ok {
		return
	}
	f.seedHold(holdID, stock.StatusPending, time.Now().Add(24*time.Hour), trip)
}

func unwrapFake(c client) (*fakeDDB, bool) {
	switch v := c.(type) {
	case *fakeDDB:
		return v, true
	case *racyDDB:
		return v.fakeDDB, true
	case *racyRefundDDB:
		return v.fakeDDB, true
	}
	return nil, false
}

func testStore(t *testing.T, mk storeFactory) {
	s := mk(t)
	want := sample()
	seedHoldIfAWS(s, want.HoldID, want.Trip)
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
	want.OperationID = id
	if !reflect.DeepEqual(got, want) {
		t.Errorf("round trip:\n got %+v\nwant %+v", got, want)
	}

	// A self-return booking has no pickup.
	sr := sample()
	sr.HoldID = "11111111111111111111111111111111"
	sr.SelfReturn, sr.Pickup = true, nil
	seedHoldIfAWS(s, sr.HoldID, sr.Trip)
	id2, err := s.Create(ctx, sr, "")
	if err != nil {
		t.Fatal(err)
	}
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

	// One live booking per hold: the claim is held by the first booking, and only a replacement of that failed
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

// fakeDDB is a multi-table DynamoDB fake for bookings, holds, schedule, webhooks, inventory and reservations.
// It evaluates the exact conditions and expressions the stores emit, including ClientRequestToken dedupe.
type fakeDDB struct {
	items map[string]map[string]types.AttributeValue
	puts  []*dynamodb.PutItemInput
	ups   []*dynamodb.UpdateItemInput
	gets  []*dynamodb.GetItemInput
	txs   []*dynamodb.TransactWriteItemsInput
	qrys  []*dynamodb.QueryInput
	ops   []string
	// tokens remembers committed ClientRequestTokens so identical retries succeed idempotently.
	tokens map[string]bool
	// pageSize makes Query return at most this many items per call; zero means no limit.
	pageSize int
	// beforeTx runs once at the start of the next TransactWriteItems, to change the table as a racing writer would.
	beforeTx func(f *fakeDDB)
	// txErrs fail the next TransactWriteItems calls, one error each, before anything is evaluated.
	txErrs []error
	// afterTxErrs apply the transaction first, then return the error (simulating a lost success response).
	afterTxErrs []error
}

func (f *fakeDDB) keyOf(table string, m map[string]types.AttributeValue) string {
	s := func(attr string) string {
		if v, ok := m[attr].(*types.AttributeValueMemberS); ok {
			return v.Value
		}
		return ""
	}
	switch table {
	case "bookings":
		return "bookings|" + s("bookingId")
	case "holds":
		return "holds|" + s("holdId")
	case "schedule":
		return "schedule|" + s("serviceMonth") + "|" + s("stopId")
	case "webhooks":
		return "webhooks|" + s("eventId")
	case "inventory":
		return "inventory|" + s("itemId")
	case "reservations":
		return "reservations|" + s("itemId") + "|" + s("reservationId")
	default:
		panic("fakeDDB: unknown table " + table)
	}
}

func (f *fakeDDB) ensure() {
	if f.items == nil {
		f.items = map[string]map[string]types.AttributeValue{}
	}
	if f.tokens == nil {
		f.tokens = map[string]bool{}
	}
}

func (f *fakeDDB) seedHold(holdID, status string, expires time.Time, trip stock.Trip) {
	f.ensure()
	row := map[string]types.AttributeValue{
		"holdId":    str(holdID),
		"status":    str(status),
		"expiresAt": str(stock.ExpiryKey(expires)),
		"revision":  num(1),
		"trip":      tripAV(trip),
		"slotKeys":  &types.AttributeValueMemberM{Value: map[string]types.AttributeValue{trip.DropoffDate.String() + "#" + trip.DropoffWindow: num(1)}},
	}
	f.items[f.keyOf("holds", row)] = row
}

func (f *fakeDDB) seedInventory(sku string, owned int) {
	f.ensure()
	row := map[string]types.AttributeValue{
		"itemId":      str(sku),
		"owned":       num(int64(owned)),
		"version":     num(0),
		"allocations": &types.AttributeValueMemberM{Value: map[string]types.AttributeValue{}},
	}
	f.items[f.keyOf("inventory", row)] = row
}

var expressionToken = regexp.MustCompile(`[#:][A-Za-z0-9_]+`)

func checkBindings(names map[string]string, vals map[string]types.AttributeValue, expressions ...*string) error {
	used := map[string]bool{}
	for _, expr := range expressions {
		if expr == nil {
			continue
		}
		for _, token := range expressionToken.FindAllString(*expr, -1) {
			used[token] = true
			if token[0] == '#' && names[token] == "" || token[0] == ':' && vals[token] == nil {
				return fmt.Errorf("fakeDDB: expression token %s is missing", token)
			}
		}
	}
	for token := range names {
		if !used[token] {
			return fmt.Errorf("fakeDDB: unused name %s", token)
		}
	}
	for token := range vals {
		if !used[token] {
			return fmt.Errorf("fakeDDB: unused value %s", token)
		}
	}
	return nil
}

func (f *fakeDDB) PutItem(_ context.Context, in *dynamodb.PutItemInput, _ ...func(*dynamodb.Options)) (*dynamodb.PutItemOutput, error) {
	if err := checkBindings(in.ExpressionAttributeNames, in.ExpressionAttributeValues, in.ConditionExpression); err != nil {
		return nil, err
	}
	f.ops = append(f.ops, "PutItem")
	f.puts = append(f.puts, in)
	f.ensure()
	k := f.keyOf(*in.TableName, in.Item)
	if in.ConditionExpression != nil {
		if !evalCondition(f.items[k], *in.ConditionExpression, in.ExpressionAttributeNames, in.ExpressionAttributeValues) {
			return nil, &types.ConditionalCheckFailedException{}
		}
	}
	f.items[k] = maps.Clone(in.Item)
	return &dynamodb.PutItemOutput{}, nil
}

func (f *fakeDDB) GetItem(_ context.Context, in *dynamodb.GetItemInput, _ ...func(*dynamodb.Options)) (*dynamodb.GetItemOutput, error) {
	f.ops = append(f.ops, "GetItem")
	f.gets = append(f.gets, in)
	return &dynamodb.GetItemOutput{Item: maps.Clone(f.items[f.keyOf(*in.TableName, in.Key)])}, nil
}

func (f *fakeDDB) UpdateItem(_ context.Context, in *dynamodb.UpdateItemInput, _ ...func(*dynamodb.Options)) (*dynamodb.UpdateItemOutput, error) {
	if err := checkBindings(in.ExpressionAttributeNames, in.ExpressionAttributeValues, in.ConditionExpression, in.UpdateExpression); err != nil {
		return nil, err
	}
	f.ops = append(f.ops, "UpdateItem")
	f.ups = append(f.ups, in)
	f.ensure()
	k := f.keyOf(*in.TableName, in.Key)
	cur := f.items[k]
	if in.ConditionExpression != nil {
		if !evalCondition(cur, *in.ConditionExpression, in.ExpressionAttributeNames, in.ExpressionAttributeValues) {
			return nil, &types.ConditionalCheckFailedException{}
		}
	}
	if cur == nil {
		cur = maps.Clone(in.Key)
	} else {
		cur = maps.Clone(cur)
	}
	applyUpdateExpr(cur, *in.UpdateExpression, in.ExpressionAttributeNames, in.ExpressionAttributeValues)
	f.items[k] = cur
	if in.ReturnValues == types.ReturnValueAllNew {
		return &dynamodb.UpdateItemOutput{Attributes: maps.Clone(cur)}, nil
	}
	return &dynamodb.UpdateItemOutput{}, nil
}

func evalCondition(row map[string]types.AttributeValue, expr string, names map[string]string, vals map[string]types.AttributeValue) bool {
	for _, raw := range strings.Split(expr, " AND ") {
		clause := strings.TrimSpace(raw)
		if strings.HasPrefix(clause, "(") && strings.HasSuffix(clause, ")") {
			inner := clause[1 : len(clause)-1]
			parts := strings.Split(inner, " OR ")
			anyOK := false
			for _, p := range parts {
				if evalAtom(row, strings.TrimSpace(p), names, vals) {
					anyOK = true
					break
				}
			}
			if !anyOK {
				return false
			}
			continue
		}
		if !evalAtom(row, clause, names, vals) {
			return false
		}
	}
	return true
}

func resolveAttr(name string, names map[string]string) string {
	if strings.HasPrefix(name, "#") {
		return names[name]
	}
	return name
}

func evalAtom(row map[string]types.AttributeValue, atom string, names map[string]string, vals map[string]types.AttributeValue) bool {
	if k, ok := strings.CutPrefix(atom, "attribute_not_exists("); ok {
		attr := resolveAttr(strings.TrimSuffix(k, ")"), names)
		return row == nil || row[attr] == nil
	}
	if k, ok := strings.CutPrefix(atom, "attribute_exists("); ok {
		attr := resolveAttr(strings.TrimSuffix(k, ")"), names)
		return row != nil && row[attr] != nil
	}
	fields := strings.Fields(atom)
	if len(fields) != 3 || row == nil {
		return false
	}
	got := lookupPath(row, fields[0], names)
	want := vals[fields[2]]
	if got == nil || want == nil {
		return false
	}
	switch fields[1] {
	case "=":
		return reflect.DeepEqual(got, want)
	case ">":
		gs, ok1 := got.(*types.AttributeValueMemberS)
		ws, ok2 := want.(*types.AttributeValueMemberS)
		return ok1 && ok2 && gs.Value > ws.Value
	case "<=":
		if gn, ok := got.(*types.AttributeValueMemberN); ok {
			wn, ok := want.(*types.AttributeValueMemberN)
			if !ok {
				return false
			}
			g, gerr := strconv.ParseInt(gn.Value, 10, 64)
			w, werr := strconv.ParseInt(wn.Value, 10, 64)
			return gerr == nil && werr == nil && g <= w
		}
		gs, ok1 := got.(*types.AttributeValueMemberS)
		ws, ok2 := want.(*types.AttributeValueMemberS)
		return ok1 && ok2 && gs.Value <= ws.Value
	default:
		panic("fakeDDB: unsupported operator " + fields[1])
	}
}

// pathParts splits "extras[1].#st" into the list attribute, its index and the resolved field. ok is false for a plain
// attribute name.
func pathParts(path string, names map[string]string) (attr string, idx int, field string, ok bool) {
	open := strings.Index(path, "[")
	if open < 0 {
		return "", 0, "", false
	}
	closeAt := strings.Index(path, "]")
	idx, _ = strconv.Atoi(path[open+1 : closeAt])
	return resolveAttr(path[:open], names), idx, resolveAttr(strings.TrimPrefix(path[closeAt+1:], "."), names), true
}

// lookupPath reads a plain attribute or a "list[i].field" path.
func lookupPath(row map[string]types.AttributeValue, path string, names map[string]string) types.AttributeValue {
	attr, idx, field, ok := pathParts(path, names)
	if !ok {
		return row[resolveAttr(path, names)]
	}
	l, _ := row[attr].(*types.AttributeValueMemberL)
	if l == nil || idx >= len(l.Value) {
		return nil
	}
	m, _ := l.Value[idx].(*types.AttributeValueMemberM)
	if m == nil {
		return nil
	}
	return m.Value[field]
}

func applyUpdateExpr(row map[string]types.AttributeValue, expr string, names map[string]string, vals map[string]types.AttributeValue) {
	setPart, remPart, _ := strings.Cut(strings.TrimPrefix(expr, "SET "), " REMOVE ")
	for _, assign := range splitTopLevel(setPart) {
		assign = strings.TrimSpace(assign)
		if assign == "" {
			continue
		}
		lhs, rhs, ok := strings.Cut(assign, " = ")
		if !ok {
			panic("fakeDDB: malformed SET clause " + assign)
		}
		attr := resolveAttr(strings.TrimSpace(lhs), names)
		rhs = strings.TrimSpace(rhs)
		if la, idx, field, ok := pathParts(strings.TrimSpace(lhs), names); ok {
			l := row[la].(*types.AttributeValueMemberL)
			m := l.Value[idx].(*types.AttributeValueMemberM)
			m.Value[field] = vals[rhs]
			continue
		}
		switch {
		case strings.HasPrefix(rhs, "list_append("):
			inner := strings.TrimSuffix(strings.TrimPrefix(rhs, "list_append("), ")")
			parts := splitTopLevel(inner)
			entry := vals[strings.TrimSpace(parts[1])].(*types.AttributeValueMemberL).Value
			var cur []types.AttributeValue
			if existing, ok := row[attr].(*types.AttributeValueMemberL); ok {
				cur = existing.Value
			}
			row[attr] = &types.AttributeValueMemberL{Value: append(append([]types.AttributeValue(nil), cur...), entry...)}
		case strings.HasPrefix(rhs, "if_not_exists("):
			if row[attr] == nil {
				row[attr] = vals[strings.TrimSpace(splitTopLevel(strings.TrimSuffix(strings.TrimPrefix(rhs, "if_not_exists("), ")"))[1])]
			}
		case strings.Contains(rhs, " + "):
			a, b, _ := strings.Cut(rhs, " + ")
			curN := int64(0)
			if v, ok := row[resolveAttr(strings.TrimSpace(a), names)].(*types.AttributeValueMemberN); ok {
				curN, _ = strconv.ParseInt(v.Value, 10, 64)
			}
			inc, _ := strconv.ParseInt(vals[strings.TrimSpace(b)].(*types.AttributeValueMemberN).Value, 10, 64)
			row[attr] = num(curN + inc)
		default:
			row[attr] = vals[rhs]
		}
	}
	if remPart != "" {
		for _, r := range strings.Split(remPart, ",") {
			delete(row, resolveAttr(strings.TrimSpace(r), names))
		}
	}
}

func splitTopLevel(s string) []string {
	var out []string
	depth, start := 0, 0
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '(':
			depth++
		case ')':
			depth--
		case ',':
			if depth == 0 {
				out = append(out, s[start:i])
				start = i + 1
			}
		}
	}
	return append(out, s[start:])
}

func (f *fakeDDB) TransactWriteItems(_ context.Context, in *dynamodb.TransactWriteItemsInput, _ ...func(*dynamodb.Options)) (*dynamodb.TransactWriteItemsOutput, error) {
	if h := f.beforeTx; h != nil {
		f.beforeTx = nil
		h(f)
	}
	f.txs = append(f.txs, in)
	f.ops = append(f.ops, "TransactWriteItems")
	f.ensure()
	if len(f.txErrs) > 0 {
		err := f.txErrs[0]
		f.txErrs = f.txErrs[1:]
		return nil, err
	}
	if in.ClientRequestToken != nil && *in.ClientRequestToken != "" && f.tokens[*in.ClientRequestToken] {
		return &dynamodb.TransactWriteItemsOutput{}, nil
	}
	reasons := make([]types.CancellationReason, len(in.TransactItems))
	failed := false
	seenKeys := map[string]bool{}
	for i, it := range in.TransactItems {
		reasons[i] = types.CancellationReason{Code: ptr("None")}
		ok := true
		var k string
		switch {
		case it.Put != nil:
			if err := checkBindings(it.Put.ExpressionAttributeNames, it.Put.ExpressionAttributeValues, it.Put.ConditionExpression); err != nil {
				return nil, err
			}
			f.ops = append(f.ops, "tx:Put")
			k = f.keyOf(*it.Put.TableName, it.Put.Item)
			if it.Put.ConditionExpression != nil {
				ok = evalCondition(f.items[k], *it.Put.ConditionExpression, it.Put.ExpressionAttributeNames, it.Put.ExpressionAttributeValues)
			}
		case it.Update != nil:
			if err := checkBindings(it.Update.ExpressionAttributeNames, it.Update.ExpressionAttributeValues, it.Update.ConditionExpression, it.Update.UpdateExpression); err != nil {
				return nil, err
			}
			f.ops = append(f.ops, "tx:Update")
			k = f.keyOf(*it.Update.TableName, it.Update.Key)
			if it.Update.ConditionExpression != nil {
				ok = evalCondition(f.items[k], *it.Update.ConditionExpression, it.Update.ExpressionAttributeNames, it.Update.ExpressionAttributeValues)
			}
		case it.Delete != nil:
			if err := checkBindings(it.Delete.ExpressionAttributeNames, it.Delete.ExpressionAttributeValues, it.Delete.ConditionExpression); err != nil {
				return nil, err
			}
			f.ops = append(f.ops, "tx:Delete")
			k = f.keyOf(*it.Delete.TableName, it.Delete.Key)
			if it.Delete.ConditionExpression != nil {
				ok = evalCondition(f.items[k], *it.Delete.ConditionExpression, it.Delete.ExpressionAttributeNames, it.Delete.ExpressionAttributeValues)
			}
		case it.ConditionCheck != nil:
			if err := checkBindings(it.ConditionCheck.ExpressionAttributeNames, it.ConditionCheck.ExpressionAttributeValues, it.ConditionCheck.ConditionExpression); err != nil {
				return nil, err
			}
			f.ops = append(f.ops, "tx:ConditionCheck")
			k = f.keyOf(*it.ConditionCheck.TableName, it.ConditionCheck.Key)
			ok = evalCondition(f.items[k], *it.ConditionCheck.ConditionExpression, it.ConditionCheck.ExpressionAttributeNames, it.ConditionCheck.ExpressionAttributeValues)
		default:
			f.ops = append(f.ops, "tx:other")
		}
		if k != "" && seenKeys[k] {
			return nil, errors.New("fakeDDB: duplicate key in transaction: " + k)
		}
		seenKeys[k] = true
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
			f.items[f.keyOf(*it.Put.TableName, it.Put.Item)] = maps.Clone(it.Put.Item)
		case it.Update != nil:
			k := f.keyOf(*it.Update.TableName, it.Update.Key)
			cur := f.items[k]
			if cur == nil {
				cur = maps.Clone(it.Update.Key)
			} else {
				cur = maps.Clone(cur)
			}
			applyUpdateExpr(cur, *it.Update.UpdateExpression, it.Update.ExpressionAttributeNames, it.Update.ExpressionAttributeValues)
			f.items[k] = cur
		case it.Delete != nil:
			delete(f.items, f.keyOf(*it.Delete.TableName, it.Delete.Key))
		}
	}
	if in.ClientRequestToken != nil && *in.ClientRequestToken != "" {
		f.tokens[*in.ClientRequestToken] = true
	}
	if len(f.afterTxErrs) > 0 {
		err := f.afterTxErrs[0]
		f.afterTxErrs = f.afterTxErrs[1:]
		return nil, err
	}
	return &dynamodb.TransactWriteItemsOutput{}, nil
}

func (f *fakeDDB) page(items []map[string]types.AttributeValue, start map[string]types.AttributeValue) ([]map[string]types.AttributeValue, map[string]types.AttributeValue) {
	sort.Slice(items, func(i, j int) bool { return f.keyOf("schedule", items[i]) < f.keyOf("schedule", items[j]) })
	if len(start) > 0 {
		i := sort.Search(len(items), func(i int) bool { return f.keyOf("schedule", items[i]) > f.keyOf("schedule", start) })
		items = items[i:]
	}
	if f.pageSize > 0 && len(items) > f.pageSize {
		last := items[f.pageSize-1]
		return items[:f.pageSize], map[string]types.AttributeValue{"serviceMonth": last["serviceMonth"], "stopId": last["stopId"]}
	}
	return items, nil
}

// Query serves the schedule table: serviceMonth equal and stopId BETWEEN :lo AND :hi, cut to pageSize before the
// FilterExpression (kind <> :block, or kind = :block) removes rows, as DynamoDB does, so a page can come back empty
// with a LastEvaluatedKey.
func (f *fakeDDB) Query(_ context.Context, in *dynamodb.QueryInput, _ ...func(*dynamodb.Options)) (*dynamodb.QueryOutput, error) {
	if err := checkBindings(in.ExpressionAttributeNames, in.ExpressionAttributeValues,
		in.KeyConditionExpression, in.FilterExpression, in.ProjectionExpression); err != nil {
		return nil, err
	}
	if in.IndexName != nil && *in.IndexName == "by-phone" {
		var rows []map[string]types.AttributeValue
		for _, row := range f.items {
			if evalCondition(row, *in.KeyConditionExpression, in.ExpressionAttributeNames, in.ExpressionAttributeValues) {
				rows = append(rows, row)
			}
		}
		sort.Slice(rows, func(i, j int) bool {
			ci, cj := strAttr(rows[i], "createdAt"), strAttr(rows[j], "createdAt")
			if ci != cj {
				if in.ScanIndexForward != nil && !*in.ScanIndexForward {
					return ci > cj
				}
				return ci < cj
			}
			return strAttr(rows[i], "bookingId") > strAttr(rows[j], "bookingId")
		})
		if in.Limit != nil && len(rows) > int(*in.Limit) {
			rows = rows[:*in.Limit]
		}
		return &dynamodb.QueryOutput{Items: rows}, nil
	}
	if strAttr(in.ExpressionAttributeValues, ":partition") == handoffReminderPartition {
		var rows []map[string]types.AttributeValue
		for k, row := range f.items {
			if strings.HasPrefix(k, "schedule|") && evalCondition(row, *in.KeyConditionExpression, in.ExpressionAttributeNames, in.ExpressionAttributeValues) {
				rows = append(rows, row)
			}
		}
		page, next := f.page(rows, in.ExclusiveStartKey)
		return &dynamodb.QueryOutput{Items: page, LastEvaluatedKey: next}, nil
	}
	if in.IndexName != nil && *in.IndexName == "pending-money" {
		order := func(row map[string]types.AttributeValue) string {
			return strAttr(row, "moneyCheckedAt") + "#" + strAttr(row, "bookingId")
		}
		var rows []map[string]types.AttributeValue
		for _, row := range f.items {
			if evalCondition(row, *in.KeyConditionExpression, in.ExpressionAttributeNames, in.ExpressionAttributeValues) &&
				(len(in.ExclusiveStartKey) == 0 || order(row) > order(in.ExclusiveStartKey)) {
				rows = append(rows, row)
			}
		}
		sort.Slice(rows, func(i, j int) bool { return order(rows[i]) < order(rows[j]) })
		if len(rows) <= int(*in.Limit) {
			return &dynamodb.QueryOutput{Items: rows}, nil
		}
		page := rows[:*in.Limit]
		last := page[len(page)-1]
		return &dynamodb.QueryOutput{Items: page, LastEvaluatedKey: map[string]types.AttributeValue{
			"bookingId": last["bookingId"], "moneyQueue": last["moneyQueue"], "moneyCheckedAt": last["moneyCheckedAt"],
		}}, nil
	}
	f.ops = append(f.ops, "Query")
	f.qrys = append(f.qrys, in)
	if in.ExpressionAttributeValues[":queue"] != nil {
		var rows, kept []map[string]types.AttributeValue
		for _, row := range f.items {
			if evalCondition(row, *in.KeyConditionExpression, in.ExpressionAttributeNames, in.ExpressionAttributeValues) {
				rows = append(rows, row)
			}
		}
		page, last := f.page(rows, in.ExclusiveStartKey)
		for _, row := range page {
			if evalCondition(row, *in.FilterExpression, in.ExpressionAttributeNames, in.ExpressionAttributeValues) {
				kept = append(kept, row)
			}
		}
		return &dynamodb.QueryOutput{Items: kept, LastEvaluatedKey: last}, nil
	}
	pk := in.ExpressionAttributeValues[":pk"].(*types.AttributeValueMemberS).Value
	lo := in.ExpressionAttributeValues[":lo"].(*types.AttributeValueMemberS).Value
	hi := in.ExpressionAttributeValues[":hi"].(*types.AttributeValueMemberS).Value
	var out []map[string]types.AttributeValue
	for k, it := range f.items {
		if !strings.HasPrefix(k, "schedule|") {
			continue
		}
		sm, ok := it["serviceMonth"].(*types.AttributeValueMemberS)
		sk, _ := it["stopId"].(*types.AttributeValueMemberS)
		if ok && sk != nil && sm.Value == pk && sk.Value >= lo && sk.Value <= hi {
			out = append(out, it)
		}
	}
	items, last := f.page(out, in.ExclusiveStartKey)
	var kept []map[string]types.AttributeValue
	for _, it := range items {
		kind, has := it["kind"].(*types.AttributeValueMemberS)
		if !has {
			continue
		}
		isBlock := kind.Value == "block"
		switch *in.FilterExpression {
		case "#kind <> :block":
			if !isBlock {
				kept = append(kept, it)
			}
		case "#kind = :block":
			if isBlock {
				kept = append(kept, it)
			}
		default:
			panic("unexpected filter " + *in.FilterExpression)
		}
	}
	return &dynamodb.QueryOutput{Items: kept, LastEvaluatedKey: last}, nil
}

// fakeStock implements Stock backed by fakeDDB, producing conditional hold/inventory actions for AWS reschedule tests.
type fakeStock struct {
	f      *fakeDDB
	invSKU string
	err    error
}

func (s *fakeStock) BuildReschedule(_ context.Context, holdID, bookingID, operationID string, from, to stock.Trip, _ []calendar.Date) ([]types.TransactWriteItem, error) {
	if s.err != nil {
		return nil, s.err
	}
	h := s.f.items[s.f.keyOf("holds", map[string]types.AttributeValue{"holdId": str(holdID)})]
	if h == nil {
		return nil, stock.ErrNotFound
	}
	if strAttr(h, "status") != stock.StatusConfirmed {
		return nil, stock.ErrNotConfirmed
	}
	if strAttr(h, "bookingId") != bookingID {
		return nil, stock.ErrOwnerChanged
	}
	rev := h["revision"]
	var items []types.TransactWriteItem
	if s.invSKU != "" {
		inv := s.f.items[s.f.keyOf("inventory", map[string]types.AttributeValue{"itemId": str(s.invSKU)})]
		if inv == nil {
			return nil, stock.ErrSoldOut
		}
		ver := inv["version"]
		items = append(items, types.TransactWriteItem{Update: &types.Update{
			TableName:                 ptr("inventory"),
			Key:                       map[string]types.AttributeValue{"itemId": str(s.invSKU)},
			UpdateExpression:          ptr("SET #version = #version + :one"),
			ConditionExpression:       ptr("#version = :seen"),
			ExpressionAttributeNames:  map[string]string{"#version": "version"},
			ExpressionAttributeValues: map[string]types.AttributeValue{":seen": ver, ":one": num(1)},
		}})
	}
	items = append(items, types.TransactWriteItem{Update: &types.Update{
		TableName:           ptr("holds"),
		Key:                 map[string]types.AttributeValue{"holdId": str(holdID)},
		UpdateExpression:    ptr("SET #trip = :trip, #revision = #revision + :one, operationId = :op"),
		ConditionExpression: ptr("#revision = :revision AND #status = :status AND bookingId = :owner AND #trip = :original"),
		ExpressionAttributeNames: map[string]string{
			"#revision": "revision", "#status": "status", "#trip": "trip",
		},
		ExpressionAttributeValues: map[string]types.AttributeValue{
			":revision": rev, ":status": str(stock.StatusConfirmed), ":owner": str(bookingID),
			":original": tripAV(from), ":trip": tripAV(to), ":one": num(1), ":op": str(operationID),
		},
	}})
	return items, nil
}

func (s *fakeStock) Get(_ context.Context, holdID string) (stock.Info, error) {
	h := s.f.items[s.f.keyOf("holds", map[string]types.AttributeValue{"holdId": str(holdID)})]
	if h == nil {
		return stock.Info{}, stock.ErrNotFound
	}
	var rev int
	if v, ok := h["revision"].(*types.AttributeValueMemberN); ok {
		rev, _ = strconv.Atoi(v.Value)
	}
	return stock.Info{
		Status:      strAttr(h, "status"),
		BookingID:   strAttr(h, "bookingId"),
		OperationID: strAttr(h, "operationId"),
		Revision:    rev,
	}, nil
}

func newTestAWS(f *fakeDDB) *AWS {
	a := newAWS(f, "bookings", "holds", "schedule", "webhooks", &fakeStock{f: f})
	a.now = func() time.Time { return time.Date(2026, 12, 1, 9, 30, 0, 0, time.UTC) }
	a.pause = func(context.Context, int) error { return nil }
	a.randRead = func(b []byte) (int, error) {
		for i := range b {
			b[i] = 0xab
		}
		return len(b), nil
	}
	return a
}

func newPlainAWS(c client) *AWS {
	var stk Stock
	if f, ok := unwrapFake(c); ok {
		stk = &fakeStock{f: f}
	}
	a := newAWS(c, "bookings", "holds", "schedule", "webhooks", stk)
	a.pause = func(context.Context, int) error { return nil }
	return a
}

func TestAWS(t *testing.T) {
	testStore(t, func(*testing.T) Store {
		return newPlainAWS(&fakeDDB{})
	})
}

func TestAWSShape(t *testing.T) {
	f := &fakeDDB{}
	a := newTestAWS(f)
	b := sample()
	f.seedHold(b.HoldID, stock.StatusPending, a.now().Add(time.Hour), b.Trip)
	const want = "abababababababababababababababab"
	id, err := a.Create(ctx, b, "")
	if err != nil {
		t.Fatal(err)
	}
	if id != want {
		t.Fatalf("id = %q", id)
	}
	if len(f.txs) != 1 || len(f.txs[0].TransactItems) != 4 {
		t.Fatalf("transactions = %+v", f.txs)
	}
	p := f.txs[0].TransactItems[0].Put
	if *p.TableName != "bookings" || *p.ConditionExpression != "attribute_not_exists(bookingId)" {
		t.Errorf("put = %v %v", *p.TableName, *p.ConditionExpression)
	}
	claim := f.txs[0].TransactItems[1].Update
	if *claim.TableName != "holds" || *claim.ConditionExpression != "#status = :pending AND expiresAt = :expiry AND attribute_not_exists(bookingId)" {
		t.Errorf("claim = %v %q", *claim.TableName, *claim.ConditionExpression)
	}
	if holdRow := f.items["holds|"+b.HoldID]; strAttr(holdRow, "bookingId") != want {
		t.Errorf("hold row = %+v", holdRow)
	}
	// Mark predecessor failed so replacement succeeds via ConditionCheck.
	if err := a.SetStatus(ctx, id, StatusPendingPayment, StatusFailed); err != nil {
		t.Fatal(err)
	}
	a.randRead = func(buf []byte) (int, error) {
		for i := range buf {
			buf[i] = 0xcd
		}
		return len(buf), nil
	}
	id2, err := a.Create(ctx, b, want)
	if err != nil {
		t.Fatal(err)
	}
	tx2 := f.txs[1].TransactItems
	if len(tx2) != 5 || tx2[1].Update == nil || tx2[2].ConditionCheck == nil {
		t.Fatalf("replacement tx = %+v", tx2)
	}
	if *tx2[1].Update.ConditionExpression != "#status = :pending AND expiresAt = :expiry AND bookingId = :prev" {
		t.Errorf("takeover condition = %q", *tx2[1].Update.ConditionExpression)
	}
	if *tx2[2].ConditionCheck.TableName != "bookings" || *tx2[2].ConditionCheck.ConditionExpression != "#status = :failed" || strAttr(tx2[2].ConditionCheck.Key, "bookingId") != want {
		t.Errorf("predecessor check = %+v", tx2[2].ConditionCheck)
	}
	for k, v := range map[string]string{
		"bookingId": want, "status": "pending_payment", "mode": "payment", "createdAt": "2026-12-01T09:30:00Z",
	} {
		if got, ok := p.Item[k].(*types.AttributeValueMemberS); !ok || got.Value != v {
			t.Errorf("%s = %v, want %q", k, p.Item[k], v)
		}
	}
	if n := p.Item["depositCents"].(*types.AttributeValueMemberN).Value; n != "2500" {
		t.Errorf("depositCents = %s", n)
	}
	if _, err := a.Get(ctx, id2); err != nil {
		t.Fatal(err)
	}
	lastGet := f.gets[len(f.gets)-1]
	if !*lastGet.ConsistentRead || strAttr(lastGet.Key, "bookingId") != id2 {
		t.Errorf("get = %+v", lastGet)
	}
	f.ups = nil
	if err := a.SetStatus(ctx, id2, StatusPendingPayment, StatusConfirmed); err != nil {
		t.Fatal(err)
	}
	// Becoming confirmed is one transaction: the conditional status update (with manage token, stopKeys, revision bump)
	// and a Put per stop — no separate manage lookup/token items.
	last := f.txs[len(f.txs)-1].TransactItems
	if len(f.ups) != 0 || len(last) != 3 || last[0].Update == nil || last[1].Put == nil || last[2].Put == nil {
		t.Fatalf("confirm wrote %d plain updates, transaction %+v", len(f.ups), last)
	}
	u := last[0].Update
	if *u.ConditionExpression != "#s = :from AND attribute_not_exists(manageTokenHash) AND #rev = :rev" || u.ExpressionAttributeNames["#s"] != "status" || u.ExpressionAttributeNames["#rev"] != "revision" {
		t.Errorf("update = %q %v", *u.ConditionExpression, u.ExpressionAttributeNames)
	}
}

// AC2: every item across bookings, holds, webhooks and schedule uses plain column names and native Maps/Lists, never
// pk/sk/recordType or JSON strings.
func TestAWSNativeMapsAndNoLegacyKeys(t *testing.T) {
	f := &fakeDDB{}
	a := newTestAWS(f)
	a.randRead = defaultRand
	b := sample()
	f.seedHold(b.HoldID, stock.StatusPending, a.now().Add(time.Hour), b.Trip)
	id, err := a.Create(ctx, b, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := a.SetStatus(ctx, id, StatusPendingPayment, StatusConfirmed); err != nil {
		t.Fatal(err)
	}
	out, back := ToteCounts(20, 1), ToteCounts(19, 1)
	if err := a.Apply(ctx, id, Transition{
		From: StatusConfirmed, To: StatusDelivered,
		Entry: HistoryEntry{Action: "delivered", At: "2026-12-05T10:00:00Z", Details: HistoryDetails{Counts: &out}},
	}); err != nil {
		t.Fatal(err)
	}
	if err := a.Apply(ctx, id, Transition{
		From: StatusDelivered, To: StatusCollected,
		Entry:          HistoryEntry{Action: "collected", At: "2026-12-12T10:00:00Z", Details: HistoryDetails{Counts: &back}},
		CountsOut:      &out,
		CountsReturned: &back,
		MissingItems:   true,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := a.MarkEvent(ctx, "evt_native"); err != nil {
		t.Fatal(err)
	}

	row := f.items["bookings|"+id]
	for _, mapAttr := range []string{"trip", "addOns", "contact", "dropoff", "pickup", "quote", "source", "countsOut", "countsReturned"} {
		if _, ok := row[mapAttr].(*types.AttributeValueMemberM); !ok {
			t.Errorf("booking.%s is %T, want native Map", mapAttr, row[mapAttr])
		}
	}
	for _, listAttr := range []string{"history", "stopKeys"} {
		l, ok := row[listAttr].(*types.AttributeValueMemberL)
		if !ok || len(l.Value) == 0 {
			t.Fatalf("booking.%s is %T, want non-empty List", listAttr, row[listAttr])
		}
		if _, ok := l.Value[0].(*types.AttributeValueMemberM); !ok {
			t.Errorf("booking.%s[0] is %T, want native Map", listAttr, l.Value[0])
		}
	}
	// History details must also be a native Map, never a JSON string.
	h0 := row["history"].(*types.AttributeValueMemberL).Value[0].(*types.AttributeValueMemberM).Value
	if _, ok := h0["details"].(*types.AttributeValueMemberM); !ok {
		t.Errorf("history[0].details is %T, want native Map", h0["details"])
	}

	var checkNoLegacy func(path string, v types.AttributeValue)
	checkNoLegacy = func(path string, v types.AttributeValue) {
		switch x := v.(type) {
		case *types.AttributeValueMemberS:
			if strings.HasPrefix(x.Value, "{") || strings.HasPrefix(x.Value, "[") {
				t.Errorf("%s holds JSON string %q", path, x.Value)
			}
		case *types.AttributeValueMemberM:
			for k, e := range x.Value {
				checkNoLegacy(path+"."+k, e)
			}
		case *types.AttributeValueMemberL:
			for i, e := range x.Value {
				checkNoLegacy(path+"["+strconv.Itoa(i)+"]", e)
			}
		}
	}
	for k, it := range f.items {
		for attr, v := range it {
			if attr == "pk" || attr == "sk" || attr == "recordType" {
				t.Errorf("%s has legacy attribute %s", k, attr)
			}
			checkNoLegacy(k+"."+attr, v)
		}
	}
}

func TestCreateHoldClaimConditionsBothStores(t *testing.T) {
	now := time.Date(2026, 12, 1, 9, 30, 0, 0, time.UTC)
	days := calendar.HeldDays("2026-12-05", "2026-12-12", 1)
	for _, kind := range []string{"memory", "aws"} {
		t.Run(kind, func(t *testing.T) {
			var s Store
			var mkHold func(status string, exp time.Time) string
			if kind == "memory" {
				sm := stock.NewMemoryWithClock(map[string]int{stock.Dollies: 10}, func() time.Time { return now })
				sm.SetStopsPerWindow(10)
				m := NewMemoryWithStock(sm)
				m.SetNow(func() time.Time { return now })
				s = m
				mkHold = func(status string, exp time.Time) string {
					// Seed with future expiry so Hold succeeds, then adjust clock or status as needed.
					origNow := now
					if !exp.After(now) {
						now = exp.Add(-time.Minute)
					}
					hid, err := sm.Hold(ctx, stock.HoldReq{Days: days, Need: stock.Need{stock.Dollies: 1}, ExpiresAt: exp, Trip: sample().Trip})
					now = origNow
					if err != nil {
						t.Fatal(err)
					}
					switch status {
					case stock.StatusConfirmed:
						if err := sm.Confirm(ctx, hid); err != nil {
							t.Fatal(err)
						}
					case stock.StatusReleased:
						if err := sm.Release(ctx, hid); err != nil {
							t.Fatal(err)
						}
					}
					return hid
				}
			} else {
				f := &fakeDDB{}
				a := newTestAWS(f)
				a.randRead = defaultRand
				a.now = func() time.Time { return now }
				s = a
				seq := 0
				mkHold = func(status string, exp time.Time) string {
					seq++
					hid := "a000000000000000000000000000000" + strconv.Itoa(seq)
					f.seedHold(hid, status, exp, sample().Trip)
					return hid
				}
			}

			// Missing, expired, released, and confirmed holds cannot be claimed.
			b := sample()
			b.HoldID = "99999999999999999999999999999999"
			if _, err := s.Create(ctx, b, ""); !errors.Is(err, ErrHoldNotPending) {
				t.Errorf("missing hold = %v, want ErrHoldNotPending", err)
			}
			b.HoldID = mkHold(stock.StatusPending, now.Add(-time.Second))
			if _, err := s.Create(ctx, b, ""); !errors.Is(err, ErrHoldNotPending) {
				t.Errorf("expired hold = %v, want ErrHoldNotPending", err)
			}
			b.HoldID = mkHold(stock.StatusReleased, now.Add(time.Hour))
			if _, err := s.Create(ctx, b, ""); !errors.Is(err, ErrHoldNotPending) {
				t.Errorf("released hold = %v, want ErrHoldNotPending", err)
			}
			b.HoldID = mkHold(stock.StatusConfirmed, now.Add(time.Hour))
			if _, err := s.Create(ctx, b, ""); !errors.Is(err, ErrHoldNotPending) {
				t.Errorf("confirmed hold = %v, want ErrHoldNotPending", err)
			}

			// Live pending hold: first claim succeeds, duplicate fails, replacement requires predecessor to be failed.
			b.HoldID = mkHold(stock.StatusPending, now.Add(time.Hour))
			id1, err := s.Create(ctx, b, "")
			if err != nil {
				t.Fatal(err)
			}
			if _, err := s.Create(ctx, b, ""); !errors.Is(err, ErrHoldClaimed) {
				t.Errorf("double claim = %v, want ErrHoldClaimed", err)
			}
			// Predecessor is still pending_payment, not failed: replacement must fail.
			if _, err := s.Create(ctx, b, id1); !errors.Is(err, ErrHoldClaimed) {
				t.Errorf("replace live predecessor = %v, want ErrHoldClaimed", err)
			}
			if err := s.SetStatus(ctx, id1, StatusPendingPayment, StatusFailed); err != nil {
				t.Fatal(err)
			}
			id2, err := s.Create(ctx, b, id1)
			if err != nil {
				t.Fatalf("replace failed predecessor = %v", err)
			}
			if owner, err := s.HoldOwner(ctx, b.HoldID); err != nil || owner != id2 {
				t.Errorf("owner = %q %v, want %q", owner, err, id2)
			}
		})
	}
}

func TestTermsAndSourceRoundTrip(t *testing.T) {
	for name, s := range map[string]Store{"memory": NewMemory(), "aws": newPlainAWS(&fakeDDB{})} {
		t.Run(name, func(t *testing.T) {
			b := sample()
			seedHoldIfAWS(s, b.HoldID, b.Trip)
			id, err := s.Create(ctx, b, "")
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
	if first, err := a.MarkEvent(ctx, "evt_9"); err != nil || !first {
		t.Fatalf("first mark = %v %v", first, err)
	}
	if first, err := a.MarkEvent(ctx, "evt_9"); err != nil || first {
		t.Fatalf("duplicate mark = %v %v", first, err)
	}
	p := f.puts[0]
	if *p.TableName != "webhooks" || *p.ConditionExpression != "attribute_not_exists(eventId)" || strAttr(p.Item, "eventId") != "evt_9" {
		t.Errorf("put = %+v", p)
	}
	for _, legacy := range []string{"pk", "sk", "recordType", "ttl"} {
		if _, has := p.Item[legacy]; has {
			t.Errorf("webhook item has legacy attribute %s", legacy)
		}
	}
	want := time.Date(2026, 12, 1, 9, 30, 0, 0, time.UTC).Add(30 * 24 * time.Hour).Unix()
	if got := p.Item["deleteAfter"].(*types.AttributeValueMemberN).Value; got != strconv.FormatInt(want, 10) {
		t.Errorf("deleteAfter = %s, want %d", got, want)
	}
}

func TestAWSDevIntentsRoundTrip(t *testing.T) {
	f := &fakeDDB{}
	a := newTestAWS(f)
	if got, v, err := a.LoadDevIntents(ctx, "bk1"); err != nil || got != nil || v != 0 {
		t.Fatalf("load before save = %q, %d, %v", got, v, err)
	}
	if ok, err := a.SaveDevIntents(ctx, "bk1", []byte(`[{"ID":"pi_fake_bk1_1"}]`), 0); err != nil || !ok {
		t.Fatalf("first save = %v, %v", ok, err)
	}
	// A second writer that loaded version 0 too loses, and writes nothing.
	if ok, err := a.SaveDevIntents(ctx, "bk1", []byte(`[{"ID":"stale"}]`), 0); err != nil || ok {
		t.Fatalf("stale save = %v, %v, want a lost race", ok, err)
	}
	if ok, err := a.SaveDevIntents(ctx, "bk1", []byte(`[{"ID":"pi_fake_bk1_1"},{"ID":"pi_fake_bk1_2"}]`), 1); err != nil || !ok {
		t.Fatalf("second save = %v, %v", ok, err)
	}
	got, v, err := a.LoadDevIntents(ctx, "bk1")
	if err != nil || v != 2 || string(got) != `[{"ID":"pi_fake_bk1_1"},{"ID":"pi_fake_bk1_2"}]` {
		t.Fatalf("load = %q, %d, %v", got, v, err)
	}
	p := f.puts[len(f.puts)-1]
	if *p.TableName != "webhooks" || strAttr(p.Item, "eventId") != "devfake_intents#bk1" || p.ConditionExpression == nil || *p.ConditionExpression != "intentsVersion = :v" {
		t.Errorf("put = %+v", p)
	}
	if _, ok := p.Item["deleteAfter"].(*types.AttributeValueMemberN); !ok {
		t.Error("devfake intents item has no TTL")
	}
}

// An item saved before versions existed (no version attribute) reads as version 0 and is replaced once.
func TestAWSDevIntentsWithoutVersion(t *testing.T) {
	f := &fakeDDB{}
	a := newTestAWS(f)
	f.ensure()
	k := f.keyOf("webhooks", map[string]types.AttributeValue{"eventId": str("devfake_intents#bk2")})
	f.items[k] = map[string]types.AttributeValue{"eventId": str("devfake_intents#bk2"), "intents": str(`[]`)}
	if _, v, err := a.LoadDevIntents(ctx, "bk2"); err != nil || v != 0 {
		t.Fatalf("load = %d, %v", v, err)
	}
	if ok, err := a.SaveDevIntents(ctx, "bk2", []byte(`[{"ID":"x"}]`), 0); err != nil || !ok {
		t.Fatalf("save over an unversioned item = %v, %v", ok, err)
	}
}

func TestAWSErrors(t *testing.T) {
	boom := errors.New("boom")
	a := newPlainAWS(errClient{boom})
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
	a = newPlainAWS(&fakeDDB{})
	seedHoldIfAWS(a, sample().HoldID, sample().Trip)
	a.randRead = func([]byte) (int, error) { return 0, rerr }
	if _, err := a.Create(ctx, sample(), ""); !errors.Is(err, rerr) {
		t.Errorf("rand = %v", err)
	}
	// A malformed item is an error, not a zero booking.
	f := &fakeDDB{items: map[string]map[string]types.AttributeValue{
		"bookings|x": {"bookingId": str("x")},
	}}
	if _, err := newPlainAWS(f).Get(ctx, "x"); err == nil || errors.Is(err, ErrNotFound) {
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
	for name, s := range map[string]Store{"memory": NewMemory(), "aws": newPlainAWS(&fakeDDB{})} {
		t.Run(name, func(t *testing.T) {
			b := sample()
			b.SelfPickup, b.Trip.SelfPickup, b.Handoff, b.Dropoff = true, true, &Handoff{Label: "Spot", Address: "1 Spot St", Instructions: "Text on arrival"}, Address{}
			seedHoldIfAWS(s, b.HoldID, b.Trip)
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
			old := sample()
			old.HoldID = "fedcba9876543210fedcba9876543210"
			seedHoldIfAWS(s, old.HoldID, old.Trip)
			id, err = s.Create(ctx, old, "")
			if err != nil {
				t.Fatal(err)
			}
			got, _ = s.Get(ctx, id)
			if got.SelfPickup || got.Trip.SelfPickup || got.Handoff != nil || got.Dropoff.PlaceID != "p1" {
				t.Errorf("doorstep booking = %+v", got)
			}
		})
	}
}

func TestAWSReturnOnlyPreservesDeliveryAndHandoff(t *testing.T) {
	b := sample()
	b.SelfReturn, b.Pickup = true, nil
	b.Handoff = &Handoff{Label: "Return spot", Address: "1 Spot St", Instructions: "Meet at your car"}
	item, err := bookingItem("test", b, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	got, err := decode(item)
	if err != nil || got.SelfPickup || !got.SelfReturn || got.Handoff == nil || *got.Handoff != *b.Handoff || got.Dropoff != b.Dropoff || got.Pickup != nil {
		t.Fatalf("return-only booking: %+v, %v", got, err)
	}
}

func TestAWSSelfPickupStoresNoDropoff(t *testing.T) {
	f := &fakeDDB{}
	b := sample()
	b.SelfPickup, b.Handoff, b.Dropoff = true, &Handoff{Label: "Spot"}, Address{}
	a := newTestAWS(f)
	f.seedHold(b.HoldID, stock.StatusPending, a.now().Add(time.Hour), b.Trip)
	if _, err := a.Create(ctx, b, ""); err != nil {
		t.Fatal(err)
	}
	item := f.txs[0].TransactItems[0].Put.Item
	if _, ok := item["dropoff"]; ok {
		t.Error("dropoff stored for a self-pickup booking")
	}
	if v, _ := item["selfPickup"].(*types.AttributeValueMemberBOOL); v == nil || !v.Value {
		t.Error("selfPickup flag not stored")
	}
	f = &fakeDDB{}
	a = newTestAWS(f)
	f.seedHold(sample().HoldID, stock.StatusPending, a.now().Add(time.Hour), sample().Trip)
	_, _ = a.Create(ctx, sample(), "")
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
	a := newTestAWS(f)
	f.seedHold(b.HoldID, stock.StatusPending, a.now().Add(time.Hour), b.Trip)
	if _, err := a.Create(ctx, b, ""); err != nil {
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
	var out []string
	for k, it := range f.items {
		if !strings.HasPrefix(k, "schedule|") {
			continue
		}
		if sm, ok := it["serviceMonth"].(*types.AttributeValueMemberS); ok && sm.Value == "2026-12" {
			out = append(out, it["stopId"].(*types.AttributeValueMemberS).Value+"="+it["status"].(*types.AttributeValueMemberS).Value)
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
	seedHoldIfAWS(s, b.HoldID, b.Trip)
	id, err := s.Create(ctx, b, "")
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func TestScheduleIndexBothStores(t *testing.T) {
	for name, mk := range map[string]func() Store{"memory": func() Store { return NewMemory() }, "aws": func() Store { return newPlainAWS(&fakeDDB{}) }} {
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
			if err := s.SetStatus(ctx, id, StatusPendingPayment, StatusConfirmed); !errors.Is(err, ErrWrongStatus) {
				t.Fatalf("repeat = %v", err)
			}
			if got := scheduleOf(t, s); !reflect.DeepEqual(got, want) {
				t.Fatalf("after repeat: %+v", got)
			}
			if err := s.SetStatus(ctx, id, StatusConfirmed, StatusNeedsAttention); err != nil {
				t.Fatal(err)
			}
			got := scheduleOf(t, s)
			if len(got) != 2 || got[0].Status != StatusNeedsAttention || got[1].Status != StatusNeedsAttention {
				t.Fatalf("needs_attention = %+v", got)
			}
			if err := s.SetStatus(ctx, id, StatusNeedsAttention, StatusFailed); err != nil {
				t.Fatal(err)
			}
			if got := scheduleOf(t, s); len(got) != 0 {
				t.Fatalf("after failed: %+v", got)
			}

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
			if err := s.SetStatus(ctx, rv, StatusPendingReview, StatusExpired); err != nil {
				t.Fatal(err)
			}
			if items, _ := s.Schedule(ctx, "2027-01-01", "2027-01-31"); len(items) != 0 {
				t.Fatalf("expired review still indexed: %+v", items)
			}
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
	if got := f.sched(); !reflect.DeepEqual(got, []string{"2026-12-05#08:00#dropoff#" + id + "=confirmed", "2026-12-12#13:00#pickup#" + id + "=confirmed"}) {
		t.Fatalf("items = %v", got)
	}
	it := f.items["schedule|2026-12|2026-12-05#08:00#dropoff#"+id]
	for k, v := range map[string]string{
		"serviceMonth": "2026-12", "stopId": "2026-12-05#08:00#dropoff#" + id, "date": "2026-12-05", "leg": "dropoff",
		"startsAt": "2026-12-05T08:00", "endsAt": "2026-12-05T11:00",
		"kind": "dropoff", "windowId": "sat-am", "status": "confirmed", "bookingId": id,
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
		case "GetItem", "PutItem", "UpdateItem", "DeleteItem", "Query", "TransactWriteItems", "tx:Put", "tx:Update", "tx:Delete", "tx:ConditionCheck":
		default:
			t.Errorf("op %s is not granted", op)
		}
	}
	if len(f.qrys) != 3 {
		t.Errorf("a Dec to Feb range ran %d queries, want one per month", len(f.qrys))
	}
}

func TestPaginationAcrossPages(t *testing.T) {
	f := &fakeDDB{}
	ids := confirmedBookings(t, f, 5)
	f.pageSize = 2
	if len(f.sched()) != 10 {
		t.Fatalf("items = %d", len(f.sched()))
	}
	f.qrys = nil
	items, err := newPlainAWS(f).Schedule(ctx, "2026-12-01", "2026-12-31")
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
		out.Item = maps.Clone(out.Item)
	}
	if r.onGet != nil {
		r.onGet()
	}
	return out, err
}

func TestStatusMovedBetweenReadAndTransact(t *testing.T) {
	f := &fakeDDB{}
	a := newPlainAWS(&racyDDB{fakeDDB: f, onGet: func() {
		for k, it := range f.items {
			if strings.HasPrefix(k, "bookings|") {
				it["status"] = str(StatusExpired)
			}
		}
	}})
	id := newBooking(t, a, "a0000000000000000000000000000001", nil)
	if err := a.SetStatus(ctx, id, StatusPendingPayment, StatusConfirmed); !errors.Is(err, ErrWrongStatus) {
		t.Fatalf("SetStatus = %v", err)
	}
	if len(f.sched()) != 0 {
		t.Fatalf("items written: %v", f.sched())
	}
	rv := newBooking(t, a, "a0000000000000000000000000000003", func(b *Booking) { b.Status, b.Mode = StatusPendingReview, ModeSetup })
	f.items["bookings|"+rv]["status"] = str(StatusPendingReview)
	if err := a.MarkCardSaved(ctx, rv); !errors.Is(err, ErrWrongStatus) {
		t.Fatalf("MarkCardSaved = %v", err)
	}
	if len(f.sched()) != 0 {
		t.Fatalf("items written: %v", f.sched())
	}
	if _, ok := f.items["bookings|"+rv]["cardSaved"]; ok {
		t.Error("cardSaved was set although the transaction was cancelled")
	}
}

func TestScheduleInvalidRangeMakesNoQueries(t *testing.T) {
	f := &fakeDDB{}
	a := newPlainAWS(f)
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
	a := newPlainAWS(f)
	_ = a.SetStatus(ctx, ids[0], StatusConfirmed, StatusNeedsAttention)
	for _, it := range []map[string]types.AttributeValue{
		{"serviceMonth": str("2026-12"), "stopId": str("2026-12-05#08:00#dropoff#x"), "date": str("2026-12-05"), "kind": str("dropoff")},
		{"serviceMonth": str("2026-12"), "stopId": str("2026-12-06#08:00#dropoff#y"), "date": str("garbage"), "kind": str("dropoff"), "bookingId": str("y")},
		{"serviceMonth": str("2026-12"), "stopId": str("2026-12-07#08:00#dropoff#z"), "date": str("2026-12-07"), "bookingId": str("z")},
	} {
		f.items[f.keyOf("schedule", it)] = it
	}
	items, err := a.Schedule(ctx, "2026-12-01", "2026-12-31")
	if err != nil || len(items) != 2 {
		t.Fatalf("items = %+v %v", items, err)
	}
}

func TestApplyBothStores(t *testing.T) {
	for name, mk := range map[string]func() Store{"memory": func() Store { return NewMemory() }, "aws": func() Store { return newPlainAWS(&fakeDDB{}) }} {
		t.Run(name, func(t *testing.T) {
			s := mk()
			id := newBooking(t, s, "a0000000000000000000000000000001", nil)
			_ = s.SetStatus(ctx, id, StatusPendingPayment, StatusConfirmed)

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
			out, back := ToteCounts(21, 1), ToteCounts(20, 1)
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

// Apply is one transaction: the booking update (conditioned on status and revision, updating stopKeys and revision)
// comes first, then only Put and Delete of schedule items.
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
	if *u.ConditionExpression != "#s = :from AND #rev = :rev" ||
		!strings.Contains(*u.UpdateExpression, "list_append(if_not_exists(#h, :empty), :entry)") ||
		!strings.Contains(*u.UpdateExpression, "stopKeys = :sk, #rev = #rev + :one") {
		t.Errorf("update = %q / %q", *u.UpdateExpression, *u.ConditionExpression)
	}
}

func TestMalformedBookingErrorsNameTheItem(t *testing.T) {
	f := &fakeDDB{}
	a := newTestAWS(f)
	a.randRead = defaultRand
	id := newBooking(t, a, "a0000000000000000000000000000001", nil)
	item := f.items["bookings|"+id]
	item["history"] = &types.AttributeValueMemberL{Value: []types.AttributeValue{str("x")}}
	_, err := a.Get(ctx, id)
	if err == nil || !strings.Contains(err.Error(), "malformed booking "+id) || !strings.Contains(err.Error(), "history") {
		t.Errorf("err = %v", err)
	}
	item["history"] = str("not-a-list")
	if _, err := a.Get(ctx, id); err == nil || !strings.Contains(err.Error(), "history") {
		t.Errorf("err = %v", err)
	}
}

func TestPaymentFieldsBothStores(t *testing.T) {
	for name, mk := range map[string]func() Store{"memory": func() Store { return NewMemory() }, "aws": func() Store { return newPlainAWS(&fakeDDB{}) }} {
		t.Run(name, func(t *testing.T) {
			s := mk()
			id := newBooking(t, s, "a0000000000000000000000000000001", func(b *Booking) { b.Status, b.Mode = StatusPendingReview, ModeSetup })
			if err := s.SetPayment(ctx, "ffffffffffffffffffffffffffffffff", PaymentFields{StripeCustomerID: "cus_1"}); !errors.Is(err, ErrNotFound) {
				t.Fatalf("unknown = %v", err)
			}
			if err := s.SetPayment(ctx, id, PaymentFields{StripeCustomerID: "cus_1", PaymentMethodID: "pm_1"}); err != nil {
				t.Fatal(err)
			}
			if err := s.SetPayment(ctx, id, PaymentFields{}); err != nil {
				t.Fatal(err)
			}
			if err := s.MarkCardSaved(ctx, id); err != nil {
				t.Fatal(err)
			}
			b, _ := s.Get(ctx, id)
			if b.StripeCustomerID != "cus_1" || b.PaymentMethodID != "pm_1" || b.Status != StatusPendingReview {
				t.Fatalf("booking = %+v", b)
			}

			e1 := HistoryEntry{Action: "approved_pay_link", At: "2026-12-01T10:00:00Z"}
			if err := s.Apply(ctx, id, Transition{From: StatusPendingReview, To: StatusAwaitingPayment, Entry: e1, Payment: &PaymentFields{CheckoutURL: "https://pay.test/1"}}); err != nil {
				t.Fatal(err)
			}
			if got := scheduleOf(t, s); len(got) != 2 || got[0].Status != StatusAwaitingPayment {
				t.Fatalf("schedule = %+v", got)
			}
			e2 := HistoryEntry{Action: "paid", At: "2026-12-01T11:00:00Z"}
			if err := s.Apply(ctx, id, Transition{From: StatusAwaitingPayment, To: StatusConfirmed, Entry: e2,
				Payment: &PaymentFields{DepositPaymentIntentID: "pi_1", DepositPaidAt: "2026-12-01T11:00:00Z"}}); err != nil {
				t.Fatal(err)
			}
			yes, no := true, false
			e3 := HistoryEntry{Action: "cancelled", At: "2026-12-02T10:00:00Z", Details: HistoryDetails{Refund: &yes}}
			if err := s.Apply(ctx, id, Transition{From: StatusConfirmed, To: StatusCancelled, Entry: e3,
				Payment: &PaymentFields{PaySessionID: "cs_pay_1", DepositRefundAttempt: "2", PayLinkAttempt: "0-r1", PayLinkExpiresAt: "2026-12-02T10:00:00Z"}}); err != nil {
				t.Fatal(err)
			}
			if got := scheduleOf(t, s); len(got) != 0 {
				t.Fatalf("schedule after cancel = %+v", got)
			}
			e4 := HistoryEntry{Action: "refund_failed", At: "2026-12-02T10:00:01Z"}
			if err := s.Apply(ctx, id, Transition{From: StatusCancelled, To: StatusCancelled, Entry: e4, Payment: &PaymentFields{DepositRefundFailed: &yes}}); err != nil {
				t.Fatal(err)
			}
			if b, _ := s.Get(ctx, id); !b.DepositRefundFailed || b.DepositRefundID != "" {
				t.Fatalf("booking = %+v", b)
			}
			e5 := HistoryEntry{Action: "refunded", At: "2026-12-02T10:05:00Z"}
			if err := s.Apply(ctx, id, Transition{From: StatusCancelled, To: StatusCancelled, Entry: e5,
				Payment: &PaymentFields{DepositRefundID: "re_1", DepositRefundedAt: "2026-12-02T10:05:00Z", DepositRefundFailed: &no}}); err != nil {
				t.Fatal(err)
			}
			b, _ = s.Get(ctx, id)
			if b.Status != StatusCancelled || b.StripeCustomerID != "cus_1" || b.PaymentMethodID != "pm_1" || b.CheckoutURL != "https://pay.test/1" ||
				b.DepositPaymentIntentID != "pi_1" || b.DepositPaidAt != "2026-12-01T11:00:00Z" || b.DepositRefundID != "re_1" ||
				b.DepositRefundedAt != "2026-12-02T10:05:00Z" || b.DepositRefundFailed ||
				b.PaySessionID != "cs_pay_1" || b.DepositRefundAttempt != "2" || b.PayLinkAttempt != "0-r1" || b.PayLinkExpiresAt != "2026-12-02T10:00:00Z" ||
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
	for name, mk := range map[string]func() Store{"memory": func() Store { return NewMemory() }, "aws": func() Store { return newPlainAWS(&fakeDDB{}) }} {
		t.Run(name, func(t *testing.T) {
			s := mk()
			id := newBooking(t, s, "a0000000000000000000000000000001", nil)
			_ = s.SetStatus(ctx, id, StatusPendingPayment, StatusCancelled)
			// Wrong status with OnlyIfNoRefund must still report ErrWrongStatus, not ErrRefundRecorded.
			if err := s.Apply(ctx, id, Transition{From: StatusConfirmed, To: StatusCancelled, OnlyIfNoRefund: true}); !errors.Is(err, ErrWrongStatus) {
				t.Fatalf("wrong status = %v, want ErrWrongStatus", err)
			}
			rec := func(refund string) error {
				return s.Apply(ctx, id, Transition{From: StatusCancelled, To: StatusCancelled, OnlyIfNoRefund: true,
					Entry: HistoryEntry{Action: "refunded"}, Payment: &PaymentFields{DepositRefundID: refund}})
			}
			if err := rec("re_1"); err != nil {
				t.Fatal(err)
			}
			if err := rec("re_1"); !errors.Is(err, ErrRefundRecorded) {
				t.Fatalf("second = %v", err)
			}
			if b, _ := s.Get(ctx, id); len(b.History) != 1 || b.DepositRefundID != "re_1" {
				t.Errorf("booking = %+v", b)
			}
		})
	}
}

// OnlyIfNoDeposit records a deposit PaymentIntent and the confirmed status in one write: the first intent wins, the same
// intent again is accepted (a repeat delivery), and another intent gets ErrDepositRecorded and writes nothing.
func TestApplyOnlyIfNoDepositBothStores(t *testing.T) {
	for name, mk := range map[string]func() Store{"memory": func() Store { return NewMemory() }, "aws": func() Store { return newPlainAWS(&fakeDDB{}) }} {
		t.Run(name, func(t *testing.T) {
			s := mk()
			id := newBooking(t, s, "a0000000000000000000000000000001", nil)
			pay := func(from, to, pi string) error {
				return s.Apply(ctx, id, Transition{From: from, To: to, OnlyIfNoDeposit: true, Entry: HistoryEntry{Action: "paid"},
					Payment: &PaymentFields{DepositPaymentIntentID: pi}})
			}
			if err := pay(StatusPendingPayment, StatusConfirmed, "pi_a"); err != nil {
				t.Fatal(err)
			}
			// The status moved first: the loser sees the wrong status, as on a plain SetStatus.
			if err := pay(StatusPendingPayment, StatusConfirmed, "pi_b"); !errors.Is(err, ErrWrongStatus) {
				t.Fatalf("loser on a moved status = %v", err)
			}
			// Same status, another intent: the deposit condition alone refuses it.
			if err := pay(StatusConfirmed, StatusConfirmed, "pi_b"); !errors.Is(err, ErrDepositRecorded) {
				t.Fatalf("other intent = %v, want ErrDepositRecorded", err)
			}
			if err := pay(StatusConfirmed, StatusConfirmed, "pi_a"); err != nil {
				t.Fatalf("same intent = %v", err)
			}
			if b, _ := s.Get(ctx, id); b.DepositPaymentIntentID != "pi_a" || len(b.History) != 2 {
				t.Errorf("booking = %+v", b)
			}
			// The burned-key count is stored with the payment fields and only ever grows.
			if err := s.SetPayment(ctx, id, PaymentFields{CheckoutKeysBurned: 2}); err != nil {
				t.Fatal(err)
			}
			if b, _ := s.Get(ctx, id); b.CheckoutKeysBurned != 2 {
				t.Errorf("burned = %d", b.CheckoutKeysBurned)
			}
		})
	}
}

// A different intent written after the read but before the write fails the stored condition, so the loser cannot
// overwrite the winner's intent.
func TestAWSApplyOnlyIfNoDepositRaceCondition(t *testing.T) {
	f := &fakeDDB{}
	r := &racyRefundDDB{fakeDDB: f}
	a := newPlainAWS(r)
	id := newBooking(t, a, "a0000000000000000000000000000001", nil)
	r.onGet = func(it map[string]types.AttributeValue) {
		it["depositPaymentIntentId"] = str("pi_other")
		r.onGet = nil
	}
	err := a.Apply(ctx, id, Transition{From: StatusPendingPayment, To: StatusConfirmed, OnlyIfNoDeposit: true,
		Entry: HistoryEntry{Action: "paid"}, Payment: &PaymentFields{DepositPaymentIntentID: "pi_mine"}})
	if !errors.Is(err, ErrDepositRecorded) {
		t.Fatalf("err = %v, want ErrDepositRecorded", err)
	}
	cond := *f.txs[len(f.txs)-1].TransactItems[0].Update.ConditionExpression
	if !strings.Contains(cond, "attribute_not_exists(depositPaymentIntentId)") {
		t.Errorf("ConditionExpression = %q", cond)
	}
	if b, _ := a.Get(ctx, id); b.Status != StatusPendingPayment || b.DepositPaymentIntentID != "pi_other" {
		t.Errorf("booking = %+v", b)
	}
}

type racyRefundDDB struct {
	*fakeDDB
	onGet func(it map[string]types.AttributeValue)
}

func (r *racyRefundDDB) GetItem(ctx context.Context, in *dynamodb.GetItemInput, opts ...func(*dynamodb.Options)) (*dynamodb.GetItemOutput, error) {
	out, err := r.fakeDDB.GetItem(ctx, in, opts...)
	if err == nil && out.Item != nil && r.onGet != nil {
		snap := maps.Clone(out.Item)
		r.onGet(r.items[r.keyOf(*in.TableName, in.Key)])
		out.Item = snap
	}
	return out, err
}

func TestAWSApplyOnlyIfNoRefundRaceCondition(t *testing.T) {
	f := &fakeDDB{}
	r := &racyRefundDDB{fakeDDB: f}
	a := newPlainAWS(r)
	id := newBooking(t, a, "a0000000000000000000000000000001", nil)
	_ = a.SetStatus(ctx, id, StatusPendingPayment, StatusCancelled)
	r.onGet = func(it map[string]types.AttributeValue) {
		it["refundId"] = str("re_other")
		r.onGet = nil
	}
	err := a.Apply(ctx, id, Transition{
		From: StatusCancelled, To: StatusCancelled, OnlyIfNoRefund: true,
		Entry: HistoryEntry{Action: "refunded"}, Payment: &PaymentFields{DepositRefundID: "re_mine"},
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
	out := ToteCounts(20, 1)
	for _, tc := range []struct {
		back Counts
		want bool
	}{
		{ToteCounts(19, 1), true},
		{ToteCounts(20, 0), true},
		{ToteCounts(20, 1), false},
		{ToteCounts(21, 2), false},
	} {
		if got := tc.back.Short(out); got != tc.want {
			t.Errorf("(%+v).Short(%+v) = %v, want %v", tc.back, out, got, tc.want)
		}
	}
}

// confirmedBookings makes n confirmed bookings on one table, each with its two schedule stops.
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
	return ids
}

// Create classifies transaction cancellations: a failed booking Put is the raw cancellation, and a claim that lost a race
// since Create's read is told apart by re-reading the hold.
func TestAWSCreateCancellationReasons(t *testing.T) {
	expires := time.Date(2026, 12, 1, 9, 30, 0, 0, time.UTC).Add(time.Hour)
	setup := func(hold string) (*fakeDDB, *AWS, Booking) {
		f := &fakeDDB{}
		a := newTestAWS(f)
		a.randRead = defaultRand
		b := sample()
		b.HoldID = hold
		f.seedHold(hold, stock.StatusPending, expires, b.Trip)
		return f, a, b
	}
	t.Run("booking put failed", func(t *testing.T) {
		f, a, b := setup("a0000000000000000000000000000041")
		f.txErrs = []error{ccfAt(0, "ConditionalCheckFailed", "None")}
		_, err := a.Create(ctx, b, "")
		var tc *types.TransactionCanceledException
		if !errors.As(err, &tc) || errors.Is(err, ErrHoldClaimed) || errors.Is(err, ErrHoldNotPending) {
			t.Fatalf("Create = %v, want the raw TransactionCanceledException", err)
		}
	})
	t.Run("claimed by another booking", func(t *testing.T) {
		f, a, b := setup("a0000000000000000000000000000042")
		f.beforeTx = func(f *fakeDDB) { f.items["holds|"+b.HoldID]["bookingId"] = str("other") }
		if _, err := a.Create(ctx, b, ""); !errors.Is(err, ErrHoldClaimed) {
			t.Fatalf("Create = %v, want ErrHoldClaimed", err)
		}
	})
	t.Run("released between read and write", func(t *testing.T) {
		f, a, b := setup("a0000000000000000000000000000043")
		f.beforeTx = func(f *fakeDDB) { f.items["holds|"+b.HoldID]["status"] = str(stock.StatusReleased) }
		if _, err := a.Create(ctx, b, ""); !errors.Is(err, ErrHoldNotPending) {
			t.Fatalf("Create = %v, want ErrHoldNotPending", err)
		}
	})
	t.Run("predecessor no longer failed", func(t *testing.T) {
		f, a, b := setup("a0000000000000000000000000000044")
		prev := newBooking(t, a, "a0000000000000000000000000000045", nil)
		f.items["bookings|"+prev]["status"] = str(StatusFailed)
		f.items["holds|"+b.HoldID]["bookingId"] = str(prev)
		f.beforeTx = func(f *fakeDDB) { f.items["bookings|"+prev]["status"] = str(StatusCancelled) }
		if _, err := a.Create(ctx, b, prev); !errors.Is(err, ErrHoldClaimed) {
			t.Fatalf("Create = %v, want ErrHoldClaimed", err)
		}
	})
}

// The replay identity and the Checkout inputs survive a save and a read on AWS, so a retry sends identical parameters.
func TestAWSCreateKeepsTheReplayIdentityAndCheckoutInputs(t *testing.T) {
	expires := time.Date(2026, 12, 1, 9, 30, 0, 0, time.UTC).Add(time.Hour)
	f := &fakeDDB{}
	a := newTestAWS(f)
	a.randRead = defaultRand
	b := sample()
	b.HoldID = "a0000000000000000000000000000051"
	b.SubmissionID, b.Fingerprint = "5f0c1d7e-3b1a-4c8e-9a41-2d6f0b7c9e11", "abc123"
	b.CheckoutExpiresAt, b.CheckoutBase = "2026-12-01T10:01:00Z", "https://rent.example.test"
	f.seedHold(b.HoldID, stock.StatusPending, expires, b.Trip)
	id, err := a.Create(ctx, b, "")
	if err != nil {
		t.Fatal(err)
	}
	got, err := a.Get(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if got.SubmissionID != b.SubmissionID || got.Fingerprint != b.Fingerprint || got.CheckoutExpiresAt != b.CheckoutExpiresAt || got.CheckoutBase != b.CheckoutBase {
		t.Errorf("round trip = %+v", got)
	}
}

func TestPartyCountsShortAndClone(t *testing.T) {
	out := Counts{"chairs": 24, "tables6": 4, "coolers": 1}
	if (Counts{"chairs": 24, "tables6": 4, "coolers": 1}).Short(out) {
		t.Error("equal counts are short")
	}
	if !(Counts{"chairs": 24, "tables6": 3, "coolers": 1}).Short(out) {
		t.Error("one table fewer is not short")
	}
	if !(Counts{"chairs": 24, "tables6": 4}).Short(out) {
		t.Error("a missing key (zero) is not short")
	}
	c := out.Clone()
	c["chairs"] = 1
	if out["chairs"] != 24 {
		t.Error("Clone shares its map")
	}
	if Counts(nil).Clone() != nil {
		t.Error("nil Clone is not nil")
	}
}

func TestBookingItemRoundTripsRentalTax(t *testing.T) {
	b := sample()
	b.Quote = pricing.Result{
		SubtotalCents: 5555, TaxCents: 389, TotalCents: 5944,
		DepositCents: 2500, DueLaterCents: 3444,
		Tax: &pricing.TaxSnapshot{
			Source: "ohio-finder-rehearsal-fixture", Jurisdiction: "OH/39025", Date: "2026-12-03",
			RateBasisPoints: 700, TaxableCents: 5555,
		},
	}
	item, err := bookingItem("aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", b, time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	got, err := decode(item)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got.Quote, b.Quote) {
		t.Fatalf("saved quote = %+v, want %+v", got.Quote, b.Quote)
	}
}
