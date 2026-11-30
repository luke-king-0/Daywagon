// Package blocks stores the dates the owner cannot work. A block stops new holds and bookings with a drop-off,
// handoff or pickup on that day; existing bookings stay.
package blocks

import (
	"context"
	"sort"
	"sync"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"

	"github.com/luke-king-0/ReadyBorrow/api/internal/calendar"
)

const blockPK = "BLOCK"

// Block is one blocked date. Reason is the owner's note and may be empty.
type Block struct {
	Date      calendar.Date `json:"date"`
	Reason    string        `json:"reason"`
	CreatedAt string        `json:"createdAt"`
}

// Store keeps the blocks. Put and Delete are idempotent.
type Store interface {
	// List returns the blocks dated from..to inclusive, oldest first, with one Query.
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

// AWS is a Store backed by DynamoDB: one item per date at pk=BLOCK, sk=<yyyy-mm-dd>.
type AWS struct {
	c     client
	table string
	now   func() time.Time
}

// NewAWS wraps a DynamoDB client.
func NewAWS(c *dynamodb.Client, table string) *AWS { return newAWS(c, table) }

func newAWS(c client, table string) *AWS { return &AWS{c: c, table: table, now: time.Now} }

func str(s string) types.AttributeValue { return &types.AttributeValueMemberS{Value: s} }

// List queries the BLOCK partition for the sort-key range, following pagination.
func (a *AWS) List(ctx context.Context, from, to calendar.Date) ([]Block, error) {
	var out []Block
	var start map[string]types.AttributeValue
	for {
		res, err := a.c.Query(ctx, &dynamodb.QueryInput{
			TableName:                 &a.table,
			KeyConditionExpression:    ptr("pk = :pk AND sk BETWEEN :from AND :to"),
			ExpressionAttributeValues: map[string]types.AttributeValue{":pk": str(blockPK), ":from": str(string(from)), ":to": str(string(to))},
			ConsistentRead:            ptr(true),
			ExclusiveStartKey:         start,
		})
		if err != nil {
			return nil, err
		}
		for _, it := range res.Items {
			get := func(k string) string {
				v, _ := it[k].(*types.AttributeValueMemberS)
				if v == nil {
					return ""
				}
				return v.Value
			}
			if d := calendar.Date(get("sk")); d.Valid() {
				out = append(out, Block{Date: d, Reason: get("reason"), CreatedAt: get("createdAt")})
			}
		}
		if len(res.LastEvaluatedKey) == 0 {
			return out, nil
		}
		start = res.LastEvaluatedKey
	}
}

// Put creates the block or changes the reason of an existing one, keeping its original createdAt. A single
// UpdateItem does both, and returns the stored item.
func (a *AWS) Put(ctx context.Context, b Block) (Block, error) {
	expr := "SET createdAt = if_not_exists(createdAt, :now), recordType = :t"
	vals := map[string]types.AttributeValue{":now": str(a.now().UTC().Format(time.RFC3339)), ":t": str("ownerBlock")}
	if b.Reason != "" {
		expr += ", reason = :r"
		vals[":r"] = str(b.Reason)
	} else {
		expr += " REMOVE reason"
	}
	res, err := a.c.UpdateItem(ctx, &dynamodb.UpdateItemInput{
		TableName:                 &a.table,
		Key:                       map[string]types.AttributeValue{"pk": str(blockPK), "sk": str(string(b.Date))},
		UpdateExpression:          &expr,
		ExpressionAttributeValues: vals,
		ReturnValues:              types.ReturnValueAllNew,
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
	_, err := a.c.DeleteItem(ctx, &dynamodb.DeleteItemInput{
		TableName: &a.table,
		Key:       map[string]types.AttributeValue{"pk": str(blockPK), "sk": str(string(date))},
	})
	return err
}

func ptr[T any](v T) *T { return &v }
