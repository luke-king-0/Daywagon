package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"time"

	"github.com/luke-king-0/ReadyBorrow/api/internal/config"
	"github.com/luke-king-0/ReadyBorrow/api/internal/demand"
	"github.com/luke-king-0/ReadyBorrow/api/internal/pricing"
)

const (
	maxQuoteBody  = 16 << 10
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

type quoteRequest struct {
	Dropoff    *pointJSON `json:"dropoff"`
	Pickup     *pointJSON `json:"pickup"`
	SelfReturn bool       `json:"selfReturn"`
	Plan       string     `json:"plan"`
	AddOns     struct {
		BigTotes   int `json:"bigTotes"`
		SmallTotes int `json:"smallTotes"`
		Dollies    int `json:"dollies"`
	} `json:"addOns"`
}

// quote prices a request and logs a demand entry. A nil recorder skips logging.
func quote(cfg config.Config, rec demand.Recorder) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var req quoteRequest
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxQuoteBody))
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

		in := pricing.Input{
			Hub:        cfg.Hub,
			Dropoff:    dropoff,
			SelfReturn: req.SelfReturn,
			Plan:       req.Plan,
			AddOns: pricing.AddOns{
				BigTotePacks:   req.AddOns.BigTotes,
				SmallTotePacks: req.AddOns.SmallTotes,
				DollyPacks:     req.AddOns.Dollies,
			},
		}
		// A pickup sent with selfReturn is ignored, so it is never priced or logged.
		if !req.SelfReturn && req.Pickup != nil {
			p, ok := req.Pickup.point()
			if !ok {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_location"})
				return
			}
			in.Pickup = &p
		}

		res, err := pricing.Quote(pricing.DefaultConfig(), in)
		if err != nil {
			writeQuoteError(w, err)
			return
		}
		if rec != nil {
			recordDemand(r.Context(), rec, in, res)
		}
		writeJSON(w, http.StatusOK, res)
	}
}

func writeQuoteError(w http.ResponseWriter, err error) {
	codes := []struct {
		err  error
		code string
	}{
		{pricing.ErrInvalidLocation, "invalid_location"},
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
func recordDemand(ctx context.Context, rec demand.Recorder, in pricing.Input, res pricing.Result) {
	var dropoff, pickup float64
	var hasPickup bool
	for _, t := range res.Trips {
		switch t.Kind {
		case pricing.KindDropoff:
			dropoff = t.Miles
		case pricing.KindPickup:
			pickup, hasPickup = t.Miles, true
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
