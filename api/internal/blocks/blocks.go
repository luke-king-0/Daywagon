// Package blocks stores the dates the owner cannot work. A block stops new holds and bookings with a drop-off,
// handoff or pickup on that day; existing bookings stay.
package blocks

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"sync"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"

	"github.com/luke-king-0/ReadyBorrow/api/internal/calendar"
	"github.com/luke-king-0/ReadyBorrow/api/internal/schedule"
)

// Block is one blocked date or single window on a date. WindowID is empty for a whole-day block. Reason is the
// owner's note and may be empty.
type Block struct {
	Date        calendar.Date `json:"date"`
	WindowID    string        `json:"windowId,omitempty"`
	WindowLabel string        `json:"windowLabel,omitempty"`
	Reason      string        `json:"reason"`
	CreatedAt   string        `json:"createdAt"`
}

// Store keeps the blocks. Put and Delete are idempotent.
type Store interface {
	// List returns the blocks dated from..to inclusive, oldest first, across month partitions.
	List(ctx context.Context, from, to calendar.Date) ([]Block, error)
	// Put saves the block, or changes the reason of the block already on that date/window (its CreatedAt is kept),
	// and returns it with CreatedAt set.
	Put(ctx context.Context, b Block) (Block, error)
	// Delete removes the whole-day block (windowID == "") or single-window block on date. Deleting an absent block
	// is not an error.
	Delete(ctx context.Context, date calendar.Date, windowID string) error
}

// Set is the whole-day blocked dates in blocks.
func Set(bs []Block) map[calendar.Date]bool {
	out := make(map[calendar.Date]bool, len(bs))
	for _, b := range bs {
		if b.WindowID == "" {
			out[b.Date] = true
		}
	}
	return out
}

// Index indexes whole-day and single-window blocks for lookup.
type Index struct {
	days    map[calendar.Date]bool
	windows map[calendar.Date]map[string]bool
}

// NewIndex builds an Index from blocks.
func NewIndex(bs []Block) Index {
	ix := Index{days: map[calendar.Date]bool{}, windows: map[calendar.Date]map[string]bool{}}
	for _, b := range bs {
		if b.WindowID == "" {
			ix.days[b.Date] = true
			continue
		}
		if ix.windows[b.Date] == nil {
			ix.windows[b.Date] = map[string]bool{}
		}
		ix.windows[b.Date][b.WindowID] = true
	}
	return ix
}

// DayBlocked reports whether the entire day d is blocked.
func (ix Index) DayBlocked(d calendar.Date) bool { return ix.days[d] }

// WindowBlocked reports whether (d, windowID) is blocked by either a whole-day block or a single-window block.
func (ix Index) WindowBlocked(d calendar.Date, windowID string) bool {
	if ix.days[d] {
		return true
	}
	return windowID != "" && ix.windows[d][windowID]
}

type memKey struct {
	date     calendar.Date
	windowID string
}

// Memory is an in-memory Store for tests.
type Memory struct {
	mu  sync.Mutex
	m   map[memKey]Block
	Now func() time.Time
}

// NewMemory returns an empty store.
func NewMemory() *Memory { return &Memory{m: map[memKey]Block{}, Now: time.Now} }

// List implements Store.
func (s *Memory) List(_ context.Context, from, to calendar.Date) ([]Block, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []Block
	for k, b := range s.m {
		if k.date >= from && k.date <= to {
			out = append(out, b)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Date != out[j].Date {
			return out[i].Date < out[j].Date
		}
		return out[i].WindowID < out[j].WindowID
	})
	return out, nil
}

// Put implements Store.
func (s *Memory) Put(_ context.Context, b Block) (Block, error) {
	if !b.Date.Valid() {
		return Block{}, ErrInvalidDate
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	k := memKey{b.Date, b.WindowID}
	if old, ok := s.m[k]; ok {
		b.CreatedAt = old.CreatedAt
	} else {
		b.CreatedAt = s.Now().UTC().Format(time.RFC3339)
	}
	s.m[k] = b
	return b, nil
}

// Delete implements Store.
func (s *Memory) Delete(_ context.Context, date calendar.Date, windowID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.m, memKey{date, windowID})
	return nil
}

type client interface {
	UpdateItem(ctx context.Context, in *dynamodb.UpdateItemInput, optFns ...func(*dynamodb.Options)) (*dynamodb.UpdateItemOutput, error)
	GetItem(ctx context.Context, in *dynamodb.GetItemInput, optFns ...func(*dynamodb.Options)) (*dynamodb.GetItemOutput, error)
	TransactWriteItems(ctx context.Context, in *dynamodb.TransactWriteItemsInput, optFns ...func(*dynamodb.Options)) (*dynamodb.TransactWriteItemsOutput, error)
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
			out = append(out, Block{Date: d, WindowID: get("windowId"), Reason: get("reason"), CreatedAt: get("createdAt")})
		}
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// ErrInvalidDate is returned for a block whose date cannot form a key.
var ErrInvalidDate = errors.New("blocks: invalid date")

// blockKey is the deterministic key of a whole-day or single-window block; the caller has checked d.Valid().
func blockKey(d calendar.Date, windowID string) map[string]types.AttributeValue {
	if windowID == "" {
		return schedule.AvailabilityKey(d)
	}
	return map[string]types.AttributeValue{"serviceMonth": str(string(d)[:7]), "stopId": str(string(d) + "#block#" + windowID)}
}

func blockTimes(d calendar.Date, windowID string) (string, string, bool) {
	if windowID == "" {
		return string(d) + "T00:00", string(d.AddDays(1)) + "T00:00", true
	}
	if w, ok := calendar.DefaultConfig().FindWindow(windowID, false); ok {
		return fmt.Sprintf("%sT%02d:%02d", d, w.StartMinute/60, w.StartMinute%60),
			fmt.Sprintf("%sT%02d:%02d", d, w.EndMinute/60, w.EndMinute%60), false
	}
	return string(d) + "T00:00", string(d.AddDays(1)) + "T00:00", false
}

// Put keeps the original createdAt. A window block and its flag on the date's
// availability item change together, so admissions cannot race the block.
func (a *AWS) Put(ctx context.Context, b Block) (Block, error) {
	if !b.Date.Valid() {
		return Block{}, ErrInvalidDate
	}
	startsAt, endsAt, fullDay := blockTimes(b.Date, b.WindowID)
	expr := "SET createdAt = if_not_exists(createdAt, :now), #kind = :t, #date = :date, startsAt = :start, endsAt = :end, fullDay = :full"
	vals := map[string]types.AttributeValue{":now": str(a.now().UTC().Format(time.RFC3339)), ":t": str("block"), ":date": str(string(b.Date)), ":start": str(startsAt), ":end": str(endsAt), ":full": &types.AttributeValueMemberBOOL{Value: fullDay}}
	if b.WindowID != "" {
		expr += ", windowId = :win"
		vals[":win"] = str(b.WindowID)
	}
	if b.Reason != "" {
		expr += ", reason = :r"
		vals[":r"] = str(b.Reason)
	} else {
		expr += " REMOVE reason"
	}
	key := blockKey(b.Date, b.WindowID)
	names := map[string]string{"#kind": "kind", "#date": "date"}
	var row map[string]types.AttributeValue
	if b.WindowID == "" {
		res, err := a.c.UpdateItem(ctx, &dynamodb.UpdateItemInput{
			TableName: &a.table, Key: key, UpdateExpression: &expr,
			ExpressionAttributeNames: names, ExpressionAttributeValues: vals, ReturnValues: types.ReturnValueAllNew,
		})
		if err != nil {
			return Block{}, err
		}
		row = res.Attributes
	} else {
		flag := "SET #win = :blocked"
		_, err := a.c.TransactWriteItems(ctx, &dynamodb.TransactWriteItemsInput{TransactItems: []types.TransactWriteItem{
			{Update: &types.Update{TableName: &a.table, Key: key, UpdateExpression: &expr, ExpressionAttributeNames: names, ExpressionAttributeValues: vals}},
			{Update: &types.Update{TableName: &a.table, Key: schedule.AvailabilityKey(b.Date), UpdateExpression: &flag,
				ExpressionAttributeNames:  map[string]string{"#win": schedule.WindowBlockAttribute(b.WindowID)},
				ExpressionAttributeValues: map[string]types.AttributeValue{":blocked": &types.AttributeValueMemberBOOL{Value: true}}}},
		}})
		if err != nil {
			return Block{}, err
		}
		consistent := true
		res, err := a.c.GetItem(ctx, &dynamodb.GetItemInput{TableName: &a.table, Key: key, ConsistentRead: &consistent})
		if err != nil {
			return Block{}, err
		}
		row = res.Item
	}
	if c, ok := row["createdAt"].(*types.AttributeValueMemberS); ok {
		b.CreatedAt = c.Value
	}
	return b, nil
}

// Delete removes the block but leaves the day's crew counts and other blocks alone.
func (a *AWS) Delete(ctx context.Context, date calendar.Date, windowID string) error {
	if !date.Valid() {
		return nil
	}
	day := schedule.AvailabilityKey(date)
	if windowID == "" {
		expr := "REMOVE createdAt, #kind, #date, startsAt, endsAt, fullDay, reason"
		_, err := a.c.UpdateItem(ctx, &dynamodb.UpdateItemInput{TableName: &a.table, Key: day, UpdateExpression: &expr,
			ExpressionAttributeNames: map[string]string{"#kind": "kind", "#date": "date"}})
		return err
	}
	expr := "REMOVE #win"
	_, err := a.c.TransactWriteItems(ctx, &dynamodb.TransactWriteItemsInput{TransactItems: []types.TransactWriteItem{
		{Delete: &types.Delete{TableName: &a.table, Key: blockKey(date, windowID)}},
		{Update: &types.Update{TableName: &a.table, Key: day, UpdateExpression: &expr,
			ExpressionAttributeNames: map[string]string{"#win": schedule.WindowBlockAttribute(windowID)}}},
	}})
	return err
}
