package routes

import (
	"math"

	"github.com/luke-king-0/ReadyBorrow/api/internal/pricing"
)

// simplify applies Douglas-Peucker in degrees and always keeps both endpoints.
func simplify(path []pricing.Point, tol float64) []pricing.Point {
	if len(path) < 3 {
		return path
	}
	keep := make([]bool, len(path))
	keep[0], keep[len(path)-1] = true, true
	var walk func(lo, hi int)
	walk = func(lo, hi int) {
		worst, at := 0.0, -1
		for i := lo + 1; i < hi; i++ {
			if d := segDist(path[i], path[lo], path[hi]); d > worst {
				worst, at = d, i
			}
		}
		if at >= 0 && worst > tol {
			keep[at] = true
			walk(lo, at)
			walk(at, hi)
		}
	}
	walk(0, len(path)-1)
	out := make([]pricing.Point, 0, len(path))
	for i, p := range path {
		if keep[i] {
			out = append(out, p)
		}
	}
	return out
}

// segDist is the planar distance from p to segment a-b, treating lng and lat as x and y.
func segDist(p, a, b pricing.Point) float64 {
	dx, dy := b.Lng-a.Lng, b.Lat-a.Lat
	l2 := dx*dx + dy*dy
	if l2 == 0 {
		return math.Hypot(p.Lng-a.Lng, p.Lat-a.Lat)
	}
	t := math.Max(0, math.Min(1, ((p.Lng-a.Lng)*dx+(p.Lat-a.Lat)*dy)/l2))
	return math.Hypot(p.Lng-(a.Lng+t*dx), p.Lat-(a.Lat+t*dy))
}
