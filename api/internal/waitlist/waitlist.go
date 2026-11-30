// Package waitlist stores sign-ups for products that are not on offer yet, such as party seating. An entry holds an
// email address, which is personal data: never log it.
package waitlist

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"strconv"
	"sync"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"
)

// ProductSeating is the only product with a waitlist so far.
const ProductSeating = "seating"

// Entry is one sign-up. EventMonth ("yyyy-mm"), Guests (0 means unknown) and Notes are optional.
type Entry struct {
	Email      string
	Product    string
	EventMonth string
	Guests     int
	Notes      string
	CreatedAt  time.Time
}

// Store saves entries. Faked in tests. A repeat sign-up is stored again.
type Store interface {
	Add(ctx context.Context, e Entry) error
}

type client interface {
	PutItem(ctx context.Context, in *dynamodb.PutItemInput, optFns ...func(*dynamodb.Options)) (*dynamodb.PutItemOutput, error)
}

// AWS is a Store backed by DynamoDB PutItem.
type AWS struct {
	c        client
	table    string
	randRead func([]byte) (int, error)
}

// NewAWS wraps a DynamoDB client.
func NewAWS(c *dynamodb.Client, table string) *AWS {
	return &AWS{c: c, table: table, randRead: rand.Read}
}

// Add writes the entry under pk WAITLIST#<product> and sk <createdAt>#<random>. It has no TTL.
func (a *AWS) Add(ctx context.Context, e Entry) error {
	suffix := make([]byte, 4)
	if _, err := a.randRead(suffix); err != nil {
		return err
	}
	created := e.CreatedAt.UTC().Format(time.RFC3339Nano)
	item := map[string]types.AttributeValue{
		"pk":         str("WAITLIST#" + e.Product),
		"sk":         str(created + "#" + hex.EncodeToString(suffix)),
		"type":       str("waitlist"), // legacy discriminator; nothing reads it
		"recordType": str("waitlistEntry"),
		"email":      str(e.Email),
		"product":    str(e.Product),
		"createdAt":  str(created),
	}
	if e.EventMonth != "" {
		item["eventMonth"] = str(e.EventMonth)
	}
	if e.Guests > 0 {
		item["guests"] = &types.AttributeValueMemberN{Value: strconv.Itoa(e.Guests)}
	}
	if e.Notes != "" {
		item["notes"] = str(e.Notes)
	}
	_, err := a.c.PutItem(ctx, &dynamodb.PutItemInput{TableName: &a.table, Item: item})
	return err
}

func str(s string) types.AttributeValue { return &types.AttributeValueMemberS{Value: s} }

// Memory is an in-memory Store. Used by tests.
type Memory struct {
	mu      sync.Mutex
	entries []Entry
}

// NewMemory returns an empty store.
func NewMemory() *Memory { return &Memory{} }

// Add implements Store.
func (m *Memory) Add(_ context.Context, e Entry) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.entries = append(m.entries, e)
	return nil
}

// Entries returns a copy of what was added.
func (m *Memory) Entries() []Entry {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]Entry(nil), m.entries...)
}
