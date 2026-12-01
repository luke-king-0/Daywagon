// Package demand logs quote distances, selections and sanitized marketing attribution to measure delivery demand.
// It excludes coordinates because AWS terms forbid storing results of single-use place lookups.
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

	"github.com/luke-king-0/ReadyBorrow/api/internal/attribution"
	"github.com/luke-king-0/ReadyBorrow/api/internal/calendar"
)

const ttlDays = 400

// Entry is one quote's demand signal. Miles are ROAD miles from the hub; the recorder rounds them to 1 decimal.
type Entry struct {
	Product string
	Items   map[string]int
	// DropoffMiles is not stored when SelfPickup is set.
	DropoffMiles float64
	// PickupMiles is nil when there is no pickup trip.
	PickupMiles *float64
	// TripMiles is the total of all trips.
	TripMiles   float64
	NeedsReview bool
	Plan        string
	// Pack counts, not items.
	BigTotePacks, SmallTotePacks, DollyPacks int
	SelfReturn, SelfPickup                   bool
	// Source is the sanitized campaign attribution and referrer host.
	Source attribution.Source
	Time   time.Time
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

// NewAWS wraps a DynamoDB client. The month bucket uses calendar.NewYork, which falls back to UTC if the zone
// can't be loaded.
func NewAWS(c *dynamodb.Client, table string) *AWS {
	return &AWS{c: c, table: table, loc: calendar.NewYork(), randRead: rand.Read}
}

// Record writes the entry under kind demand#<yyyy-mm> and id <ts>#<rand>, with deleteAfter 400 days on.
func (a *AWS) Record(ctx context.Context, e Entry) error {
	suffix := make([]byte, 4)
	if _, err := a.randRead(suffix); err != nil {
		return err
	}
	t := e.Time.UTC()
	item := map[string]types.AttributeValue{
		"kind":        str("demand#" + t.In(a.loc).Format("2006-01")),
		"id":          str(t.Format(time.RFC3339Nano) + "#" + hex.EncodeToString(suffix)),
		"deleteAfter": num(strconv.FormatInt(t.AddDate(0, 0, ttlDays).Unix(), 10)),
		"tripMiles":   miles(e.TripMiles),
		"needsReview": &types.AttributeValueMemberBOOL{Value: e.NeedsReview},
		"plan":        str(e.Plan),
		"bigTotes":    num(strconv.Itoa(e.BigTotePacks)),
		"smallTotes":  num(strconv.Itoa(e.SmallTotePacks)),
		"dollies":     num(strconv.Itoa(e.DollyPacks)),
		"selfReturn":  &types.AttributeValueMemberBOOL{Value: e.SelfReturn},
		"selfPickup":  &types.AttributeValueMemberBOOL{Value: e.SelfPickup},
		"createdAt":   str(t.Format(time.RFC3339Nano)),
	}
	// A self-pickup quote has no drop-off trip: leave dropoffMiles out rather than record a misleading 0.
	if e.Product == "party" {
		item["product"] = str(e.Product)
		for k, n := range e.Items {
			item[k] = num(strconv.Itoa(n))
		}
	}
	if !e.SelfPickup {
		item["dropoffMiles"] = miles(e.DropoffMiles)
	}
	if e.PickupMiles != nil {
		item["pickupMiles"] = miles(*e.PickupMiles)
	}
	if !e.Source.IsZero() {
		src := map[string]types.AttributeValue{}
		for k, v := range map[string]string{"utmSource": e.Source.UTMSource, "utmMedium": e.Source.UTMMedium, "utmCampaign": e.Source.UTMCampaign, "referrer": e.Source.Referrer} {
			if v != "" {
				src[k] = str(v)
			}
		}
		item["source"] = &types.AttributeValueMemberM{Value: src}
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
