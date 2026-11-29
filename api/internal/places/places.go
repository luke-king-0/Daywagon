// Package places looks up US addresses: suggestions while typing, then one resolved place.
package places

import (
	"context"
	"errors"
)

// ErrNotFound means the provider has no place with the given ID.
var ErrNotFound = errors.New("place not found")

// Suggestion is one autocomplete candidate.
type Suggestion struct {
	PlaceID string
	Label   string
}

// Place is a resolved address with its position.
type Place struct {
	PlaceID string
	Label   string
	Lat     float64
	Lng     float64
}

// Provider is the geocoding backend, faked in tests.
type Provider interface {
	Suggest(ctx context.Context, query string) ([]Suggestion, error)
	Resolve(ctx context.Context, placeID string) (Place, error)
	// ResolveForStorage is Resolve with IntendedUse=Storage, required before the label or position is saved.
	ResolveForStorage(ctx context.Context, placeID string) (Place, error)
}
