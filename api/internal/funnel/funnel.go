// Package funnel counts how many visitors reach each booking step, one number per step per day. It stores no
// personal data: no ids, no IP and no addresses.
package funnel

import (
	"context"
	"sync"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"

	"github.com/luke-king-0/ReadyBorrow/api/internal/calendar"
)

// Steps is every event name the counter accepts.
var Steps = []string{
	"page_view",
	"quote_shown",
	"dates_opened",
	"hold_created",
	"booking_form_opened",
	"checkout_started",
	"booking_confirmed_view",
}

// Valid reports whether name is one of Steps.
func Valid(name string) bool {
	for _, s := range Steps {
		if s == name {
			return true
		}
	}
	return false
}

// Counter adds one to the count of a step on the day of at. Faked in tests.
type Counter interface {
	Add(ctx context.Context, name string, at time.Time) error
}

// Key returns the analytics table key for the day of at in New York: kind funnel#<yyyy-mm>, id <yyyy-mm-dd>. The
// item has no deleteAfter.
func Key(at time.Time, loc *time.Location) (kind, id string) {
	t := at.In(loc)
	return "funnel#" + t.Format("2006-01"), t.Format("2006-01-02")
}

type client interface {
	UpdateItem(ctx context.Context, in *dynamodb.UpdateItemInput, optFns ...func(*dynamodb.Options)) (*dynamodb.UpdateItemOutput, error)
}

// AWS is a Counter backed by one atomic DynamoDB ADD.
type AWS struct {
	c     client
	table string
	loc   *time.Location
}

// NewAWS wraps a DynamoDB client.
func NewAWS(c *dynamodb.Client, table string) *AWS {
	return &AWS{c: c, table: table, loc: calendar.NewYork()}
}

// Add implements Counter. The name must be valid; the handler checks it.
func (a *AWS) Add(ctx context.Context, name string, at time.Time) error {
	kind, id := Key(at, a.loc)
	expr := "ADD #n :one"
	_, err := a.c.UpdateItem(ctx, &dynamodb.UpdateItemInput{
		TableName: &a.table,
		Key: map[string]types.AttributeValue{
			"kind": &types.AttributeValueMemberS{Value: kind},
			"id":   &types.AttributeValueMemberS{Value: id},
		},
		UpdateExpression:          &expr,
		ExpressionAttributeNames:  map[string]string{"#n": name},
		ExpressionAttributeValues: map[string]types.AttributeValue{":one": &types.AttributeValueMemberN{Value: "1"}},
	})
	return err
}

// Memory is an in-memory Counter. Used by tests.
type Memory struct {
	mu     sync.Mutex
	counts map[string]int64 // "kind|id|name"
	loc    *time.Location
}

// NewMemory returns an empty counter.
func NewMemory() *Memory { return &Memory{counts: map[string]int64{}, loc: calendar.NewYork()} }

// Add implements Counter.
func (m *Memory) Add(_ context.Context, name string, at time.Time) error {
	kind, id := Key(at, m.loc)
	m.mu.Lock()
	defer m.mu.Unlock()
	m.counts[kind+"|"+id+"|"+name]++
	return nil
}

// Count returns a step's count for a month and day, such as "2026-11" and "2026-11-29".
func (m *Memory) Count(month, day, name string) int64 {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.counts["funnel#"+month+"|"+day+"|"+name]
}
