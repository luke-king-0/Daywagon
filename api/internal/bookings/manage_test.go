package bookings

import (
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"
	"github.com/aws/smithy-go"

	"github.com/luke-king-0/ReadyBorrow/api/internal/calendar"
	"github.com/luke-king-0/ReadyBorrow/api/internal/pricing"
	"github.com/luke-king-0/ReadyBorrow/api/internal/stock"
)

func TestManageTokenShape(t *testing.T) {
	bid := "0123456789abcdef0123456789abcdef"
	tok, hash, err := NewManageToken(defaultRand, bid)
	if err != nil {
		t.Fatal(err)
	}
	if len(tok) != ManageTokenLen || !ValidManageToken(tok) || strings.ContainsAny(tok, "=+/") {
		t.Errorf("token = %q", tok)
	}
	if parsed, ok := ParseManageToken(tok); !ok || parsed != bid {
		t.Errorf("ParseManageToken = %q %v, want %q", parsed, ok, bid)
	}
	if hash != HashManageToken(tok) || len(hash) != 64 || strings.Contains(hash, tok) {
		t.Errorf("hash = %q", hash)
	}
	tok2, _, _ := NewManageToken(defaultRand, bid)
	if tok == tok2 {
		t.Error("two tokens are equal")
	}
	for _, bad := range []string{
		"", tok[:ManageTokenLen-1], tok + "A", tok[:ManageTokenLen-1] + "=", tok[:ManageTokenLen-1] + "+",
		tok[:ManageTokenLen-1] + " ", strings.Repeat("A", 43), "not-a-hex-id." + tok[33:],
		strings.ToUpper(bid) + "." + tok[33:], bid + "-" + tok[33:], strings.Repeat("é", 38),
	} {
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
		"aws":    func() Store { return newPlainAWS(&fakeDDB{}) },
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
			// Apply into confirmed.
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
				gotID, ok := ParseManageToken(tok)
				if !ok || gotID != id {
					t.Errorf("ParseManageToken(%q) = %q %v, want %q", tok, gotID, ok, id)
				}
				bk, err := s.Get(ctx, id)
				if err != nil {
					t.Fatal(err)
				}
				if subtle.ConstantTimeCompare([]byte(bk.ManageTokenHash), []byte(HashManageToken(tok))) != 1 {
					t.Errorf("booking hash mismatch for %s", id)
				}
			}
			// Later moves keep the first token.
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
			// Statuses that want no token get none.
			d := newBooking(t, s, "a0000000000000000000000000000004", nil)
			if err := s.SetStatus(ctx, d, StatusPendingPayment, StatusExpired); err != nil {
				t.Fatal(err)
			}
			if _, _, err := s.ManageToken(ctx, d); err != ErrNotFound {
				t.Errorf("expired booking has a token: %v", err)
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
	if parsed, ok := ParseManageToken(tok); !ok || parsed != id {
		t.Fatalf("token %q malformed for booking %s", tok, id)
	}
	return tok
}

func TestManageTokenExpiresBothStores(t *testing.T) {
	m := NewMemory()
	f := &fakeDDB{}
	a := newPlainAWS(f)
	for name, s := range map[string]Store{"memory": m, "aws": a} {
		t.Run(name, func(t *testing.T) {
			m.SetNow(time.Now)
			a.now = time.Now
			id := newBooking(t, s, "a0000000000000000000000000000001", nil)
			if err := s.SetStatus(ctx, id, StatusPendingPayment, StatusConfirmed); err != nil {
				t.Fatal(err)
			}
			tok := mustToken(t, s, id)
			last := time.Date(2027, 1, 12, 4, 59, 58, 0, time.UTC) // a second before end of 30th day after pickup
			set := func(now time.Time) {
				m.SetNow(func() time.Time { return now })
				a.now = func() time.Time { return now }
			}
			set(last)
			if got, _, err := s.ManageToken(ctx, id); err != nil || got != tok {
				t.Fatalf("before expiry = %q %v", got, err)
			}
			b, _ := s.Get(ctx, id)
			if !b.ManageExpiresAt.After(last) {
				t.Fatalf("ManageExpiresAt = %v, want after %v", b.ManageExpiresAt, last)
			}
			set(last.Add(2 * time.Second))
			if _, _, err := s.ManageToken(ctx, id); err != ErrNotFound {
				t.Errorf("after expiry token = %v", err)
			}
			if b.ManageExpiresAt.After(last.Add(2 * time.Second)) {
				t.Error("ManageExpiresAt still after expired time")
			}
		})
	}
}

// DD11: manage token fields live on the booking row itself; no lookup or separate token items exist.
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
	wantExp := ManageExpiry(sample(), time.Time{}).Unix()
	row := f.items["bookings|"+id]
	if strAttr(row, "manageTokenHash") != hash || strAttr(row, "manageToken") != tok {
		t.Fatalf("booking manage attrs = %+v", row)
	}
	if row["manageExpiresAt"].(*types.AttributeValueMemberN).Value != itoa(wantExp) {
		t.Errorf("manageExpiresAt = %v, want %d", row["manageExpiresAt"], wantExp)
	}
	if row["manageIssuedAt"].(*types.AttributeValueMemberN).Value != itoa(a.now().Unix()) {
		t.Errorf("manageIssuedAt = %v, want %d", row["manageIssuedAt"], a.now().Unix())
	}
	// Only the booking row, hold row, and 2 schedule stops exist — no manage lookup or token items.
	for k := range f.items {
		if !strings.HasPrefix(k, "bookings|") && !strings.HasPrefix(k, "holds|") && !strings.HasPrefix(k, "schedule|") {
			t.Errorf("unexpected item %s", k)
		}
	}
	// Raw token appears only on the booking row.
	for k, it := range f.items {
		if k == "bookings|"+id {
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

// A concurrent writer that creates the token between read and write makes the conditional update fail; the retry reads
// the booking again, sees the hash, and preserves the winner's token.
func TestAWSManageTokenRaceKeepsFirst(t *testing.T) {
	f := &fakeDDB{}
	armed := false
	a := newPlainAWS(&racyDDB{fakeDDB: f, onGet: func() {
		if !armed {
			return
		}
		armed = false
		for k, it := range f.items {
			if strings.HasPrefix(k, "bookings|") {
				it["manageTokenHash"] = str("winner")
			}
		}
	}})
	id := newBooking(t, a, "a0000000000000000000000000000001", nil)
	armed = true
	if err := a.SetStatus(ctx, id, StatusPendingPayment, StatusConfirmed); err != nil {
		t.Fatalf("SetStatus = %v", err)
	}
	b, _ := a.Get(ctx, id)
	if b.Status != StatusConfirmed || b.ManageTokenHash != "winner" {
		t.Fatalf("booking = %+v", b)
	}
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
}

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
	for _, op := range f.ops {
		switch op {
		case "GetItem", "PutItem", "UpdateItem", "DeleteItem", "Query", "TransactWriteItems", "tx:Put", "tx:Update", "tx:Delete", "tx:ConditionCheck":
		default:
			t.Errorf("op %s is not granted", op)
		}
	}
	if len(f.gets) == 0 {
		t.Error("no reads recorded")
	}
}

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
	for _, kind := range []string{"memory", "aws"} {
		t.Run(kind, func(t *testing.T) {
			now := time.Date(2026, 12, 1, 9, 30, 0, 0, time.UTC)
			var s Store
			var id, holdID string
			if kind == "memory" {
				sm := stock.NewMemoryWithClock(stock.DefaultConfig().Limits, func() time.Time { return now })
				m := NewMemoryWithStock(sm)
				m.SetNow(func() time.Time { return now })
				s = m
				b := sample()
				var err error
				holdID, err = sm.Hold(ctx, stock.HoldReq{
					Days: calendar.HeldDays(b.Trip.DropoffDate, b.Trip.PickupDate, 1),
					Need: stock.Need{stock.BigTotes: 20, stock.SmallTotes: 5, stock.Dollies: 1}, ExpiresAt: now.Add(time.Hour), Trip: b.Trip,
				})
				if err != nil {
					t.Fatal(err)
				}
				b.HoldID = holdID
				id, err = m.Create(ctx, b, "")
				if err != nil {
					t.Fatal(err)
				}
				if err := sm.ConfirmForBooking(ctx, holdID, id); err != nil {
					t.Fatal(err)
				}
			} else {
				f := &fakeDDB{}
				a := newTestAWS(f)
				a.randRead = defaultRand
				a.now = func() time.Time { return now }
				s = a
				holdID = "a0000000000000000000000000000002"
				f.seedHold(holdID, stock.StatusPending, now.Add(time.Hour), sample().Trip)
				var err error
				b := sample()
				b.HoldID = holdID
				id, err = a.Create(ctx, b, "")
				if err != nil {
					t.Fatal(err)
				}
				f.items["holds|"+holdID]["status"] = str(stock.StatusConfirmed)
			}
			from := DatesOf(sample().Trip)
			to := TripDates{DropoffDate: "2026-12-12", DropoffWindow: "sat-pm", PickupDate: "2026-12-19", PickupWindow: "sat-am"}
			days1 := calendar.HeldDays(to.DropoffDate, to.PickupDate, 1)
			entry := HistoryEntry{Action: "rescheduled_by_customer", At: "2026-12-01T10:00:00Z", Details: HistoryDetails{From: &from, To: &to}}

			if err := s.Reschedule(ctx, id, Reschedule{From: from, To: to, Entry: entry, Days: days1}); err != ErrWrongStatus {
				t.Fatalf("pending_payment = %v", err)
			}
			if err := s.SetStatus(ctx, id, StatusPendingPayment, StatusConfirmed); err != nil {
				t.Fatal(err)
			}
			tok := mustToken(t, s, id)
			if err := s.Reschedule(ctx, id, Reschedule{From: to, To: from, Entry: entry, Days: days1}); err != ErrTripChanged {
				t.Fatalf("stale dates = %v", err)
			}
			if err := s.Reschedule(ctx, "ffffffffffffffffffffffffffffffff", Reschedule{From: from, To: to, Entry: entry, Days: days1}); err != ErrWrongStatus {
				t.Fatalf("missing = %v", err)
			}
			if err := s.Reschedule(ctx, id, Reschedule{From: from, To: to, Entry: entry, Days: days1}); err != nil {
				t.Fatal(err)
			}
			b, err := s.Get(ctx, id)
			if err != nil {
				t.Fatal(err)
			}
			if got := DatesOf(b.Trip); got != to || b.Status != StatusConfirmed || len(b.History) != 1 ||
				b.History[0].Details.To == nil || *b.History[0].Details.To != to || *b.History[0].Details.From != from || b.OperationID == "" {
				t.Errorf("booking = %+v", b)
			}
			items, _ := s.Schedule(ctx, "2026-12-01", "2026-12-31")
			got := map[string]bool{}
			for _, it := range items {
				got[string(it.Date)+it.Leg+it.WindowID] = true
			}
			if len(got) != 2 || !got["2026-12-12dropoffsat-pm"] || !got["2026-12-19pickupsat-am"] {
				t.Errorf("schedule = %v", got)
			}
			to2 := TripDates{DropoffDate: "2026-12-12", DropoffWindow: "sat-pm", PickupDate: "2026-12-20", PickupWindow: "sun-pm"}
			days2 := calendar.HeldDays(to2.DropoffDate, to2.PickupDate, 1)
			if err := s.Reschedule(ctx, id, Reschedule{From: to, To: to2, Entry: entry, Days: days2}); err != nil {
				t.Fatal(err)
			}
			items, _ = s.Schedule(ctx, "2026-12-01", "2026-12-31")
			if len(items) != 2 {
				t.Errorf("schedule = %+v", items)
			}
			// Token now expires 30 days after the new pickup date (2027-01-19 end of day, EST).
			now = time.Date(2027, 1, 12, 5, 0, 1, 0, time.UTC)
			if gotTok, _, err := s.ManageToken(ctx, id); err != nil || gotTok != tok {
				t.Errorf("token after old expiry = %q %v", gotTok, err)
			}
			now = time.Date(2027, 1, 20, 5, 0, 1, 0, time.UTC)
			if _, _, err := s.ManageToken(ctx, id); err != ErrNotFound {
				t.Errorf("token after new expiry = %v", err)
			}
			now = time.Date(2026, 12, 1, 9, 30, 0, 0, time.UTC)
			if err := s.Apply(ctx, id, Transition{From: StatusConfirmed, To: StatusCancelled}); err != nil {
				t.Fatal(err)
			}
			if err := s.Reschedule(ctx, id, Reschedule{From: to2, To: from, Entry: entry, Days: days1}); err != ErrWrongStatus {
				t.Errorf("cancelled = %v", err)
			}
		})
	}
}

func confirmedAWS(t *testing.T, hold string) (*fakeDDB, *AWS, string) {
	t.Helper()
	f := &fakeDDB{}
	a := newTestAWS(f)
	a.randRead = defaultRand
	id := newBooking(t, a, hold, nil)
	f.items["holds|"+hold]["status"] = str(stock.StatusConfirmed)
	if err := a.SetStatus(ctx, id, StatusPendingPayment, StatusConfirmed); err != nil {
		t.Fatal(err)
	}
	f.txs = nil
	return f, a, id
}

func TestAWSRescheduleShape(t *testing.T) {
	f, a, id := confirmedAWS(t, "a0000000000000000000000000000003")
	from := DatesOf(sample().Trip)
	to := from
	to.PickupDate = "2026-12-19"
	if err := a.Reschedule(ctx, id, Reschedule{From: from, To: to, Entry: HistoryEntry{Action: "rescheduled_by_customer"}, Days: calendar.HeldDays(to.DropoffDate, to.PickupDate, 1)}); err != nil {
		t.Fatal(err)
	}
	if len(f.txs) != 1 {
		t.Fatalf("transactions = %d, want 1", len(f.txs))
	}
	items := f.txs[0].TransactItems
	// hold update, booking update, one Delete (old pickup), two Puts (kept dropoff + new pickup).
	var kinds []string
	for _, it := range items {
		switch {
		case it.Update != nil:
			kinds = append(kinds, "update:"+*it.Update.TableName)
		case it.Delete != nil:
			kinds = append(kinds, "delete:"+*it.Delete.TableName)
		case it.Put != nil:
			kinds = append(kinds, "put:"+*it.Put.TableName)
		default:
			t.Errorf("unexpected item %+v", it)
		}
	}
	if strings.Join(kinds, ",") != "update:holds,update:bookings,delete:schedule,put:schedule,put:schedule" {
		t.Errorf("items = %v", kinds)
	}
	u := items[1].Update
	if !strings.Contains(*u.ConditionExpression, "#trip = :orig") ||
		!strings.Contains(*u.ConditionExpression, "#s = :confirmed OR #s = :awaiting") ||
		!strings.Contains(*u.ConditionExpression, "#rev = :rev") {
		t.Errorf("condition = %q", *u.ConditionExpression)
	}
	if !strings.Contains(*u.UpdateExpression, "manageExpiresAt = :mea") || !strings.Contains(*u.UpdateExpression, "operationId = :op") {
		t.Errorf("update = %q", *u.UpdateExpression)
	}
	if f.txs[0].ClientRequestToken == nil || *f.txs[0].ClientRequestToken == "" {
		t.Error("missing ClientRequestToken")
	}
}

func TestAWSRescheduleWithoutTokenSkipsExpiryUpdate(t *testing.T) {
	f, a, id := confirmedAWS(t, "a0000000000000000000000000000004")
	delete(f.items["bookings|"+id], "manageTokenHash")
	b, _ := a.Get(ctx, id)
	from := DatesOf(b.Trip)
	to := TripDates{DropoffDate: "2026-12-12", DropoffWindow: "sat-pm", PickupDate: "2026-12-19", PickupWindow: "sat-am"}
	if err := a.Reschedule(ctx, id, Reschedule{From: from, To: to, Entry: HistoryEntry{Action: "rescheduled_by_customer"}, Days: calendar.HeldDays(to.DropoffDate, to.PickupDate, 1)}); err != nil {
		t.Fatal(err)
	}
	u := f.txs[0].TransactItems[1].Update
	if strings.Contains(*u.UpdateExpression, "manageExpiresAt") {
		t.Errorf("unexpected manageExpiresAt update: %q", *u.UpdateExpression)
	}
}

func TestAWSRescheduleRetriesTransactionConflict(t *testing.T) {
	f, a, id := confirmedAWS(t, "a0000000000000000000000000000005")
	b, _ := a.Get(ctx, id)
	to := TripDates{DropoffDate: "2026-12-12", DropoffWindow: "sat-pm", PickupDate: "2026-12-19", PickupWindow: "sat-am"}
	f.txErrs = []error{&types.TransactionCanceledException{CancellationReasons: []types.CancellationReason{{Code: ptr("None")}, {Code: ptr("TransactionConflict")}}}}
	if err := a.Reschedule(ctx, id, Reschedule{From: DatesOf(b.Trip), To: to, Entry: HistoryEntry{Action: "x"}, Days: calendar.HeldDays(to.DropoffDate, to.PickupDate, 1)}); err != nil {
		t.Fatal(err)
	}
	if len(f.txs) != 2 {
		t.Fatalf("txs = %d, want 2", len(f.txs))
	}
	if *f.txs[0].ClientRequestToken == *f.txs[1].ClientRequestToken {
		t.Error("rebuild reused ClientRequestToken after CAS conflict")
	}
}

// Apply writes the schedule from the stopKeys it read, conditioned on revision. If a reschedule moved the booking in
// between, revision fails and Apply reads again, deleting the NEW stops and leaving none behind.
func TestAWSApplyRetriesWhenDatesMoved(t *testing.T) {
	f, a, id := confirmedAWS(t, "a0000000000000000000000000000006")
	b, _ := a.Get(ctx, id)
	to := TripDates{DropoffDate: "2026-12-12", DropoffWindow: "sat-pm", PickupDate: "2026-12-19", PickupWindow: "sat-am"}
	f.beforeTx = func(*fakeDDB) {
		if err := a.Reschedule(ctx, id, Reschedule{From: DatesOf(b.Trip), To: to, Entry: HistoryEntry{Action: "r"}, Days: calendar.HeldDays(to.DropoffDate, to.PickupDate, 1)}); err != nil {
			t.Error(err)
		}
	}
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
		t.Errorf("transactions = %d, want the reschedule, failed Apply and retry", n)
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

func TestPayingTheLinkRefreshesTheManageIssueTime(t *testing.T) {
	for name, mk := range map[string]func() (Store, func(time.Time)){
		"memory": func() (Store, func(time.Time)) {
			m := NewMemory()
			return m, func(now time.Time) { m.SetNow(func() time.Time { return now }) }
		},
		"aws": func() (Store, func(time.Time)) {
			a := newPlainAWS(&fakeDDB{})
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
			if err := s.Apply(ctx, id, Transition{From: StatusAwaitingPayment, To: StatusConfirmed, Entry: HistoryEntry{Action: "paid"}}); err != nil {
				t.Fatal(err)
			}
			if _, issued, err := s.ManageToken(ctx, id); err != nil || !issued.Equal(t1) {
				t.Errorf("issued after payment = %v %v, want %v", issued, err, t1)
			}
		})
	}
}

func TestAWSRescheduleRaceOutcomes(t *testing.T) {
	to := TripDates{DropoffDate: "2026-12-12", DropoffWindow: "sat-pm", PickupDate: "2026-12-19", PickupWindow: "sat-am"}
	days := calendar.HeldDays(to.DropoffDate, to.PickupDate, 1)
	t.Run("dates moved", func(t *testing.T) {
		f, a, id := confirmedAWS(t, "a0000000000000000000000000000009")
		b, _ := a.Get(ctx, id)
		f.beforeTx = func(f *fakeDDB) {
			moved := b.Trip
			moved.DropoffDate = "2026-12-06"
			f.items["bookings|"+id]["trip"] = tripAV(moved)
		}
		if err := a.Reschedule(ctx, id, Reschedule{From: DatesOf(b.Trip), To: to, Days: days}); err != ErrTripChanged {
			t.Errorf("err = %v, want ErrTripChanged", err)
		}
	})
	t.Run("cancelled meanwhile", func(t *testing.T) {
		f, a, id := confirmedAWS(t, "a000000000000000000000000000000a")
		b, _ := a.Get(ctx, id)
		f.beforeTx = func(f *fakeDDB) { f.items["bookings|"+id]["status"] = str(StatusCancelled) }
		if err := a.Reschedule(ctx, id, Reschedule{From: DatesOf(b.Trip), To: to, Days: days}); err != ErrWrongStatus {
			t.Errorf("err = %v, want ErrWrongStatus", err)
		}
	})
	t.Run("conflicts are retried up to six times then return ErrConflict", func(t *testing.T) {
		f, a, id := confirmedAWS(t, "a000000000000000000000000000000b")
		b, _ := a.Get(ctx, id)
		c := func() error { return ccfAt(1, "TransactionConflict") }
		f.txErrs = []error{c(), c(), c(), c(), c(), c()}
		err := a.Reschedule(ctx, id, Reschedule{From: DatesOf(b.Trip), To: to, Days: days})
		if !errors.Is(err, stock.ErrConflict) || len(f.txs) != reschedulePasses {
			t.Errorf("err = %v after %d transactions, want ErrConflict after %d", err, len(f.txs), reschedulePasses)
		}
	})
}

// DD8/DD10: a conflict on stock version, hold revision, or booking revision rolls back the whole transaction and
// rebuilds from fresh reads with the same operationId and a new ClientRequestToken.
func TestRescheduleAtomicRollbackOnConflicts(t *testing.T) {
	to := TripDates{DropoffDate: "2026-12-12", DropoffWindow: "sat-pm", PickupDate: "2026-12-19", PickupWindow: "sat-am"}
	days := calendar.HeldDays(to.DropoffDate, to.PickupDate, 1)
	for _, tc := range []struct {
		name   string
		mutate func(f *fakeDDB, id, holdID string)
	}{
		{"stock version conflict", func(f *fakeDDB, _, _ string) {
			f.items["inventory|bigTotes"]["version"] = num(99)
		}},
		{"hold revision conflict", func(f *fakeDDB, _, holdID string) {
			f.items["holds|"+holdID]["revision"] = num(99)
		}},
		{"booking revision conflict", func(f *fakeDDB, id, _ string) {
			f.items["bookings|"+id]["revision"] = num(99)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			holdID := "a0000000000000000000000000000011"
			f := &fakeDDB{}
			f.seedInventory("bigTotes", 30)
			stk := &fakeStock{f: f, invSKU: "bigTotes"}
			a := newAWS(f, "bookings", "holds", "schedule", "webhooks", stk)
			a.pause = func(context.Context, int) error { return nil }
			id := newBooking(t, a, holdID, nil)
			f.items["holds|"+holdID]["status"] = str(stock.StatusConfirmed)
			if err := a.SetStatus(ctx, id, StatusPendingPayment, StatusConfirmed); err != nil {
				t.Fatal(err)
			}
			b, _ := a.Get(ctx, id)
			f.txs = nil
			f.beforeTx = func(f *fakeDDB) { tc.mutate(f, id, holdID) }
			if err := a.Reschedule(ctx, id, Reschedule{From: DatesOf(b.Trip), To: to, Entry: HistoryEntry{Action: "moved"}, Days: days}); err != nil {
				t.Fatalf("Reschedule = %v", err)
			}
			if len(f.txs) != 2 {
				t.Fatalf("txs = %d, want 2 (1 cancelled + 1 rebuilt)", len(f.txs))
			}
			// Rebuilt transaction must use a NEW ClientRequestToken and the SAME operationId.
			if *f.txs[0].ClientRequestToken == *f.txs[1].ClientRequestToken {
				t.Error("reused ClientRequestToken across CAS rebuild")
			}
			op0 := strAttr(f.txs[0].TransactItems[2].Update.ExpressionAttributeValues, ":op")
			op1 := strAttr(f.txs[1].TransactItems[2].Update.ExpressionAttributeValues, ":op")
			if op0 == "" || op0 != op1 {
				t.Errorf("operationId changed across rebuild: %q vs %q", op0, op1)
			}
			got, _ := a.Get(ctx, id)
			if DatesOf(got.Trip) != to || got.OperationID != op0 || len(got.History) != 1 {
				t.Errorf("final booking = %+v", got)
			}
		})
	}
}

// DD8/DD10: 30 SKUs + maximum line/history sizes + stops fits within DynamoDB's 100-action and 4 MiB transaction
// limits, and 31 SKUs is rejected.
func TestRescheduleTransactionBudget30And31SKUs(t *testing.T) {
	now := time.Date(2026, 12, 1, 9, 30, 0, 0, time.UTC)
	limits := map[string]int{}
	need30 := stock.Need{}
	for i := range 30 {
		sku := fmt.Sprintf("sku-%02d", i)
		limits[sku] = 100
		need30[sku] = 1
	}
	sm := stock.NewMemoryWithClock(limits, func() time.Time { return now })
	fromTrip := sample().Trip
	fromDays := calendar.HeldDays(fromTrip.DropoffDate, fromTrip.PickupDate, 1)
	hid, err := sm.Hold(ctx, stock.HoldReq{Days: fromDays, Need: need30, ExpiresAt: now.Add(time.Hour), Trip: fromTrip})
	if err != nil {
		t.Fatal(err)
	}
	// 31 SKUs must be rejected at hold validation.
	need31 := stock.Need{"sku-30": 1}
	for k, v := range need30 {
		need31[k] = v
	}
	if _, err := sm.Hold(ctx, stock.HoldReq{Days: fromDays, Need: need31, ExpiresAt: now.Add(time.Hour), Trip: fromTrip}); !errors.Is(err, stock.ErrInvalid) {
		t.Fatalf("31 SKUs err = %v, want stock.ErrInvalid", err)
	}

	b := sample()
	b.ID, b.HoldID, b.Status = "0123456789abcdef0123456789abcdef", hid, StatusConfirmed
	b.ManageTokenHash = HashManageToken(b.ID + "." + strings.Repeat("A", ManageSecretLen))
	b.StopKeys = StopKeys(Stops(b))
	// Inflate booking quote lines and history to exercise worst-case payload size.
	for i := range 30 {
		b.Quote.Lines = append(b.Quote.Lines, pricing.Line{Code: fmt.Sprintf("line-%02d", i), Label: strings.Repeat("x", 80), AmountCents: 1000})
	}
	for i := range 20 {
		b.History = append(b.History, HistoryEntry{Action: "note", At: "2026-12-01T10:00:00Z", Details: HistoryDetails{Reason: strings.Repeat("r", 200), Counts: &Counts{"bigTotes": i}}})
	}
	if err := sm.ClaimForBooking(ctx, hid, "", b.ID, func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	if err := sm.ConfirmForBooking(ctx, hid, b.ID); err != nil {
		t.Fatal(err)
	}
	next := b
	next.Trip.DropoffDate, next.Trip.DropoffWindow = "2026-12-19", "sat-pm"
	next.Trip.PickupDate, next.Trip.PickupWindow = "2026-12-26", "sat-am"
	toDays := calendar.HeldDays(next.Trip.DropoffDate, next.Trip.PickupDate, 1)

	stockItems, err := sm.BuildReschedule(ctx, hid, b.ID, "op-budget", b.Trip, next.Trip, toDays)
	if err != nil {
		t.Fatal(err)
	}
	a := newTestAWS(&fakeDDB{})
	own, err := a.rescheduleWrites(b, next, HistoryEntry{
		Action: "rescheduled_by_customer", At: "2026-12-01T10:00:00Z",
		Details: HistoryDetails{From: ptr(DatesOf(b.Trip)), To: ptr(DatesOf(next.Trip)), Reason: strings.Repeat("r", 200)},
	}, "op-budget")
	if err != nil {
		t.Fatal(err)
	}
	all := append(stockItems, own...)
	if len(all) > 100 {
		t.Fatalf("30-SKU reschedule has %d actions, exceeds DynamoDB 100-action limit", len(all))
	}
	// 30*3 + 1 hold + 4 crew date-state actions + 1 booking update + 2 stop deletes + 2 stop puts = 100 actions.
	if len(all) != 100 {
		t.Errorf("30-SKU reschedule actions = %d, want 100", len(all))
	}
	var totalBytes int
	for _, it := range all {
		totalBytes += txItemBytes(it)
	}
	// Even adding worst-case 30 * 100 KiB inventory rows (~3.0 MiB), the transaction stays well under 4 MiB.
	const maxTxBytes = 4 * 1024 * 1024
	if totalBytes >= maxTxBytes || totalBytes+30*100*1024 >= maxTxBytes {
		t.Fatalf("tx bytes = %d (with 30x100KiB inventory = %d), must be < %d", totalBytes, totalBytes+30*100*1024, maxTxBytes)
	}
}

func txItemBytes(it types.TransactWriteItem) int {
	mapBytes := func(m map[string]types.AttributeValue) int {
		var walk func(types.AttributeValue) int
		walk = func(v types.AttributeValue) int {
			switch x := v.(type) {
			case *types.AttributeValueMemberS:
				return len(x.Value)
			case *types.AttributeValueMemberN:
				return len(x.Value) + 2
			case *types.AttributeValueMemberBOOL, *types.AttributeValueMemberNULL:
				return 1
			case *types.AttributeValueMemberM:
				n := 3
				for k, e := range x.Value {
					n += len(k) + walk(e)
				}
				return n
			case *types.AttributeValueMemberL:
				n := 3
				for _, e := range x.Value {
					n += walk(e)
				}
				return n
			}
			return 0
		}
		n := 0
		for k, v := range m {
			n += len(k) + walk(v)
		}
		return n
	}
	switch {
	case it.Put != nil:
		return mapBytes(it.Put.Item)
	case it.Update != nil:
		return mapBytes(it.Update.Key) + mapBytes(it.Update.ExpressionAttributeValues)
	case it.Delete != nil:
		return mapBytes(it.Delete.Key) + mapBytes(it.Delete.ExpressionAttributeValues)
	case it.ConditionCheck != nil:
		return mapBytes(it.ConditionCheck.Key) + mapBytes(it.ConditionCheck.ExpressionAttributeValues)
	}
	return 0
}

// DD15 #18: ambiguous errors retry once with the same ClientRequestToken within 10 minutes, and reconcile by strong
// reads past the window (covering both lost request and lost success response).
func TestAWSRescheduleLostRequestAndLostResponse(t *testing.T) {
	to := TripDates{DropoffDate: "2026-12-12", DropoffWindow: "sat-pm", PickupDate: "2026-12-19", PickupWindow: "sat-am"}
	days := calendar.HeldDays(to.DropoffDate, to.PickupDate, 1)

	t.Run("lost request within 10m retries with same token and succeeds", func(t *testing.T) {
		f, a, id := confirmedAWS(t, "a0000000000000000000000000000021")
		b, _ := a.Get(ctx, id)
		f.txErrs = []error{io.ErrUnexpectedEOF}
		if err := a.Reschedule(ctx, id, Reschedule{From: DatesOf(b.Trip), To: to, Entry: HistoryEntry{Action: "moved"}, Days: days}); err != nil {
			t.Fatalf("Reschedule = %v", err)
		}
		if len(f.txs) != 2 {
			t.Fatalf("txs = %d, want 2", len(f.txs))
		}
		if *f.txs[0].ClientRequestToken != *f.txs[1].ClientRequestToken {
			t.Error("ambiguous retry did not reuse ClientRequestToken")
		}
		if got, _ := a.Get(ctx, id); DatesOf(got.Trip) != to || len(got.History) != 1 {
			t.Errorf("booking = %+v", got)
		}
	})

	t.Run("lost success response within 10m dedupes on same token", func(t *testing.T) {
		f, a, id := confirmedAWS(t, "a0000000000000000000000000000022")
		b, _ := a.Get(ctx, id)
		f.afterTxErrs = []error{io.ErrUnexpectedEOF}
		if err := a.Reschedule(ctx, id, Reschedule{From: DatesOf(b.Trip), To: to, Entry: HistoryEntry{Action: "moved"}, Days: days}); err != nil {
			t.Fatalf("Reschedule = %v", err)
		}
		if len(f.txs) != 2 || *f.txs[0].ClientRequestToken != *f.txs[1].ClientRequestToken {
			t.Fatalf("expected 2 txs with same token, got %d", len(f.txs))
		}
		if got, _ := a.Get(ctx, id); DatesOf(got.Trip) != to || len(got.History) != 1 {
			t.Errorf("history duplicated or trip wrong: %+v", got)
		}
	})

	t.Run("lost success response past 10m reconciles via strong Get without replaying token", func(t *testing.T) {
		f, a, id := confirmedAWS(t, "a0000000000000000000000000000023")
		now := time.Date(2026, 12, 1, 9, 30, 0, 0, time.UTC)
		a.now = func() time.Time { return now }
		b, _ := a.Get(ctx, id)
		f.beforeTx = func(*fakeDDB) { now = now.Add(transactionTokenWindow + time.Second) }
		f.afterTxErrs = []error{io.ErrUnexpectedEOF}
		if err := a.Reschedule(ctx, id, Reschedule{From: DatesOf(b.Trip), To: to, Entry: HistoryEntry{Action: "moved"}, Days: days}); err != nil {
			t.Fatalf("Reschedule = %v, want nil after reconcile", err)
		}
		if len(f.txs) != 1 {
			t.Errorf("txs = %d, want 1 (must not replay expired token)", len(f.txs))
		}
		if got, _ := a.Get(ctx, id); DatesOf(got.Trip) != to || len(got.History) != 1 {
			t.Errorf("booking = %+v", got)
		}
	})

	t.Run("lost request past 10m does not replay token and returns error", func(t *testing.T) {
		f, a, id := confirmedAWS(t, "a0000000000000000000000000000024")
		now := time.Date(2026, 12, 1, 9, 30, 0, 0, time.UTC)
		a.now = func() time.Time { return now }
		b, _ := a.Get(ctx, id)
		f.beforeTx = func(*fakeDDB) { now = now.Add(transactionTokenWindow + time.Second) }
		f.txErrs = []error{io.ErrUnexpectedEOF}
		if err := a.Reschedule(ctx, id, Reschedule{From: DatesOf(b.Trip), To: to, Entry: HistoryEntry{Action: "moved"}, Days: days}); !errors.Is(err, io.ErrUnexpectedEOF) {
			t.Fatalf("Reschedule = %v, want io.ErrUnexpectedEOF", err)
		}
		if len(f.txs) != 1 {
			t.Errorf("txs = %d, want 1 (must not replay expired token)", len(f.txs))
		}
		if got, _ := a.Get(ctx, id); DatesOf(got.Trip) != DatesOf(b.Trip) {
			t.Errorf("booking changed on lost request: %+v", got)
		}
	})
}

func TestAWSRetryIsBoundedToMaxPasses(t *testing.T) {
	fail := func() error { return ccfAt(0, "ConditionalCheckFailed") }
	t.Run("apply", func(t *testing.T) {
		f, a, id := confirmedAWS(t, "a000000000000000000000000000000d")
		f.txErrs = []error{fail(), fail(), fail(), fail()}
		if err := a.Apply(ctx, id, Transition{From: StatusConfirmed, To: StatusCancelled}); err != ErrWriteConflict || len(f.txs) != maxPasses {
			t.Errorf("err = %v after %d transactions", err, len(f.txs))
		}
	})
	t.Run("set status", func(t *testing.T) {
		f, a, id := confirmedAWS(t, "a000000000000000000000000000000e")
		f.txErrs = []error{fail(), fail(), fail(), fail()}
		if err := a.SetStatus(ctx, id, StatusConfirmed, StatusDelivered); err != ErrWriteConflict || len(f.txs) != maxPasses {
			t.Errorf("err = %v after %d transactions", err, len(f.txs))
		}
	})
}

func TestAWSCreateReplaysOnlyWithinHoldExpiry(t *testing.T) {
	for _, tc := range []struct {
		name      string
		committed bool
		expired   bool
		wantSends int
		wantErr   error
	}{
		{name: "lost request retries", wantSends: 2},
		{name: "expired lost request", expired: true, wantSends: 1, wantErr: ErrHoldNotPending},
		{name: "expired lost success", committed: true, expired: true, wantSends: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := &fakeDDB{}
			a := newPlainAWS(f)
			now := a.now()
			a.now = func() time.Time { return now }
			b := sample()
			f.seedHold(b.HoldID, stock.StatusPending, now.Add(time.Minute), b.Trip)
			if tc.committed {
				f.afterTxErrs = []error{io.ErrUnexpectedEOF}
			} else {
				f.txErrs = []error{io.ErrUnexpectedEOF}
			}
			if tc.expired {
				f.beforeTx = func(*fakeDDB) { now = now.Add(time.Minute) }
			}
			id, err := a.Create(ctx, b, "")
			if !errors.Is(err, tc.wantErr) || len(f.txs) != tc.wantSends {
				t.Fatalf("Create returned %v after %d sends", err, len(f.txs))
			}
			if tc.wantErr != nil {
				if _, err := a.HoldOwner(ctx, b.HoldID); !errors.Is(err, ErrNotFound) {
					t.Fatalf("expired hold gained an owner: %v", err)
				}
				return
			}
			for _, tx := range f.txs {
				if tx.ClientRequestToken == nil || *tx.ClientRequestToken != id {
					t.Fatal("claim did not reuse its operation ID")
				}
			}
			got, err := a.Get(ctx, id)
			if err != nil || got.OperationID != id {
				t.Fatalf("committed claim could not be read: %v", err)
			}
		})
	}
}

func TestAWSMarkCardSavedStatusMoved(t *testing.T) {
	f := &fakeDDB{}
	a := newTestAWS(f)
	id := newBooking(t, a, "a000000000000000000000000000000f", func(b *Booking) { b.Status, b.Mode = StatusPendingReview, ModeSetup })
	f.txs = nil
	f.beforeTx = func(f *fakeDDB) { f.items["bookings|"+id]["status"] = str(StatusCancelled) }
	if err := a.MarkCardSaved(ctx, id); err != ErrWrongStatus {
		t.Fatalf("err = %v, want ErrWrongStatus", err)
	}
	got, _ := a.Get(ctx, id)
	if got.CardSaved || got.ManageTokenHash != "" || got.Status != StatusCancelled {
		t.Errorf("booking changed: %+v", got)
	}
	for k := range f.items {
		if strings.HasPrefix(k, "schedule|") {
			t.Errorf("wrote %s", k)
		}
	}
	if len(f.txs) != 1 {
		t.Errorf("transactions = %d", len(f.txs))
	}
}

// getErrStock fails Get like a stock read that times out, leaving BuildReschedule working.
type getErrStock struct {
	*fakeStock
	err error
}

func (s getErrStock) Get(context.Context, string) (stock.Info, error) { return stock.Info{}, s.err }

func rescheduleReq(t *testing.T, a *AWS, id string) Reschedule {
	t.Helper()
	b, err := a.Get(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	to := TripDates{DropoffDate: "2026-12-12", DropoffWindow: "sat-pm", PickupDate: "2026-12-19", PickupWindow: "sat-am"}
	return Reschedule{From: DatesOf(b.Trip), To: to, Entry: HistoryEntry{Action: "moved"}, Days: calendar.HeldDays(to.DropoffDate, to.PickupDate, 1)}
}

func clientAPIErr(code string) error {
	return &smithy.GenericAPIError{Code: code, Message: code, Fault: smithy.FaultClient}
}

// A lost response whose booking read shows nothing applied is still a success when the hold carries the operation id; an
// unreadable hold is an error that keeps the transport failure.
func TestAWSRescheduleReconcileFromHold(t *testing.T) {
	const holdID = "a0000000000000000000000000000031"
	setup := func(t *testing.T) (*AWS, string) {
		f, a, id := confirmedAWS(t, holdID)
		a.randRead = func(b []byte) (int, error) {
			for i := range b {
				b[i] = 0xab
			}
			return len(b), nil
		}
		op, err := newID(a.randRead)
		if err != nil {
			t.Fatal(err)
		}
		f.beforeTx = func(f *fakeDDB) { f.items["holds|"+holdID]["operationId"] = str(op) }
		f.txErrs = []error{io.ErrUnexpectedEOF, io.ErrUnexpectedEOF}
		return a, id
	}
	t.Run("hold has the operation", func(t *testing.T) {
		a, id := setup(t)
		if err := a.Reschedule(ctx, id, rescheduleReq(t, a, id)); err != nil {
			t.Fatalf("Reschedule = %v, want nil", err)
		}
	})
	t.Run("hold read fails", func(t *testing.T) {
		a, id := setup(t)
		boom := errors.New("stock down")
		a.stock = getErrStock{a.stock.(*fakeStock), boom}
		err := a.Reschedule(ctx, id, rescheduleReq(t, a, id))
		if !errors.Is(err, io.ErrUnexpectedEOF) || !errors.Is(err, boom) {
			t.Fatalf("Reschedule = %v, want both errors joined", err)
		}
	})
}

func TestAWSRescheduleSendFailures(t *testing.T) {
	t.Run("no stock", func(t *testing.T) {
		f, a, id := confirmedAWS(t, "a0000000000000000000000000000032")
		r := rescheduleReq(t, a, id)
		a.stock = nil
		if err := a.Reschedule(ctx, id, r); err == nil {
			t.Fatal("Reschedule without stock succeeded")
		}
		if len(f.txs) != 0 {
			t.Errorf("txs = %d, want 0", len(f.txs))
		}
	})
	t.Run("client error is not replayed", func(t *testing.T) {
		f, a, id := confirmedAWS(t, "a0000000000000000000000000000033")
		bad := clientAPIErr("ValidationException")
		f.txErrs = []error{bad}
		if err := a.Reschedule(ctx, id, rescheduleReq(t, a, id)); !errors.Is(err, bad) {
			t.Fatalf("Reschedule = %v, want %v", err, bad)
		}
		if len(f.txs) != 1 {
			t.Errorf("txs = %d, want 1", len(f.txs))
		}
	})
	t.Run("cancelled after the write landed", func(t *testing.T) {
		f, a, id := confirmedAWS(t, "a0000000000000000000000000000034")
		r := rescheduleReq(t, a, id)
		cctx, cancel := context.WithCancel(ctx)
		f.beforeTx = func(*fakeDDB) { cancel() }
		f.afterTxErrs = []error{context.Canceled}
		if err := a.Reschedule(cctx, id, r); err != nil {
			t.Fatalf("Reschedule = %v, want nil after reconcile", err)
		}
		if len(f.txs) != 1 {
			t.Errorf("txs = %d, want 1 (no replay after cancel)", len(f.txs))
		}
		if got, _ := a.Get(ctx, id); DatesOf(got.Trip) != r.To {
			t.Errorf("trip = %+v", got.Trip)
		}
	})
}

// Throttling is replayed with the same token, since the SDK's own retries are off.
func TestAWSThrottleReplaysWithTheSameToken(t *testing.T) {
	for _, code := range []string{"ThrottlingException", "ProvisionedThroughputExceededException", "RequestLimitExceeded"} {
		t.Run("reschedule "+code, func(t *testing.T) {
			f, a, id := confirmedAWS(t, "a0000000000000000000000000000035")
			f.txErrs = []error{clientAPIErr(code)}
			if err := a.Reschedule(ctx, id, rescheduleReq(t, a, id)); err != nil {
				t.Fatalf("Reschedule = %v", err)
			}
			if len(f.txs) != 2 || *f.txs[0].ClientRequestToken != *f.txs[1].ClientRequestToken {
				t.Fatalf("txs = %d, want 2 with one token", len(f.txs))
			}
		})
	}
	t.Run("create", func(t *testing.T) {
		f := &fakeDDB{}
		a := newPlainAWS(f)
		b := sample()
		f.seedHold(b.HoldID, stock.StatusPending, time.Now().Add(time.Hour), b.Trip)
		f.txErrs = []error{clientAPIErr("ThrottlingException")}
		id, err := a.Create(ctx, b, "")
		if err != nil {
			t.Fatal(err)
		}
		if len(f.txs) != 2 || *f.txs[0].ClientRequestToken != id || *f.txs[1].ClientRequestToken != id {
			t.Fatalf("txs = %d, want 2 with the operation id as token", len(f.txs))
		}
	})
	t.Run("bounded", func(t *testing.T) {
		f, a, id := confirmedAWS(t, "a0000000000000000000000000000036")
		for range 10 {
			f.txErrs = append(f.txErrs, clientAPIErr("ThrottlingException"))
		}
		if err := a.Reschedule(ctx, id, rescheduleReq(t, a, id)); err == nil || len(f.txs) != maxReplays+1 {
			t.Fatalf("err = %v after %d sends", err, len(f.txs))
		}
	})
}

// A hold row that vanished fails the move with stock.ErrNotFound and leaves the trip alone, in both stores.
func TestStoreRescheduleMissingHold(t *testing.T) {
	now := time.Date(2026, 12, 1, 9, 30, 0, 0, time.UTC)
	for _, kind := range []string{"memory", "aws"} {
		t.Run(kind, func(t *testing.T) {
			var s Store
			var id string
			if kind == "memory" {
				sm := stock.NewMemoryWithClock(stock.DefaultConfig().Limits, func() time.Time { return now })
				m := NewMemoryWithStock(sm)
				m.SetNow(func() time.Time { return now })
				s = m
				b := sample()
				b.HoldID = "a00000000000000000000000000000ff" // the stock never held it
				id = "b00000000000000000000000000000ff"
				m.put(Booking{}, withIDStatus(b, id, StatusConfirmed))
			} else {
				f, a, aid := confirmedAWS(t, "a0000000000000000000000000000037")
				delete(f.items, "holds|a0000000000000000000000000000037")
				s, id = a, aid
			}
			before, err := s.Get(ctx, id)
			if err != nil {
				t.Fatal(err)
			}
			to := TripDates{DropoffDate: "2026-12-12", DropoffWindow: "sat-pm", PickupDate: "2026-12-19", PickupWindow: "sat-am"}
			err = s.Reschedule(ctx, id, Reschedule{From: DatesOf(before.Trip), To: to, Entry: HistoryEntry{Action: "moved"}, Days: calendar.HeldDays(to.DropoffDate, to.PickupDate, 1)})
			if !errors.Is(err, stock.ErrNotFound) {
				t.Fatalf("Reschedule = %v, want stock.ErrNotFound", err)
			}
			if got, _ := s.Get(ctx, id); got.Trip != before.Trip {
				t.Errorf("trip = %+v, want %+v", got.Trip, before.Trip)
			}
		})
	}
}

func withIDStatus(b Booking, id, status string) Booking {
	b.ID, b.Status = id, status
	return b
}
