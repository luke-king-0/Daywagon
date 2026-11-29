package routes

import (
	"slices"
	"testing"

	"github.com/luke-king-0/ReadyBorrow/api/internal/pricing"
)

func TestSimplify(t *testing.T) {
	p := func(lng, lat float64) pricing.Point { return pricing.Point{Lat: lat, Lng: lng} }
	tests := []struct {
		name string
		in   []pricing.Point
		tol  float64
		want []pricing.Point
	}{
		{"empty", nil, 0.1, nil},
		{"two points", []pricing.Point{p(0, 0), p(1, 1)}, 0.1, []pricing.Point{p(0, 0), p(1, 1)}},
		{"collinear drops middle", []pricing.Point{p(0, 0), p(1, 1), p(2, 2)}, 0.001, []pricing.Point{p(0, 0), p(2, 2)}},
		{"small wiggle dropped", []pricing.Point{p(0, 0), p(1, 0.0001), p(2, 0)}, 0.0003, []pricing.Point{p(0, 0), p(2, 0)}},
		{"corner kept", []pricing.Point{p(0, 0), p(1, 1), p(2, 0)}, 0.0003, []pricing.Point{p(0, 0), p(1, 1), p(2, 0)}},
		{"closed loop keeps far point", []pricing.Point{p(0, 0), p(1, 1), p(0, 0)}, 0.0003, []pricing.Point{p(0, 0), p(1, 1), p(0, 0)}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := simplify(tt.in, tt.tol); !slices.Equal(got, tt.want) {
				t.Fatalf("got %v, want %v", got, tt.want)
			}
		})
	}
}
