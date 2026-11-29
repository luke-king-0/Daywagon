package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"time"

	"github.com/luke-king-0/ReadyBorrow/api/internal/funnel"
)

const maxEventBody = 1 << 10

// recordEvent adds one to the day's count of a funnel step. It stores and logs nothing about the visitor.
func recordEvent(counter funnel.Counter) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Name string `json:"name"`
		}
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxEventBody))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_json"})
			return
		}
		if err := dec.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_json"})
			return
		}
		if !funnel.Valid(req.Name) {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_event"})
			return
		}
		if counter == nil {
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "events_unavailable"})
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), lookupTimeout)
		defer cancel()
		if err := counter.Add(ctx, req.Name, time.Now()); err != nil {
			logErrorKind("funnel count failed", err)
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "events_unavailable"})
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
}
