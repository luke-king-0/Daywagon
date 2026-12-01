package admin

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

// fakeDDB is a tiny keyed table that honours the few condition expressions the store uses, and records the
// operations so a test can assert that nothing beyond the five allowed actions is called.
type fakeDDB struct {
	items map[string]map[string]types.AttributeValue
	ops   []string
	puts  []*dynamodb.PutItemInput
	dels  []*dynamodb.DeleteItemInput
	upds  []*dynamodb.UpdateItemInput
	qrys  []*dynamodb.QueryInput
	txs   []*dynamodb.TransactWriteItemsInput
	// onDelete runs after a delete succeeds, to simulate a concurrent delete.
	onDelete func(f *fakeDDB)
	// pageSize, when set, caps a Query page and pages in id order with LastEvaluatedKey.
	pageSize int
	// beforeUpdate runs at the start of each UpdateItem, to simulate a concurrent writer.
	beforeUpdate func(f *fakeDDB)
}

func newFake() *fakeDDB { return &fakeDDB{items: map[string]map[string]types.AttributeValue{}} }

func k(m map[string]types.AttributeValue) string { return sv(m, "kind") + "|" + sv(m, "id") }

func sv(m map[string]types.AttributeValue, name string) string {
	if v, ok := m[name].(*types.AttributeValueMemberS); ok {
		return v.Value
	}
	return ""
}

func nv(m map[string]types.AttributeValue, name string) int64 { return n(m, name) }

func ccf() error { return &types.ConditionalCheckFailedException{} }

func (f *fakeDDB) PutItem(_ context.Context, in *dynamodb.PutItemInput, _ ...func(*dynamodb.Options)) (*dynamodb.PutItemOutput, error) {
	f.ops = append(f.ops, "PutItem")
	f.puts = append(f.puts, in)
	if in.ConditionExpression != nil && *in.ConditionExpression == "attribute_not_exists(id)" {
		if _, ok := f.items[k(in.Item)]; ok {
			return nil, ccf()
		}
	}
	f.items[k(in.Item)] = in.Item
	return &dynamodb.PutItemOutput{}, nil
}

func (f *fakeDDB) GetItem(_ context.Context, in *dynamodb.GetItemInput, _ ...func(*dynamodb.Options)) (*dynamodb.GetItemOutput, error) {
	f.ops = append(f.ops, "GetItem")
	return &dynamodb.GetItemOutput{Item: f.items[k(in.Key)]}, nil
}

func (f *fakeDDB) DeleteItem(_ context.Context, in *dynamodb.DeleteItemInput, _ ...func(*dynamodb.Options)) (*dynamodb.DeleteItemOutput, error) {
	f.ops = append(f.ops, "DeleteItem")
	f.dels = append(f.dels, in)
	old, ok := f.items[k(in.Key)]
	if in.ConditionExpression != nil {
		if !ok {
			return nil, ccf()
		}
		if g, ok := in.ExpressionAttributeValues[":g"]; ok && sv(old, "gen") != g.(*types.AttributeValueMemberS).Value {
			return nil, ccf()
		}
		if _, live := in.ExpressionAttributeValues[":now"]; live {
			now := in.ExpressionAttributeValues[":now"].(*types.AttributeValueMemberN)
			if nv(old, "deleteAfter") <= nv(map[string]types.AttributeValue{"x": now}, "x") {
				return nil, ccf()
			}
		}
	}
	delete(f.items, k(in.Key))
	if f.onDelete != nil {
		f.onDelete(f)
	}
	out := &dynamodb.DeleteItemOutput{}
	if in.ReturnValues == types.ReturnValueAllOld {
		out.Attributes = old
	}
	return out, nil
}

func (f *fakeDDB) UpdateItem(_ context.Context, in *dynamodb.UpdateItemInput, _ ...func(*dynamodb.Options)) (*dynamodb.UpdateItemOutput, error) {
	f.ops = append(f.ops, "UpdateItem")
	f.upds = append(f.upds, in)
	if f.beforeUpdate != nil {
		hook := f.beforeUpdate
		f.beforeUpdate = nil
		hook(f)
	}
	it, ok := f.items[k(in.Key)]
	switch *in.UpdateExpression {
	case "SET signCount = :sc, backupState = :bs, lastUsedAt = :at":
		if !ok {
			return nil, ccf()
		}
		it["signCount"], it["backupState"], it["lastUsedAt"] = in.ExpressionAttributeValues[":sc"], in.ExpressionAttributeValues[":bs"], in.ExpressionAttributeValues[":at"]
	case "ADD #n :one SET #exp = if_not_exists(#exp, :end)":
		now := nv(map[string]types.AttributeValue{"x": in.ExpressionAttributeValues[":now"]}, "x")
		if ok && nv(it, "deleteAfter") <= now {
			return nil, ccf()
		}
		if !ok {
			it = map[string]types.AttributeValue{"kind": in.Key["kind"], "id": in.Key["id"], "deleteAfter": in.ExpressionAttributeValues[":end"], "count": num(0)}
			f.items[k(in.Key)] = it
		}
		it["count"] = num(nv(it, "count") + 1)
		return &dynamodb.UpdateItemOutput{Attributes: it}, nil
	case "SET credCount = :n":
		if ok && nv(it, "credCount") != 0 {
			return nil, ccf()
		}
		if _, has := it["credCount"]; has {
			return nil, ccf()
		}
		if !ok {
			it = map[string]types.AttributeValue{"kind": in.Key["kind"], "id": in.Key["id"]}
			f.items[k(in.Key)] = it
		}
		it["credCount"] = in.ExpressionAttributeValues[":n"]
	case "SET recoveryGen = :g":
		if in.ConditionExpression == nil {
			panic("recoveryGen set without a condition")
		}
		if cur, has := it["recoveryGen"]; ok && has {
			old, withOld := in.ExpressionAttributeValues[":old"]
			if !withOld || cur.(*types.AttributeValueMemberS).Value != old.(*types.AttributeValueMemberS).Value {
				return nil, ccf()
			}
		}
		if !ok {
			it = map[string]types.AttributeValue{"kind": in.Key["kind"], "id": in.Key["id"]}
			f.items[k(in.Key)] = it
		}
		it["recoveryGen"] = in.ExpressionAttributeValues[":g"]
	default:
		panic("unexpected update " + *in.UpdateExpression)
	}
	return &dynamodb.UpdateItemOutput{}, nil
}

func (f *fakeDDB) Query(_ context.Context, in *dynamodb.QueryInput, _ ...func(*dynamodb.Options)) (*dynamodb.QueryOutput, error) {
	f.ops = append(f.ops, "Query")
	f.qrys = append(f.qrys, in)
	kind := sv(in.ExpressionAttributeValues, ":k")
	out := &dynamodb.QueryOutput{}
	for _, it := range f.items {
		if sv(it, "kind") == kind {
			if in.FilterExpression != nil {
				g := sv(in.ExpressionAttributeValues, ":g")
				switch *in.FilterExpression {
				case "gen = :g":
					if sv(it, "gen") != g {
						continue
					}
				case "gen <> :g":
					if sv(it, "gen") == g {
						continue
					}
				default:
					panic("unexpected filter " + *in.FilterExpression)
				}
			}
			out.Items = append(out.Items, it)
		}
	}
	if f.pageSize > 0 {
		sort.Slice(out.Items, func(i, j int) bool { return sv(out.Items[i], "id") < sv(out.Items[j], "id") })
		if start := sv(in.ExclusiveStartKey, "id"); start != "" {
			i := sort.Search(len(out.Items), func(i int) bool { return sv(out.Items[i], "id") > start })
			out.Items = out.Items[i:]
		}
		if len(out.Items) > f.pageSize {
			out.Items = out.Items[:f.pageSize]
			out.LastEvaluatedKey = key(kind, sv(out.Items[f.pageSize-1], "id"))
		}
	}
	out.Count = int32(len(out.Items)) // #nosec G115 -- tiny test table
	if in.Select == types.SelectCount {
		out.Items = nil
	}
	return out, nil
}

// TransactWriteItems is all or nothing: every condition is checked first, then every write applied. Only Put,
// Update and Delete items are understood, as ConditionCheck needs an IAM action the Lambda lacks.
func (f *fakeDDB) TransactWriteItems(_ context.Context, in *dynamodb.TransactWriteItemsInput, _ ...func(*dynamodb.Options)) (*dynamodb.TransactWriteItemsOutput, error) {
	f.ops = append(f.ops, "TransactWriteItems")
	f.txs = append(f.txs, in)
	reasons := make([]types.CancellationReason, len(in.TransactItems))
	failed := false
	for i, ti := range in.TransactItems {
		code := "None"
		switch {
		case ti.Put != nil:
			f.ops = append(f.ops, "tx:Put")
			if _, ok := f.items[k(ti.Put.Item)]; ok && *ti.Put.ConditionExpression == "attribute_not_exists(id)" {
				code = "ConditionalCheckFailed"
			}
		case ti.Delete != nil:
			f.ops = append(f.ops, "tx:Delete")
			it, ok := f.items[k(ti.Delete.Key)]
			if !ok {
				code = "ConditionalCheckFailed"
			} else if now, live := ti.Delete.ExpressionAttributeValues[":now"]; live && nv(it, "deleteAfter") <= nv(map[string]types.AttributeValue{"x": now}, "x") {
				code = "ConditionalCheckFailed"
			}
		case ti.Update != nil:
			f.ops = append(f.ops, "tx:Update")
			if ti.Update.ConditionExpression != nil {
				if *ti.Update.ConditionExpression != "credCount > :one" {
					panic("unexpected condition " + *ti.Update.ConditionExpression)
				}
				it, ok := f.items[k(ti.Update.Key)]
				if !ok || nv(it, "credCount") <= nv(ti.Update.ExpressionAttributeValues, ":one") {
					code = "ConditionalCheckFailed"
				}
			}
		default:
			f.ops = append(f.ops, "tx:other")
		}
		if code != "None" {
			failed = true
		}
		reasons[i].Code = &code
	}
	if failed {
		return nil, &types.TransactionCanceledException{CancellationReasons: reasons}
	}
	for _, ti := range in.TransactItems {
		switch {
		case ti.Put != nil:
			f.puts = append(f.puts, &dynamodb.PutItemInput{TableName: ti.Put.TableName, Item: ti.Put.Item})
			f.items[k(ti.Put.Item)] = ti.Put.Item
		case ti.Delete != nil:
			delete(f.items, k(ti.Delete.Key))
		case ti.Update != nil:
			it, ok := f.items[k(ti.Update.Key)]
			if !ok {
				it = map[string]types.AttributeValue{"kind": ti.Update.Key["kind"], "id": ti.Update.Key["id"]}
				f.items[k(ti.Update.Key)] = it
			}
			delta := ti.Update.ExpressionAttributeValues[":one"]
			switch *ti.Update.UpdateExpression {
			case "ADD credCount :one":
			case "ADD credCount :neg":
				delta = ti.Update.ExpressionAttributeValues[":neg"]
			default:
				panic("unexpected update " + *ti.Update.UpdateExpression)
			}
			it["credCount"] = num(nv(it, "credCount") + nv(map[string]types.AttributeValue{"d": delta}, "d"))
		}
	}
	if f.onDelete != nil {
		f.onDelete(f)
	}
	return &dynamodb.TransactWriteItemsOutput{}, nil
}

// names lists an item's attribute names, sorted and space-separated. None may be pk, sk or a recordType.
func names(it map[string]types.AttributeValue) string {
	var out []string
	for k := range it {
		out = append(out, k)
	}
	sort.Strings(out)
	return strings.Join(out, " ")
}

func tokenItem(f *fakeDDB, hash string, ttl time.Time) {
	it := key(kindEnrol, hash)
	it["deleteAfter"] = num(ttl.Unix())
	f.items[k(it)] = it
}

func credCountOf(f *fakeDDB) int64 { return nv(f.items["meta|meta"], "credCount") }

var t0 = time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)

func TestAWSCredentialShape(t *testing.T) {
	f := newFake()
	a := newAWS(f, "tbl")
	ctx := context.Background()
	c := Credential{ID: "cred_id-1", PublicKey: []byte{1, 2}, SignCount: 7, Transports: []string{"internal", "hybrid"}, AAGUID: []byte{9}, UserVerified: true, BackupEligible: true, CreatedAt: t0}
	if err := a.AddCredential(ctx, c); err != nil {
		t.Fatal(err)
	}
	in := f.puts[0]
	if *in.TableName != "tbl" || sv(in.Item, "kind") != "credential" || sv(in.Item, "id") != "cred_id-1" || sv(in.Item, "createdAt") != "2026-12-01T12:00:00Z" {
		t.Fatalf("item = %v", in.Item)
	}
	if _, ok := in.Item["deleteAfter"]; ok {
		t.Error("credential has deleteAfter")
	}
	if got, want := names(in.Item), "aaguid backupEligible backupState createdAt id kind publicKey signCount transports userVerified"; got != want {
		t.Errorf("credential attributes = %s, want %s", got, want)
	}
	if _, ok := in.Item["lastUsedAt"]; ok {
		t.Error("unused credential has lastUsedAt")
	}
	if cond := f.txs[0].TransactItems[0].Put.ConditionExpression; cond == nil || *cond != "attribute_not_exists(id)" {
		t.Errorf("condition = %v", cond)
	}
	if err := a.AddCredential(ctx, c); !errors.Is(err, ErrExists) {
		t.Fatalf("duplicate err = %v", err)
	}
	if err := a.TouchCredential(ctx, "cred_id-1", 8, true, t0.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	got, err := a.CredentialByID(ctx, "cred_id-1")
	if err != nil {
		t.Fatal(err)
	}
	if got.ID != "cred_id-1" || got.SignCount != 8 || !got.BackupState || !got.BackupEligible || !got.UserVerified ||
		!got.LastUsedAt.Equal(t0.Add(time.Hour)) || !got.CreatedAt.Equal(t0) || len(got.Transports) != 2 || got.Transports[1] != "hybrid" ||
		string(got.PublicKey) != "\x01\x02" || string(got.AAGUID) != "\x09" {
		t.Errorf("credential = %+v", got)
	}
	if err := a.TouchCredential(ctx, "missing", 1, false, t0); !errors.Is(err, ErrNotFound) {
		t.Errorf("touch missing = %v", err)
	}
	if _, err := a.CredentialByID(ctx, "missing"); !errors.Is(err, ErrNotFound) {
		t.Errorf("get missing = %v", err)
	}
	list, err := a.Credentials(ctx)
	if err != nil || len(list) != 1 || list[0].ID != "cred_id-1" {
		t.Fatalf("list = %+v %v", list, err)
	}
	q := f.qrys[len(f.qrys)-1]
	if *q.KeyConditionExpression != "kind = :k" || sv(q.ExpressionAttributeValues, ":k") != "credential" || !*q.ConsistentRead {
		t.Errorf("query = %+v", q)
	}
}

func TestAWSCredentialCounter(t *testing.T) {
	ctx := context.Background()
	f := newFake()
	a := newAWS(f, "tbl")
	for i, id := range []string{"a", "b", "c"} {
		if err := a.AddCredential(ctx, Credential{ID: id, CreatedAt: t0}); err != nil {
			t.Fatal(err)
		}
		if got := credCountOf(f); got != int64(i+1) {
			t.Fatalf("count after add %d = %d", i+1, got)
		}
	}
	// A duplicate add changes nothing.
	if err := a.AddCredential(ctx, Credential{ID: "a", CreatedAt: t0}); !errors.Is(err, ErrExists) || credCountOf(f) != 3 {
		t.Fatalf("dup = %v count %d", err, credCountOf(f))
	}
	// Each add is one transaction: the credential put plus the META update.
	tx := f.txs[0].TransactItems
	if len(tx) != 2 || tx[0].Put == nil || tx[1].Update == nil || sv(tx[1].Update.Key, "kind") != "meta" || sv(tx[1].Update.Key, "id") != "meta" {
		t.Fatalf("add transaction = %+v", tx)
	}
	if err := a.DeleteCredential(ctx, "zzz"); !errors.Is(err, ErrNotFound) || credCountOf(f) != 3 {
		t.Fatalf("missing = %v count %d", err, credCountOf(f))
	}
	if err := a.DeleteCredential(ctx, "a"); err != nil || credCountOf(f) != 2 {
		t.Fatalf("delete a = %v count %d", err, credCountOf(f))
	}
	del := f.txs[len(f.txs)-1].TransactItems
	if del[0].Delete == nil || del[1].Update == nil || *del[1].Update.ConditionExpression != "credCount > :one" {
		t.Fatalf("delete transaction = %+v", del)
	}
	if err := a.DeleteCredential(ctx, "b"); err != nil {
		t.Fatal(err)
	}
	// The last one is protected, and stays.
	if err := a.DeleteCredential(ctx, "c"); !errors.Is(err, ErrLastCredential) {
		t.Fatalf("last = %v", err)
	}
	if _, ok := f.items["credential|c"]; !ok || credCountOf(f) != 1 {
		t.Fatal("last credential removed or counter wrong")
	}
}

// Two deletes that both read two credentials: the counter condition lets only the first through.
func TestAWSDeleteRace(t *testing.T) {
	ctx := context.Background()
	f := newFake()
	a := newAWS(f, "tbl")
	_ = a.AddCredential(ctx, Credential{ID: "a", CreatedAt: t0})
	_ = a.AddCredential(ctx, Credential{ID: "b", CreatedAt: t0})
	errs := []error{a.DeleteCredential(ctx, "a"), a.DeleteCredential(ctx, "b")}
	if errs[0] != nil || !errors.Is(errs[1], ErrLastCredential) {
		t.Fatalf("errs = %v", errs)
	}
	if len(f.items) < 2 {
		t.Fatalf("items = %v", f.items)
	}
	if _, ok := f.items["credential|b"]; !ok {
		t.Fatal("b removed")
	}
}

// Credentials that exist before META does (written by an older build) are counted once, not assumed to be zero.
func TestAWSMetaInitialisedFromCount(t *testing.T) {
	ctx := context.Background()
	f := newFake()
	for _, id := range []string{"x", "y"} {
		it := key(kindCredential, id)
		f.items[k(it)] = it
	}
	a := newAWS(f, "tbl")
	if err := a.DeleteCredential(ctx, "x"); err != nil {
		t.Fatal(err)
	}
	if got := credCountOf(f); got != 1 {
		t.Fatalf("count = %d", got)
	}
	if got, want := names(f.items["meta|meta"]), "credCount id kind"; got != want {
		t.Errorf("meta attributes = %s, want %s", got, want)
	}
	if err := a.DeleteCredential(ctx, "y"); !errors.Is(err, ErrLastCredential) {
		t.Fatalf("last = %v", err)
	}
}

func TestAWSEnrolToken(t *testing.T) {
	ctx := context.Background()
	f := newFake()
	a := newAWS(f, "tbl")
	if err := a.PutEnrolToken(ctx, "h1", t0.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	it := f.puts[0].Item
	if sv(it, "kind") != "enrol-token" || sv(it, "id") != "h1" || nv(it, "deleteAfter") != t0.Add(time.Hour).Unix() || names(it) != "deleteAfter id kind" {
		t.Fatalf("item = %v", it)
	}
	if err := a.CheckEnrolToken(ctx, "h1", t0); err != nil {
		t.Fatal(err)
	}
	if err := a.CheckEnrolToken(ctx, "h1", t0.Add(time.Hour)); !errors.Is(err, ErrNotFound) {
		t.Errorf("expired check = %v", err)
	}
	if err := a.CheckEnrolToken(ctx, "nope", t0); !errors.Is(err, ErrNotFound) {
		t.Errorf("missing check = %v", err)
	}
	if err := a.ConsumeEnrolToken(ctx, "h1", t0.Add(time.Hour)); !errors.Is(err, ErrNotFound) {
		t.Errorf("expired consume = %v", err)
	}
	if err := a.ConsumeEnrolToken(ctx, "h1", t0); err != nil {
		t.Fatal(err)
	}
	if err := a.ConsumeEnrolToken(ctx, "h1", t0); !errors.Is(err, ErrNotFound) {
		t.Errorf("second consume = %v", err)
	}
	d := f.dels[0]
	if *d.ConditionExpression != "attribute_exists(id) AND #exp > :now" || d.ExpressionAttributeNames["#exp"] != "deleteAfter" {
		t.Errorf("delete = %+v", d)
	}
}

func TestAWSRecoveryCodes(t *testing.T) {
	ctx := context.Background()
	f := newFake()
	a := newAWS(f, "tbl")
	if n, _ := a.CountRecoveryCodes(ctx); n != 0 {
		t.Fatalf("empty count = %d", n)
	}
	if err := a.ConsumeRecoveryCode(ctx, "h1"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("consume with no set = %v", err)
	}
	if err := a.ReplaceRecoveryCodes(ctx, []string{"h1", "h2", "h3"}); err != nil {
		t.Fatal(err)
	}
	it := f.items["recovery-code|h1"]
	if sv(it, "kind") != "recovery-code" || sv(it, "id") != "h1" || sv(it, "gen") == "" || names(it) != "gen id kind" {
		t.Fatalf("item = %v", it)
	}
	if n, _ := a.CountRecoveryCodes(ctx); n != 3 {
		t.Fatalf("count = %d", n)
	}
	if err := a.ConsumeRecoveryCode(ctx, "h2"); err != nil {
		t.Fatal(err)
	}
	if err := a.ConsumeRecoveryCode(ctx, "h2"); !errors.Is(err, ErrNotFound) {
		t.Errorf("reuse = %v", err)
	}
	// Replacing invalidates the old set and removes it.
	if err := a.ReplaceRecoveryCodes(ctx, []string{"n1"}); err != nil {
		t.Fatal(err)
	}
	if n, _ := a.CountRecoveryCodes(ctx); n != 1 {
		t.Errorf("count after replace = %d", n)
	}
	if err := a.ConsumeRecoveryCode(ctx, "h1"); !errors.Is(err, ErrNotFound) {
		t.Errorf("old code = %v", err)
	}
	if _, ok := f.items["recovery-code|h1"]; ok {
		t.Error("old code item left behind")
	}
}

// New codes only count once the generation switches, so a half-written set is inert and the old set stays good.
func TestAWSRecoveryReplaceIsAtomic(t *testing.T) {
	ctx := context.Background()
	f := newFake()
	good := newAWS(f, "tbl")
	if err := good.ReplaceRecoveryCodes(ctx, []string{"o1", "o2"}); err != nil {
		t.Fatal(err)
	}
	failing := &putFailer{fakeDDB: f, after: 2}
	if err := newAWS(failing, "tbl").ReplaceRecoveryCodes(ctx, []string{"n1", "n2", "n3"}); err == nil {
		t.Fatal("expected a write failure")
	}
	if n, _ := good.CountRecoveryCodes(ctx); n != 2 {
		t.Fatalf("live codes = %d, want the old two", n)
	}
	if err := good.ConsumeRecoveryCode(ctx, "n1"); !errors.Is(err, ErrNotFound) {
		t.Errorf("half-written code usable: %v", err)
	}
	if err := good.ConsumeRecoveryCode(ctx, "o1"); err != nil {
		t.Errorf("old code lost: %v", err)
	}
}

// putFailer lets `after` PutItem calls through, then fails.
type putFailer struct {
	*fakeDDB
	after int
}

func (p *putFailer) PutItem(ctx context.Context, in *dynamodb.PutItemInput, o ...func(*dynamodb.Options)) (*dynamodb.PutItemOutput, error) {
	if p.after--; p.after < 0 {
		return nil, errors.New("write failed")
	}
	return p.fakeDDB.PutItem(ctx, in, o...)
}

func TestAWSSessionAndCeremony(t *testing.T) {
	ctx := context.Background()
	f := newFake()
	a := newAWS(f, "tbl")
	if err := a.PutSession(ctx, "sh", Session{Method: "passkey", Expires: t0.Add(12 * time.Hour)}); err != nil {
		t.Fatal(err)
	}
	it := f.puts[0].Item
	if sv(it, "kind") != "session" || sv(it, "id") != "sh" || sv(it, "method") != "passkey" || names(it) != "deleteAfter id kind method" || nv(it, "deleteAfter") != t0.Add(12*time.Hour).Unix() {
		t.Fatalf("item = %v", it)
	}
	s, err := a.GetSession(ctx, "sh", t0)
	if err != nil || s.Method != "passkey" {
		t.Fatalf("session = %+v %v", s, err)
	}
	if _, err := a.GetSession(ctx, "sh", t0.Add(12*time.Hour)); !errors.Is(err, ErrNotFound) {
		t.Errorf("expired = %v", err)
	}
	if err := a.DeleteSession(ctx, "sh"); err != nil {
		t.Fatal(err)
	}
	if _, err := a.GetSession(ctx, "sh", t0); !errors.Is(err, ErrNotFound) {
		t.Errorf("deleted = %v", err)
	}

	if err := a.PutCeremony(ctx, "ch", Ceremony{Kind: "enrol", TokenHash: "th", Data: []byte(`{"x":1}`), Expires: t0.Add(5 * time.Minute)}); err != nil {
		t.Fatal(err)
	}
	it = f.puts[1].Item
	if sv(it, "kind") != "ceremony" || sv(it, "id") != "ch" || sv(it, "ceremonyKind") != "enrol" || names(it) != "ceremonyKind data deleteAfter id kind tokenHash" || sv(it, "tokenHash") != "th" || nv(it, "deleteAfter") != t0.Add(5*time.Minute).Unix() {
		t.Fatalf("item = %v", it)
	}
	c, err := a.TakeCeremony(ctx, "ch", t0)
	if err != nil || c.Kind != "enrol" || c.TokenHash != "th" || string(c.Data) != `{"x":1}` {
		t.Fatalf("ceremony = %+v %v", c, err)
	}
	if _, err := a.TakeCeremony(ctx, "ch", t0); !errors.Is(err, ErrNotFound) {
		t.Errorf("second take = %v", err)
	}
	_ = a.PutCeremony(ctx, "old", Ceremony{Kind: "login", Data: []byte("{}"), Expires: t0})
	if _, err := a.TakeCeremony(ctx, "old", t0.Add(time.Second)); !errors.Is(err, ErrNotFound) {
		t.Errorf("expired take = %v", err)
	}
}

func TestAWSAttempts(t *testing.T) {
	ctx := context.Background()
	f := newFake()
	a := newAWS(f, "tbl")
	if n, _ := a.Attempts(ctx, "sc", t0); n != 0 {
		t.Fatalf("fresh = %d", n)
	}
	for want := 1; want <= 3; want++ {
		if n, err := a.RecordFailure(ctx, "sc", t0.Add(time.Duration(want)*time.Minute), 15*time.Minute); err != nil || n != want {
			t.Fatalf("failure %d = %d %v", want, n, err)
		}
	}
	it := f.items["login-attempts|sc"]
	if sv(it, "kind") != "login-attempts" || sv(it, "id") != "sc" || names(it) != "count deleteAfter id kind" {
		t.Errorf("attempt item = %v", it)
	}
	if nv(it, "deleteAfter") != t0.Add(time.Minute+15*time.Minute).Unix() {
		t.Errorf("deleteAfter = %d, set by the first failure", nv(it, "deleteAfter"))
	}
	if n, _ := a.Attempts(ctx, "sc", t0.Add(14*time.Minute)); n != 3 {
		t.Errorf("attempts = %d", n)
	}
	if n, _ := a.Attempts(ctx, "sc", t0.Add(17*time.Minute)); n != 0 {
		t.Errorf("expired attempts = %d", n)
	}
	// A leftover item past its deleteAfter restarts at one.
	if n, err := a.RecordFailure(ctx, "sc", t0.Add(20*time.Minute), 15*time.Minute); err != nil || n != 1 {
		t.Fatalf("restart = %d %v", n, err)
	}
	if nv(f.items["login-attempts|sc"], "deleteAfter") != t0.Add(35*time.Minute).Unix() {
		t.Error("restart deleteAfter")
	}
	if err := a.ClearAttempts(ctx, "sc"); err != nil {
		t.Fatal(err)
	}
	if n, _ := a.Attempts(ctx, "sc", t0.Add(20*time.Minute)); n != 0 {
		t.Errorf("cleared = %d", n)
	}
}

// The store may only use the actions the Lambda role already has: no ConditionCheck, no Scan, no batch calls.
func TestAWSUsesOnlyGrantedActions(t *testing.T) {
	ctx := context.Background()
	f := newFake()
	a := newAWS(f, "tbl")
	_ = a.AddCredential(ctx, Credential{ID: "a", CreatedAt: t0})
	_ = a.AddCredential(ctx, Credential{ID: "b", CreatedAt: t0})
	_ = a.TouchCredential(ctx, "a", 1, false, t0)
	_ = a.DeleteCredential(ctx, "b")
	_ = a.DeleteCredential(ctx, "a")
	_ = a.PutEnrolToken(ctx, "t", t0.Add(time.Hour))
	_ = a.ConsumeEnrolToken(ctx, "t", t0)
	_ = a.ReplaceRecoveryCodes(ctx, []string{"r"})
	_ = a.ConsumeRecoveryCode(ctx, "r")
	_, _ = a.RecordFailure(ctx, "s", t0, time.Minute)
	for _, op := range f.ops {
		switch op {
		case "GetItem", "PutItem", "UpdateItem", "DeleteItem", "Query", "TransactWriteItems", "tx:Put", "tx:Update", "tx:Delete":
		default:
			t.Errorf("op %s is not granted", op)
		}
	}
}

// Legacy credentials with no META are counted first, so adding one gives the right total.
func TestAWSAddOverLegacyCredentials(t *testing.T) {
	ctx := context.Background()
	f := newFake()
	for _, id := range []string{"x", "y"} {
		it := key(kindCredential, id)
		f.items[k(it)] = it
	}
	if err := newAWS(f, "tbl").AddCredential(ctx, Credential{ID: "z", CreatedAt: t0}); err != nil {
		t.Fatal(err)
	}
	if got := credCountOf(f); got != 3 {
		t.Fatalf("count = %d, want 3", got)
	}
}

// A delete that lands between another delete's read and write can't empty the table: the counter condition holds.
func TestAWSConcurrentDelete(t *testing.T) {
	ctx := context.Background()
	f := newFake()
	a := newAWS(f, "tbl")
	_ = a.AddCredential(ctx, Credential{ID: "a", CreatedAt: t0})
	_ = a.AddCredential(ctx, Credential{ID: "b", CreatedAt: t0})
	var concurrent error
	f.onDelete = func(f *fakeDDB) { // runs once "a" is gone, as a second request would
		f.onDelete = nil
		concurrent = a.DeleteCredential(ctx, "b")
	}
	if err := a.DeleteCredential(ctx, "a"); err != nil {
		t.Fatal(err)
	}
	if !errors.Is(concurrent, ErrLastCredential) {
		t.Fatalf("concurrent delete = %v", concurrent)
	}
	if _, ok := f.items["credential|b"]; !ok || credCountOf(f) != 1 {
		t.Fatalf("items = %v", f.items)
	}
}

func TestAWSEnrolCredentialIsAtomic(t *testing.T) {
	ctx := context.Background()
	f := newFake()
	a := newAWS(f, "tbl")
	tokenItem(f, "th", t0.Add(time.Hour))
	if err := a.EnrolCredential(ctx, "th", t0, Credential{ID: "c1", CreatedAt: t0}); err != nil {
		t.Fatal(err)
	}
	if _, ok := f.items["enrol-token|th"]; ok {
		t.Error("token still there")
	}
	if _, ok := f.items["credential|c1"]; !ok || credCountOf(f) != 1 {
		t.Fatalf("credential not stored: count %d", credCountOf(f))
	}
	tx := f.txs[len(f.txs)-1].TransactItems
	if len(tx) != 3 || tx[0].Delete == nil || tx[1].Put == nil || tx[2].Update == nil || tx[0].ConditionCheck != nil {
		t.Fatalf("transaction = %+v", tx)
	}
	// Reuse, and an expired token, write nothing.
	if err := a.EnrolCredential(ctx, "th", t0, Credential{ID: "c2", CreatedAt: t0}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("reuse = %v", err)
	}
	tokenItem(f, "old", t0)
	if err := a.EnrolCredential(ctx, "old", t0, Credential{ID: "c3", CreatedAt: t0}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expired = %v", err)
	}
	// A taken credential id leaves the token in place.
	tokenItem(f, "t2", t0.Add(time.Hour))
	if err := a.EnrolCredential(ctx, "t2", t0, Credential{ID: "c1", CreatedAt: t0}); !errors.Is(err, ErrExists) {
		t.Fatalf("dup = %v", err)
	}
	if _, ok := f.items["enrol-token|t2"]; !ok || credCountOf(f) != 1 {
		t.Error("a failed enrolment changed state")
	}
	if _, ok := f.items["credential|c2"]; ok {
		t.Error("credential stored with a spent token")
	}
}

// Of two replacements that read the same generation, only one can switch it; the loser removes its own items.
func TestAWSRecoveryReplaceRace(t *testing.T) {
	ctx := context.Background()
	f := newFake()
	a := newAWS(f, "tbl")
	if err := a.ReplaceRecoveryCodes(ctx, []string{"o1", "o2"}); err != nil {
		t.Fatal(err)
	}
	f.beforeUpdate = func(f *fakeDDB) { // the other request switches first
		f.beforeUpdate = nil
		if err := newAWS(f, "tbl").ReplaceRecoveryCodes(ctx, []string{"w1", "w2", "w3"}); err != nil {
			t.Error(err)
		}
	}
	if err := a.ReplaceRecoveryCodes(ctx, []string{"l1", "l2"}); !errors.Is(err, ErrCodesChanged) {
		t.Fatalf("loser = %v", err)
	}
	if n, _ := a.CountRecoveryCodes(ctx); n != 3 {
		t.Fatalf("live codes = %d, want the winner's 3", n)
	}
	if err := a.ConsumeRecoveryCode(ctx, "w1"); err != nil {
		t.Errorf("winner's code: %v", err)
	}
	for _, h := range []string{"l1", "l2"} {
		if _, ok := f.items["recovery-code|"+h]; ok {
			t.Errorf("loser's %s left behind", h)
		}
	}
}

func TestAWSSessionKeepsCredential(t *testing.T) {
	ctx := context.Background()
	f := newFake()
	a := newAWS(f, "tbl")
	_ = a.PutSession(ctx, "s1", Session{Method: "passkey", CredID: "cred-1", Expires: t0.Add(time.Hour)})
	_ = a.PutSession(ctx, "s2", Session{Method: "recovery", Expires: t0.Add(time.Hour)})
	if sv(f.items["session|s1"], "credId") != "cred-1" {
		t.Errorf("item = %v", f.items["session|s1"])
	}
	if _, ok := f.items["session|s2"]["credId"]; ok {
		t.Error("recovery session has a credId")
	}
	got, err := a.GetSession(ctx, "s1", t0)
	if err != nil || got.CredID != "cred-1" {
		t.Fatalf("session = %+v %v", got, err)
	}
}

// Only kind=session items are queried and deleted, across pages, and the kept one survives.
func TestAWSDeleteSessionsExcept(t *testing.T) {
	ctx := context.Background()
	f := newFake()
	f.pageSize = 2
	a := newAWS(f, "tbl")
	for _, h := range []string{"s1", "s2", "keep", "s4", "s5"} {
		if err := a.PutSession(ctx, h, Session{Method: "recovery", Expires: t0.Add(time.Hour)}); err != nil {
			t.Fatal(err)
		}
	}
	_ = a.PutEnrolToken(ctx, "tok", t0.Add(time.Hour))
	_ = a.ReplaceRecoveryCodes(ctx, []string{"r"})
	f.qrys, f.dels, f.ops = nil, nil, nil

	if err := a.DeleteSessionsExcept(ctx, "keep"); err != nil {
		t.Fatal(err)
	}
	if len(f.qrys) != 3 {
		t.Errorf("queries = %d, want 3 pages", len(f.qrys))
	}
	for _, q := range f.qrys {
		if sv(q.ExpressionAttributeValues, ":k") != kindSession {
			t.Errorf("queried kind %q", sv(q.ExpressionAttributeValues, ":k"))
		}
	}
	var gone []string
	for _, d := range f.dels {
		if sv(d.Key, "kind") != kindSession {
			t.Errorf("deleted kind %q", sv(d.Key, "kind"))
		}
		gone = append(gone, sv(d.Key, "id"))
	}
	sort.Strings(gone)
	if strings.Join(gone, ",") != "s1,s2,s4,s5" {
		t.Errorf("deleted %v", gone)
	}
	for _, op := range f.ops {
		if op != "Query" && op != "DeleteItem" {
			t.Errorf("op %s", op)
		}
	}
	if _, err := a.GetSession(ctx, "keep", t0); err != nil {
		t.Errorf("kept session: %v", err)
	}
	if _, err := a.GetSession(ctx, "s1", t0); !errors.Is(err, ErrNotFound) {
		t.Errorf("s1 = %v", err)
	}
	if err := a.CheckEnrolToken(ctx, "tok", t0); err != nil {
		t.Errorf("enrol token touched: %v", err)
	}
}

// opFailer fails Query or DeleteItem, whichever is set.
type opFailer struct {
	*fakeDDB
	query, del bool
}

func (o *opFailer) Query(ctx context.Context, in *dynamodb.QueryInput, opt ...func(*dynamodb.Options)) (*dynamodb.QueryOutput, error) {
	if o.query {
		return nil, errors.New("query failed")
	}
	return o.fakeDDB.Query(ctx, in, opt...)
}

func (o *opFailer) DeleteItem(ctx context.Context, in *dynamodb.DeleteItemInput, opt ...func(*dynamodb.Options)) (*dynamodb.DeleteItemOutput, error) {
	if o.del {
		return nil, errors.New("delete failed")
	}
	return o.fakeDDB.DeleteItem(ctx, in, opt...)
}

func TestAWSDeleteSessionsExceptFailures(t *testing.T) {
	ctx := context.Background()
	for name, o := range map[string]*opFailer{"query": {query: true}, "delete": {del: true}} {
		t.Run(name, func(t *testing.T) {
			o.fakeDDB = newFake()
			a := newAWS(o, "tbl")
			for _, h := range []string{"s1", "keep"} {
				if err := a.PutSession(ctx, h, Session{Method: "recovery", Expires: t0.Add(time.Hour)}); err != nil {
					t.Fatal(err)
				}
			}
			if err := a.DeleteSessionsExcept(ctx, "keep"); err == nil {
				t.Fatal("DeleteSessionsExcept hid the failure")
			}
		})
	}
}
