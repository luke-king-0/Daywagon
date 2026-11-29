package pricing

import (
	"math"
	"testing"
)

func TestMiles(t *testing.T) {
	amelia := Point{39.028, -84.218}
	batavia := Point{39.077, -84.177}
	tests := []struct {
		name      string
		a, b      Point
		want, tol float64
	}{
		{"same point", amelia, amelia, 0, 0},
		{"amelia to batavia", amelia, batavia, 4, 0.5},
		{"symmetric", batavia, amelia, 4, 0.5},
		{"one degree of latitude", Point{0, 0}, Point{1, 0}, earthRadiusMiles * math.Pi / 180, 1e-9},
		{"antipodes stay finite", Point{0, 0}, Point{0, 180}, earthRadiusMiles * math.Pi, 1e-6},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := Miles(tt.a, tt.b); math.Abs(got-tt.want) > tt.tol {
				t.Fatalf("Miles = %v, want %v ± %v", got, tt.want, tt.tol)
			}
		})
	}
}
