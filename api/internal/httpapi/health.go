package httpapi

import (
	"net/http"

	"github.com/luke-king-0/Daywagon/api/internal/config"
)

func health(cfg config.Config) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok", "version": cfg.Version})
	}
}
