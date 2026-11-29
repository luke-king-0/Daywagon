package bookings

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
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
				"pk":        str(claimPrefix + b.HoldID),
				"sk":        str(claimSK),
				"bookingId": str(id),
				"ttl":       num(a.now().Add(claimTTL).Unix()),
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
		return Booking{}, fmt.Errorf("bookings: malformed booking: %w", err)
	}
	b.ID = id
	return b, nil
}

// SetStatus updates the status only if the booking currently has status from.
func (a *AWS) SetStatus(ctx context.Context, id, from, to string) error {
	_, err := a.c.UpdateItem(ctx, &dynamodb.UpdateItemInput{
		TableName:                 &a.table,
		Key:                       key(id),
		UpdateExpression:          ptr("SET #s = :to"),
		ConditionExpression:       ptr("#s = :from"),
		ExpressionAttributeNames:  map[string]string{"#s": "status"},
		ExpressionAttributeValues: map[string]types.AttributeValue{":from": str(from), ":to": str(to)},
	})
	var ccf *types.ConditionalCheckFailedException
	if errors.As(err, &ccf) {
		return ErrWrongStatus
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
		ConditionExpression:       ptr("attribute_exists(pk)"),
		ExpressionAttributeValues: vals,
	})
	var ccf *types.ConditionalCheckFailedException
	if errors.As(err, &ccf) {
		return ErrNotFound
	}
	return err
}

// MarkCardSaved sets cardSaved on an existing booking.
func (a *AWS) MarkCardSaved(ctx context.Context, id string) error {
	_, err := a.c.UpdateItem(ctx, &dynamodb.UpdateItemInput{
		TableName:           &a.table,
		Key:                 key(id),
		UpdateExpression:    ptr("SET cardSaved = :t"),
		ConditionExpression: ptr("attribute_exists(pk)"),
		ExpressionAttributeValues: map[string]types.AttributeValue{
			":t": &types.AttributeValueMemberBOOL{Value: true},
		},
	})
	var ccf *types.ConditionalCheckFailedException
	if errors.As(err, &ccf) {
		return ErrNotFound
	}
	return err
}

// MarkEvent writes pk=EVENT#<id>, sk=EVENT with a 30 day ttl, only if it does not exist.
func (a *AWS) MarkEvent(ctx context.Context, eventID string) (bool, error) {
	_, err := a.c.PutItem(ctx, &dynamodb.PutItemInput{
		TableName: &a.table,
		Item: map[string]types.AttributeValue{
			"pk":  str(eventPrefix + eventID),
			"sk":  str(eventSK),
			"ttl": num(a.now().Add(eventTTL).Unix()),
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
