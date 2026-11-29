package httpapi

import (
	"math"
	"slices"
	"testing"

	"github.com/luke-king-0/ReadyBorrow/api/internal/pricing"
)

// line is a path due north from the equator: one degree of latitude is about 69.09 mi.
func line(lats ...float64) []pricing.Point {
	out := make([]pricing.Point, len(lats))
	for i, l := range lats {
		out[i] = pricing.Point{Lat: l, Lng: -84}
	}
	return out
}

func TestSplitPathAllFree(t *testing.T) {
	path := line(0, 0.1, 0.2)
	for _, miles := range []float64{5, 12} {
		free, paid := splitPath(path, miles, 12)
		if len(free) != 3 || paid == nil || len(paid) != 0 {
			t.Fatalf("miles %v: free %v paid %v", miles, free, paid)
		}
	}
	if free, paid := splitPath(nil, 5, 12); len(free) != 0 || paid == nil {
		t.Fatalf("empty path: %v %v", free, paid)
	}
}

func TestSplitPathMidSegment(t *testing.T) {
	// One segment, 24 road mi, 12 free: the cut is at half the path.
	free, paid := splitPath(line(0, 1), 24, 12)
	want := [2]float64{-84, 0.5}
	if len(free) != 2 || len(paid) != 2 || free[1] != want || paid[0] != want || paid[1] != [2]float64{-84, 1} {
		t.Fatalf("free %v paid %v", free, paid)
	}
}

func TestSplitPathScalesToRoadMiles(t *testing.T) {
	// Path length is about 69 mi but road distance says 36: free 12 is a third of the way along.
	free, paid := splitPath(line(0, 1), 36, 12)
	if math.Abs(free[1][1]-1.0/3) > 1e-9 || len(paid) != 2 {
		t.Fatalf("free %v paid %v", free, paid)
	}
}

func TestSplitPathExactBoundary(t *testing.T) {
	// The cut lands on the middle vertex: it ends the free path and starts the paid one, once.
	free, paid := splitPath(line(0, 0.5, 1), 24, 12)
	mid := [2]float64{-84, 0.5}
	if len(free) != 2 || free[1] != mid || !slices.Equal(paid, [][2]float64{mid, {-84, 1}}) {
		t.Fatalf("free %v paid %v", free, paid)
	}
}

func TestSplitPathSecondSegment(t *testing.T) {
	free, paid := splitPath(line(0, 0.25, 1), 40, 12)
	if len(free) != 3 || len(paid) != 2 || free[2] != paid[0] || free[2][1] <= 0.25 || free[2][1] >= 1 {
		t.Fatalf("free %v paid %v", free, paid)
	}
}

func TestSplitPathDuplicatedVertexAtSplit(t *testing.T) {
	// The middle vertex repeats and the cut lands on it: neither part repeats it.
	free, paid := splitPath(line(0, 0.5, 0.5, 1), 24, 12)
	mid := [2]float64{-84, 0.5}
	if !slices.Equal(free, [][2]float64{{-84, 0}, mid}) || !slices.Equal(paid, [][2]float64{mid, {-84, 1}}) {
		t.Fatalf("free %v paid %v", free, paid)
	}
}

func TestSplitPathOnVertexHasNoDuplicate(t *testing.T) {
	free, paid := splitPath(line(0, 0.25, 0.5, 1), 24, 12)
	for i := 1; i < len(free); i++ {
		if free[i] == free[i-1] {
			t.Fatalf("duplicate in free %v", free)
		}
	}
	if free[len(free)-1] != paid[0] || len(paid) != 2 {
		t.Fatalf("free %v paid %v", free, paid)
	}
}
