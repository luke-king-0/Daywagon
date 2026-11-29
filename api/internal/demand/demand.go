// Package demand logs one anonymous record per quote so we can see how far customers ask us to deliver.
// It stores distances only, never coordinates: AWS terms forbid storing results of single-use place lookups.
package demand

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"log/slog"
	"math"
	"strconv"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"
)

const ttlDays = 400

// Entry is one quote's demand signal. Miles are ROAD miles from the hub; the recorder rounds them to 1 decimal.
type Entry struct {
	DropoffMiles float64
	// PickupMiles is nil when there is no pickup trip.
	PickupMiles *float64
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

// NewAWS wraps a DynamoDB client. If America/New_York can't be loaded, the month bucket falls back to UTC
// rather than failing every quote.
func NewAWS(c *dynamodb.Client, table string) *AWS {
	loc, err := time.LoadLocation("America/New_York")
	if err != nil {
		slog.Warn("America/New_York not loaded, using UTC for demand month buckets")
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
		"pk":           str("DEMAND#" + t.In(a.loc).Format("2006-01")),
		"sk":           str(t.Format(time.RFC3339Nano) + "#" + hex.EncodeToString(suffix)),
		"type":         str("demand"),
		"ttl":          num(strconv.FormatInt(t.AddDate(0, 0, ttlDays).Unix(), 10)),
		"dropoffMiles": miles(e.DropoffMiles),
		"tripMiles":    miles(e.TripMiles),
		"needsReview":  &types.AttributeValueMemberBOOL{Value: e.NeedsReview},
		"plan":         str(e.Plan),
		"bigTotes":     num(strconv.Itoa(e.BigTotePacks)),
		"smallTotes":   num(strconv.Itoa(e.SmallTotePacks)),
		"dollies":      num(strconv.Itoa(e.DollyPacks)),
		"selfReturn":   &types.AttributeValueMemberBOOL{Value: e.SelfReturn},
		"createdAt":    str(t.Format(time.RFC3339Nano)),
	}
	if e.PickupMiles != nil {
		item["pickupMiles"] = miles(*e.PickupMiles)
	}
	_, err := a.c.PutItem(ctx, &dynamodb.PutItemInput{TableName: &a.table, Item: item})
	return err
}

func str(s string) types.AttributeValue { return &types.AttributeValueMemberS{Value: s} }
func num(s string) types.AttributeValue { return &types.AttributeValueMemberN{Value: s} }

func miles(v float64) types.AttributeValue {
	return num(strconv.FormatFloat(round(v, 1), 'f', 1, 64))
}

func round(v float64, places int) float64 {
	p := math.Pow10(places)
	return math.Round(v*p) / p
}
