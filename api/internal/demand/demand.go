// Package demand logs one anonymous record per quote so we can see where customers ask for delivery.
// Coordinates are rounded to 2 decimals (~1 km) here, so no caller can store an exact location.
package demand

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"math"
	"strconv"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"

	"github.com/luke-king-0/ReadyBorrow/api/internal/pricing"
)

const ttlDays = 400

// Entry is one quote's demand signal. Coordinates may be exact; the recorder rounds them.
type Entry struct {
	Dropoff pricing.Point
	Pickup  *pricing.Point
	// TripMiles is the total of all trips.
	TripMiles   float64
	NeedsReview bool
	Plan        string
	// Pack counts, not items.
	BigTotePacks, SmallTotePacks, DollyPacks int
	SelfReturn                               bool
	Time                                     time.Time
}

// Recorder stores an Entry. Faked in tests.
type Recorder interface {
	Record(ctx context.Context, e Entry) error
}

// client is the slice of the DynamoDB client we use.
type client interface {
	PutItem(ctx context.Context, in *dynamodb.PutItemInput, optFns ...func(*dynamodb.Options)) (*dynamodb.PutItemOutput, error)
}

// AWS is a Recorder backed by DynamoDB PutItem.
type AWS struct {
	c     client
	table string
	// loc picks the month bucket; randRead fills the sort-key suffix. Both are swapped in tests.
	loc      *time.Location
	randRead func([]byte) (int, error)
}

// NewAWS wraps a DynamoDB client. Judgment call: if America/New_York can't be loaded (no tzdata), the month
// bucket falls back to UTC rather than failing every quote.
func NewAWS(c *dynamodb.Client, table string) *AWS {
	loc, err := time.LoadLocation("America/New_York")
	if err != nil {
		loc = time.UTC
	}
	return &AWS{c: c, table: table, loc: loc, randRead: rand.Read}
}

// Record writes the entry with a 400-day TTL.
func (a *AWS) Record(ctx context.Context, e Entry) error {
	suffix := make([]byte, 4)
	if _, err := a.randRead(suffix); err != nil {
		return err
	}
	t := e.Time.UTC()
	item := map[string]types.AttributeValue{
		"pk":          str("DEMAND#" + t.In(a.loc).Format("2006-01")),
		"sk":          str(t.Format(time.RFC3339Nano) + "#" + hex.EncodeToString(suffix)),
		"type":        str("demand"),
		"ttl":         num(strconv.FormatInt(t.AddDate(0, 0, ttlDays).Unix(), 10)),
		"dropoffLat":  coord(e.Dropoff.Lat),
		"dropoffLng":  coord(e.Dropoff.Lng),
		"tripMiles":   num(strconv.FormatFloat(round(e.TripMiles, 1), 'f', 1, 64)),
		"needsReview": &types.AttributeValueMemberBOOL{Value: e.NeedsReview},
		"plan":        str(e.Plan),
		"bigTotes":    num(strconv.Itoa(e.BigTotePacks)),
		"smallTotes":  num(strconv.Itoa(e.SmallTotePacks)),
		"dollies":     num(strconv.Itoa(e.DollyPacks)),
		"selfReturn":  &types.AttributeValueMemberBOOL{Value: e.SelfReturn},
		"createdAt":   str(t.Format(time.RFC3339Nano)),
	}
	if e.Pickup != nil {
		item["pickupLat"] = coord(e.Pickup.Lat)
		item["pickupLng"] = coord(e.Pickup.Lng)
	}
	_, err := a.c.PutItem(ctx, &dynamodb.PutItemInput{TableName: &a.table, Item: item})
	return err
}

func str(s string) types.AttributeValue { return &types.AttributeValueMemberS{Value: s} }
func num(s string) types.AttributeValue { return &types.AttributeValueMemberN{Value: s} }

func coord(v float64) types.AttributeValue {
	return num(strconv.FormatFloat(round(v, 2), 'f', 2, 64))
}

func round(v float64, places int) float64 {
	p := math.Pow10(places)
	return math.Round(v*p) / p
}
