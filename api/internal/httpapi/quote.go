package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/luke-king-0/ReadyBorrow/api/internal/config"
	"github.com/luke-king-0/ReadyBorrow/api/internal/demand"
	"github.com/luke-king-0/ReadyBorrow/api/internal/pricing"
)

const (
	maxQuoteBody  = 16 << 10
	demandTimeout = 2 * time.Second
	defaultPlan   = "1w"
)

type pointJSON struct {
	Lat float64 `json:"lat"`
	Lng float64 `json:"lng"`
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
		if err := dec.Decode(&req); err != nil || req.Dropoff == nil {
			code := "invalid_json"
			if err == nil {
				code = "invalid_location"
			}
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": code})
			return
		}
		if req.Plan == "" {
			req.Plan = defaultPlan
		}

		in := pricing.Input{
			Hub:        cfg.Hub,
			Dropoff:    pricing.Point{Lat: req.Dropoff.Lat, Lng: req.Dropoff.Lng},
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
			in.Pickup = &pricing.Point{Lat: req.Pickup.Lat, Lng: req.Pickup.Lng}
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
	var miles float64
	for _, t := range res.Trips {
		miles += t.Miles
	}
	ctx, cancel := context.WithTimeout(ctx, demandTimeout)
	defer cancel()
	err := rec.Record(ctx, demand.Entry{
		Dropoff:        in.Dropoff,
		Pickup:         in.Pickup,
		TripMiles:      miles,
		NeedsReview:    res.NeedsReview,
		Plan:           in.Plan,
		BigTotePacks:   in.AddOns.BigTotePacks,
		SmallTotePacks: in.AddOns.SmallTotePacks,
		DollyPacks:     in.AddOns.DollyPacks,
		SelfReturn:     in.SelfReturn,
		Time:           time.Now(),
	})
	if err != nil {
		logErrorKind("demand record failed", err)
	}
}
