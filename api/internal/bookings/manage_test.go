package bookings

import (
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"
)

func TestManageTokenShape(t *testing.T) {
	tok, hash, err := NewManageToken(defaultRand)
	if err != nil {
		t.Fatal(err)
	}
	if len(tok) != 43 || !ValidManageToken(tok) || strings.ContainsAny(tok, "=+/") {
		t.Errorf("token = %q", tok)
	}
	if hash != HashManageToken(tok) || len(hash) != 64 || strings.Contains(hash, tok) {
		t.Errorf("hash = %q", hash)
	}
	tok2, _, _ := NewManageToken(defaultRand)
	if tok == tok2 {
		t.Error("two tokens are equal")
	}
	for _, bad := range []string{"", tok[:42], tok + "A", tok[:42] + "=", tok[:42] + "+", tok[:42] + " ", strings.Repeat("é", 22)} {
		if ValidManageToken(bad) {
			t.Errorf("%q is valid", bad)
		}
	}
}

func TestManageExpiry(t *testing.T) {
	b := sample() // pickup 2026-12-12
	got := ManageExpiry(b, time.Time{})
	// 30 days later is 2027-01-11; its last second in New York (EST, UTC-5) is 2027-01-12 04:59:59 UTC.
	if want := time.Date(2027, 1, 12, 4, 59, 59, 0, time.UTC); !got.Equal(want) {
		t.Errorf("expiry = %v, want %v", got.UTC(), want)
	}
	b.Trip.PickupDate = "2026-10-20" // 30 days later is Nov 19, EST
	if got, want := ManageExpiry(b, time.Time{}), time.Date(2026, 11, 20, 4, 59, 59, 0, time.UTC); !got.Equal(want) {
		t.Errorf("expiry = %v, want %v", got.UTC(), want)
	}
	b.Trip.PickupDate = ""
	now := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	if got := ManageExpiry(b, now); !got.Equal(now.AddDate(0, 0, 60)) {
		t.Errorf("fallback = %v", got)
	}
}

func TestWantsToken(t *testing.T) {
	for _, c := range []struct {
		status string
		card   bool
		want   bool
	}{
		{StatusConfirmed, false, true}, {StatusAwaitingPayment, false, true}, {StatusDelivered, false, true},
		{StatusPendingReview, true, true}, {StatusPendingReview, false, false},
		{StatusPendingPayment, false, false}, {StatusExpired, false, false}, {StatusFailed, false, false},
		{StatusCancelled, true, false}, {StatusDeclined, true, false}, {StatusNeedsAttention, true, false}, {StatusCollected, true, false},
	} {
		if got := WantsToken(c.status, c.card); got != c.want {
			t.Errorf("WantsToken(%s, %v) = %v", c.status, c.card, got)
		}
	}
}

func bothStores() map[string]func() Store {
	return map[string]func() Store{
		"memory": func() Store { return NewMemory() },
		"aws":    func() Store { return newAWS(&fakeDDB{}, "tbl", "sched") },
	}
}

func TestManageTokenCreatedWithEachStatusChange(t *testing.T) {
	for name, mk := range bothStores() {
		t.Run(name, func(t *testing.T) {
			s := mk()
			// SetStatus into confirmed.
			a := newBooking(t, s, "a0000000000000000000000000000001", nil)
			if _, _, err := s.ManageToken(ctx, a); err != ErrNotFound {
				t.Fatalf("pending booking has a token: %v", err)
			}
			if err := s.SetStatus(ctx, a, StatusPendingPayment, StatusConfirmed); err != nil {
				t.Fatal(err)
			}
			tokA := mustToken(t, s, a)
			// Apply into confirmed (the owner approves a review booking whose card was saved without a token, as a
			// legacy booking would be: here it simply gets one).
			b := newBooking(t, s, "a0000000000000000000000000000002", nil)
			if err := s.Apply(ctx, b, Transition{From: StatusPendingPayment, To: StatusConfirmed, Entry: HistoryEntry{Action: "paid"}}); err != nil {
				t.Fatal(err)
			}
			tokB := mustToken(t, s, b)
			// MarkCardSaved on a booking in review.
			c := newBooking(t, s, "a0000000000000000000000000000003", func(b *Booking) { b.Status, b.Mode = StatusPendingReview, ModeSetup })
			if _, _, err := s.ManageToken(ctx, c); err != ErrNotFound {
				t.Fatalf("review booking without a card has a token: %v", err)
			}
			if err := s.MarkCardSaved(ctx, c); err != nil {
				t.Fatal(err)
			}
			tokC := mustToken(t, s, c)
			if tokA == tokB || tokB == tokC || tokA == tokC {
				t.Fatal("tokens are not unique")
			}
			for id, tok := range map[string]string{a: tokA, b: tokB, c: tokC} {
				got, err := s.LookupManage(ctx, HashManageToken(tok))
				if err != nil || got != id {
					t.Errorf("LookupManage = %q %v, want %q", got, err, id)
				}
				bk, _ := s.Get(ctx, id)
				if bk.ManageTokenHash != HashManageToken(tok) {
					t.Errorf("booking hash = %q", bk.ManageTokenHash)
				}
			}
			// Later moves, retries and repeats keep the first token: confirmed to delivered, review to awaiting, a
			// repeated card-saved.
			if err := s.Apply(ctx, a, Transition{From: StatusConfirmed, To: StatusDelivered, Entry: HistoryEntry{Action: "delivered"}}); err != nil {
				t.Fatal(err)
			}
			if err := s.Apply(ctx, c, Transition{From: StatusPendingReview, To: StatusAwaitingPayment, Entry: HistoryEntry{Action: "approved_pay_link"}}); err != nil {
				t.Fatal(err)
			}
			if err := s.MarkCardSaved(ctx, c); err != ErrWrongStatus && err != nil {
				t.Fatal(err)
			}
			if mustToken(t, s, a) != tokA || mustToken(t, s, c) != tokC {
				t.Error("a later move replaced the token")
			}
			// Statuses that want no token, and unknown or malformed lookups.
			d := newBooking(t, s, "a0000000000000000000000000000004", nil)
			if err := s.SetStatus(ctx, d, StatusPendingPayment, StatusExpired); err != nil {
				t.Fatal(err)
			}
			if _, _, err := s.ManageToken(ctx, d); err != ErrNotFound {
				t.Errorf("expired booking has a token: %v", err)
			}
			if _, err := s.LookupManage(ctx, HashManageToken(strings.Repeat("A", 43))); err != ErrNotFound {
				t.Errorf("unknown lookup = %v", err)
			}
		})
	}
}

func mustToken(t *testing.T, s Store, id string) string {
	t.Helper()
	tok, _, err := s.ManageToken(ctx, id)
	if err != nil {
		t.Fatalf("no token for %s: %v", id, err)
	}
	if !ValidManageToken(tok) {
		t.Fatalf("token %q is malformed", tok)
	}
	return tok
}

func TestManageTokenExpiresBothStores(t *testing.T) {
	m := NewMemory()
	f := &fakeDDB{}
	a := newAWS(f, "tbl", "sched")
	for name, s := range map[string]Store{"memory": m, "aws": a} {
		t.Run(name, func(t *testing.T) {
			m.SetNow(time.Now)
			a.now = time.Now
			id := newBooking(t, s, "a0000000000000000000000000000001", nil)
			if err := s.SetStatus(ctx, id, StatusPendingPayment, StatusConfirmed); err != nil {
				t.Fatal(err)
			}
			tok := mustToken(t, s, id)
			hash := HashManageToken(tok)
			last := time.Date(2027, 1, 12, 4, 59, 58, 0, time.UTC) // a second before the end of the 30th day after pickup
			set := func(now time.Time) {
				m.SetNow(func() time.Time { return now })
				a.now = func() time.Time { return now }
			}
			set(last)
			if got, err := s.LookupManage(ctx, hash); err != nil || got != id {
				t.Fatalf("before expiry = %q %v", got, err)
			}
			set(last.Add(2 * time.Second))
			if _, err := s.LookupManage(ctx, hash); err != ErrNotFound {
				t.Errorf("after expiry lookup = %v", err)
			}
			if _, _, err := s.ManageToken(ctx, id); err != ErrNotFound {
				t.Errorf("after expiry token = %v", err)
			}
		})
	}
}

func TestAWSManageItemShapes(t *testing.T) {
	f := &fakeDDB{}
	a := newTestAWS(f)
	a.randRead = defaultRand
	id := newBooking(t, a, "a0000000000000000000000000000001", nil)
	if err := a.SetStatus(ctx, id, StatusPendingPayment, StatusConfirmed); err != nil {
		t.Fatal(err)
	}
	tok := mustToken(t, a, id)
	hash := HashManageToken(tok)
	wantTTL := ManageExpiry(sample(), time.Time{}).Unix()
	s := func(it map[string]types.AttributeValue, k string) string {
		return it[k].(*types.AttributeValueMemberS).Value
	}
	lookup := f.items["MANAGE#"+hash+"|MANAGE"]
	if lookup == nil || s(lookup, "bookingId") != id || lookup["ttl"].(*types.AttributeValueMemberN).Value != itoa(wantTTL) {
		t.Fatalf("lookup item = %+v", lookup)
	}
	if s(lookup, "recordType") != "manageLookup" {
		t.Errorf("lookup recordType = %q", s(lookup, "recordType"))
	}
	if _, has := lookup["token"]; has {
		t.Error("the lookup item holds the raw token")
	}
	plain := f.items["BOOKING#"+id+"|MANAGETOKEN"]
	if plain == nil || s(plain, "token") != tok || plain["ttl"].(*types.AttributeValueMemberN).Value != itoa(wantTTL) {
		t.Fatalf("token item = %+v", plain)
	}
	if s(plain, "recordType") != "manageToken" || s(plain, "bookingId") != id {
		t.Errorf("token item recordType/bookingId = %q/%q", s(plain, "recordType"), s(plain, "bookingId"))
	}
	if got := s(f.items["BOOKING#"+id+"|BOOKING"], "manageTokenHash"); got != hash {
		t.Errorf("booking hash = %q", got)
	}
	// Raw token appears nowhere except the one token item.
	for k, it := range f.items {
		if k == "BOOKING#"+id+"|MANAGETOKEN" {
			continue
		}
		for attr, v := range it {
			if sv, ok := v.(*types.AttributeValueMemberS); ok && strings.Contains(sv.Value, tok) {
				t.Errorf("raw token stored in %s.%s", k, attr)
			}
		}
	}
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }

// A concurrent writer that creates the token between this one's read and write makes the conditional update fail;
// the retry reads the booking again, sees the hash and writes none, so only one token ever exists.
func TestAWSManageTokenRaceKeepsFirst(t *testing.T) {
	f := &fakeDDB{}
	armed := false
	a := newAWS(&racyDDB{fakeDDB: f, onGet: func() {
		if !armed {
			return
		}
		armed = false
		for k, it := range f.items {
			if strings.HasPrefix(k, "BOOKING#") && strings.HasSuffix(k, "|BOOKING") {
				it["manageTokenHash"] = str("winner")
			}
		}
	}}, "tbl", "sched")
	id := newBooking(t, a, "a0000000000000000000000000000001", nil)
	armed = true
	if err := a.SetStatus(ctx, id, StatusPendingPayment, StatusConfirmed); err != nil {
		t.Fatalf("SetStatus = %v", err)
	}
	b, _ := a.Get(ctx, id)
	if b.Status != StatusConfirmed || b.ManageTokenHash != "winner" {
		t.Fatalf("booking = %+v", b)
	}
	for k := range f.items {
		if strings.HasPrefix(k, "MANAGE#") || strings.HasSuffix(k, "|MANAGETOKEN") {
			t.Errorf("the loser wrote %s", k)
		}
	}
	// The same race through Apply and MarkCardSaved.
	id2 := newBooking(t, a, "a0000000000000000000000000000002", nil)
	armed = true
	if err := a.Apply(ctx, id2, Transition{From: StatusPendingPayment, To: StatusConfirmed, Entry: HistoryEntry{Action: "paid"}}); err != nil {
		t.Fatalf("Apply = %v", err)
	}
	if b2, _ := a.Get(ctx, id2); b2.Status != StatusConfirmed || b2.ManageTokenHash != "winner" {
		t.Errorf("apply booking = %+v", b2)
	}
	id3 := newBooking(t, a, "a0000000000000000000000000000003", func(b *Booking) { b.Status, b.Mode = StatusPendingReview, ModeSetup })
	armed = true
	if err := a.MarkCardSaved(ctx, id3); err != nil {
		t.Fatalf("MarkCardSaved = %v", err)
	}
	if b3, _ := a.Get(ctx, id3); !b3.CardSaved || b3.ManageTokenHash != "winner" {
		t.Errorf("review booking = %+v", b3)
	}
	// None of the three losers wrote a token item of its own.
	for k := range f.items {
		if strings.HasPrefix(k, "MANAGE#") || strings.HasSuffix(k, "|MANAGETOKEN") {
			t.Errorf("a loser wrote %s", k)
		}
	}
}

// Only the five Lambda actions and Put, Update and Delete inside transactions are used, with no ConditionCheck.
func TestAWSManageGrantedActions(t *testing.T) {
	f := &fakeDDB{}
	a := newTestAWS(f)
	a.randRead = defaultRand
	id := newBooking(t, a, "a0000000000000000000000000000001", nil)
	_ = a.SetStatus(ctx, id, StatusPendingPayment, StatusConfirmed)
	id2 := newBooking(t, a, "a0000000000000000000000000000002", nil)
	_ = a.Apply(ctx, id2, Transition{From: StatusPendingPayment, To: StatusConfirmed, Entry: HistoryEntry{Action: "paid"}})
	id3 := newBooking(t, a, "a0000000000000000000000000000003", func(b *Booking) { b.Status, b.Mode = StatusPendingReview, ModeSetup })
	_ = a.MarkCardSaved(ctx, id3)
	_, _, _ = a.ManageToken(ctx, id)
	_, _ = a.LookupManage(ctx, "x")
	for _, op := range f.ops {
		switch op {
		case "GetItem", "PutItem", "UpdateItem", "DeleteItem", "Query", "TransactWriteItems", "tx:Put", "tx:Update", "tx:Delete":
		default:
			t.Errorf("op %s is not granted", op)
		}
	}
	for _, tx := range f.txs {
		for _, it := range tx.TransactItems {
			if it.ConditionCheck != nil {
				t.Error("ConditionCheck is not granted")
			}
		}
	}
	if len(f.gets) == 0 {
		t.Error("no reads recorded")
	}
}

// A token made by a status change records when, for the public window.
func TestManageTokenIssuedAt(t *testing.T) {
	for name, mk := range bothStores() {
		t.Run(name, func(t *testing.T) {
			s := mk()
			id := newBooking(t, s, "a0000000000000000000000000000001", nil)
			before := time.Now().Add(-time.Minute)
			if err := s.SetStatus(ctx, id, StatusPendingPayment, StatusConfirmed); err != nil {
				t.Fatal(err)
			}
			_, issued, err := s.ManageToken(ctx, id)
			if err != nil || issued.Before(before) || issued.After(time.Now().Add(time.Minute)) {
				t.Errorf("issued = %v %v", issued, err)
			}
		})
	}
}

func TestStoreReschedule(t *testing.T) {
	for name, mk := range bothStores() {
		t.Run(name, func(t *testing.T) {
			s := mk()
			setNow := func(now time.Time) {
				switch v := s.(type) {
				case *Memory:
					v.SetNow(func() time.Time { return now })
				case *AWS:
					v.now = func() time.Time { return now }
				}
			}
			setNow(time.Date(2026, 12, 1, 9, 30, 0, 0, time.UTC))
			id := newBooking(t, s, "a0000000000000000000000000000002", nil) // 2026-12-05 sat-am to 2026-12-12 sat-pm
			from := DatesOf(sample().Trip)
			to := TripDates{DropoffDate: "2026-12-12", DropoffWindow: "sat-pm", PickupDate: "2026-12-19", PickupWindow: "sat-am"}
			entry := HistoryEntry{Action: "rescheduled_by_customer", At: "2026-12-01T10:00:00Z", Details: HistoryDetails{From: &from, To: &to}}

			// Not allowed from a status that is not confirmed or awaiting payment.
			if err := s.Reschedule(ctx, id, Reschedule{From: from, To: to, Entry: entry}); err != ErrWrongStatus {
				t.Fatalf("pending_payment = %v", err)
			}
			if err := s.SetStatus(ctx, id, StatusPendingPayment, StatusConfirmed); err != nil {
				t.Fatal(err)
			}
			tok := mustToken(t, s, id)
			hash := HashManageToken(tok)
			// Dates that are not the ones read: another reschedule won.
			if err := s.Reschedule(ctx, id, Reschedule{From: to, To: from, Entry: entry}); err != ErrTripChanged {
				t.Fatalf("stale dates = %v", err)
			}
			if err := s.Reschedule(ctx, "ffffffffffffffffffffffffffffffff", Reschedule{From: from, To: to, Entry: entry}); err != ErrWrongStatus {
				t.Fatalf("missing = %v", err)
			}
			if err := s.Reschedule(ctx, id, Reschedule{From: from, To: to, Entry: entry}); err != nil {
				t.Fatal(err)
			}
			b, err := s.Get(ctx, id)
			if err != nil {
				t.Fatal(err)
			}
			if got := DatesOf(b.Trip); got != to || b.Status != StatusConfirmed || len(b.History) != 1 || b.History[0].Details.To == nil || *b.History[0].Details.To != to || *b.History[0].Details.From != from {
				t.Errorf("booking = %+v", b)
			}
			// The old stops (12-05 drop-off, 12-12 pickup) are gone and the new ones are indexed; a stop's key includes
			// its leg, so the new drop-off on 12-12 does not collide with the old pickup there.
			items, _ := s.Schedule(ctx, "2026-12-01", "2026-12-31")
			got := map[string]bool{}
			for _, it := range items {
				got[string(it.Date)+it.Leg+it.WindowID] = true
			}
			want := map[string]bool{"2026-12-12dropoffsat-pm": true, "2026-12-19pickupsat-am": true}
			if len(got) != 2 || !got["2026-12-12dropoffsat-pm"] || !got["2026-12-19pickupsat-am"] {
				t.Errorf("schedule = %v, want %v", got, want)
			}
			// The same stop keeps its item when only the other leg moves.
			to2 := TripDates{DropoffDate: "2026-12-12", DropoffWindow: "sat-pm", PickupDate: "2026-12-20", PickupWindow: "sun-pm"}
			if err := s.Reschedule(ctx, id, Reschedule{From: to, To: to2, Entry: entry}); err != nil {
				t.Fatal(err)
			}
			items, _ = s.Schedule(ctx, "2026-12-01", "2026-12-31")
			if len(items) != 2 {
				t.Errorf("schedule = %+v", items)
			}
			// Both token items now expire 30 days after the new pickup date (2027-01-19 end of day, EST).
			setNow(time.Date(2027, 1, 12, 5, 0, 1, 0, time.UTC)) // past the old expiry
			if got, err := s.LookupManage(ctx, hash); err != nil || got != id {
				t.Errorf("lookup after old expiry = %q %v", got, err)
			}
			if got, _, err := s.ManageToken(ctx, id); err != nil || got != tok {
				t.Errorf("token after old expiry = %q %v", got, err)
			}
			setNow(time.Date(2027, 1, 20, 5, 0, 1, 0, time.UTC))
			if _, err := s.LookupManage(ctx, hash); err != ErrNotFound {
				t.Errorf("lookup after new expiry = %v", err)
			}
			// Cancelled bookings cannot be moved.
			setNow(time.Date(2026, 12, 1, 9, 30, 0, 0, time.UTC))
			if err := s.Apply(ctx, id, Transition{From: StatusConfirmed, To: StatusCancelled}); err != nil {
				t.Fatal(err)
			}
			if err := s.Reschedule(ctx, id, Reschedule{From: to2, To: from, Entry: entry}); err != ErrWrongStatus {
				t.Errorf("cancelled = %v", err)
			}
		})
	}
}

func TestAWSRescheduleShape(t *testing.T) {
	f := &fakeDDB{}
	a := newTestAWS(f)
	id := newBooking(t, a, "a0000000000000000000000000000003", nil)
	if err := a.SetStatus(ctx, id, StatusPendingPayment, StatusConfirmed); err != nil {
		t.Fatal(err)
	}
	from := DatesOf(sample().Trip)
	// Only the pickup moves: the drop-off stop keeps its item, so it is Put but never Deleted in the same transaction.
	to := from
	to.PickupDate = "2026-12-19"
	f.txs = nil
	if err := a.Reschedule(ctx, id, Reschedule{From: from, To: to, Entry: HistoryEntry{Action: "rescheduled_by_customer"}}); err != nil {
		t.Fatal(err)
	}
	items := f.txs[0].TransactItems
	// booking update, one Delete (old pickup), two Puts, two token ttl Updates.
	var kinds []string
	for _, it := range items {
		switch {
		case it.Update != nil:
			kinds = append(kinds, "update")
		case it.Delete != nil:
			kinds = append(kinds, "delete")
		case it.Put != nil:
			kinds = append(kinds, "put")
		default:
			t.Errorf("unexpected item %+v", it)
		}
	}
	if strings.Join(kinds, ",") != "update,delete,put,put,update,update" {
		t.Errorf("items = %v", kinds)
	}
	if len(items) > 100 {
		t.Errorf("%d items", len(items))
	}
	u := items[0].Update
	if !strings.Contains(*u.ConditionExpression, "dropoffDate = :od") || !strings.Contains(*u.ConditionExpression, "#s = :confirmed OR #s = :awaiting") {
		t.Errorf("condition = %q", *u.ConditionExpression)
	}
	for _, it := range items[4:] {
		if it.Update.ConditionExpression == nil || *it.Update.ConditionExpression != "attribute_exists(pk)" || *it.Update.UpdateExpression != "SET #ttl = :ttl" {
			t.Errorf("token update = %q", *it.Update.UpdateExpression)
		}
	}
	// No ConditionCheck anywhere: the Lambda role has no such action.
	for _, tx := range f.txs {
		for _, it := range tx.TransactItems {
			if it.ConditionCheck != nil {
				t.Error("ConditionCheck used")
			}
		}
	}
}

// A booking whose token items are gone (expired and swept, or never written) still moves: their ttl updates are skipped.
func TestAWSRescheduleSkipsMissingTokenItems(t *testing.T) {
	f := &fakeDDB{}
	a := newTestAWS(f)
	id := newBooking(t, a, "a0000000000000000000000000000004", nil)
	if err := a.SetStatus(ctx, id, StatusPendingPayment, StatusConfirmed); err != nil {
		t.Fatal(err)
	}
	b, _ := a.Get(ctx, id)
	delete(f.items, f.k(manageLookupKey(b.ManageTokenHash)))
	delete(f.items, f.k(manageTokenKey(id)))
	from := DatesOf(b.Trip)
	to := TripDates{DropoffDate: "2026-12-12", DropoffWindow: "sat-pm", PickupDate: "2026-12-19", PickupWindow: "sat-am"}
	f.txs = nil
	if err := a.Reschedule(ctx, id, Reschedule{From: from, To: to, Entry: HistoryEntry{Action: "rescheduled_by_customer"}}); err != nil {
		t.Fatal(err)
	}
	if got, _ := a.Get(ctx, id); DatesOf(got.Trip) != to {
		t.Errorf("trip = %+v", got.Trip)
	}
	// No stub token items were created.
	if _, ok := f.items[f.k(manageTokenKey(id))]; ok {
		t.Error("a token stub was created")
	}
	for _, it := range f.txs[0].TransactItems {
		if it.Update != nil && *it.Update.UpdateExpression == "SET #ttl = :ttl" {
			t.Error("ttl update for a missing item")
		}
	}
}

func TestAWSRescheduleRetriesTransactionConflict(t *testing.T) {
	f := &fakeDDB{}
	a := newTestAWS(f)
	id := newBooking(t, a, "a0000000000000000000000000000005", nil)
	if err := a.SetStatus(ctx, id, StatusPendingPayment, StatusConfirmed); err != nil {
		t.Fatal(err)
	}
	b, _ := a.Get(ctx, id)
	to := TripDates{DropoffDate: "2026-12-12", DropoffWindow: "sat-pm", PickupDate: "2026-12-19", PickupWindow: "sat-am"}
	f.txErrs = []error{&types.TransactionCanceledException{CancellationReasons: []types.CancellationReason{{Code: ptr("None")}, {Code: ptr("TransactionConflict")}}}}
	if err := a.Reschedule(ctx, id, Reschedule{From: DatesOf(b.Trip), To: to, Entry: HistoryEntry{Action: "x"}}); err != nil {
		t.Fatal(err)
	}
}

// Apply writes the schedule from the dates it read. If a reschedule moved them in between, the write fails and Apply
// reads again, so the delete hits the NEW stops and no schedule item is left behind.
func TestAWSApplyRetriesWhenDatesMoved(t *testing.T) {
	f := &fakeDDB{}
	a := newTestAWS(f)
	id := newBooking(t, a, "a0000000000000000000000000000006", nil)
	if err := a.SetStatus(ctx, id, StatusPendingPayment, StatusConfirmed); err != nil {
		t.Fatal(err)
	}
	b, _ := a.Get(ctx, id)
	to := TripDates{DropoffDate: "2026-12-12", DropoffWindow: "sat-pm", PickupDate: "2026-12-19", PickupWindow: "sat-am"}
	f.beforeTx = func(*fakeDDB) {
		// A reschedule wins the race: it commits (through the same fake) before Apply's first transaction runs.
		if err := a.Reschedule(ctx, id, Reschedule{From: DatesOf(b.Trip), To: to, Entry: HistoryEntry{Action: "r"}}); err != nil {
			t.Error(err)
		}
	}
	// The fake clears beforeTx before running it, so the reschedule inside it does not trigger the hook again.
	if err := a.Apply(ctx, id, Transition{From: StatusConfirmed, To: StatusCancelled, Entry: HistoryEntry{Action: "cancelled"}}); err != nil {
		t.Fatal(err)
	}
	left, _ := a.Schedule(ctx, "2026-12-01", "2026-12-31")
	if len(left) != 0 {
		t.Errorf("schedule items left behind: %+v", left)
	}
	if got, _ := a.Get(ctx, id); got.Status != StatusCancelled || DatesOf(got.Trip) != to {
		t.Errorf("booking = %+v", got)
	}
	if n := len(f.txs); n < 3 {
		t.Errorf("transactions = %d, want the failed Apply, the retry and the reschedule", n)
	}
}

func ccfAt(n int, codes ...string) error {
	var rs []types.CancellationReason
	for range n {
		rs = append(rs, types.CancellationReason{Code: ptr("None")})
	}
	for _, c := range codes {
		rs = append(rs, types.CancellationReason{Code: ptr(c)})
	}
	return &types.TransactionCanceledException{CancellationReasons: rs}
}

func confirmedAWS(t *testing.T, hold string) (*fakeDDB, *AWS, string) {
	t.Helper()
	f := &fakeDDB{}
	a := newTestAWS(f)
	id := newBooking(t, a, hold, nil)
	if err := a.SetStatus(ctx, id, StatusPendingPayment, StatusConfirmed); err != nil {
		t.Fatal(err)
	}
	f.txs = nil
	return f, a, id
}

// Paying a pay-now link starts the public manage window again, in both stores.
func TestPayingTheLinkRefreshesTheManageIssueTime(t *testing.T) {
	for name, mk := range map[string]func() (Store, func(time.Time)){
		"memory": func() (Store, func(time.Time)) {
			m := NewMemory()
			return m, func(now time.Time) { m.SetNow(func() time.Time { return now }) }
		},
		"aws": func() (Store, func(time.Time)) {
			a := newAWS(&fakeDDB{}, "tbl", "sched")
			return a, func(now time.Time) { a.now = func() time.Time { return now } }
		},
	} {
		t.Run(name, func(t *testing.T) {
			s, setNow := mk()
			t0 := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
			setNow(t0)
			id := newBooking(t, s, "a0000000000000000000000000000007", func(b *Booking) { b.Status, b.Mode = StatusPendingReview, ModeSetup })
			if err := s.MarkCardSaved(ctx, id); err != nil {
				t.Fatal(err)
			}
			if err := s.Apply(ctx, id, Transition{From: StatusPendingReview, To: StatusAwaitingPayment, Entry: HistoryEntry{Action: "approved_pay_link"}}); err != nil {
				t.Fatal(err)
			}
			if _, issued, err := s.ManageToken(ctx, id); err != nil || !issued.Equal(t0) {
				t.Fatalf("issued at approval = %v %v", issued, err)
			}
			t1 := t0.Add(5 * time.Hour)
			setNow(t1)
			// A confirm from another status does not touch the issue time; only the paid pay link does.
			if err := s.Apply(ctx, id, Transition{From: StatusAwaitingPayment, To: StatusConfirmed, Entry: HistoryEntry{Action: "paid"}}); err != nil {
				t.Fatal(err)
			}
			if _, issued, err := s.ManageToken(ctx, id); err != nil || !issued.Equal(t1) {
				t.Errorf("issued after payment = %v %v, want %v", issued, err, t1)
			}
		})
	}
}

// If the token item vanishes between its read and the write, the update's condition fails and the second pass leaves it
// out: the reschedule goes through and no stub item is created.
func TestAWSRescheduleTokenItemVanishesAfterTheRead(t *testing.T) {
	f, a, id := confirmedAWS(t, "a0000000000000000000000000000008")
	b, _ := a.Get(ctx, id)
	f.beforeTx = func(f *fakeDDB) { delete(f.items, f.k(manageTokenKey(id))) }
	to := TripDates{DropoffDate: "2026-12-12", DropoffWindow: "sat-pm", PickupDate: "2026-12-19", PickupWindow: "sat-am"}
	if err := a.Reschedule(ctx, id, Reschedule{From: DatesOf(b.Trip), To: to, Entry: HistoryEntry{Action: "r"}}); err != nil {
		t.Fatal(err)
	}
	if len(f.txs) != 2 {
		t.Errorf("transactions = %d, want 2 (the failed one and the retry)", len(f.txs))
	}
	if got, _ := a.Get(ctx, id); DatesOf(got.Trip) != to {
		t.Errorf("trip = %+v", got.Trip)
	}
	if _, ok := f.items[f.k(manageTokenKey(id))]; ok {
		t.Error("a token stub was created")
	}
}

func TestAWSRescheduleRaceOutcomes(t *testing.T) {
	to := TripDates{DropoffDate: "2026-12-12", DropoffWindow: "sat-pm", PickupDate: "2026-12-19", PickupWindow: "sat-am"}
	t.Run("dates moved", func(t *testing.T) {
		f, a, id := confirmedAWS(t, "a0000000000000000000000000000009")
		b, _ := a.Get(ctx, id)
		f.beforeTx = func(f *fakeDDB) { f.items[f.k(key(id))]["dropoffDate"] = str("2026-12-06") }
		if err := a.Reschedule(ctx, id, Reschedule{From: DatesOf(b.Trip), To: to}); err != ErrTripChanged {
			t.Errorf("err = %v, want ErrTripChanged", err)
		}
	})
	t.Run("cancelled meanwhile", func(t *testing.T) {
		f, a, id := confirmedAWS(t, "a000000000000000000000000000000a")
		b, _ := a.Get(ctx, id)
		f.beforeTx = func(f *fakeDDB) { f.items[f.k(key(id))]["status"] = str(StatusCancelled) }
		if err := a.Reschedule(ctx, id, Reschedule{From: DatesOf(b.Trip), To: to}); err != ErrWrongStatus {
			t.Errorf("err = %v, want ErrWrongStatus", err)
		}
	})
	t.Run("conflicts are retried three times then returned", func(t *testing.T) {
		f, a, id := confirmedAWS(t, "a000000000000000000000000000000b")
		b, _ := a.Get(ctx, id)
		c := func() error { return ccfAt(1, "TransactionConflict") }
		f.txErrs = []error{c(), c(), c(), c()}
		err := a.Reschedule(ctx, id, Reschedule{From: DatesOf(b.Trip), To: to})
		var tc *types.TransactionCanceledException
		if !errors.As(err, &tc) || len(f.txs) != 3 {
			t.Errorf("err = %v after %d transactions, want the conflict after 3", err, len(f.txs))
		}
	})
	t.Run("a failed condition is not retried", func(t *testing.T) {
		f, a, id := confirmedAWS(t, "a000000000000000000000000000000c")
		b, _ := a.Get(ctx, id)
		f.txErrs = []error{ccfAt(0, "ConditionalCheckFailed"), ccfAt(0, "ConditionalCheckFailed")}
		if err := a.Reschedule(ctx, id, Reschedule{From: DatesOf(b.Trip), To: to}); err != ErrTripChanged || len(f.txs) != 1 {
			t.Errorf("err = %v after %d transactions", err, len(f.txs))
		}
	})
}

// Apply and SetStatus read again once when their write fails, and then give up.
func TestAWSRetryIsBoundedToTwoTransactions(t *testing.T) {
	fail := func() error { return ccfAt(0, "ConditionalCheckFailed") }
	t.Run("apply", func(t *testing.T) {
		f, a, id := confirmedAWS(t, "a000000000000000000000000000000d")
		f.txErrs = []error{fail(), fail(), fail(), fail()}
		if err := a.Apply(ctx, id, Transition{From: StatusConfirmed, To: StatusCancelled}); err != ErrWrongStatus || len(f.txs) != 2 {
			t.Errorf("err = %v after %d transactions", err, len(f.txs))
		}
	})
	t.Run("set status", func(t *testing.T) {
		f, a, id := confirmedAWS(t, "a000000000000000000000000000000e")
		f.txErrs = []error{fail(), fail(), fail(), fail()}
		if err := a.SetStatus(ctx, id, StatusConfirmed, StatusDelivered); err != ErrWrongStatus || len(f.txs) != 2 {
			t.Errorf("err = %v after %d transactions", err, len(f.txs))
		}
	})
}

// MarkCardSaved whose booking moved to another status since its first read fails and writes nothing.
func TestAWSMarkCardSavedStatusMoved(t *testing.T) {
	f := &fakeDDB{}
	a := newTestAWS(f)
	id := newBooking(t, a, "a000000000000000000000000000000f", func(b *Booking) { b.Status, b.Mode = StatusPendingReview, ModeSetup })
	f.txs = nil
	f.beforeTx = func(f *fakeDDB) { f.items[f.k(key(id))]["status"] = str(StatusCancelled) }
	if err := a.MarkCardSaved(ctx, id); err != ErrWrongStatus {
		t.Fatalf("err = %v, want ErrWrongStatus", err)
	}
	got, _ := a.Get(ctx, id)
	if got.CardSaved || got.ManageTokenHash != "" || got.Status != StatusCancelled {
		t.Errorf("booking changed: %+v", got)
	}
	for k := range f.items {
		if strings.HasPrefix(k, "MANAGE#") || strings.HasSuffix(k, "|MANAGETOKEN") || strings.HasPrefix(k, "SCHEDULE#") {
			t.Errorf("wrote %s", k)
		}
	}
	if len(f.txs) != 1 {
		t.Errorf("transactions = %d", len(f.txs))
	}
}
