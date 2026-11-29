package httpapi

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/aws/smithy-go"
	"github.com/go-chi/chi/v5"

	"github.com/luke-king-0/ReadyBorrow/api/internal/places"
)

const (
	lookupTimeout = 3 * time.Second
	minQueryLen   = 3
	maxQueryLen   = 100
	maxPlaceIDLen = 512
)

type suggestionJSON struct {
	PlaceID string `json:"placeId"`
	Label   string `json:"label"`
}

type placeJSON struct {
	PlaceID string  `json:"placeId"`
	Label   string  `json:"label"`
	Lat     float64 `json:"lat"`
	Lng     float64 `json:"lng"`
}

// suggest and resolve share one failure path. A nil provider means startup couldn't build one.
func suggest(p places.Provider) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		q := strings.TrimSpace(r.URL.Query().Get("q"))
		if n := utf8.RuneCountInString(q); n < minQueryLen || n > maxQueryLen {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_query"})
			return
		}
		if p == nil {
			lookupUnavailable(w, http.StatusServiceUnavailable)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), lookupTimeout)
		defer cancel()
		got, err := p.Suggest(ctx, q)
		if err != nil {
			logLookupError("place suggest failed", err)
			lookupUnavailable(w, http.StatusBadGateway)
			return
		}
		out := make([]suggestionJSON, 0, len(got))
		for _, s := range got {
			out = append(out, suggestionJSON{PlaceID: s.PlaceID, Label: s.Label})
		}
		writeJSON(w, http.StatusOK, map[string]any{"suggestions": out})
	}
}

func resolve(p places.Provider) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id := chi.URLParam(r, "placeId")
		if id == "" || len(id) > maxPlaceIDLen {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_place_id"})
			return
		}
		if p == nil {
			lookupUnavailable(w, http.StatusServiceUnavailable)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), lookupTimeout)
		defer cancel()
		got, err := p.Resolve(ctx, id)
		if errors.Is(err, places.ErrNotFound) {
			slog.Warn("place not found", "kind", "not_found")
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "not_found"})
			return
		}
		if err != nil {
			logLookupError("place resolve failed", err)
			lookupUnavailable(w, http.StatusBadGateway)
			return
		}
		writeJSON(w, http.StatusOK, placeJSON{PlaceID: got.PlaceID, Label: got.Label, Lat: got.Lat, Lng: got.Lng})
	}
}

func lookupUnavailable(w http.ResponseWriter, status int) {
	writeJSON(w, status, map[string]string{"error": "lookup_unavailable"})
}

// logLookupError logs the error kind only: SDK messages can echo the query or place ID.
func logLookupError(msg string, err error) {
	kind := fmt.Sprintf("%T", err)
	var ae smithy.APIError
	if errors.As(err, &ae) {
		kind = ae.ErrorCode()
	}
	slog.Error(msg, "kind", kind)
}
