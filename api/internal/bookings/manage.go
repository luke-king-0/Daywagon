package bookings

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"

	"github.com/luke-king-0/ReadyBorrow/api/internal/calendar"
)

// The manage token is the customer's private link to their booking: "<bookingId>.<secret>", where the secret is 32
// random bytes as base64url without padding (43 characters). The id lets the handler read the booking strongly and
// compare the token's SHA-256 (hex, manageTokenHash) in constant time, so no lookup index exists. The booking row also
// keeps the raw token (manageToken), which only ManageToken reads: the public GET /api/bookings/{id} and the admin
// booking detail show the link from it. The booking id must not become a long-lived cancel or reschedule credential,
// so the public status endpoint shows the link only for ManagePublicWindow after issue (manageIssuedAt): the return
// page right after checkout or approval. After that only the owner's admin detail returns it. The token stops
// working at manageExpiresAt, 30 days after the pickup date, end of day in New York.
const (
	// ManageSecretLen is the length of the random part of a token.
	ManageSecretLen = 43
	// ManageTokenLen is the length of a whole token: a 32-character booking id, a dot and the secret.
	ManageTokenLen = 32 + 1 + ManageSecretLen
	// manageTTLDays is how long after the pickup date a token works.
	manageTTLDays = 30
	// ManagePublicWindow is how long after issue the public booking status may show the manage link.
	ManagePublicWindow = 2 * time.Hour
)

// NewManageToken makes a token for the booking and its hash from the given random source.
func NewManageToken(read func([]byte) (int, error), bookingID string) (token, hash string, err error) {
	raw := make([]byte, 32)
	if _, err := read(raw); err != nil {
		return "", "", err
	}
	token = bookingID + "." + base64.RawURLEncoding.EncodeToString(raw)
	return token, HashManageToken(token), nil
}

// HashManageToken returns the hex SHA-256 used to validate a presented manage token.
func HashManageToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// ParseManageToken returns the booking id in a token of the right shape: a booking id, a dot and 43 base64url
// characters.
func ParseManageToken(s string) (bookingID string, ok bool) {
	if len(s) != ManageTokenLen || s[32] != '.' || !ValidID(s[:32]) {
		return "", false
	}
	for i := 33; i < len(s); i++ {
		c := s[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', c == '-', c == '_':
		default:
			return "", false
		}
	}
	return s[:32], true
}

// ValidManageToken reports whether s has the shape of a token.
func ValidManageToken(s string) bool {
	_, ok := ParseManageToken(s)
	return ok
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

// addTokenToUpdate stores the token on the booking row in the update u, only when the booking still has none, so two
// deliveries that race cannot both create a token: the loser's condition fails and it reads again.
func addTokenToUpdate(u *types.Update, token, hash string, issued, expires time.Time) {
	expr := *u.UpdateExpression + ", manageTokenHash = :mth, manageToken = :mt, manageIssuedAt = :mia, manageExpiresAt = :mea"
	cond := *u.ConditionExpression + " AND attribute_not_exists(manageTokenHash)"
	u.UpdateExpression, u.ConditionExpression = &expr, &cond
	u.ExpressionAttributeValues[":mth"] = str(hash)
	u.ExpressionAttributeValues[":mt"] = str(token)
	u.ExpressionAttributeValues[":mia"] = num(issued.Unix())
	u.ExpressionAttributeValues[":mea"] = num(expires.Unix())
}

// ManageToken returns the raw token kept on the booking row and when it was issued, or ErrNotFound when it has none or
// it expired.
func (a *AWS) ManageToken(ctx context.Context, id string) (string, time.Time, error) {
	b, err := a.Get(ctx, id)
	if err != nil {
		return "", time.Time{}, err
	}
	if b.manageToken == "" || !b.ManageExpiresAt.After(a.now()) {
		return "", time.Time{}, ErrNotFound
	}
	return b.manageToken, b.ManageIssuedAt, nil
}

const (
	phoneIndex     = "by-phone"
	phoneLookupMax = 20
)

// ListByPhone queries the by-phone GSI for recent bookings matching phoneHash, newest first.
func (a *AWS) ListByPhone(ctx context.Context, phoneHash string) ([]Booking, error) {
	if phoneHash == "" {
		return nil, nil
	}
	limit := int32(phoneLookupMax)
	forward := false
	res, err := a.c.Query(ctx, &dynamodb.QueryInput{
		TableName:                 &a.table,
		IndexName:                 ptr(phoneIndex),
		KeyConditionExpression:    ptr("phoneHash = :ph"),
		ExpressionAttributeValues: map[string]types.AttributeValue{":ph": str(phoneHash)},
		ScanIndexForward:          &forward,
		Limit:                     &limit,
	})
	if err != nil {
		return nil, err
	}
	out := make([]Booking, 0, len(res.Items))
	for _, it := range res.Items {
		// The index is keys-only and eventually consistent. Confirm the current phone on the booking
		// before returning any reservation to the SMS service.
		b, err := a.Get(ctx, strAttr(it, "bookingId"))
		if errors.Is(err, ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if subtle.ConstantTimeCompare([]byte(HashPhone(b.Contact.Phone)), []byte(phoneHash)) == 1 {
			out = append(out, b)
		}
	}
	return out, nil
}
