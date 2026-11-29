package routes

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/aws/aws-sdk-go-v2/service/georoutes"
	"github.com/aws/aws-sdk-go-v2/service/georoutes/types"

	"github.com/luke-king-0/ReadyBorrow/api/internal/pricing"
)

type fakeClient struct {
	in  *georoutes.CalculateRoutesInput
	out *georoutes.CalculateRoutesOutput
	err error
}

func (f *fakeClient) CalculateRoutes(_ context.Context, in *georoutes.CalculateRoutesInput, _ ...func(*georoutes.Options)) (*georoutes.CalculateRoutesOutput, error) {
	f.in = in
	return f.out, f.err
}

func leg(dist int64, line ...[]float64) types.RouteLeg {
	return types.RouteLeg{
		Geometry: &types.RouteLegGeometry{LineString: line},
		VehicleLegDetails: &types.RouteVehicleLegDetails{
			Summary: &types.RouteVehicleSummary{Overview: &types.RouteVehicleOverviewSummary{Distance: dist}},
		},
	}
}

func routeOut(legs ...types.RouteLeg) *georoutes.CalculateRoutesOutput {
	return &georoutes.CalculateRoutesOutput{Routes: []types.Route{{Legs: legs}}}
}

func TestRouteRequestShape(t *testing.T) {
	f := &fakeClient{out: routeOut(leg(1000, []float64{-84.2, 39.0}, []float64{-84.1, 39.1}))}
	_, err := newAWS(f).Route(context.Background(), pricing.Point{Lat: 39.028, Lng: -84.218}, pricing.Point{Lat: 39.5, Lng: -84.0})
	if err != nil {
		t.Fatal(err)
	}
	in := f.in
	if !slices.Equal(in.Origin, []float64{-84.218, 39.028}) || !slices.Equal(in.Destination, []float64{-84.0, 39.5}) {
		t.Fatalf("origin %v destination %v, want [lng lat]", in.Origin, in.Destination)
	}
	if in.TravelMode != types.RouteTravelModeCar || in.LegGeometryFormat != types.GeometryFormatSimple {
		t.Fatalf("mode %q format %q", in.TravelMode, in.LegGeometryFormat)
	}
	if in.DepartNow != nil || in.DepartureTime != nil || in.ArrivalTime != nil || in.Traffic != nil {
		t.Fatalf("time or traffic options set: %+v", in)
	}
	if in.Avoid == nil || in.Avoid.Ferries == nil || !*in.Avoid.Ferries {
		t.Fatalf("ferries not avoided: %+v", in.Avoid)
	}
	if !slices.Equal(in.LegAdditionalFeatures, []types.RouteLegAdditionalFeature{types.RouteLegAdditionalFeatureSummary}) {
		t.Fatalf("features = %v", in.LegAdditionalFeatures)
	}
}

func TestRouteSumsLegsAndJoinsPaths(t *testing.T) {
	f := &fakeClient{out: routeOut(
		leg(8046, []float64{-84.2, 39.0}, []float64{-84.1, 39.1}),
		leg(8047, []float64{-84.1, 39.1}, []float64{-84.0, 39.2}),
	)}
	r, err := newAWS(f).Route(context.Background(), pricing.Point{}, pricing.Point{})
	if err != nil {
		t.Fatal(err)
	}
	if r.Meters != 16093 {
		t.Fatalf("meters = %v", r.Meters)
	}
	if got := r.Miles(); got < 9.999 || got > 10.001 {
		t.Fatalf("miles = %v", got)
	}
	// The joint is not duplicated; the points are collinear so simplification keeps only the ends.
	want := []pricing.Point{{Lat: 39.0, Lng: -84.2}, {Lat: 39.2, Lng: -84.0}}
	if !slices.Equal(r.Path, want) {
		t.Fatalf("path = %v, want %v", r.Path, want)
	}
}

func TestRouteSimplifiesPath(t *testing.T) {
	f := &fakeClient{out: routeOut(leg(5000,
		[]float64{0, 0}, []float64{0.1, 0.00001}, []float64{0.2, 0}, []float64{0.3, 0.1},
	))}
	r, err := newAWS(f).Route(context.Background(), pricing.Point{}, pricing.Point{})
	if err != nil {
		t.Fatal(err)
	}
	want := []pricing.Point{{Lat: 0, Lng: 0}, {Lat: 0, Lng: 0.2}, {Lat: 0.1, Lng: 0.3}}
	if !slices.Equal(r.Path, want) {
		t.Fatalf("path = %v, want %v", r.Path, want)
	}
}

func TestRouteErrors(t *testing.T) {
	boom := errors.New("boom")
	for name, tc := range map[string]struct {
		f    *fakeClient
		want error
	}{
		"client error":   {&fakeClient{err: boom}, boom},
		"no routes":      {&fakeClient{out: &georoutes.CalculateRoutesOutput{}}, ErrNoRoute},
		"no geometry":    {&fakeClient{out: routeOut(leg(1))}, ErrNoRoute},
		"leg has no sum": {&fakeClient{out: routeOut(types.RouteLeg{Geometry: &types.RouteLegGeometry{}})}, ErrIncompleteLeg},
		"no legs":        {&fakeClient{out: routeOut()}, ErrNoRoute},
		"nil summary": {&fakeClient{out: routeOut(types.RouteLeg{
			Geometry:          &types.RouteLegGeometry{LineString: [][]float64{{0, 0}, {1, 1}}},
			VehicleLegDetails: &types.RouteVehicleLegDetails{},
		})}, ErrIncompleteLeg},
		"nil overview": {&fakeClient{out: routeOut(types.RouteLeg{
			Geometry:          &types.RouteLegGeometry{LineString: [][]float64{{0, 0}, {1, 1}}},
			VehicleLegDetails: &types.RouteVehicleLegDetails{Summary: &types.RouteVehicleSummary{}},
		})}, ErrIncompleteLeg},
		"short position": {&fakeClient{out: routeOut(leg(1000, []float64{-84.2}, []float64{-84.1, 39.1}))}, ErrMalformedPosition},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := newAWS(tc.f).Route(context.Background(), pricing.Point{}, pricing.Point{})
			if err == nil || (tc.want != nil && !errors.Is(err, tc.want)) {
				t.Fatalf("err = %v, want %v", err, tc.want)
			}
		})
	}
}

func TestRouteSinglePointIsFree(t *testing.T) {
	from, to := pricing.Point{Lat: 39, Lng: -84}, pricing.Point{Lat: 39.0001, Lng: -84}
	for name, l := range map[string]types.RouteLeg{
		"one point":     leg(0, []float64{-84, 39}),
		"zero distance": leg(0, []float64{-84, 39}, []float64{-84, 39}),
	} {
		t.Run(name, func(t *testing.T) {
			r, err := newAWS(&fakeClient{out: routeOut(l)}).Route(context.Background(), from, to)
			if err != nil {
				t.Fatal(err)
			}
			if r.Meters != 0 || !slices.Equal(r.Path, []pricing.Point{from, to}) {
				t.Fatalf("route = %+v", r)
			}
		})
	}
}
