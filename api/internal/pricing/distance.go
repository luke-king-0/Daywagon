package pricing

import "math"

// earthRadiusMiles is the mean Earth radius in statute miles.
const earthRadiusMiles = 3958.8

// Point is a WGS84 position in degrees.
type Point struct {
	Lat, Lng float64
}

// Miles is the great-circle (haversine) distance between a and b in statute miles.
func Miles(a, b Point) float64 {
	const rad = math.Pi / 180
	dLat := (b.Lat - a.Lat) * rad
	dLng := (b.Lng - a.Lng) * rad
	h := math.Sin(dLat/2)*math.Sin(dLat/2) +
		math.Cos(a.Lat*rad)*math.Cos(b.Lat*rad)*math.Sin(dLng/2)*math.Sin(dLng/2)
	// Clamp so rounding error near antipodes cannot push Sqrt/Asin out of domain.
	h = math.Min(1, math.Max(0, h))
	return 2 * earthRadiusMiles * math.Asin(math.Sqrt(h))
}
