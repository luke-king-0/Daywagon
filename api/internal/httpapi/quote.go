package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"sync"
	"time"

	"github.com/luke-king-0/ReadyBorrow/api/internal/attribution"
	"github.com/luke-king-0/ReadyBorrow/api/internal/config"
	"github.com/luke-king-0/ReadyBorrow/api/internal/demand"
	"github.com/luke-king-0/ReadyBorrow/api/internal/pricing"
	"github.com/luke-king-0/ReadyBorrow/api/internal/routes"
)

const (
	maxBody       = 16 << 10 // JSON request bodies, shared by quote, holds, bookings and waitlist
	demandTimeout = 500 * time.Millisecond
	defaultPlan   = "1w"
)

type pointJSON struct {
	Lat *float64 `json:"lat"`
	Lng *float64 `json:"lng"`
}

// point converts to a pricing point; ok is false when either coordinate was omitted.
func (p pointJSON) point() (pricing.Point, bool) {
	if p.Lat == nil || p.Lng == nil {
		return pricing.Point{}, false
	}
	return pricing.Point{Lat: *p.Lat, Lng: *p.Lng}, true
}

func validPoint(p pricing.Point) bool {
	// Comparisons with NaN are false, so NaN fails the range checks; Inf fails them too.
	return p.Lat >= -90 && p.Lat <= 90 && p.Lng >= -180 && p.Lng <= 180
}

// quoteTrip is a priced trip plus its route, split at the free-mile point.
type quoteTrip struct {
	pricing.Trip
	FreePath [][2]float64 `json:"freePath"`
	PaidPath [][2]float64 `json:"paidPath"`
}

// quoteResponse is the pricing result with each trip's route added. Its Trips shadows Result.Trips.
type quoteResponse struct {
	pricing.Result
	Trips []quoteTrip `json:"trips"`
}

type quoteRequest struct {
	Dropoff    *pointJSON         `json:"dropoff"`
	Pickup     *pointJSON         `json:"pickup"`
	SelfReturn bool               `json:"selfReturn"`
	Plan       string             `json:"plan"`
	AddOns     addOnsJSON         `json:"addOns"`
	Source     attribution.Source `json:"source"`
}

// addOnsJSON is add-on pack counts, as sent to quote and holds.
type addOnsJSON struct {
	BigTotes   int `json:"bigTotes"`
	SmallTotes int `json:"smallTotes"`
	Dollies    int `json:"dollies"`
}

// quote prices a request over road miles and logs a demand entry. A nil recorder skips logging.
func quote(cfg config.Config, rp routes.Provider, rec demand.Recorder) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var req quoteRequest
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBody))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_json"})
			return
		}
		// A second decode must hit EOF, otherwise there is trailing content.
		if err := dec.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_json"})
			return
		}
		var dropoff pricing.Point
		ok := req.Dropoff != nil
		if ok {
			dropoff, ok = req.Dropoff.point()
		}
		if !ok {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_location"})
			return
		}
		if req.Plan == "" {
			req.Plan = defaultPlan
		}

		pcfg := pricing.DefaultConfig()
		addOns := pricing.AddOns{
			BigTotePacks:   req.AddOns.BigTotes,
			SmallTotePacks: req.AddOns.SmallTotes,
			DollyPacks:     req.AddOns.Dollies,
		}
		// Reject bad plans and add-ons before paying for a route lookup.
		if err := pricing.Validate(pcfg, req.Plan, addOns); err != nil {
			writeQuoteError(w, err)
			return
		}
		// A pickup sent with selfReturn is ignored, so it is never routed or logged.
		var pickup *pricing.Point
		if !req.SelfReturn {
			if req.Pickup == nil {
				writeQuoteError(w, pricing.ErrPickupRequired)
				return
			}
			p, ok := req.Pickup.point()
			if !ok {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_location"})
				return
			}
			pickup = &p
		}
		if !validPoint(dropoff) || (pickup != nil && !validPoint(*pickup)) {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_location"})
			return
		}
		if rp == nil {
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "route_unavailable"})
			return
		}

		pr, err := priceTrip(r.Context(), cfg.Hub, rp, dropoff, pickup, req.SelfReturn, req.Plan, addOns)
		if err != nil {
			writePriceError(w, err)
			return
		}
		in, res, dropRoute, pickRoute := pr.in, pr.res, pr.dropRoute, pr.pickRoute
		if rec != nil {
			recordDemand(r.Context(), rec, in, res, attribution.Sanitize(req.Source))
		}

		out := quoteResponse{Result: res, Trips: make([]quoteTrip, len(res.Trips))}
		for i, t := range res.Trips {
			rt, miles := dropRoute, in.DropoffMiles
			if t.Kind == pricing.KindPickup {
				rt, miles = *pickRoute, *in.PickupMiles
			}
			out.Trips[i] = quoteTrip{Trip: t}
			out.Trips[i].FreePath, out.Trips[i].PaidPath = splitPath(rt.Path, miles, float64(pcfg.FreeRoadMilesPerTrip))
		}
		writeJSON(w, http.StatusOK, out)
	}
}

// priced is a quote with the inputs and routes it came from.
type priced struct {
	in        pricing.Input
	res       pricing.Result
	dropRoute routes.Route
	pickRoute *routes.Route
}

// routeError marks a failed route lookup, so writePriceError can tell it from a pricing error.
type routeError struct{ err error }

func (e routeError) Error() string { return e.err.Error() }
func (e routeError) Unwrap() error { return e.err }

// priceTrip routes the hub to the drop-off and pickup (nil when selfReturn) and prices the trip. The quote and
// booking handlers share it, so a booking is priced exactly as it was quoted.
func priceTrip(ctx context.Context, hub pricing.Point, rp routes.Provider, dropoff pricing.Point, pickup *pricing.Point, selfReturn bool, plan string, addOns pricing.AddOns) (priced, error) {
	dropRoute, pickRoute, err := fetchRoutes(ctx, rp, hub, dropoff, pickup)
	if err != nil {
		return priced{}, routeError{err}
	}
	in := pricing.Input{
		DropoffMiles: dropRoute.Miles(),
		SelfReturn:   selfReturn,
		Plan:         plan,
		AddOns:       addOns,
	}
	if pickRoute != nil {
		m := pickRoute.Miles()
		in.PickupMiles = &m
	}
	res, err := pricing.Quote(pricing.DefaultConfig(), in)
	if err != nil {
		return priced{}, err
	}
	return priced{in: in, res: res, dropRoute: dropRoute, pickRoute: pickRoute}, nil
}

// writePriceError answers a priceTrip failure: route lookups map to 422 or 502, anything else as a quote error.
func writePriceError(w http.ResponseWriter, err error) {
	var re routeError
	if errors.As(err, &re) {
		logErrorKind("route lookup failed", re.err)
		if onlyNoRoute(re.err) {
			writeJSON(w, http.StatusUnprocessableEntity, map[string]string{"error": "no_route"})
			return
		}
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": "route_unavailable"})
		return
	}
	writeQuoteError(w, err)
}

// fetchRoutes looks up hub to drop-off and, when pickup is set, hub to pickup, concurrently.
func fetchRoutes(ctx context.Context, rp routes.Provider, hub, dropoff pricing.Point, pickup *pricing.Point) (drop routes.Route, pick *routes.Route, err error) {
	var wg sync.WaitGroup
	var dropErr, pickErr error
	one := func(to pricing.Point) (routes.Route, error) {
		ctx, cancel := context.WithTimeout(ctx, lookupTimeout)
		defer cancel()
		return rp.Route(ctx, hub, to)
	}
	wg.Go(func() { drop, dropErr = one(dropoff) })
	if pickup != nil {
		var pr routes.Route
		wg.Go(func() {
			pr, pickErr = one(*pickup)
			pick = &pr
		})
	}
	wg.Wait()
	return drop, pick, errors.Join(dropErr, pickErr)
}

// onlyNoRoute is true when every failed lookup found no route, so retrying cannot help. Any other failure is an outage.
func onlyNoRoute(err error) bool {
	if j, ok := err.(interface{ Unwrap() []error }); ok {
		for _, e := range j.Unwrap() {
			if !onlyNoRoute(e) {
				return false
			}
		}
		return true
	}
	return errors.Is(err, routes.ErrNoRoute)
}

func writeQuoteError(w http.ResponseWriter, err error) {
	codes := []struct {
		err  error
		code string
	}{
		{pricing.ErrInvalidPlan, "invalid_plan"},
		{pricing.ErrInvalidAddOns, "invalid_add_ons"},
		{pricing.ErrPickupRequired, "pickup_required"},
	}
	for _, c := range codes {
		if errors.Is(err, c.err) {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": c.code})
			return
		}
	}
	logErrorKind("quote failed", err)
	writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "quote_failed"})
}

// recordDemand never fails the quote; a write error is logged by kind only.
func recordDemand(ctx context.Context, rec demand.Recorder, in pricing.Input, res pricing.Result, src attribution.Source) {
	var dropoff, pickup float64
	var hasPickup bool
	for _, t := range res.Trips {
		switch t.Kind {
		case pricing.KindDropoff:
			dropoff = t.RoadMiles
		case pricing.KindPickup:
			pickup, hasPickup = t.RoadMiles, true
		}
	}
	e := demand.Entry{
		DropoffMiles:   dropoff,
		TripMiles:      dropoff + pickup,
		NeedsReview:    res.NeedsReview,
		Plan:           in.Plan,
		BigTotePacks:   in.AddOns.BigTotePacks,
		SmallTotePacks: in.AddOns.SmallTotePacks,
		DollyPacks:     in.AddOns.DollyPacks,
		SelfReturn:     in.SelfReturn,
		Source:         src,
		Time:           time.Now(),
	}
	if hasPickup {
		e.PickupMiles = &pickup
	}
	// A slow table must not hold up the quote.
	ctx, cancel := context.WithTimeout(ctx, demandTimeout)
	defer cancel()
	err := rec.Record(ctx, e)
	if err != nil {
		logErrorKind("demand record failed", err)
	}
}
