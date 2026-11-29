package httpapi

import (
	"github.com/luke-king-0/ReadyBorrow/api/internal/pricing"
)

// splitPath cuts path where the free miles end and returns both parts as [lng, lat] lists sharing the split point.
// The route's road distance is proportional to its path length, so the cut sits at free/roadMiles of the path.
// paid is empty (not nil) when the trip is within the free miles.
func splitPath(path []pricing.Point, roadMiles, free float64) (freePath, paidPath [][2]float64) {
	freePath, paidPath = [][2]float64{}, [][2]float64{}
	if len(path) == 0 {
		return
	}
	var total float64
	for i := 1; i < len(path); i++ {
		total += pricing.Miles(path[i-1], path[i])
	}
	if roadMiles <= free || total == 0 {
		for _, p := range path {
			freePath = append(freePath, lngLat(p))
		}
		return
	}
	target := total * free / roadMiles
	var cum float64
	for i := 1; i < len(path); i++ {
		seg := pricing.Miles(path[i-1], path[i])
		if seg == 0 || cum+seg < target {
			cum += seg
			continue
		}
		f := (target - cum) / seg
		a, b := path[i-1], path[i]
		split := pricing.Point{Lat: a.Lat + (b.Lat-a.Lat)*f, Lng: a.Lng + (b.Lng-a.Lng)*f}
		for _, p := range path[:i] {
			freePath = append(freePath, lngLat(p))
		}
		if len(freePath) == 0 || freePath[len(freePath)-1] != lngLat(split) {
			freePath = append(freePath, lngLat(split))
		}
		paidPath = append(paidPath, lngLat(split))
		for _, p := range path[i:] {
			if lngLat(p) != lngLat(split) {
				paidPath = append(paidPath, lngLat(p))
			}
		}
		return
	}
	// Rounding left the target just past the last segment: the whole path is free.
	for _, p := range path {
		freePath = append(freePath, lngLat(p))
	}
	return
}

func lngLat(p pricing.Point) [2]float64 { return [2]float64{p.Lng, p.Lat} }
