package httpapi

import (
	"context"
	"net/http"
	"time"

	"github.com/luke-king-0/ReadyBorrow/api/internal/funnel"
)

const maxEventBody = 1 << 10

// recordEvent adds one to the day's count of a funnel step. It stores and logs nothing about the visitor.
func recordEvent(counter funnel.Counter) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Name    string `json:"name"`
			Product string `json:"product"`
		}
		if !decodeJSON(w, r, maxEventBody, &req) {
			return
		}
		if !funnel.Valid(req.Name) {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_event"})
			return
		}
		name := req.Name
		switch req.Product {
		case "", "moving", "moving-kit":
		case "party":
			name = "party_" + req.Name
		default:
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_event"})
			return
		}
		if counter == nil {
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "events_unavailable"})
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), lookupTimeout)
		defer cancel()
		if err := counter.Add(ctx, name, time.Now()); err != nil {
			logErrorKind(ctx, "funnel count failed", err)
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "events_unavailable"})
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
}
