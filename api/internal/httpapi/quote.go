package httpapi

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"time"

	"github.com/luke-king-0/Daywagon/api/internal/attribution"
	"github.com/luke-king-0/Daywagon/api/internal/config"
	"github.com/luke-king-0/Daywagon/api/internal/demand"
	"github.com/luke-king-0/Daywagon/api/internal/places"
	"github.com/luke-king-0/Daywagon/api/internal/pricing"
	"github.com/luke-king-0/Daywagon/api/internal/routes"
)

const (
	maxBody           = 16 << 10 // JSON request bodies, shared by quote, holds, bookings and waitlist
	demandTimeout     = 500 * time.Millisecond
	defaultPlan       = "1w"
	quotePricingModel = "visit-zones"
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

// quoteTrip is a priced trip plus its full route in longitude/latitude order.
type quoteTrip struct {
	pricing.Trip
	Path [][2]float64 `json:"path"`
}

// quoteResponse is the pricing result with each trip's route added. Its Trips shadows Result.Trips.
type quoteResponse struct {
	PricingModel string `json:"pricingModel"`
	pricing.Result
	Trips []quoteTrip `json:"trips"`
}

type quoteRequest struct {
	DropoffPlaceID string         `json:"dropoffPlaceId"`
	PricingModel   string         `json:"pricingModel"`
	Product        string         `json:"product"`
	Items          map[string]int `json:"items"`
	Dropoff        *pointJSON     `json:"dropoff"`
	Pickup         *pointJSON     `json:"pickup"`
	// SelfPickup means the customer collects the kit, so no dropoff is needed (one sent is ignored).
	SelfPickup bool `json:"selfPickup"`
	// SelfReturn means the customer returns the kit, so no pickup is needed (one sent is ignored).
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
// TODO: When rental defaults change, align quote, hold and booking normalization before updating validation.
func quote(cfg config.Config, rp routes.Provider, rec demand.Recorder, provider places.Provider, rehearsal *TaxRehearsal) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var req quoteRequest
		if !decodeJSON(w, r, maxBody, &req) {
			return
		}
		if req.PricingModel != quotePricingModel {
			writeJSON(w, http.StatusConflict, map[string]string{"error": "pricing_changed", "message": "Reload the page to see current visit prices."})
			return
		}
		if req.SelfPickup && !calendarFor(cfg).Handoff.Enabled {
			writeSelfPickupUnavailable(w)
			return
		}
		// A drop-off sent with selfPickup is ignored, so it is never routed or logged.
		var dropoff *pricing.Point
		if rehearsal != nil && !req.SelfPickup {
			if provider == nil || req.DropoffPlaceID == "" || len(req.DropoffPlaceID) > maxPlaceIDLen {
				writeQuoteError(r.Context(), w, pricing.ErrTaxUnresolved)
				return
			}
			ctx, cancel := context.WithTimeout(r.Context(), lookupTimeout)
			place, err := provider.Resolve(ctx, req.DropoffPlaceID)
			cancel()
			if err != nil || place.PlaceID != req.DropoffPlaceID {
				writeQuoteError(r.Context(), w, pricing.ErrTaxUnresolved)
				return
			}
			dropoff = &pricing.Point{Lat: place.Lat, Lng: place.Lng}
		} else if !req.SelfPickup {
			ok := req.Dropoff != nil
			var d pricing.Point
			if ok {
				d, ok = req.Dropoff.point()
			}
			if !ok {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_location"})
				return
			}
			dropoff = &d
		}
		if req.Product == pricing.Party && req.Plan == "" {
			req.Plan = pricing.PartyPlan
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
		selection := pricing.Input{Product: req.Product, Items: req.Items, Plan: req.Plan, AddOns: addOns, SelfPickup: req.SelfPickup, SelfReturn: req.SelfReturn}
		if err := pricing.ValidateSelection(pcfg, selection); err != nil {
			writeQuoteError(r.Context(), w, err)
			return
		}
		// A pickup sent with selfReturn is ignored, so it is never routed or logged.
		var pickup *pricing.Point
		if !req.SelfReturn && rehearsal != nil && req.Product == pricing.Party {
			pickup = dropoff // Party delivery and collection use the same verified location.
		} else if !req.SelfReturn {
			if req.Product == pricing.Party {
				req.Pickup = req.Dropoff
			}
			if req.Pickup == nil {
				writeQuoteError(r.Context(), w, pricing.ErrPickupRequired)
				return
			}
			p, ok := req.Pickup.point()
			if !ok {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_location"})
				return
			}
			pickup = &p
		}
		if (dropoff != nil && !validPoint(*dropoff)) || (pickup != nil && !validPoint(*pickup)) {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_location"})
			return
		}
		// Two self-handled stops need no route, so only a quote with a doorstep trip needs the provider.
		if rp == nil && (dropoff != nil || pickup != nil) {
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "route_unavailable"})
			return
		}

		pr, err := priceTrip(r.Context(), cfg.Hub, rp, dropoff, pickup, selection)
		if err != nil {
			writePriceError(r.Context(), w, err)
			return
		}
		if rehearsal != nil {
			pr.res, err = rehearsal.apply(r.Context(), pr, req.DropoffPlaceID)
			if err != nil {
				writeQuoteError(r.Context(), w, err)
				return
			}
		}
		in, res, dropRoute, pickRoute := pr.in, pr.res, pr.dropRoute, pr.pickRoute
		if rec != nil {
			recordDemand(r.Context(), rec, in, res, attribution.Sanitize(req.Source))
		}

		out := quoteResponse{PricingModel: quotePricingModel, Result: res, Trips: make([]quoteTrip, len(res.Trips))}
		for i, t := range res.Trips {
			rt := dropRoute
			if t.Kind == pricing.KindPickup {
				rt = pickRoute
			}
			out.Trips[i] = quoteTrip{Trip: t, Path: make([][2]float64, len(rt.Path))}
			for j, point := range rt.Path {
				out.Trips[i].Path[j] = [2]float64{point.Lng, point.Lat}
			}
		}
		writeJSON(w, http.StatusOK, out)
	}
}

// priced is a quote with the inputs and routes it came from.
type priced struct {
	in        pricing.Input
	res       pricing.Result
	dropRoute *routes.Route
	pickRoute *routes.Route
}

// routeError marks a failed route lookup, so writePriceError can tell it from a pricing error.
type routeError struct{ err error }

func (e routeError) Error() string { return e.err.Error() }
func (e routeError) Unwrap() error { return e.err }

// priceTrip routes the hub to the drop-off (nil when selfPickup) and pickup (nil when selfReturn) and prices the
// trip. A skipped stop has no route lookup, distance fee or review check. The quote and booking handlers share
// it, so a booking is priced exactly as it was quoted. A point farther from the hub than the service radius
// fails with pricing.ErrOutOfArea before any route lookup is paid for.
func priceTrip(ctx context.Context, hub pricing.Point, rp routes.Provider, dropoff, pickup *pricing.Point, in pricing.Input) (priced, error) {
	maxMiles := pricing.DefaultConfig().MaxServiceMiles
	if (dropoff != nil && pricing.Miles(hub, *dropoff) > maxMiles) || (pickup != nil && pricing.Miles(hub, *pickup) > maxMiles) {
		return priced{}, pricing.ErrOutOfArea
	}
	dropRoute, pickRoute, err := fetchRoutes(ctx, rp, hub, dropoff, pickup)
	if err != nil {
		return priced{}, routeError{err}
	}
	if dropRoute != nil {
		in.DropoffMiles = dropRoute.Miles()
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

// writePriceError answers a priceTrip failure: route lookups map to 422 or 502, anything else as a quote error
// (400 out_of_area for a point beyond the service radius).
func writePriceError(ctx context.Context, w http.ResponseWriter, err error) {
	var re routeError
	if errors.As(err, &re) {
		if onlyNoRoute(re.err) {
			// A customer's address with no drivable route: user input, answered 422, not an outage.
			logOperationWarn(ctx, "quote.route", "lookup", "no_route", "route lookup found no route", re.err)
			writeJSON(w, http.StatusUnprocessableEntity, map[string]string{"error": "no_route"})
			return
		}
		logErrorKind(ctx, "route lookup failed", re.err)
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": "route_unavailable"})
		return
	}
	writeQuoteError(ctx, w, err)
}

// fetchRoutes looks up hub to each stop that is set, concurrently. A nil stop is not looked up.
func fetchRoutes(ctx context.Context, rp routes.Provider, hub pricing.Point, dropoff, pickup *pricing.Point) (drop, pick *routes.Route, err error) {
	var wg sync.WaitGroup
	var dropErr, pickErr error
	one := func(to pricing.Point) (routes.Route, error) {
		ctx, cancel := context.WithTimeout(ctx, lookupTimeout)
		defer cancel()
		return rp.Route(ctx, hub, to)
	}
	if dropoff != nil {
		var dr routes.Route
		wg.Go(func() {
			dr, dropErr = one(*dropoff)
			drop = &dr
		})
	}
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

func writeQuoteError(ctx context.Context, w http.ResponseWriter, err error) {
	if errors.Is(err, pricing.ErrTaxUnresolved) {
		writeJSON(w, http.StatusUnprocessableEntity, map[string]string{"error": "tax_unresolved"})
		return
	}
	codes := []struct {
		err  error
		code string
	}{
		{pricing.ErrPartyPickupMinimum, "party_pickup_minimum"},
		{pricing.ErrPartyMinimum, "party_delivery_minimum"},
		{pricing.ErrPartyItems, "invalid_party_items"},
		{pricing.ErrInvalidPlan, "invalid_plan"},
		{pricing.ErrInvalidAddOns, "invalid_add_ons"},
		{pricing.ErrPickupRequired, "pickup_required"},
		{pricing.ErrOutOfArea, "out_of_area"},
	}
	for _, c := range codes {
		if errors.Is(err, c.err) {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": c.code})
			return
		}
	}
	logErrorKind(ctx, "quote failed", err)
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
		DropoffMiles: dropoff,
		TripMiles:    dropoff + pickup,
		NeedsReview:  res.NeedsReview,
		Plan:         in.Plan, Product: in.Product, Items: in.Items,
		BigTotePacks:   in.AddOns.BigTotePacks,
		SmallTotePacks: in.AddOns.SmallTotePacks,
		DollyPacks:     in.AddOns.DollyPacks,
		SelfReturn:     in.SelfReturn,
		SelfPickup:     in.SelfPickup,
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
		logErrorKind(ctx, "demand record failed", err)
	}
}
