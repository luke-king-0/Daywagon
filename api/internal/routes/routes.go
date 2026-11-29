// Package routes finds the driving route between two points.
package routes

import (
	"context"
	"errors"

	"github.com/luke-king-0/ReadyBorrow/api/internal/pricing"
)

// ErrNoRoute means the provider found no drivable route.
var ErrNoRoute = errors.New("no route")

// Malformed provider responses.
var (
	ErrIncompleteLeg     = errors.New("route leg is incomplete")
	ErrMalformedPosition = errors.New("route position is malformed")
)

const metersPerMile = 1609.344

// Route is a driving route. Path is the simplified geometry from origin to destination.
type Route struct {
	Meters float64
	Path   []pricing.Point
}

// Miles is the route distance in statute miles.
func (r Route) Miles() float64 { return r.Meters / metersPerMile }

// Provider is the routing backend, faked in tests.
type Provider interface {
	Route(ctx context.Context, from, to pricing.Point) (Route, error)
}
