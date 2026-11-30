package bookings

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"strconv"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"

	"github.com/luke-king-0/ReadyBorrow/api/internal/calendar"
)

// The manage token is the customer's private link to their booking: 32 random bytes as base64url without padding
// (43 characters). Only its SHA-256 (hex) is the lookup key, at pk=MANAGE#<hash>, sk=MANAGE. The booking also holds
// the hash (manageTokenHash). The raw token is kept in one more item, pk=BOOKING#<id>, sk=MANAGETOKEN, which only
// ManageToken reads; the public GET /api/bookings/{id} and the admin booking detail use it to show the link.
// The booking id must not become a long-lived cancel or reschedule credential, so the public status endpoint shows
// the link only for ManagePublicWindow after the token is issued (manageIssuedAt, written with the token): the return
// page right after checkout or approval. After that only the owner's admin detail returns it. Both items expire (ttl) 30 days after the pickup date, end of day in New York.
const (
	manageLookupPrefix = "MANAGE#"
	manageLookupSK     = "MANAGE"
	manageTokenSK      = "MANAGETOKEN"
	// ManageTokenLen is the length of a raw token.
	ManageTokenLen = 43
	// manageTTLDays is how long after the pickup date a token works.
	manageTTLDays = 30
	// ManagePublicWindow is how long after issue the public booking status may show the manage link.
	ManagePublicWindow = 2 * time.Hour
)

// NewManageToken makes a token and its hash from the given random source.
func NewManageToken(read func([]byte) (int, error)) (token, hash string, err error) {
	raw := make([]byte, 32)
	if _, err := read(raw); err != nil {
		return "", "", err
	}
	token = base64.RawURLEncoding.EncodeToString(raw)
	return token, HashManageToken(token), nil
}

// HashManageToken is the hex SHA-256 stored in place of the token.
func HashManageToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// ValidManageToken reports whether s has the shape of a token: 43 base64url characters.
func ValidManageToken(s string) bool {
	if len(s) != ManageTokenLen {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', c == '-', c == '_':
		default:
			return false
		}
	}
	return true
}

// WantsToken reports whether a booking in this status (and card state) gets a manage token: confirmed, awaiting
// payment, delivered, or in review with its card saved.
func WantsToken(status string, cardSaved bool) bool {
	switch status {
	case StatusConfirmed, StatusAwaitingPayment, StatusDelivered:
		return true
	case StatusPendingReview:
		return cardSaved
	}
	return false
}

// ManageExpiry is when b's token stops working: the end of the New York day 30 days after the pickup date. A
// booking with no valid pickup date falls back to 60 days from now.
func ManageExpiry(b Booking, now time.Time) time.Time {
	loc := calendar.NewYork()
	if !b.Trip.PickupDate.Valid() {
		return now.AddDate(0, 0, 60)
	}
	d := b.Trip.PickupDate.AddDays(manageTTLDays + 1) // the day after the last day, at its midnight, minus a second
	t, err := time.ParseInLocation("2006-01-02", string(d), loc)
	if err != nil {
		return now.AddDate(0, 0, 60)
	}
	return t.Add(-time.Second)
}

// manageLookupKey and manageTokenKey are the keys of the two token items.
func manageLookupKey(hash string) map[string]types.AttributeValue {
	return map[string]types.AttributeValue{"pk": str(manageLookupPrefix + hash), "sk": str(manageLookupSK)}
}

func manageTokenKey(id string) map[string]types.AttributeValue {
	return map[string]types.AttributeValue{"pk": str(bookingPrefix + id), "sk": str(manageTokenSK)}
}

// tokenPuts are the two token items for booking b, to ride in a transaction. The booking's own hash is set by the
// caller in its update.
func tokenPuts(table string, b Booking, token, hash string, expires, issued time.Time) []types.TransactWriteItem {
	ttl := num(expires.Unix())
	notExists := ptr("attribute_not_exists(pk)")
	lookup := manageLookupKey(hash)
	lookup["recordType"], lookup["bookingId"], lookup["ttl"] = str("manageLookup"), str(b.ID), ttl
	plain := manageTokenKey(b.ID)
	plain["recordType"], plain["bookingId"] = str("manageToken"), str(b.ID)
	plain["token"], plain["ttl"], plain["manageIssuedAt"] = str(token), ttl, num(issued.Unix())
	return []types.TransactWriteItem{
		{Put: &types.Put{TableName: &table, Item: lookup, ConditionExpression: notExists}},
		{Put: &types.Put{TableName: &table, Item: plain, ConditionExpression: notExists}},
	}
}

// addTokenToUpdate adds the hash to a booking update, only when the booking still has none, so two deliveries that
// race cannot both create a token: the loser's transaction is cancelled and it reads again.
func addTokenToUpdate(u *types.Update, hash string) {
	expr := *u.UpdateExpression + ", manageTokenHash = :mth"
	cond := *u.ConditionExpression + " AND attribute_not_exists(manageTokenHash)"
	u.UpdateExpression, u.ConditionExpression = &expr, &cond
	u.ExpressionAttributeValues[":mth"] = str(hash)
}

// ManageToken reads the raw token kept for the booking and when it was issued, or ErrNotFound when it has none (or it
// expired). A backfilled token has the zero issue time (the Unix epoch).
func (a *AWS) ManageToken(ctx context.Context, id string) (string, time.Time, error) {
	res, err := a.c.GetItem(ctx, &dynamodb.GetItemInput{TableName: &a.table, Key: manageTokenKey(id), ConsistentRead: ptr(true)})
	if err != nil {
		return "", time.Time{}, err
	}
	tok, _ := res.Item["token"].(*types.AttributeValueMemberS)
	if tok == nil || tok.Value == "" || ttlPassed(res.Item, a.now()) {
		return "", time.Time{}, ErrNotFound
	}
	var issued int64
	if n, ok := res.Item["manageIssuedAt"].(*types.AttributeValueMemberN); ok {
		issued, _ = strconv.ParseInt(n.Value, 10, 64)
	}
	return tok.Value, time.Unix(issued, 0), nil
}

// LookupManage returns the booking id behind a token hash, or ErrNotFound when unknown or expired. DynamoDB deletes
// expired items lazily, so the ttl is checked here.
func (a *AWS) LookupManage(ctx context.Context, hash string) (string, error) {
	res, err := a.c.GetItem(ctx, &dynamodb.GetItemInput{TableName: &a.table, Key: manageLookupKey(hash), ConsistentRead: ptr(true)})
	if err != nil {
		return "", err
	}
	id, _ := res.Item["bookingId"].(*types.AttributeValueMemberS)
	if id == nil || id.Value == "" || ttlPassed(res.Item, a.now()) {
		return "", ErrNotFound
	}
	return id.Value, nil
}

func ttlPassed(it map[string]types.AttributeValue, now time.Time) bool {
	n, _ := it["ttl"].(*types.AttributeValueMemberN)
	if n == nil {
		return false
	}
	v, err := strconv.ParseInt(n.Value, 10, 64)
	return err == nil && v <= now.Unix()
}
