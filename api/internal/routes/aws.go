package routes

import (
	"context"

	"github.com/aws/aws-sdk-go-v2/service/georoutes"
	"github.com/aws/aws-sdk-go-v2/service/georoutes/types"

	"github.com/luke-king-0/ReadyBorrow/api/internal/pricing"
)

// simplifyTolerance is about 33 m in degrees: invisible on the map, much smaller payloads.
const simplifyTolerance = 0.0003

var avoidFerries = true

// client is the slice of the geo-routes client we use, so tests can fake it.
type client interface {
	CalculateRoutes(ctx context.Context, in *georoutes.CalculateRoutesInput, optFns ...func(*georoutes.Options)) (*georoutes.CalculateRoutesOutput, error)
}

// AWS is a Provider backed by Amazon Location Routes V2.
type AWS struct {
	c client
}

// NewAWS wraps a geo-routes client.
func NewAWS(c *georoutes.Client) *AWS {
	return newAWS(c)
}

func newAWS(c client) *AWS {
	return &AWS{c: c}
}

// Route runs CalculateRoutes for a car with no departure time and no traffic options (the cheapest tier).
// Summary is requested only to get each leg's distance.
func (a *AWS) Route(ctx context.Context, from, to pricing.Point) (Route, error) {
	out, err := a.c.CalculateRoutes(ctx, &georoutes.CalculateRoutesInput{
		// Positions are [lon, lat].
		Origin:                []float64{from.Lng, from.Lat},
		Destination:           []float64{to.Lng, to.Lat},
		TravelMode:            types.RouteTravelModeCar,
		LegGeometryFormat:     types.GeometryFormatSimple,
		Avoid:                 &types.RouteAvoidanceOptions{Ferries: &avoidFerries},
		LegAdditionalFeatures: []types.RouteLegAdditionalFeature{types.RouteLegAdditionalFeatureSummary},
	})
	if err != nil {
		return Route{}, err
	}
	if len(out.Routes) == 0 || len(out.Routes[0].Legs) == 0 {
		return Route{}, ErrNoRoute
	}
	var meters float64
	var path []pricing.Point
	for _, leg := range out.Routes[0].Legs {
		if leg.Geometry == nil || leg.VehicleLegDetails == nil || leg.VehicleLegDetails.Summary == nil || leg.VehicleLegDetails.Summary.Overview == nil {
			return Route{}, ErrIncompleteLeg
		}
		meters += float64(leg.VehicleLegDetails.Summary.Overview.Distance)
		for _, c := range leg.Geometry.LineString {
			if len(c) < 2 {
				return Route{}, ErrMalformedPosition
			}
			p := pricing.Point{Lat: c[1], Lng: c[0]}
			// Adjacent legs share a joint point.
			if len(path) > 0 && path[len(path)-1] == p {
				continue
			}
			path = append(path, p)
		}
	}
	if len(path) < 2 {
		// A trip to the hub itself has no distance: it is free, not unroutable.
		if meters == 0 || len(path) == 1 {
			return Route{Path: []pricing.Point{from, to}}, nil
		}
		return Route{}, ErrNoRoute
	}
	return Route{Meters: meters, Path: simplify(path, simplifyTolerance)}, nil
}
