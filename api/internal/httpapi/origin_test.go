package httpapi

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestVerifyOrigin(t *testing.T) {
	const testValue = "test-origin-verification-value"
	for name, tc := range map[string]struct {
		expected string
		headers  []string
		status   int
	}{
		"valid":               {testValue, []string{testValue}, http.StatusNoContent},
		"missing":             {testValue, nil, http.StatusForbidden},
		"incorrect":           {testValue, []string{"other-value"}, http.StatusForbidden},
		"duplicates":          {testValue, []string{testValue, testValue}, http.StatusForbidden},
		"combined duplicates": {testValue, []string{testValue + "," + testValue}, http.StatusForbidden},
		"unavailable":         {"", []string{""}, http.StatusForbidden},
		"blank configuration": {" ", []string{" "}, http.StatusForbidden},
	} {
		t.Run(name, func(t *testing.T) {
			called := false
			next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				called = true
				if len(r.Header.Values(originVerifyHeader)) != 0 {
					t.Error("origin header forwarded to router")
				}
				if r.Header.Get("Stripe-Signature") != "signature-for-test" {
					t.Error("Stripe signature header lost")
				}
				w.WriteHeader(http.StatusNoContent)
			})
			req := httptest.NewRequest(http.MethodPost, "/api/stripe/webhook", nil)
			req.Header.Set("Stripe-Signature", "signature-for-test")
			for _, value := range tc.headers {
				req.Header.Add(originVerifyHeader, value)
			}
			w := httptest.NewRecorder()
			VerifyOrigin(next, tc.expected).ServeHTTP(w, req)
			if got := w.Code; got != tc.status {
				t.Errorf("status = %d, want %d", got, tc.status)
			}
			if called != (tc.status == http.StatusNoContent) {
				t.Errorf("downstream called = %v for status %d", called, tc.status)
			}
			if tc.status == http.StatusForbidden &&
				(w.Header().Get("Content-Type") != "application/json" ||
					w.Header().Get("Cache-Control") != "no-store" ||
					errCode(t, w) != "forbidden") {
				t.Error("expected a non-cacheable JSON forbidden response")
			}
		})
	}
}
