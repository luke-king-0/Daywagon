package httpapi

import (
	"context"
	"net/http"

	"github.com/luke-king-0/ReadyBorrow/api/internal/balance"
)

// devRunBalance runs the balance job once, for local testing. It is registered only on stage "local".
func devRunBalance(run func(context.Context) (balance.Summary, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if run == nil {
			unavailable(w, http.StatusServiceUnavailable)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), moneyTimeout)
		defer cancel()
		sum, err := run(ctx)
		if err != nil {
			logErrorKind(ctx, "dev balance run failed", err)
			storeUnavailable(w, "booking_unavailable")
			return
		}
		writeJSON(w, http.StatusOK, sum)
	}
}
