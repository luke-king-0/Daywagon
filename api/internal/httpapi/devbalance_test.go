package httpapi

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/luke-king-0/ReadyBorrow/api/internal/balance"
	"github.com/luke-king-0/ReadyBorrow/api/internal/config"
)

func TestDevRunBalanceOnlyOnLocal(t *testing.T) {
	ran := 0
	run := func(context.Context) (balance.Summary, error) { ran++; return balance.Summary{Paid: 2}, nil }
	for stage, want := range map[string]int{"local": http.StatusOK, "dev": http.StatusNotFound, "prod": http.StatusNotFound} {
		h := NewRouter(config.Config{Stage: stage}, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, WithBalanceJob(run))
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/dev/run-balance", nil))
		if rec.Code != want {
			t.Errorf("%s: status = %d, want %d", stage, rec.Code, want)
		}
	}
	if ran != 1 {
		t.Fatalf("job ran %d times", ran)
	}
	h := NewRouter(config.Config{Stage: "local"}, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/dev/run-balance", nil))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("no job: status = %d", rec.Code)
	}
}
