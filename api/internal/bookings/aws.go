package bookings

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"strconv"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"
	"github.com/aws/smithy-go"

	"github.com/luke-king-0/Daywagon/api/internal/calendar"
	"github.com/luke-king-0/Daywagon/api/internal/pricing"
	"github.com/luke-king-0/Daywagon/api/internal/stock"
)

// client is the slice of the DynamoDB client we use.
type client interface {
	PutItem(ctx context.Context, in *dynamodb.PutItemInput, optFns ...func(*dynamodb.Options)) (*dynamodb.PutItemOutput, error)
	GetItem(ctx context.Context, in *dynamodb.GetItemInput, optFns ...func(*dynamodb.Options)) (*dynamodb.GetItemOutput, error)
	UpdateItem(ctx context.Context, in *dynamodb.UpdateItemInput, optFns ...func(*dynamodb.Options)) (*dynamodb.UpdateItemOutput, error)
	Query(ctx context.Context, in *dynamodb.QueryInput, optFns ...func(*dynamodb.Options)) (*dynamodb.QueryOutput, error)
	TransactWriteItems(ctx context.Context, in *dynamodb.TransactWriteItemsInput, optFns ...func(*dynamodb.Options)) (*dynamodb.TransactWriteItemsOutput, error)
}

// Stock is the part of the hold store a reschedule composes with: the hold's write set, and a strong read of the hold
// to reconcile after an ambiguous answer. stock.Store satisfies it.
type Stock interface {
	BuildReschedule(ctx context.Context, holdID, bookingID, operationID string, from, to stock.Trip, days []calendar.Date) ([]types.TransactWriteItem, error)
	Get(ctx context.Context, holdID string) (stock.Info, error)
}

// AWS is a Store backed by DynamoDB: one bookings item per booking (key bookingId), the claim on the holds item, stops
// in the schedule table and webhook markers in the webhooks table.
type AWS struct {
	c             client
	table         string
	holdsTable    string
	scheduleTable string
	webhookTable  string
	stock         Stock
	now           func() time.Time
	randRead      func([]byte) (int, error)
	pause         func(context.Context, int) error
}

// NewAWS wraps a DynamoDB client. stk composes the stock writes of a reschedule and may be nil where no reschedule runs.
func NewAWS(c *dynamodb.Client, bookingsTable, holdsTable, scheduleTable, webhooksTable string, stk Stock) *AWS {
	return newAWS(c, bookingsTable, holdsTable, scheduleTable, webhooksTable, stk)
}

func newAWS(c client, bookingsTable, holdsTable, scheduleTable, webhooksTable string, stk Stock) *AWS {
	return &AWS{c: c, table: bookingsTable, holdsTable: holdsTable, scheduleTable: scheduleTable, webhookTable: webhooksTable,
		stock: stk, now: time.Now, randRead: defaultRand, pause: backoff}
}

func backoff(ctx context.Context, i int) error {
	t := time.NewTimer(time.Duration(1<<i) * 5 * time.Millisecond)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

func tripAV(t stock.Trip) types.AttributeValue {
	m := map[string]types.AttributeValue{
		"dropoffDate": str(string(t.DropoffDate)), "dropoffWindow": str(t.DropoffWindow),
		"pickupDate": str(string(t.PickupDate)), "pickupWindow": str(t.PickupWindow), "plan": str(t.Plan),
	}
	if t.PartyDate != "" {
		m["partyDate"] = str(string(t.PartyDate))
	}
	return &types.AttributeValueMemberM{Value: m}
}

func stopKeysAV(keys []StopKey) (types.AttributeValue, error) {
	if keys == nil {
		keys = []StopKey{}
	}
	return toAV(keys)
}

// bookingItem is the item Create puts. Every nested value is a native Map or List.
func bookingItem(id string, b Booking, now time.Time) (map[string]types.AttributeValue, error) {
	empty, _ := stopKeysAV(nil)
	item := map[string]types.AttributeValue{
		"bookingId":    str(id),
		"status":       str(b.Status),
		"mode":         str(b.Mode),
		"holdId":       str(b.HoldID),
		"trip":         tripAV(b.Trip),
		"selfReturn":   &types.AttributeValueMemberBOOL{Value: b.SelfReturn},
		"depositCents": num(b.Quote.DepositCents),
		"createdAt":    str(now.UTC().Format(time.RFC3339)),
		"termsVersion": str(b.TermsVersion),
		"agreedAt":     str(b.AgreedAt),
		"revision":     num(0),
		"stopKeys":     empty,
		"history":      &types.AttributeValueMemberL{Value: []types.AttributeValue{}},
	}
	for k, v := range map[string]string{"submissionId": b.SubmissionID, "fingerprint": b.Fingerprint,
		"checkoutExpiresAt": b.CheckoutExpiresAt, "checkoutBase": b.CheckoutBase, "checkoutReturnKey": b.CheckoutReturnKey} {
		if v != "" {
			item[k] = str(v)
		}
	}
	if ph := HashPhone(b.Contact.Phone); ph != "" {
		item["phoneHash"] = str(ph)
	}

	nested := map[string]any{"addOns": b.AddOns, "contact": b.Contact, "quote": b.Quote}
	if b.Product != "" {
		item["product"] = str(b.Product)
	}
	if b.Product == pricing.Party {
		nested["items"] = b.Items
	}
	if !b.Source.IsZero() {
		nested["source"] = b.Source
	}
	if b.SelfPickup {
		// No doorstep drop-off: store the flag and the handoff snapshot, and no dropoff address.
		item["selfPickup"] = &types.AttributeValueMemberBOOL{Value: true}
		if b.Handoff != nil {
			nested["handoff"] = b.Handoff
		}
	} else {
		nested["dropoff"] = b.Dropoff
	}
	if b.Pickup != nil {
		nested["pickup"] = b.Pickup
	}
	for k, v := range nested {
		av, err := toAV(v)
		if err != nil {
			return nil, err
		}
		item[k] = av
	}
	return item, nil
}

// Create writes the booking and claims the hold in one transaction: the hold's bookingId is set only while the hold is
// pending and unexpired and has no booking (or has the failed predecessor replaces, which a ConditionCheck on the
// predecessor's status backs up in the same transaction).
func (a *AWS) Create(ctx context.Context, b Booking, replaces string) (string, error) {
	hold, err := a.readHold(ctx, b.HoldID)
	if err != nil {
		return "", err
	}
	if len(hold) == 0 {
		return "", ErrHoldNotPending
	}
	if strAttr(hold, "bookingId") != replaces {
		return "", ErrHoldClaimed
	}
	if strAttr(hold, "status") != stock.StatusPending {
		return "", ErrHoldNotPending
	}
	// An older hold has no protected windows. Existing Checkout replays do
	// not claim a new booking, but a fresh claim must use a new hold.
	if b.Trip.DropoffDate.Valid() && b.Trip.DropoffWindow != "" && hold["slotKeys"] == nil {
		return "", ErrHoldNotPending
	}
	expiry := strAttr(hold, "expiresAt")
	deadline, err := time.Parse(time.RFC3339Nano, expiry)
	if err != nil {
		return "", err
	}
	id, err := newID(a.randRead)
	if err != nil {
		return "", err
	}
	item, err := bookingItem(id, b, a.now())
	if err != nil {
		return "", err
	}
	item["operationId"] = str(id)
	cond := "#status = :pending AND expiresAt = :expiry"
	vals := map[string]types.AttributeValue{":pending": str(stock.StatusPending), ":expiry": str(expiry), ":id": str(id)}
	if replaces != "" {
		cond += " AND bookingId = :prev"
		vals[":prev"] = str(replaces)
	} else {
		cond += " AND attribute_not_exists(bookingId)"
	}
	items := []types.TransactWriteItem{
		{Put: &types.Put{TableName: &a.table, Item: item, ConditionExpression: ptr("attribute_not_exists(bookingId)")}},
		{Update: &types.Update{
			TableName: &a.holdsTable, Key: map[string]types.AttributeValue{"holdId": str(b.HoldID)},
			UpdateExpression: ptr("SET bookingId = :id"), ConditionExpression: &cond,
			ExpressionAttributeNames:  map[string]string{"#status": "status"},
			ExpressionAttributeValues: vals,
		}},
	}
	if replaces != "" {
		items = append(items, types.TransactWriteItem{ConditionCheck: &types.ConditionCheck{
			TableName: &a.table, Key: key(replaces), ConditionExpression: ptr("#status = :failed"),
			ExpressionAttributeNames:  map[string]string{"#status": "status"},
			ExpressionAttributeValues: map[string]types.AttributeValue{":failed": str(StatusFailed)},
		}})
	}
	firstBlockCheck := len(items)
	trip := b.Trip
	trip.SelfReturn = b.SelfReturn
	items = append(items, stock.TripOpenChecks(a.scheduleTable, trip)...)
	err = a.sendClaim(ctx, id, deadline, items)
	var tc *types.TransactionCanceledException
	if errors.As(err, &tc) && len(tc.CancellationReasons) >= 2 {
		failed := func(i int) bool {
			c := tc.CancellationReasons[i].Code
			return c != nil && *c == "ConditionalCheckFailed"
		}
		switch {
		case failed(0):
			return "", err
		case replaces != "" && len(tc.CancellationReasons) > 2 && failed(2):
			return "", ErrHoldClaimed
		case failed(1):
			return "", a.whyNotClaimed(ctx, b.HoldID, replaces)
		}
		for i := firstBlockCheck; i < len(tc.CancellationReasons); i++ {
			if failed(i) {
				return "", stock.ErrDateBlocked
			}
		}
	}
	if err != nil {
		return "", err
	}
	return id, nil
}

// sendClaim replays an identical booking claim only before the hold expiry and token expiry.
func (a *AWS) sendClaim(ctx context.Context, id string, deadline time.Time, items []types.TransactWriteItem) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	started := a.now()
	if !started.Before(deadline) {
		return ErrHoldNotPending
	}
	input := &dynamodb.TransactWriteItemsInput{TransactItems: items, ClientRequestToken: &id}
	send := func() error {
		_, err := a.c.TransactWriteItems(ctx, input, func(o *dynamodb.Options) { o.RetryMaxAttempts = 1 })
		return err
	}
	err := send()
	for r, amb := 0, 0; err != nil; r++ {
		rejected := throttled(err) || onlyConflicts(err)
		if r >= maxReplays || (!rejected && (!ambiguous(err) || amb >= 1)) {
			break
		}
		if rejected {
			if a.pause(ctx, r+1) != nil {
				break
			}
		} else {
			amb++
		}
		if ctx.Err() != nil || !a.now().Before(deadline) || !a.now().Before(started.Add(transactionTokenWindow)) {
			break
		}
		err = send()
	}
	if err == nil {
		return nil
	}
	if !ambiguous(err) && !errors.Is(err, context.Canceled) {
		return err
	}
	// The booking can exist only if the same transaction claimed its hold.
	readCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
	defer cancel()
	b, readErr := a.Get(readCtx, id)
	if readErr == nil && b.OperationID == id {
		return nil
	}
	if readErr != nil && !errors.Is(readErr, ErrNotFound) {
		return errors.Join(err, readErr)
	}
	if !a.now().Before(deadline) {
		return ErrHoldNotPending
	}
	return err
}

// whyNotClaimed tells another booking's claim from a hold that is no longer live, after the claim condition failed.
func (a *AWS) whyNotClaimed(ctx context.Context, holdID, replaces string) error {
	hold, err := a.readHold(ctx, holdID)
	if err != nil {
		return err
	}
	if len(hold) > 0 && strAttr(hold, "bookingId") != replaces {
		return ErrHoldClaimed
	}
	return ErrHoldNotPending
}

// HoldOwner reads the bookingId on the hold's row.
func (a *AWS) HoldOwner(ctx context.Context, holdID string) (string, error) {
	hold, err := a.readHold(ctx, holdID)
	if err != nil {
		return "", err
	}
	owner := strAttr(hold, "bookingId")
	if owner == "" {
		return "", ErrNotFound
	}
	return owner, nil
}

func (a *AWS) readHold(ctx context.Context, holdID string) (map[string]types.AttributeValue, error) {
	res, err := a.c.GetItem(ctx, &dynamodb.GetItemInput{
		TableName:      &a.holdsTable,
		Key:            map[string]types.AttributeValue{"holdId": str(holdID)},
		ConsistentRead: ptr(true),
	})
	if err != nil {
		return nil, err
	}
	return res.Item, nil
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

// maxPasses bounds the read-and-write passes of one mutation. A pass fails only when the booking moved under it.
const maxPasses = 3

// mutate is the shared write path for every change that can move the booking's stops. Each pass reads the booking
// strongly, lets edit build the booking update against what it read, then writes that update, the new stop rows and
// the exact deletes of the old-only stop keys in one transaction conditioned on the revision that was read. The
// revision and stopKeys are updated by the same transaction. A condition that failed means the booking moved, so the
// next pass reads again and edit decides again. missing is what an unknown booking returns.
func (a *AWS) mutate(ctx context.Context, id string, missing error, edit func(pass int, b Booking) (Booking, *types.Update, error)) error {
	for pass := 0; ; pass++ {
		b, err := a.Get(ctx, id)
		if errors.Is(err, ErrNotFound) {
			return missing
		}
		if err != nil {
			return err
		}
		next, u, err := edit(pass, b)
		if err != nil || u == nil {
			return err
		}
		if pass == maxPasses {
			return ErrWriteConflict
		}
		items, err := a.withStops(b, next, u)
		if err != nil {
			return err
		}
		if shouldQueueConfirmation(b, next) {
			outbox, err := a.confirmationWrite(next, u)
			if err != nil {
				return err
			}
			items = append(items, outbox)
		}
		err = wrongStatus(a.transact(ctx, items))
		if !errors.Is(err, ErrWrongStatus) && !onlyConflicts(err) {
			return err
		}
	}
}

// withStops adds the revision condition and bump, the new stopKeys, and the stop writes to a booking update. Deletes
// cover exactly the keys the booking stored that the next state no longer occupies, window-only moves included.
func (a *AWS) withStops(b, next Booking, u *types.Update) ([]types.TransactWriteItem, error) {
	sched := ScheduleItems(next)
	sk, err := stopKeysAV(StopKeys(sched))
	if err != nil {
		return nil, err
	}
	expr, removes, _ := strings.Cut(*u.UpdateExpression, " REMOVE ")
	expr += ", stopKeys = :sk, #rev = #rev + :one"
	if clearHandoffReminder(b, next) {
		if removes != "" {
			removes += ", "
		}
		removes += "handoffReminder"
	}
	if removes != "" {
		expr += " REMOVE " + removes
	}
	cond := *u.ConditionExpression + " AND #rev = :rev"
	u.UpdateExpression, u.ConditionExpression = &expr, &cond
	u.ExpressionAttributeNames["#rev"] = "revision"
	u.ExpressionAttributeValues[":sk"] = sk
	u.ExpressionAttributeValues[":one"] = num(1)
	u.ExpressionAttributeValues[":rev"] = num(int64(b.Revision))
	return append([]types.TransactWriteItem{{Update: u}}, StopWrites(a.scheduleTable, b.StopKeys, sched)...), nil
}

// SetStatus updates the status only if the booking currently has status from. When either status can carry schedule
// items, the status update and the stop writes are one transaction conditioned on the booking's revision, so the index
// never disagrees with the status. A booking that reaches a status wanting a manage token gets it in the same update.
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
	return a.mutate(ctx, id, ErrWrongStatus, func(_ int, b Booking) (Booking, *types.Update, error) {
		if b.Status != from {
			return b, nil, ErrWrongStatus
		}
		b.Status = to
		u := a.statusUpdate(id, from, to)
		balanceInit(b, u)
		if err := a.tokenWrites(b, u); err != nil {
			return b, nil, err
		}
		return b, u, nil
	})
}

// tokenWrites makes a manage token for b when its status wants one and it has none, and adds it to the booking update
// u. It adds nothing when no token is due. b carries the new status.
func (a *AWS) tokenWrites(b Booking, u *types.Update) error {
	if b.ManageTokenHash != "" || !WantsToken(b.Status, b.CardSaved) {
		return nil
	}
	token, hash, err := NewManageToken(a.randRead, b.ID)
	if err != nil {
		return err
	}
	addTokenToUpdate(u, token, hash, a.now(), ManageExpiry(b, a.now()))
	if ph := HashPhone(b.Contact.Phone); ph != "" {
		expr := *u.UpdateExpression + ", phoneHash = if_not_exists(phoneHash, :ph)"
		u.UpdateExpression = &expr
		u.ExpressionAttributeValues[":ph"] = str(ph)
	}
	return nil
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

func (a *AWS) transact(ctx context.Context, items []types.TransactWriteItem) error {
	_, err := a.c.TransactWriteItems(ctx, &dynamodb.TransactWriteItemsInput{TransactItems: items})
	return err
}

// Apply is SetStatus plus the history entry, counts and optional payment fields, in one transaction with the stop
// writes. The booking update is item 0, conditional on the status read, the revision and (when t.OnlyIfNoRefund is
// set) attribute_not_exists(refundId), returning ErrWrongStatus or ErrRefundRecorded if a concurrent write moved it.
func (a *AWS) Apply(ctx context.Context, id string, t Transition) error {
	return a.mutate(ctx, id, ErrWrongStatus, func(_ int, b Booking) (Booking, *types.Update, error) {
		if b.Status != t.From {
			return b, nil, ErrWrongStatus
		}
		if err := checkTransition(b, t); err != nil {
			return b, nil, err
		}
		if t.OnlyIfNoRefund && b.DepositRefundID != "" {
			return b, nil, ErrRefundRecorded
		}
		if depositTaken(b, t) {
			return b, nil, ErrDepositRecorded
		}
		b.Status = t.To
		entry, err := toAV(t.Entry)
		if err != nil {
			return b, nil, err
		}
		u := a.statusUpdate(id, t.From, t.To)
		closingMoney := !BalanceChargeable(t.To)
		if t.ExpectedMoneyVersion != nil {
			u.ConditionExpression = ptr(*u.ConditionExpression + moneyVersionGuard(*t.ExpectedMoneyVersion, u.ExpressionAttributeValues))
		} else if closingMoney {
			u.ConditionExpression = ptr(*u.ConditionExpression + moneyVersionGuard(b.MoneyVersion, u.ExpressionAttributeValues))
		}
		if t.ExpectedBalanceIntent != nil {
			cond := *u.ConditionExpression
			if *t.ExpectedBalanceIntent == "" {
				cond += " AND attribute_not_exists(balancePaymentIntentId)"
			} else {
				cond += " AND balancePaymentIntentId = :cancelIntent"
				u.ExpressionAttributeValues[":cancelIntent"] = str(*t.ExpectedBalanceIntent)
			}
			u.ConditionExpression = &cond
		}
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
			av, err := toAV(c.v)
			if err != nil {
				return b, nil, err
			}
			expr += ", " + c.attr + " = " + c.val
			u.ExpressionAttributeValues[c.val] = av
		}
		if t.CountsReturned != nil {
			expr += ", missingItems = :mi"
			u.ExpressionAttributeValues[":mi"] = &types.AttributeValueMemberBOOL{Value: t.MissingItems}
		}
		if t.Payment != nil {
			b.BalanceRefundStatus = cmp.Or(t.Payment.BalanceRefundStatus, b.BalanceRefundStatus)
			b.DepositPaymentIntentID = cmp.Or(t.Payment.DepositPaymentIntentID, b.DepositPaymentIntentID)
			b.DepositPaidAt = cmp.Or(t.Payment.DepositPaidAt, b.DepositPaidAt)
			if t.Payment.BalanceRefundStatus == BalanceRefundOwed {
				expr += ", moneyQueue = :queue, moneyCheckedAt = if_not_exists(moneyCheckedAt, :unchecked)"
				u.ExpressionAttributeValues[":queue"], u.ExpressionAttributeValues[":unchecked"] = str("pending"), str("0")
			}
			pe, pn, pv := paymentSets(*t.Payment)
			if pe != "" {
				expr += ", " + pe
				maps.Copy(u.ExpressionAttributeNames, pn)
				maps.Copy(u.ExpressionAttributeValues, pv)
			}
		}
		if t.To == StatusCancelled && cancelUnpinnedExtras(&b) {
			av, err := toAV(b.Extras)
			if err != nil {
				return b, nil, err
			}
			expr += ", extras = :cancelExtras, moneyVersion = :cancelVersion"
			u.ExpressionAttributeValues[":cancelExtras"] = av
			u.ExpressionAttributeValues[":cancelVersion"] = num(int64(b.MoneyVersion + 1))
		}
		// Paying a pay-now link confirms the booking long after the token was issued at approval: the public manage
		// window (ManagePublicWindow, read from manageIssuedAt) starts again at payment, in the same update.
		if t.From == StatusAwaitingPayment && t.To == StatusConfirmed && b.ManageTokenHash != "" {
			expr += ", manageIssuedAt = :mia2"
			u.ExpressionAttributeValues[":mia2"] = num(a.now().Unix())
		}
		u.UpdateExpression = &expr
		if t.OnlyIfNoRefund {
			cond := *u.ConditionExpression + " AND attribute_not_exists(refundId)"
			u.ConditionExpression = &cond
		}
		if t.OnlyIfNoDeposit {
			// A concurrent write of another intent fails the condition, and the retry then reads it and returns
			// ErrDepositRecorded. The same intent again is allowed, so a repeat delivery still passes.
			cond := *u.ConditionExpression + " AND (attribute_not_exists(depositPaymentIntentId)"
			if t.Payment != nil && t.Payment.DepositPaymentIntentID != "" {
				cond += " OR depositPaymentIntentId = :p_depositPaymentIntentId"
			}
			cond += ")"
			u.ConditionExpression = &cond
		}
		balanceInit(b, u)
		if err := a.tokenWrites(b, u); err != nil {
			return b, nil, err
		}
		if closingMoney && !b.HasPendingMoney() {
			u.UpdateExpression = ptr(*u.UpdateExpression + " REMOVE moneyQueue")
		}
		return b, u, nil
	})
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
	add("refundId", p.DepositRefundID)
	add("refundedAt", p.DepositRefundedAt)
	add("paySessionId", p.PaySessionID)
	add("refundAttempt", p.DepositRefundAttempt)
	add("payLinkAttempt", p.PayLinkAttempt)
	add("payLinkExpiresAt", p.PayLinkExpiresAt)
	add("balanceRefundStatus", p.BalanceRefundStatus)
	if p.CheckoutKeysBurned > 0 {
		parts = append(parts, "#p_keysBurned = :p_keysBurned")
		names["#p_keysBurned"] = "checkoutKeysBurned"
		vals[":p_keysBurned"] = num(int64(p.CheckoutKeysBurned))
	}
	if p.DepositRefundFailed != nil {
		parts = append(parts, "#p_refundFailed = :p_refundFailed")
		names["#p_refundFailed"] = "refundFailed"
		vals[":p_refundFailed"] = &types.AttributeValueMemberBOOL{Value: *p.DepositRefundFailed}
	}
	return strings.Join(parts, ", "), names, vals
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

// SetPayment stores the payment fields on an existing booking.
func (a *AWS) SetPayment(ctx context.Context, id string, p PaymentFields) error {
	expr, names, vals := paymentSets(p)
	if expr == "" {
		return nil
	}
	_, err := a.c.UpdateItem(ctx, &dynamodb.UpdateItemInput{
		TableName:                 &a.table,
		Key:                       key(id),
		UpdateExpression:          ptr("SET " + expr),
		ConditionExpression:       ptr("attribute_exists(bookingId)"),
		ExpressionAttributeNames:  names,
		ExpressionAttributeValues: vals,
	})
	var ccf *types.ConditionalCheckFailedException
	if errors.As(err, &ccf) {
		return ErrNotFound
	}
	return err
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
		ConditionExpression:       ptr("attribute_exists(bookingId)"),
		ExpressionAttributeValues: vals,
	})
	var ccf *types.ConditionalCheckFailedException
	if errors.As(err, &ccf) {
		return ErrNotFound
	}
	return err
}

// MarkCardSaved sets cardSaved on an existing booking and writes its stops in the same transaction, so a pending_review
// booking enters the index exactly when its card is saved. The update is conditional on the status and revision read,
// so a status that moved in between fails the call (the webhook then answers 500 and Stripe retries it).
func (a *AWS) MarkCardSaved(ctx context.Context, id string) error {
	var firstStatus string
	return a.mutate(ctx, id, ErrNotFound, func(pass int, b Booking) (Booking, *types.Update, error) {
		if b.CardSaved {
			return b, nil, nil
		}
		if pass == 0 {
			firstStatus = b.Status
		} else if b.Status != firstStatus {
			return b, nil, ErrWrongStatus // moved since the first read: the retry only covers a revision bump in between
		}
		b.CardSaved = true
		u := &types.Update{
			TableName:                 &a.table,
			Key:                       key(id),
			UpdateExpression:          ptr("SET cardSaved = :t"),
			ConditionExpression:       ptr("attribute_exists(bookingId) AND #s = :cur"),
			ExpressionAttributeNames:  map[string]string{"#s": "status"},
			ExpressionAttributeValues: map[string]types.AttributeValue{":t": &types.AttributeValueMemberBOOL{Value: true}, ":cur": str(b.Status)},
		}
		if err := a.tokenWrites(b, u); err != nil {
			return b, nil, err
		}
		return b, u, nil
	})
}

// MarkEvent writes the event marker with a 30 day deleteAfter, only if it does not exist.
func (a *AWS) MarkEvent(ctx context.Context, eventID string) (bool, error) {
	_, err := a.c.PutItem(ctx, &dynamodb.PutItemInput{
		TableName: &a.webhookTable,
		Item: map[string]types.AttributeValue{
			"eventId":     str(eventID),
			"deleteAfter": num(a.now().Add(eventTTL).Unix()),
		},
		ConditionExpression: ptr("attribute_not_exists(eventId)"),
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
		TableName:      &a.webhookTable,
		Key:            map[string]types.AttributeValue{"eventId": str(eventID)},
		ConsistentRead: ptr(true),
	})
	if err != nil {
		return false, err
	}
	return len(res.Item) > 0, nil
}

// LoadDevIntents reads the dev fake PaymentIntents saved for a booking and their version (payments.IntentStore). It
// returns nil data and version 0 when there are none. The marker lives in the webhooks table beside the event markers
// and expires with them.
func (a *AWS) LoadDevIntents(ctx context.Context, bookingID string) ([]byte, int64, error) {
	res, err := a.c.GetItem(ctx, &dynamodb.GetItemInput{
		TableName:      &a.webhookTable,
		Key:            map[string]types.AttributeValue{"eventId": str(devIntentsKey + bookingID)},
		ConsistentRead: ptr(true),
	})
	if err != nil {
		return nil, 0, err
	}
	var version int64
	if v, ok := res.Item["intentsVersion"].(*types.AttributeValueMemberN); ok {
		version, _ = strconv.ParseInt(v.Value, 10, 64)
	}
	v, _ := res.Item["intents"].(*types.AttributeValueMemberS)
	if v == nil {
		return nil, version, nil
	}
	return []byte(v.Value), version, nil
}

// SaveDevIntents replaces the dev fake PaymentIntents saved for a booking, only if their version is still the one the
// caller loaded (payments.IntentStore), so a concurrent pay and cancel cannot overwrite each other. It returns
// saved=false, writing nothing, when another writer got there first.
func (a *AWS) SaveDevIntents(ctx context.Context, bookingID string, data []byte, version int64) (bool, error) {
	cond := "(attribute_not_exists(eventId) OR attribute_not_exists(intentsVersion))"
	var vals map[string]types.AttributeValue
	if version > 0 {
		cond = "intentsVersion = :v"
		vals = map[string]types.AttributeValue{":v": num(version)}
	}
	_, err := a.c.PutItem(ctx, &dynamodb.PutItemInput{
		TableName: &a.webhookTable,
		Item: map[string]types.AttributeValue{
			"eventId":        str(devIntentsKey + bookingID),
			"intents":        str(string(data)),
			"intentsVersion": num(version + 1),
			"deleteAfter":    num(a.now().Add(eventTTL).Unix()),
		},
		ConditionExpression:       &cond,
		ExpressionAttributeValues: vals,
	})
	var ccf *types.ConditionalCheckFailedException
	if errors.As(err, &ccf) {
		return false, nil
	}
	return err == nil, err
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
	n := func(k string) int64 {
		v, _ := it[k].(*types.AttributeValueMemberN)
		if v == nil {
			return 0
		}
		x, _ := strconv.ParseInt(v.Value, 10, 64)
		return x
	}
	flag := func(k string) bool {
		v, _ := it[k].(*types.AttributeValueMemberBOOL)
		return v != nil && v.Value
	}
	b.Status, b.Mode, b.HoldID = s("status"), s("mode"), s("holdId")
	if b.Status == "" {
		return Booking{}, errors.New("status missing")
	}
	var trip struct {
		PartyDate     calendar.Date `json:"partyDate"`
		DropoffDate   calendar.Date `json:"dropoffDate"`
		DropoffWindow string        `json:"dropoffWindow"`
		PickupDate    calendar.Date `json:"pickupDate"`
		PickupWindow  string        `json:"pickupWindow"`
		Plan          string        `json:"plan"`
	}
	if err := needMap(it, "trip", &trip); err != nil {
		return Booking{}, err
	}
	if !trip.DropoffDate.Valid() || !trip.PickupDate.Valid() || trip.PickupDate < trip.DropoffDate {
		return Booking{}, errors.New("trip: invalid dates")
	}
	b.Trip = stock.Trip{PartyDate: trip.PartyDate, DropoffDate: trip.DropoffDate, DropoffWindow: trip.DropoffWindow, PickupDate: trip.PickupDate, PickupWindow: trip.PickupWindow, Plan: trip.Plan}
	b.SessionID, b.CheckoutURL, b.CreatedAt = s("sessionId"), s("checkoutUrl"), s("createdAt")
	b.TermsVersion, b.AgreedAt = s("termsVersion"), s("agreedAt")
	b.SubmissionID, b.Fingerprint = s("submissionId"), s("fingerprint")
	b.CheckoutExpiresAt, b.CheckoutBase, b.CheckoutReturnKey = s("checkoutExpiresAt"), s("checkoutBase"), s("checkoutReturnKey")
	b.CheckoutKeysBurned = int(n("checkoutKeysBurned"))
	b.CardSaved, b.MissingItems, b.SelfReturn, b.DepositRefundFailed = flag("cardSaved"), flag("missingItems"), flag("selfReturn"), flag("refundFailed")
	b.SelfPickup = flag("selfPickup")
	b.confirmationQueued = flag("confirmationQueued")
	b.Trip.SelfPickup = b.SelfPickup
	b.Trip.SelfReturn = b.SelfReturn
	if av, ok := it["source"]; ok {
		if err := fromAV(av, &b.Source); err != nil {
			return Booking{}, fmt.Errorf("source: %w", err)
		}
	}
	for attr, dst := range map[string]any{"countsOut": &b.CountsOut, "countsReturned": &b.CountsReturned, "handoff": &b.Handoff, "pickup": &b.Pickup} {
		if av, ok := it[attr]; ok {
			if err := fromAV(av, dst); err != nil {
				return Booking{}, fmt.Errorf("%s: %w", attr, err)
			}
		}
	}
	b.StripeCustomerID, b.PaymentMethodID = s("stripeCustomerId"), s("paymentMethodId")
	b.DepositPaymentIntentID, b.DepositPaidAt = s("depositPaymentIntentId"), s("depositPaidAt")
	b.DepositRefundID, b.DepositRefundedAt = s("refundId"), s("refundedAt")
	b.PaySessionID, b.PayLinkAttempt, b.PayLinkExpiresAt = s("paySessionId"), s("payLinkAttempt"), s("payLinkExpiresAt")
	b.DepositRefundAttempt = s("refundAttempt")
	b.HandoffReminder = s("handoffReminder") == "open"
	b.BalanceStatus, b.BalanceAttempts, b.BalanceErrorKind = s("balanceStatus"), int(n("balanceAttempts")), s("balanceErrorKind")
	b.BalanceLastAttemptDate, b.BalanceIntentGeneration = calendar.Date(s("balanceLastAttemptDate")), int(n("balanceIntentGeneration"))
	b.BalanceRefundAttempt = int(n("balanceRefundAttempt"))
	b.BalanceRefundStatus, b.MoneyCheckedAt, b.MoneyVersion = s("balanceRefundStatus"), s("moneyCheckedAt"), int(n("moneyVersion"))
	b.BalancePaymentIntentID, b.BalancePaidAt, b.BalanceRefundID = s("balancePaymentIntentId"), s("balancePaidAt"), s("balanceRefundId")
	if av, ok := it["extras"]; ok {
		if err := fromAV(av, &b.Extras); err != nil {
			return Booking{}, fmt.Errorf("extras: %w", err)
		}
		if len(b.Extras) == 0 {
			b.Extras = nil
		}
	}
	b.ManageTokenHash, b.manageToken = s("manageTokenHash"), s("manageToken")
	if x := n("manageIssuedAt"); x > 0 {
		b.ManageIssuedAt = time.Unix(x, 0)
	}
	if x := n("manageExpiresAt"); x > 0 {
		b.ManageExpiresAt = time.Unix(x, 0)
	}
	b.Revision, b.OperationID = int(n("revision")), s("operationId")
	if av, ok := it["stopKeys"]; ok {
		if err := fromAV(av, &b.StopKeys); err != nil {
			return Booking{}, fmt.Errorf("stopKeys: %w", err)
		}
		if len(b.StopKeys) == 0 {
			b.StopKeys = nil
		}
	}
	if av, ok := it["history"]; ok {
		if err := fromAV(av, &b.History); err != nil {
			return Booking{}, fmt.Errorf("history: %w", err)
		}
		if len(b.History) == 0 {
			b.History = nil
		}
	}
	var addOns pricing.AddOns
	required := map[string]any{"addOns": &addOns, "contact": &b.Contact, "quote": &b.Quote}
	b.Product = s("product")
	if b.Product == pricing.Party {
		required["items"] = &b.Items
	}
	if !b.SelfPickup {
		required["dropoff"] = &b.Dropoff
	}
	for k, dst := range required {
		if err := needMap(it, k, dst); err != nil {
			return Booking{}, err
		}
	}
	b.AddOns = addOns
	return b, nil
}

func key(id string) map[string]types.AttributeValue {
	return map[string]types.AttributeValue{"bookingId": str(id)}
}

func str(s string) types.AttributeValue { return &types.AttributeValueMemberS{Value: s} }
func strAttr(it map[string]types.AttributeValue, k string) string {
	v, _ := it[k].(*types.AttributeValueMemberS)
	if v == nil {
		return ""
	}
	return v.Value
}
func num(n int64) types.AttributeValue {
	return &types.AttributeValueMemberN{Value: strconv.FormatInt(n, 10)}
}
func ptr[T any](v T) *T { return &v }

// transactionTokenWindow is how long an identical retry may reuse a ClientRequestToken: DynamoDB remembers a token for 10
// minutes. Past it the write is reconciled by strong reads instead.
const transactionTokenWindow = 10 * time.Minute

// reschedulePasses bounds the rebuilds of one reschedule after compare-and-swap cancellations.
const reschedulePasses = 6

// Reschedule moves the booking, its hold's stock and its per-window crew slots in ONE transaction: the stock write
// set from BuildReschedule (up to 3n+5 actions: 3n stock, 1 hold, up to 4 service-date counter/block gates), the
// booking update (1), and the stop writes (up to 4), staying within 100 actions at n = 30. One operation id names
// the logical write across rebuilds. A cancellation (a stock version, day state, hold or booking revision moved) rebuilds
// from fresh reads with the same operation id and a new ClientRequestToken. An ambiguous answer retries once with
// the same token while still inside the ten minute window, and is otherwise reconciled by strong reads: the
// operation id, or the target dates, mean it was applied.
func (a *AWS) Reschedule(ctx context.Context, id string, r Reschedule) error {
	if a.stock == nil {
		return errors.New("bookings: no stock store for reschedule")
	}
	op, err := newID(a.randRead)
	if err != nil {
		return err
	}
	for pass := 0; pass < reschedulePasses; pass++ {
		if pass > 0 {
			if err := a.pause(ctx, pass); err != nil {
				return err
			}
		}
		b, err := a.Get(ctx, id)
		if errors.Is(err, ErrNotFound) {
			return ErrWrongStatus
		}
		if err != nil {
			return err
		}
		if b.OperationID == op {
			return nil // an earlier send of this operation landed
		}
		if b.Status != StatusConfirmed && b.Status != StatusAwaitingPayment {
			return ErrWrongStatus
		}
		if DatesOf(b.Trip) != r.From {
			return ErrTripChanged
		}
		next := b
		next.Trip.PartyDate = r.To.PartyDate
		next.Trip.DropoffDate, next.Trip.DropoffWindow = r.To.DropoffDate, r.To.DropoffWindow
		next.Trip.PickupDate, next.Trip.PickupWindow = r.To.PickupDate, r.To.PickupWindow
		stockItems, err := a.stock.BuildReschedule(ctx, b.HoldID, id, op, b.Trip, next.Trip, r.Days)
		if errors.Is(err, stock.ErrConflict) {
			continue // the hold's trip or a version moved while building: read again
		}
		if err != nil {
			return err
		}
		own, err := a.rescheduleWrites(b, next, r.Entry, op)
		if err != nil {
			return err
		}
		done, err := a.send(ctx, id, op, r.To, append(stockItems, own...))
		if err != nil {
			return err
		}
		if done {
			return nil
		}
	}
	return stock.ErrConflict
}

// rescheduleWrites is the booking update and stop writes of a reschedule, conditioned on the status, the exact trip
// that was read and the revision.
func (a *AWS) rescheduleWrites(b, next Booking, entry HistoryEntry, op string) ([]types.TransactWriteItem, error) {
	hist, err := toAV(entry)
	if err != nil {
		return nil, err
	}
	u := &types.Update{
		TableName: &a.table, Key: key(b.ID),
		UpdateExpression:         ptr("SET #trip = :trip, #h = list_append(if_not_exists(#h, :empty), :entry), operationId = :op"),
		ConditionExpression:      ptr("(#s = :confirmed OR #s = :awaiting) AND #trip = :orig"),
		ExpressionAttributeNames: map[string]string{"#s": "status", "#h": "history", "#trip": "trip"},
		ExpressionAttributeValues: map[string]types.AttributeValue{
			":trip": tripAV(next.Trip), ":orig": tripAV(b.Trip), ":op": str(op),
			":confirmed": str(StatusConfirmed), ":awaiting": str(StatusAwaitingPayment),
			":empty": &types.AttributeValueMemberL{Value: []types.AttributeValue{}},
			":entry": &types.AttributeValueMemberL{Value: []types.AttributeValue{hist}},
		},
	}
	if b.ManageTokenHash != "" {
		expr := *u.UpdateExpression + ", manageExpiresAt = :mea"
		u.UpdateExpression = &expr
		u.ExpressionAttributeValues[":mea"] = num(ManageExpiry(next, a.now()).Unix())
	}
	return a.withStops(b, next, u)
}

// send submits the transaction. It returns done=false, err=nil for a CAS cancellation so the caller rebuilds from fresh
// reads, done=true once applied (directly or after reconciling an ambiguous error), and err on failure.
func (a *AWS) send(ctx context.Context, id, op string, target TripDates, items []types.TransactWriteItem) (bool, error) {
	token, err := newID(a.randRead)
	if err != nil {
		return false, err
	}
	started := a.now()
	input := &dynamodb.TransactWriteItemsInput{TransactItems: items, ClientRequestToken: &token}
	for send, amb := 0, 0; ; send++ {
		if send > 0 && (!a.now().Before(started.Add(transactionTokenWindow)) || ctx.Err() != nil) {
			break // the token may no longer dedupe: reconcile instead of replaying it
		}
		// SDK retries would bypass the window check on the next transmission.
		_, err = a.c.TransactWriteItems(ctx, input, func(o *dynamodb.Options) { o.RetryMaxAttempts = 1 })
		if err == nil {
			return true, nil
		}
		if cancelled(err) {
			return false, nil
		}
		switch {
		case errors.Is(err, context.Canceled):
			// The write may have landed before the caller gave up: skip the replay, reconcile below.
		case throttled(err):
			if send >= maxReplays || a.pause(ctx, send+1) != nil {
				return false, err
			}
			continue
		case ambiguous(err):
			if amb++; amb > 1 {
				break
			}
			continue
		default:
			return false, err
		}
		break
	}
	// A transport error may have delivered the write. The strong reads get their own bounded context.
	readCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
	defer cancel()
	b, gerr := a.Get(readCtx, id)
	if gerr != nil {
		return false, errors.Join(err, gerr)
	}
	if b.OperationID == op || DatesOf(b.Trip) == target {
		return true, nil
	}
	h, herr := a.stock.Get(readCtx, b.HoldID)
	if herr != nil && !errors.Is(herr, stock.ErrNotFound) {
		return false, errors.Join(err, herr)
	}
	if herr == nil && h.OperationID == op {
		return true, nil
	}
	return false, err
}

// cancelled is true when a transaction was cancelled only by compare-and-swap conditions or conflicts, which a rebuild
// from fresh reads can clear.
func cancelled(err error) bool {
	var e *types.TransactionCanceledException
	if !errors.As(err, &e) {
		return false
	}
	retry := false
	for _, r := range e.CancellationReasons {
		if r.Code == nil {
			continue
		}
		switch *r.Code {
		case "None":
		case "TransactionConflict", "ConditionalCheckFailed":
			retry = true
		default:
			return false
		}
	}
	return retry
}

// maxReplays bounds same-token replays of one transaction after throttling or an ambiguous answer.
const maxReplays = 3

// throttled is true for a throttling answer: the SDK's own retries are off, and the write was not applied.
func throttled(err error) bool {
	var api smithy.APIError
	if !errors.As(err, &api) {
		return false
	}
	switch api.ErrorCode() {
	case "ThrottlingException", "ProvisionedThroughputExceededException", "RequestLimitExceeded":
		return true
	}
	return false
}

// ambiguous is true when the outcome is unknown: a server fault, an in-progress token, or a transport error.
func ambiguous(err error) bool {
	var api smithy.APIError
	if errors.As(err, &api) {
		return api.ErrorFault() == smithy.FaultServer || api.ErrorCode() == "TransactionInProgressException"
	}
	return !errors.Is(err, context.Canceled)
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
