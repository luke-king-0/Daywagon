package httpapi

import (
	"bytes"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/luke-king-0/ReadyBorrow/api/internal/config"
)

func TestCSPReportLogsDirectiveAndHostOnly(t *testing.T) {
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })

	for _, tc := range []struct{ body, want string }{
		{`{"csp-report":{"effective-directive":"connect-src","blocked-uri":"https://tiles.example.test/v2/x?key=secret123"}}`, "directive=connect-src blocked=https://tiles.example.test"},
		{`{"csp-report":{"violated-directive":"style-src-attr","blocked-uri":"inline"}}`, "directive=style-src-attr blocked=inline"},
		{`{"csp-report":{"effective-directive":"worker-src","blocked-uri":"blob:https://site.example.test/1234"}}`, "directive=worker-src blocked=blob:"},
		{`{"csp-report":{"effective-directive":"me@example.test","blocked-uri":"555 123 4567"}}`, "directive=other blocked=other"},
	} {
		buf.Reset()
		w := httptest.NewRecorder()
		NewRouter(config.Config{}, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil).ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/api/csp-report", strings.NewReader(tc.body)))
		if w.Code != http.StatusNoContent {
			t.Fatalf("status %d", w.Code)
		}
		if !strings.Contains(buf.String(), tc.want) {
			t.Errorf("log %q, want %q", buf.String(), tc.want)
		}
		for _, leak := range []string{"secret123", "/v2/", "1234", "me@", "555"} {
			if strings.Contains(buf.String(), leak) {
				t.Errorf("log leaks %q: %s", leak, buf.String())
			}
		}
	}
}

func TestCSPReportIgnoresBadBody(t *testing.T) {
	w := httptest.NewRecorder()
	NewRouter(config.Config{}, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil).ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/api/csp-report", strings.NewReader("not json")))
	if w.Code != http.StatusNoContent {
		t.Fatalf("status %d", w.Code)
	}
}
