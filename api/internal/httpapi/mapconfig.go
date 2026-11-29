package httpapi

import (
	"context"
	"net/http"
	"sync"

	"github.com/luke-king-0/ReadyBorrow/api/internal/config"
	"github.com/luke-king-0/ReadyBorrow/api/internal/mapkey"
)

// mapConfig serves the dev map spike. Prod answers 404 so the view stays hidden there.
// A nil source means startup couldn't build one. The key is cached after the first success only.
func mapConfig(cfg config.Config, src mapkey.Source) http.HandlerFunc {
	var (
		mu     sync.Mutex
		cached string
	)
	return func(w http.ResponseWriter, r *http.Request) {
		if cfg.Stage == "prod" {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "not_found"})
			return
		}
		if src == nil || cfg.MapKeyName == "" || cfg.Region == "" {
			mapUnavailable(w)
			return
		}
		mu.Lock()
		defer mu.Unlock()
		if cached == "" {
			ctx, cancel := context.WithTimeout(r.Context(), lookupTimeout)
			defer cancel()
			v, err := src.Value(ctx, cfg.MapKeyName)
			if err != nil {
				logLookupError("map key lookup failed", err)
				mapUnavailable(w)
				return
			}
			cached = v
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"styleUrl": "https://maps.geo." + cfg.Region + ".amazonaws.com/v2/styles/Standard/descriptor?key=" + cached,
			"stage":    cfg.Stage,
			"hub":      map[string]float64{"lat": cfg.Hub.Lat, "lng": cfg.Hub.Lng},
		})
	}
}

func mapUnavailable(w http.ResponseWriter) {
	writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "map_unavailable"})
}
