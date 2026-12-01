// Package blocks stores the dates the owner cannot work. A block stops new holds and bookings with a drop-off,
// handoff or pickup on that day; existing bookings stay.
package blocks

import (
	"context"
	"errors"
	"sort"
	"sync"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"

	"github.com/luke-king-0/ReadyBorrow/api/internal/calendar"
	"github.com/luke-king-0/ReadyBorrow/api/internal/schedule"
)

// Block is one blocked date. Reason is the owner's note and may be empty.
type Block struct {
	Date      calendar.Date `json:"date"`
	Reason    string        `json:"reason"`
	CreatedAt string        `json:"createdAt"`
}

// Store keeps the blocks. Put and Delete are idempotent.
type Store interface {
	// List returns the blocks dated from..to inclusive, oldest first, across month partitions.
	List(ctx context.Context, from, to calendar.Date) ([]Block, error)
	// Put saves the block, or changes the reason of the block already on that date (its CreatedAt is kept), and
	// returns it with CreatedAt set.
	Put(ctx context.Context, b Block) (Block, error)
	// Delete removes the block on a date. A date with no block is not an error.
	Delete(ctx context.Context, date calendar.Date) error
}

// Set is the dates in blocks.
func Set(bs []Block) map[calendar.Date]bool {
	out := make(map[calendar.Date]bool, len(bs))
	for _, b := range bs {
		out[b.Date] = true
	}
	return out
}

// Memory is an in-memory Store for tests.
type Memory struct {
	mu  sync.Mutex
	m   map[calendar.Date]Block
	Now func() time.Time
}

// NewMemory returns an empty store.
func NewMemory() *Memory { return &Memory{m: map[calendar.Date]Block{}, Now: time.Now} }

// List implements Store.
func (s *Memory) List(_ context.Context, from, to calendar.Date) ([]Block, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []Block
	for d, b := range s.m {
		if d >= from && d <= to {
			out = append(out, b)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Date < out[j].Date })
	return out, nil
}

// Put implements Store.
func (s *Memory) Put(_ context.Context, b Block) (Block, error) {
	if !b.Date.Valid() {
		return Block{}, ErrInvalidDate
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if old, ok := s.m[b.Date]; ok {
		b.CreatedAt = old.CreatedAt
	} else {
		b.CreatedAt = s.Now().UTC().Format(time.RFC3339)
	}
	s.m[b.Date] = b
	return b, nil
}

// Delete implements Store.
func (s *Memory) Delete(_ context.Context, date calendar.Date) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.m, date)
	return nil
}

type client interface {
	UpdateItem(ctx context.Context, in *dynamodb.UpdateItemInput, optFns ...func(*dynamodb.Options)) (*dynamodb.UpdateItemOutput, error)
	DeleteItem(ctx context.Context, in *dynamodb.DeleteItemInput, optFns ...func(*dynamodb.Options)) (*dynamodb.DeleteItemOutput, error)
	Query(ctx context.Context, in *dynamodb.QueryInput, optFns ...func(*dynamodb.Options)) (*dynamodb.QueryOutput, error)
}

// AWS is a Store backed by DynamoDB: one item per date in its service month.
type AWS struct {
	c     client
	table string
	now   func() time.Time
}

// NewAWS wraps a DynamoDB client.
func NewAWS(c *dynamodb.Client, table string) *AWS { return newAWS(c, table) }

func newAWS(c client, table string) *AWS { return &AWS{c: c, table: table, now: time.Now} }

func str(s string) types.AttributeValue { return &types.AttributeValueMemberS{Value: s} }

// List reads the block rows dated from..to from each month partition, following pagination.
func (a *AWS) List(ctx context.Context, from, to calendar.Date) ([]Block, error) {
	var out []Block
	err := schedule.Read(ctx, a.c, a.table, from, to, true, func(it map[string]types.AttributeValue) {
		get := func(k string) string {
			v, _ := it[k].(*types.AttributeValueMemberS)
			if v == nil {
				return ""
			}
			return v.Value
		}
		if d := calendar.Date(get("date")); d.Valid() {
			out = append(out, Block{Date: d, Reason: get("reason"), CreatedAt: get("createdAt")})
		}
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// ErrInvalidDate is returned for a block whose date cannot form a key.
var ErrInvalidDate = errors.New("blocks: invalid date")

// blockKey is the deterministic key of a whole-day block; the caller has checked d.Valid().
func blockKey(d calendar.Date) map[string]types.AttributeValue {
	return map[string]types.AttributeValue{"serviceMonth": str(string(d)[:7]), "stopId": str(string(d) + "#block#day")}
}

// Put creates the block or changes the reason of an existing one, keeping its original createdAt. A single
// UpdateItem does both, and returns the stored item.
func (a *AWS) Put(ctx context.Context, b Block) (Block, error) {
	if !b.Date.Valid() {
		return Block{}, ErrInvalidDate
	}
	expr := "SET createdAt = if_not_exists(createdAt, :now), #kind = :t, #date = :date, startsAt = :start, endsAt = :end, fullDay = :full"
	vals := map[string]types.AttributeValue{":now": str(a.now().UTC().Format(time.RFC3339)), ":t": str("block"), ":date": str(string(b.Date)), ":start": str(string(b.Date) + "T00:00"), ":end": str(string(b.Date.AddDays(1)) + "T00:00"), ":full": &types.AttributeValueMemberBOOL{Value: true}}
	if b.Reason != "" {
		expr += ", reason = :r"
		vals[":r"] = str(b.Reason)
	} else {
		expr += " REMOVE reason"
	}
	res, err := a.c.UpdateItem(ctx, &dynamodb.UpdateItemInput{
		TableName:                &a.table,
		Key:                      blockKey(b.Date),
		UpdateExpression:         &expr,
		ExpressionAttributeNames: map[string]string{"#kind": "kind", "#date": "date"}, ExpressionAttributeValues: vals,
		ReturnValues: types.ReturnValueAllNew,
	})
	if err != nil {
		return Block{}, err
	}
	if c, ok := res.Attributes["createdAt"].(*types.AttributeValueMemberS); ok {
		b.CreatedAt = c.Value
	}
	return b, nil
}

// Delete removes the item; deleting an absent one succeeds.
func (a *AWS) Delete(ctx context.Context, date calendar.Date) error {
	if !date.Valid() {
		return nil // no block can exist on an invalid date
	}
	_, err := a.c.DeleteItem(ctx, &dynamodb.DeleteItemInput{
		TableName: &a.table,
		Key:       blockKey(date),
	})
	return err
}
