package bookings

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"strconv"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"

	"github.com/luke-king-0/ReadyBorrow/api/internal/calendar"
	"github.com/luke-king-0/ReadyBorrow/api/internal/pricing"
	"github.com/luke-king-0/ReadyBorrow/api/internal/stock"
)

const (
	bookingPrefix = "BOOKING#"
	bookingSK     = "BOOKING"
	eventPrefix   = "EVENT#"
	eventSK       = "EVENT"
	claimPrefix   = "HOLDBOOKING#"
	claimSK       = "HOLDBOOKING"
)

// client is the slice of the DynamoDB client we use.
type client interface {
	PutItem(ctx context.Context, in *dynamodb.PutItemInput, optFns ...func(*dynamodb.Options)) (*dynamodb.PutItemOutput, error)
	GetItem(ctx context.Context, in *dynamodb.GetItemInput, optFns ...func(*dynamodb.Options)) (*dynamodb.GetItemOutput, error)
	UpdateItem(ctx context.Context, in *dynamodb.UpdateItemInput, optFns ...func(*dynamodb.Options)) (*dynamodb.UpdateItemOutput, error)
	Query(ctx context.Context, in *dynamodb.QueryInput, optFns ...func(*dynamodb.Options)) (*dynamodb.QueryOutput, error)
	TransactWriteItems(ctx context.Context, in *dynamodb.TransactWriteItemsInput, optFns ...func(*dynamodb.Options)) (*dynamodb.TransactWriteItemsOutput, error)
}

// AWS is a Store backed by DynamoDB, one item per booking at pk=BOOKING#<id>, sk=BOOKING.
type AWS struct {
	c        client
	table    string
	now      func() time.Time
	randRead func([]byte) (int, error)
}

// NewAWS wraps a DynamoDB client.
func NewAWS(c *dynamodb.Client, table string) *AWS { return newAWS(c, table) }

func newAWS(c client, table string) *AWS {
	return &AWS{c: c, table: table, now: time.Now, randRead: defaultRand}
}

// Create writes the booking and the hold's claim item (pk=HOLDBOOKING#<holdId>) in one transaction. The claim is
// written only if the hold has none, or its owner is the failed booking replaces. Nested values (contact,
// addresses, quote) are stored as JSON strings.
func (a *AWS) Create(ctx context.Context, b Booking, replaces string) (string, error) {
	id, err := newID(a.randRead)
	if err != nil {
		return "", err
	}
	item := map[string]types.AttributeValue{
		"pk":            str(bookingPrefix + id),
		"sk":            str(bookingSK),
		"recordType":    str("booking"),
		"bookingId":     str(id),
		"status":        str(b.Status),
		"mode":          str(b.Mode),
		"holdId":        str(b.HoldID),
		"dropoffDate":   str(string(b.Trip.DropoffDate)),
		"dropoffWindow": str(b.Trip.DropoffWindow),
		"pickupDate":    str(string(b.Trip.PickupDate)),
		"pickupWindow":  str(b.Trip.PickupWindow),
		"plan":          str(b.Trip.Plan),
		"selfReturn":    &types.AttributeValueMemberBOOL{Value: b.SelfReturn},
		"depositCents":  num(b.Quote.DepositCents),
		"createdAt":     str(a.now().UTC().Format(time.RFC3339)),
		"termsVersion":  str(b.TermsVersion),
		"agreedAt":      str(b.AgreedAt),
	}
	if !b.Source.IsZero() {
		raw, err := json.Marshal(b.Source)
		if err != nil {
			return "", err
		}
		item["source"] = str(string(raw))
	}
	fields := map[string]any{"addOns": b.AddOns, "contact": b.Contact, "quote": b.Quote}
	if b.SelfPickup {
		// No doorstep drop-off: store the flag and the handoff snapshot, and no dropoff address.
		item["selfPickup"] = &types.AttributeValueMemberBOOL{Value: true}
		if b.Handoff != nil {
			fields["handoff"] = b.Handoff
		}
	} else {
		fields["dropoff"] = b.Dropoff
	}
	for k, v := range fields {
		raw, err := json.Marshal(v)
		if err != nil {
			return "", err
		}
		item[k] = str(string(raw))
	}
	if b.Pickup != nil {
		raw, err := json.Marshal(b.Pickup)
		if err != nil {
			return "", err
		}
		item["pickup"] = str(string(raw))
	}
	claimCond := "attribute_not_exists(pk)"
	var claimVals map[string]types.AttributeValue
	if replaces != "" {
		claimCond += " OR bookingId = :prev"
		claimVals = map[string]types.AttributeValue{":prev": str(replaces)}
	}
	_, err = a.c.TransactWriteItems(ctx, &dynamodb.TransactWriteItemsInput{TransactItems: []types.TransactWriteItem{
		{Put: &types.Put{
			TableName:           &a.table,
			Item:                item,
			ConditionExpression: ptr("attribute_not_exists(pk)"),
		}},
		{Put: &types.Put{
			TableName: &a.table,
			Item: map[string]types.AttributeValue{
				"pk":         str(claimPrefix + b.HoldID),
				"sk":         str(claimSK),
				"recordType": str("bookingHoldClaim"),
				"holdId":     str(b.HoldID),
				"bookingId":  str(id),
				"ttl":        num(a.now().Add(claimTTL).Unix()),
			},
			ConditionExpression:       &claimCond,
			ExpressionAttributeValues: claimVals,
		}},
	}})
	var tc *types.TransactionCanceledException
	if errors.As(err, &tc) && len(tc.CancellationReasons) == 2 {
		if c := tc.CancellationReasons[1].Code; c != nil && *c == "ConditionalCheckFailed" {
			return "", ErrHoldClaimed
		}
	}
	if err != nil {
		return "", err
	}
	return id, nil
}

// HoldOwner reads the hold's claim item.
func (a *AWS) HoldOwner(ctx context.Context, holdID string) (string, error) {
	res, err := a.c.GetItem(ctx, &dynamodb.GetItemInput{
		TableName:      &a.table,
		Key:            map[string]types.AttributeValue{"pk": str(claimPrefix + holdID), "sk": str(claimSK)},
		ConsistentRead: ptr(true),
	})
	if err != nil {
		return "", err
	}
	owner, _ := res.Item["bookingId"].(*types.AttributeValueMemberS)
	if owner == nil || owner.Value == "" {
		return "", ErrNotFound
	}
	return owner.Value, nil
}

// Get reads a booking strongly consistently.
func (a *AWS) Get(ctx context.Context, id string) (Booking, error) {
	res, err := a.c.GetItem(ctx, &dynamodb.GetItemInput{TableName: &a.table, Key: key(id), ConsistentRead: ptr(true)})
	if err != nil {
		return Booking{}, err
	}
	if len(res.Item) == 0 {
		return Booking{}, ErrNotFound
	}
	b, err := decode(res.Item)
	if err != nil {
		return Booking{}, fmt.Errorf("bookings: malformed booking %s: %w", id, err)
	}
	b.ID = id
	return b, nil
}

// SetStatus updates the status only if the booking currently has status from. When either status can carry schedule
// items, the status update and the item writes are one TransactWriteItems, so the index never disagrees with the
// status: the booking update (conditional on from) is joined by a Put of each stop's item when the new status is
// indexed, or a Delete of it when not. Puts overwrite, so a repeat is harmless. The stops come from a read first;
// they never change after creation, and the condition on from catches a status that moved in between.
func (a *AWS) SetStatus(ctx context.Context, id, from, to string) error {
	if !scheduleRelevant(from) && !scheduleRelevant(to) {
		u := a.statusUpdate(id, from, to)
		_, err := a.c.UpdateItem(ctx, &dynamodb.UpdateItemInput{
			TableName: u.TableName, Key: u.Key, UpdateExpression: u.UpdateExpression,
			ConditionExpression: u.ConditionExpression, ExpressionAttributeNames: u.ExpressionAttributeNames,
			ExpressionAttributeValues: u.ExpressionAttributeValues,
		})
		return wrongStatus(err)
	}
	// A booking that reaches a status wanting a manage token gets it in this same transaction. If another writer
	// created the token first, the update's condition fails; one more pass reads the booking again and finds it.
	for attempt := 0; ; attempt++ {
		b, err := a.Get(ctx, id)
		if errors.Is(err, ErrNotFound) {
			return ErrWrongStatus
		}
		if err != nil {
			return err
		}
		b.Status = to
		u := a.statusUpdate(id, from, to)
		extra, err := a.tokenWrites(b, u)
		if err != nil {
			return err
		}
		sched := a.scheduleWrites(b)
		pinTrip(u, b)
		items := []types.TransactWriteItem{{Update: u}}
		items = append(items, extra...)
		items = append(items, sched...)
		err = wrongStatus(a.transact(ctx, items))
		if errors.Is(err, ErrWrongStatus) && attempt == 0 {
			continue
		}
		return err
	}
}

// conditionFailedAfterFirst reports whether a cancelled transaction failed a condition on any item after the first
// (the booking update): a token or schedule item changed under it, which one more pass over fresh reads can clear.
func conditionFailedAfterFirst(err error) bool {
	var tc *types.TransactionCanceledException
	if !errors.As(err, &tc) {
		return false
	}
	for i, r := range tc.CancellationReasons {
		if i > 0 && r.Code != nil && *r.Code == "ConditionalCheckFailed" {
			return true
		}
	}
	return false
}

// pinTrip adds the dates the schedule writes were built from to a booking update's condition, so a reschedule that
// moved the dates in between fails the write (ErrWrongStatus) instead of leaving schedule items for the old dates. The
// caller reads again and retries once.
func pinTrip(u *types.Update, b Booking) {
	cond := *u.ConditionExpression + " AND dropoffDate = :xd AND pickupDate = :xp"
	u.ConditionExpression = &cond
	u.ExpressionAttributeValues[":xd"] = str(string(b.Trip.DropoffDate))
	u.ExpressionAttributeValues[":xp"] = str(string(b.Trip.PickupDate))
}

// tokenWrites makes a manage token for b when its status wants one and it has none: the Puts of its two items, and
// the hash added to the booking update u. It returns nothing when no token is due. b carries the new status.
func (a *AWS) tokenWrites(b Booking, u *types.Update) ([]types.TransactWriteItem, error) {
	if b.ManageTokenHash != "" || !WantsToken(b.Status, b.CardSaved) {
		return nil, nil
	}
	token, hash, err := NewManageToken(a.randRead)
	if err != nil {
		return nil, err
	}
	addTokenToUpdate(u, hash)
	return tokenPuts(a.table, b, token, hash, ManageExpiry(b, a.now()), a.now()), nil
}

func (a *AWS) statusUpdate(id, from, to string) *types.Update {
	return &types.Update{
		TableName:                 &a.table,
		Key:                       key(id),
		UpdateExpression:          ptr("SET #s = :to"),
		ConditionExpression:       ptr("#s = :from"),
		ExpressionAttributeNames:  map[string]string{"#s": "status"},
		ExpressionAttributeValues: map[string]types.AttributeValue{":from": str(from), ":to": str(to)},
	}
}

// wrongStatus maps a failed condition on the booking update (item 0 of a transaction, or a plain update) to
// ErrWrongStatus.
func wrongStatus(err error) error {
	var ccf *types.ConditionalCheckFailedException
	if errors.As(err, &ccf) {
		return ErrWrongStatus
	}
	var tc *types.TransactionCanceledException
	if errors.As(err, &tc) && len(tc.CancellationReasons) > 0 {
		if c := tc.CancellationReasons[0].Code; c != nil && *c == "ConditionalCheckFailed" {
			return ErrWrongStatus
		}
	}
	return err
}

func (a *AWS) transact(ctx context.Context, items []types.TransactWriteItem) error {
	_, err := a.c.TransactWriteItems(ctx, &dynamodb.TransactWriteItemsInput{TransactItems: items})
	return err
}

// scheduleWrites is a Put per stop of b when b's status is indexed (with b.Status and b.CardSaved as given), or a
// Delete per stop otherwise. A Delete of an absent item succeeds.
func (a *AWS) scheduleWrites(b Booking) []types.TransactWriteItem {
	indexed := Indexed(b.Status, b.CardSaved)
	var out []types.TransactWriteItem
	for _, st := range Stops(b) {
		if indexed {
			out = append(out, types.TransactWriteItem{Put: &types.Put{TableName: &a.table, Item: scheduleAttrs(st)}})
		} else {
			out = append(out, types.TransactWriteItem{Delete: &types.Delete{TableName: &a.table, Key: scheduleKey(st)}})
		}
	}
	return out
}

func scheduleKey(s ScheduleItem) map[string]types.AttributeValue {
	return map[string]types.AttributeValue{"pk": str(s.PK()), "sk": str(s.SK())}
}

func scheduleAttrs(s ScheduleItem) map[string]types.AttributeValue {
	return map[string]types.AttributeValue{
		"pk": str(s.PK()), "sk": str(s.SK()), "recordType": str("scheduleStop"),
		// date is the legacy attribute the reader (Schedule) uses and serviceDate is its readable copy; windowId and
		// serviceWindowId likewise. Neither legacy name is removed or renamed.
		"date": str(string(s.Date)), "serviceDate": str(string(s.Date)), "leg": str(s.Leg), "kind": str(s.Kind),
		"windowId": str(s.WindowID), "serviceWindowId": str(s.WindowID), "status": str(s.Status), "bookingId": str(s.BookingID),
	}
}

// ScheduleAttrs is the stored shape of a schedule item, shared with the backfill command.
func ScheduleAttrs(s ScheduleItem) map[string]types.AttributeValue { return scheduleAttrs(s) }

// Schedule queries each month partition the range touches for the items dated from..to. sk starts with the date, so
// BETWEEN from and to plus "~" (above every character that follows the date) takes whole days. It uses a strongly
// consistent read and follows pagination.
func (a *AWS) Schedule(ctx context.Context, from, to calendar.Date) ([]ScheduleItem, error) {
	if !from.Valid() || !to.Valid() || to < from {
		return nil, nil
	}
	var out []ScheduleItem
	seen := map[string]bool{}
	for d := from; d <= to; d = d.AddDays(1) {
		pk := SchedulePK(d)
		if seen[pk] {
			continue
		}
		seen[pk] = true
		var start map[string]types.AttributeValue
		for {
			res, err := a.c.Query(ctx, &dynamodb.QueryInput{
				TableName:              &a.table,
				KeyConditionExpression: ptr("pk = :pk AND sk BETWEEN :lo AND :hi"),
				ExpressionAttributeValues: map[string]types.AttributeValue{
					":pk": str(pk), ":lo": str(string(from)), ":hi": str(string(to) + "~"),
				},
				ConsistentRead:    ptr(true),
				ExclusiveStartKey: start,
			})
			if err != nil {
				return nil, err
			}
			for _, it := range res.Items {
				if si, ok := decodeSchedule(it); ok {
					out = append(out, si)
				}
			}
			if len(res.LastEvaluatedKey) == 0 {
				break
			}
			start = res.LastEvaluatedKey
		}
	}
	return out, nil
}

func decodeSchedule(it map[string]types.AttributeValue) (ScheduleItem, bool) {
	s := func(k string) string {
		v, _ := it[k].(*types.AttributeValueMemberS)
		if v == nil {
			return ""
		}
		return v.Value
	}
	si := ScheduleItem{
		Date: calendar.Date(s("date")), Leg: s("leg"), Kind: s("kind"), WindowID: s("windowId"),
		Status: s("status"), BookingID: s("bookingId"),
	}
	return si, si.Date.Valid() && si.BookingID != "" && si.Kind != ""
}

// Apply is SetStatus plus the history entry, counts and optional payment fields, in one transaction with the schedule
// writes. The booking update is item 0 and conditional on the status read (plus attribute_not_exists(refundId) when
// t.OnlyIfNoRefund is set), returning ErrWrongStatus or ErrRefundRecorded if a concurrent write moved it in between.
func (a *AWS) Apply(ctx context.Context, id string, t Transition) error {
	for attempt := 0; ; attempt++ {
		retry, err := a.applyOnce(ctx, id, t)
		if retry && attempt == 0 {
			continue
		}
		return err
	}
}

// applyOnce is one read-and-write pass of Apply. retry is true when a transaction that carried a new manage token
// failed its status condition, which a concurrent token creation can cause, so a second pass should read again.
func (a *AWS) applyOnce(ctx context.Context, id string, t Transition) (retry bool, err error) {
	b, err := a.Get(ctx, id)
	if errors.Is(err, ErrNotFound) {
		return false, ErrWrongStatus
	}
	if err != nil {
		return false, err
	}
	if b.Status != t.From {
		return false, ErrWrongStatus
	}
	b.Status = t.To
	entry, err := encodeHistory(t.Entry)
	if err != nil {
		return false, err
	}
	u := a.statusUpdate(id, t.From, t.To)
	expr := "SET #s = :to, #h = list_append(if_not_exists(#h, :empty), :entry)"
	u.ExpressionAttributeNames["#h"] = "history"
	u.ExpressionAttributeValues[":empty"] = &types.AttributeValueMemberL{Value: []types.AttributeValue{}}
	u.ExpressionAttributeValues[":entry"] = &types.AttributeValueMemberL{Value: []types.AttributeValue{entry}}
	for _, c := range []struct {
		attr, val string
		v         *Counts
	}{{"countsOut", ":co", t.CountsOut}, {"countsReturned", ":cr", t.CountsReturned}} {
		if c.v == nil {
			continue
		}
		raw, err := json.Marshal(c.v)
		if err != nil {
			return false, err
		}
		expr += ", " + c.attr + " = " + c.val
		u.ExpressionAttributeValues[c.val] = str(string(raw))
	}
	if t.CountsReturned != nil {
		expr += ", missingItems = :mi"
		u.ExpressionAttributeValues[":mi"] = &types.AttributeValueMemberBOOL{Value: t.MissingItems}
	}
	if t.Payment != nil {
		pe, pn, pv := paymentSets(*t.Payment)
		if pe != "" {
			expr += ", " + pe
			maps.Copy(u.ExpressionAttributeNames, pn)
			maps.Copy(u.ExpressionAttributeValues, pv)
		}
	}
	u.UpdateExpression = &expr
	if t.OnlyIfNoRefund {
		if b.RefundID != "" {
			return false, ErrRefundRecorded
		}
		cond := *u.ConditionExpression + " AND attribute_not_exists(refundId)"
		u.ConditionExpression = &cond
	}
	extra, err := a.tokenWrites(b, u)
	if err != nil {
		return false, err
	}
	sched := a.scheduleWrites(b)
	pinTrip(u, b)
	items := []types.TransactWriteItem{{Update: u}}
	items = append(items, extra...)
	items = append(items, sched...)
	// Paying a pay-now link confirms the booking long after the token was issued at approval: the public manage window
	// (ManagePublicWindow, read from manageIssuedAt) starts again at payment, in the same transaction. An item that is
	// gone is skipped, and one that vanishes before the write fails its condition and the second pass skips it.
	refreshed := false
	if t.From == StatusAwaitingPayment && t.To == StatusConfirmed && b.ManageTokenHash != "" {
		res, err := a.c.GetItem(ctx, &dynamodb.GetItemInput{TableName: &a.table, Key: manageTokenKey(id), ConsistentRead: ptr(true)})
		if err != nil {
			return false, err
		}
		if len(res.Item) > 0 {
			refreshed = true
			items = append(items, types.TransactWriteItem{Update: &types.Update{
				TableName: &a.table, Key: manageTokenKey(id), UpdateExpression: ptr("SET manageIssuedAt = :mia"),
				ConditionExpression:       ptr("attribute_exists(pk)"),
				ExpressionAttributeValues: map[string]types.AttributeValue{":mia": num(a.now().Unix())},
			}})
		}
	}
	err = wrongStatus(a.transact(ctx, items))
	if t.OnlyIfNoRefund && errors.Is(err, ErrWrongStatus) {
		// The status was read a moment ago, so the likelier cause is a refund recorded in between.
		return false, ErrRefundRecorded
	}
	return errors.Is(err, ErrWrongStatus) || (refreshed && conditionFailedAfterFirst(err)), err
}

// paymentSets builds the SET clauses (without the SET keyword) for the payment fields that are set.
func paymentSets(p PaymentFields) (expr string, names map[string]string, vals map[string]types.AttributeValue) {
	names, vals = map[string]string{}, map[string]types.AttributeValue{}
	var parts []string
	add := func(attr, v string) {
		if v == "" {
			return
		}
		parts = append(parts, "#p_"+attr+" = :p_"+attr)
		names["#p_"+attr] = attr
		vals[":p_"+attr] = str(v)
	}
	add("stripeCustomerId", p.StripeCustomerID)
	add("paymentMethodId", p.PaymentMethodID)
	add("depositPaymentIntentId", p.DepositPaymentIntentID)
	add("depositPaidAt", p.DepositPaidAt)
	add("checkoutUrl", p.CheckoutURL)
	add("refundId", p.RefundID)
	add("refundedAt", p.RefundedAt)
	add("paySessionId", p.PaySessionID)
	add("refundAttempt", p.RefundAttempt)
	add("payLinkAttempt", p.PayLinkAttempt)
	add("payLinkExpiresAt", p.PayLinkExpiresAt)
	if p.RefundFailed != nil {
		parts = append(parts, "#p_refundFailed = :p_refundFailed")
		names["#p_refundFailed"] = "refundFailed"
		vals[":p_refundFailed"] = &types.AttributeValueMemberBOOL{Value: *p.RefundFailed}
	}
	return strings.Join(parts, ", "), names, vals
}

// SetPayment stores the payment fields on an existing booking.
func (a *AWS) SetPayment(ctx context.Context, id string, p PaymentFields) error {
	expr, names, vals := paymentSets(p)
	if expr == "" {
		return nil
	}
	names["#pk"] = "pk"
	_, err := a.c.UpdateItem(ctx, &dynamodb.UpdateItemInput{
		TableName:                 &a.table,
		Key:                       key(id),
		UpdateExpression:          ptr("SET " + expr),
		ConditionExpression:       ptr("attribute_exists(#pk)"),
		ExpressionAttributeNames:  names,
		ExpressionAttributeValues: vals,
	})
	var ccf *types.ConditionalCheckFailedException
	if errors.As(err, &ccf) {
		return ErrNotFound
	}
	return err
}

func encodeHistory(e HistoryEntry) (types.AttributeValue, error) {
	raw, err := json.Marshal(e.Details)
	if err != nil {
		return nil, err
	}
	return &types.AttributeValueMemberM{Value: map[string]types.AttributeValue{
		"action": str(e.Action), "at": str(e.At), "details": str(string(raw)),
	}}, nil
}

func decodeHistory(av types.AttributeValue) ([]HistoryEntry, error) {
	l, ok := av.(*types.AttributeValueMemberL)
	if !ok {
		return nil, nil
	}
	var out []HistoryEntry
	for i, v := range l.Value {
		m, ok := v.(*types.AttributeValueMemberM)
		if !ok {
			return nil, fmt.Errorf("history[%d]: not a map", i)
		}
		s := func(k string) string {
			x, _ := m.Value[k].(*types.AttributeValueMemberS)
			if x == nil {
				return ""
			}
			return x.Value
		}
		e := HistoryEntry{Action: s("action"), At: s("at")}
		if raw := s("details"); raw != "" {
			if err := json.Unmarshal([]byte(raw), &e.Details); err != nil {
				return nil, fmt.Errorf("history[%d]: details: %w", i, err)
			}
		}
		out = append(out, e)
	}
	return out, nil
}

// SetSession stores the Checkout session id, and the Checkout URL when given, on an existing booking.
func (a *AWS) SetSession(ctx context.Context, id, sessionID, checkoutURL string) error {
	expr := "SET sessionId = :s"
	vals := map[string]types.AttributeValue{":s": str(sessionID)}
	if checkoutURL != "" {
		expr += ", checkoutUrl = :u"
		vals[":u"] = str(checkoutURL)
	}
	_, err := a.c.UpdateItem(ctx, &dynamodb.UpdateItemInput{
		TableName:                 &a.table,
		Key:                       key(id),
		UpdateExpression:          &expr,
		ConditionExpression:       ptr("attribute_exists(pk)"),
		ExpressionAttributeValues: vals,
	})
	var ccf *types.ConditionalCheckFailedException
	if errors.As(err, &ccf) {
		return ErrNotFound
	}
	return err
}

// MarkCardSaved sets cardSaved on an existing booking and writes its schedule items in the same transaction, so a
// pending_review booking enters the index exactly when its card is saved. The update is conditional on the status
// read, so a status that moved in between fails the call (the webhook then answers 500 and Stripe retries it).
func (a *AWS) MarkCardSaved(ctx context.Context, id string) error {
	var firstStatus string
	for attempt := 0; ; attempt++ {
		b, err := a.Get(ctx, id)
		if err != nil {
			return err
		}
		if attempt == 0 {
			firstStatus = b.Status
		} else if b.Status != firstStatus {
			return ErrWrongStatus // moved since the first read: the retry only covers a token made in between
		}
		b.CardSaved = true
		u := &types.Update{
			TableName:                 &a.table,
			Key:                       key(id),
			UpdateExpression:          ptr("SET cardSaved = :t"),
			ConditionExpression:       ptr("attribute_exists(pk) AND #s = :cur"),
			ExpressionAttributeNames:  map[string]string{"#s": "status"},
			ExpressionAttributeValues: map[string]types.AttributeValue{":t": &types.AttributeValueMemberBOOL{Value: true}, ":cur": str(b.Status)},
		}
		extra, err := a.tokenWrites(b, u)
		if err != nil {
			return err
		}
		items := []types.TransactWriteItem{{Update: u}}
		items = append(items, extra...)
		for _, w := range a.scheduleWrites(b) {
			if w.Put != nil { // never delete here: only an indexed status is written
				items = append(items, w)
			}
		}
		err = wrongStatus(a.transact(ctx, items))
		if errors.Is(err, ErrWrongStatus) && len(extra) > 0 && attempt == 0 {
			continue
		}
		return err
	}
}

// MarkEvent writes pk=EVENT#<id>, sk=EVENT with a 30 day ttl, only if it does not exist.
func (a *AWS) MarkEvent(ctx context.Context, eventID string) (bool, error) {
	_, err := a.c.PutItem(ctx, &dynamodb.PutItemInput{
		TableName: &a.table,
		Item: map[string]types.AttributeValue{
			"pk":         str(eventPrefix + eventID),
			"sk":         str(eventSK),
			"recordType": str("webhookEvent"),
			"ttl":        num(a.now().Add(eventTTL).Unix()),
		},
		ConditionExpression: ptr("attribute_not_exists(pk)"),
	})
	var ccf *types.ConditionalCheckFailedException
	if errors.As(err, &ccf) {
		return false, nil
	}
	return err == nil, err
}

// HasEvent reads the event marker.
func (a *AWS) HasEvent(ctx context.Context, eventID string) (bool, error) {
	res, err := a.c.GetItem(ctx, &dynamodb.GetItemInput{
		TableName:      &a.table,
		Key:            map[string]types.AttributeValue{"pk": str(eventPrefix + eventID), "sk": str(eventSK)},
		ConsistentRead: ptr(true),
	})
	if err != nil {
		return false, err
	}
	return len(res.Item) > 0, nil
}

func decode(it map[string]types.AttributeValue) (Booking, error) {
	var b Booking
	s := func(k string) string {
		v, _ := it[k].(*types.AttributeValueMemberS)
		if v == nil {
			return ""
		}
		return v.Value
	}
	b.Status, b.Mode, b.HoldID = s("status"), s("mode"), s("holdId")
	b.Trip = stock.Trip{
		DropoffDate:   calendar.Date(s("dropoffDate")),
		DropoffWindow: s("dropoffWindow"),
		PickupDate:    calendar.Date(s("pickupDate")),
		PickupWindow:  s("pickupWindow"),
		Plan:          s("plan"),
	}
	b.SessionID, b.CheckoutURL, b.CreatedAt = s("sessionId"), s("checkoutUrl"), s("createdAt")
	b.TermsVersion, b.AgreedAt = s("termsVersion"), s("agreedAt")
	if raw := s("source"); raw != "" {
		if err := json.Unmarshal([]byte(raw), &b.Source); err != nil {
			return Booking{}, fmt.Errorf("source: %w", err)
		}
	}
	if v, ok := it["cardSaved"].(*types.AttributeValueMemberBOOL); ok {
		b.CardSaved = v.Value
	}
	for k, dst := range map[string]**Counts{"countsOut": &b.CountsOut, "countsReturned": &b.CountsReturned} {
		if raw := s(k); raw != "" {
			*dst = &Counts{}
			if err := json.Unmarshal([]byte(raw), *dst); err != nil {
				return Booking{}, fmt.Errorf("%s: %w", k, err)
			}
		}
	}
	if v, ok := it["missingItems"].(*types.AttributeValueMemberBOOL); ok {
		b.MissingItems = v.Value
	}
	b.StripeCustomerID, b.PaymentMethodID = s("stripeCustomerId"), s("paymentMethodId")
	b.DepositPaymentIntentID, b.DepositPaidAt = s("depositPaymentIntentId"), s("depositPaidAt")
	b.RefundID, b.RefundedAt = s("refundId"), s("refundedAt")
	b.PaySessionID, b.PayLinkAttempt, b.PayLinkExpiresAt = s("paySessionId"), s("payLinkAttempt"), s("payLinkExpiresAt")
	b.RefundAttempt = s("refundAttempt")
	b.ManageTokenHash = s("manageTokenHash")
	if v, ok := it["refundFailed"].(*types.AttributeValueMemberBOOL); ok {
		b.RefundFailed = v.Value
	}
	hist, err := decodeHistory(it["history"])
	if err != nil {
		return Booking{}, err
	}
	b.History = hist
	if v, ok := it["selfReturn"].(*types.AttributeValueMemberBOOL); ok {
		b.SelfReturn = v.Value
	}
	if b.Status == "" {
		return Booking{}, errors.New("status missing")
	}
	if v, ok := it["selfPickup"].(*types.AttributeValueMemberBOOL); ok {
		b.SelfPickup = v.Value
		b.Trip.SelfPickup = v.Value
	}
	var addOns pricing.AddOns
	required := map[string]any{"addOns": &addOns, "contact": &b.Contact, "quote": &b.Quote}
	if !b.SelfPickup {
		required["dropoff"] = &b.Dropoff
	}
	for k, dst := range required {
		if err := json.Unmarshal([]byte(s(k)), dst); err != nil {
			return Booking{}, fmt.Errorf("%s: %w", k, err)
		}
	}
	if raw := s("handoff"); raw != "" {
		b.Handoff = &Handoff{}
		if err := json.Unmarshal([]byte(raw), b.Handoff); err != nil {
			return Booking{}, fmt.Errorf("handoff: %w", err)
		}
	}
	b.AddOns = addOns
	if raw := s("pickup"); raw != "" {
		b.Pickup = &Address{}
		if err := json.Unmarshal([]byte(raw), b.Pickup); err != nil {
			return Booking{}, fmt.Errorf("pickup: %w", err)
		}
	}
	return b, nil
}

func key(id string) map[string]types.AttributeValue {
	return map[string]types.AttributeValue{"pk": str(bookingPrefix + id), "sk": str(bookingSK)}
}

func str(s string) types.AttributeValue { return &types.AttributeValueMemberS{Value: s} }
func num(n int64) types.AttributeValue {
	return &types.AttributeValueMemberN{Value: strconv.FormatInt(n, 10)}
}
func ptr[T any](v T) *T { return &v }

// Reschedule moves the booking's dates in one transaction. Item 0 is the booking update, conditioned on the status
// and on the dates and windows read, so two reschedules that race cannot both apply. Then come a Delete for each old
// schedule item the new stops do not reuse (a Put and a Delete of one key cannot share a transaction), a Put for each
// new stop, and an Update of each manage token item's ttl (conditioned on the item existing, so a missing one is not
// created as a stub). At most 7 items.
func (a *AWS) Reschedule(ctx context.Context, id string, r Reschedule) error {
	// A token item that vanished between its read and the write fails its condition at an index after the first. One
	// more pass reads again and leaves it out.
	err := a.rescheduleOnce(ctx, id, r)
	if errors.Is(err, errTokenItemMoved) {
		err = a.rescheduleOnce(ctx, id, r)
		if errors.Is(err, errTokenItemMoved) {
			return errors.New("bookings: manage token items kept changing during a reschedule")
		}
	}
	return err
}

// errTokenItemMoved means a token item's attribute_exists condition failed: the item went away after it was read.
var errTokenItemMoved = errors.New("manage token item changed")

func (a *AWS) rescheduleOnce(ctx context.Context, id string, r Reschedule) error {
	b, err := a.Get(ctx, id)
	if errors.Is(err, ErrNotFound) {
		return ErrWrongStatus
	}
	if err != nil {
		return err
	}
	if b.Status != StatusConfirmed && b.Status != StatusAwaitingPayment {
		return ErrWrongStatus
	}
	if DatesOf(b.Trip) != r.From {
		return ErrTripChanged
	}
	entry, err := encodeHistory(r.Entry)
	if err != nil {
		return err
	}
	old := Stops(b)
	b.Trip.DropoffDate, b.Trip.DropoffWindow = r.To.DropoffDate, r.To.DropoffWindow
	b.Trip.PickupDate, b.Trip.PickupWindow = r.To.PickupDate, r.To.PickupWindow
	update := &types.Update{
		TableName: &a.table, Key: key(id),
		UpdateExpression:         ptr("SET dropoffDate = :nd, dropoffWindow = :nw, pickupDate = :np, pickupWindow = :npw, #h = list_append(if_not_exists(#h, :empty), :entry)"),
		ConditionExpression:      ptr("(#s = :confirmed OR #s = :awaiting) AND dropoffDate = :od AND dropoffWindow = :ow AND pickupDate = :op AND pickupWindow = :opw"),
		ExpressionAttributeNames: map[string]string{"#s": "status", "#h": "history"},
		ExpressionAttributeValues: map[string]types.AttributeValue{
			":nd": str(string(r.To.DropoffDate)), ":nw": str(r.To.DropoffWindow), ":np": str(string(r.To.PickupDate)), ":npw": str(r.To.PickupWindow),
			":od": str(string(r.From.DropoffDate)), ":ow": str(r.From.DropoffWindow), ":op": str(string(r.From.PickupDate)), ":opw": str(r.From.PickupWindow),
			":confirmed": str(StatusConfirmed), ":awaiting": str(StatusAwaitingPayment),
			":empty": &types.AttributeValueMemberL{Value: []types.AttributeValue{}},
			":entry": &types.AttributeValueMemberL{Value: []types.AttributeValue{entry}},
		},
	}
	items := []types.TransactWriteItem{{Update: update}}
	fresh := map[string]bool{}
	next := Stops(b)
	for _, st := range next {
		fresh[st.PK()+"|"+st.SK()] = true
	}
	for _, st := range old {
		if !fresh[st.PK()+"|"+st.SK()] {
			items = append(items, types.TransactWriteItem{Delete: &types.Delete{TableName: &a.table, Key: scheduleKey(st)}})
		}
	}
	for _, st := range next {
		items = append(items, types.TransactWriteItem{Put: &types.Put{TableName: &a.table, Item: scheduleAttrs(st)}})
	}
	// The token items' expiry follows the new pickup date. An item that is gone (expired and swept, or never written for
	// an old booking) is skipped, so it can never block the move. Each update requires its item to exist, so a stub is
	// never created; one that vanishes after the read fails that condition and Reschedule reads again once.
	if b.ManageTokenHash != "" {
		ttl := num(ManageExpiry(b, a.now()).Unix())
		for _, k := range []map[string]types.AttributeValue{manageLookupKey(b.ManageTokenHash), manageTokenKey(id)} {
			res, err := a.c.GetItem(ctx, &dynamodb.GetItemInput{TableName: &a.table, Key: k, ConsistentRead: ptr(true)})
			if err != nil {
				return err
			}
			if len(res.Item) == 0 {
				continue
			}
			items = append(items, types.TransactWriteItem{Update: &types.Update{
				TableName: &a.table, Key: k, UpdateExpression: ptr("SET #ttl = :ttl"),
				ConditionExpression:       ptr("attribute_exists(pk)"),
				ExpressionAttributeNames:  map[string]string{"#ttl": "ttl"},
				ExpressionAttributeValues: map[string]types.AttributeValue{":ttl": ttl},
			}})
		}
	}
	for attempt := 0; ; attempt++ {
		err = a.transact(ctx, items)
		if err == nil || attempt == 2 || !onlyConflicts(err) {
			break
		}
	}
	if conditionFailedAfterFirst(err) {
		return errTokenItemMoved
	}
	err = wrongStatus(err)
	if errors.Is(err, ErrWrongStatus) {
		// The booking was read a moment ago, so say which condition moved: its status, or its dates.
		cur, gerr := a.Get(ctx, id)
		if gerr == nil && (cur.Status == StatusConfirmed || cur.Status == StatusAwaitingPayment) {
			return ErrTripChanged
		}
	}
	return err
}

// onlyConflicts is true when a cancelled transaction has no failed condition, only TransactionConflict reasons (another
// transaction touching the same items), which a retry can clear.
func onlyConflicts(err error) bool {
	var tc *types.TransactionCanceledException
	if !errors.As(err, &tc) {
		return false
	}
	found := false
	for _, r := range tc.CancellationReasons {
		switch {
		case r.Code == nil || *r.Code == "None":
		case *r.Code == "TransactionConflict":
			found = true
		default:
			return false
		}
	}
	return found
}
