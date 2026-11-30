package httpapi

import (
	"crypto/sha256"
	"crypto/subtle"
	"net/http"
	"strings"
)

const originVerifyHeader = "X-Origin-Verify"

// VerifyOrigin rejects requests without the single expected CloudFront origin header. An empty secret denies all
// requests so a configured Lambda can fail closed when the secret cannot be loaded.
func VerifyOrigin(next http.Handler, secret string) http.Handler {
	expected := sha256.Sum256([]byte(secret))
	hasSecret := strings.TrimSpace(secret) != ""
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		values := r.Header.Values(originVerifyHeader)
		// API Gateway HTTP API v2 combines duplicate header values with commas.
		if hasSecret && len(values) == 1 && !strings.Contains(values[0], ",") {
			provided := sha256.Sum256([]byte(values[0]))
			if subtle.ConstantTimeCompare(provided[:], expected[:]) == 1 {
				r.Header.Del(originVerifyHeader)
				next.ServeHTTP(w, r)
				return
			}
		}
		logRoute(r.Context(), "origin_guard")
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "forbidden"})
	})
}
