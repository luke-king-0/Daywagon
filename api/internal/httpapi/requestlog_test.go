package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/aws/aws-lambda-go/events"
	"github.com/awslabs/aws-lambda-go-api-proxy/httpadapter"
	"github.com/go-chi/chi/v5"

	"github.com/luke-king-0/ReadyBorrow/api/internal/bookings"
	"github.com/luke-king-0/ReadyBorrow/api/internal/config"
	"github.com/luke-king-0/ReadyBorrow/api/internal/reqlog"
)

func requestLogBuffer(t *testing.T) *bytes.Buffer {
	t.Helper()
	buf := new(bytes.Buffer)
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(buf, nil)))
	t.Cleanup(func() { slog.SetDefault(old) })
	return buf
}

func readRequestLogs(t *testing.T, buf *bytes.Buffer) []map[string]any {
	t.Helper()
	var records []map[string]any
	dec := json.NewDecoder(buf)
	for {
		var record map[string]any
		if err := dec.Decode(&record); errors.Is(err, io.EOF) {
			return records
		} else if err != nil {
			t.Fatalf("decode log: %v", err)
		}
		records = append(records, record)
	}
}

func TestRequestLogsUseGatewayIDAndMatchedTemplate(t *testing.T) {
	buf := requestLogBuffer(t)
	p := &fakeProvider{err: errors.New("private-provider-value")}
	router := NewRouter(config.Config{}, p, nil, nil, nil, nil, nil, nil, nil, nil, nil)
	adapter := httpadapter.NewV2(router)
	path := "/api/places/privatePlaceId"
	response, err := adapter.ProxyWithContext(context.Background(), events.APIGatewayV2HTTPRequest{
		Version: "2.0", RawPath: path, RawQueryString: "q=private-query-value",
		Headers: map[string]string{"X-Request-Id": "private-spoofed-id"},
		RequestContext: events.APIGatewayV2HTTPRequestContext{
			RequestID: "gateway-id",
			HTTP:      events.APIGatewayV2HTTPRequestContextHTTPDescription{Method: http.MethodGet, Path: path},
		},
	})
	if err != nil || response.StatusCode != http.StatusBadGateway || response.Headers["X-Request-Id"] != "gateway-id" {
		t.Fatalf("response status=%d request_id=%q err=%v", response.StatusCode, response.Headers["X-Request-Id"], err)
	}
	for _, secret := range []string{"private-provider-value", "privatePlaceId", "private-query-value", "private-spoofed-id"} {
		if strings.Contains(buf.String(), secret) {
			t.Errorf("logs contain %q", secret)
		}
	}
	records := readRequestLogs(t, buf)
	if len(records) != 2 || records[0]["event"] != "dependency.error" || records[0]["request_id"] != "gateway-id" {
		t.Fatalf("dependency error and completion logs = %v", records)
	}
	request := records[1]
	if request["event"] != "http.request" || request["route"] != "/api/places/{placeId}" || request["method"] != http.MethodGet ||
		request["status"] != float64(http.StatusBadGateway) || request["level"] != "ERROR" || request["request_id"] != "gateway-id" {
		t.Fatalf("request log = %v", request)
	}
	if duration, ok := request["duration_ms"].(float64); !ok || duration < 0 {
		t.Errorf("duration_ms = %v", request["duration_ms"])
	}
}

func TestRequestLogsUnmatchedAndGuardRejections(t *testing.T) {
	buf := requestLogBuffer(t)
	guard := WithOriginGuard(func(next http.Handler) http.Handler { return VerifyOrigin(next, "test-origin-value") })
	router := NewRouter(config.Config{}, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, guard)
	var previousID string
	for _, tc := range []struct {
		name, method, path, origin, route, loggedMethod, allow string
		status                                                 int
	}{
		{"guard", http.MethodGet, "/api/health", "wrong-value", "origin_guard", http.MethodGet, "", http.StatusForbidden},
		{"unknown", http.MethodGet, "/api/private-unmatched", "test-origin-value", "unmatched", http.MethodGet, "", http.StatusNotFound},
		{"disallowed", http.MethodPost, "/api/health", "test-origin-value", "unmatched", http.MethodPost, http.MethodGet, http.StatusMethodNotAllowed},
		{"custom method", "PRIVATE-METHOD", "/api/health", "test-origin-value", "unmatched", "OTHER", http.MethodGet, http.StatusMethodNotAllowed},
		{"matched", http.MethodGet, "/api/health", "test-origin-value", "/api/health", http.MethodGet, "", http.StatusOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(tc.method, tc.path+"?q=private-query", nil)
			req.Header.Set("X-Request-Id", "private-id")
			req.Header.Set(originVerifyHeader, tc.origin)
			w := httptest.NewRecorder()
			router.ServeHTTP(w, req)
			id := w.Header().Get("X-Request-Id")
			if w.Code != tc.status || w.Header().Get("Allow") != tc.allow || id == "" || id == "private-id" || id == previousID {
				t.Fatalf("status=%d Allow=%q request_id=%q", w.Code, w.Header().Get("Allow"), id)
			}
			previousID = id
			for _, secret := range []string{"private-unmatched", "private-query", "private-id", "test-origin-value", "wrong-value", "PRIVATE-METHOD"} {
				if strings.Contains(buf.String(), secret) {
					t.Errorf("logs contain %q", secret)
				}
			}
			records := readRequestLogs(t, buf)
			if len(records) != 1 || records[0]["event"] != "http.request" || records[0]["route"] != tc.route ||
				records[0]["method"] != tc.loggedMethod || records[0]["status"] != float64(tc.status) || records[0]["request_id"] != id {
				t.Fatalf("request logs = %v", records)
			}
		})
	}
}

func TestRequestLogsRecoverWithoutLoggingPanicOrChangingStartedResponse(t *testing.T) {
	buf := requestLogBuffer(t)
	router := chi.NewRouter()
	router.Use(captureRoute)
	router.Get("/before/{id}", func(http.ResponseWriter, *http.Request) { panic([]string{"private-panic"}) })
	router.Get("/after/{id}", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusAccepted)
		_, _ = io.WriteString(w, "started")
		w.(http.Flusher).Flush()
		panic("private-panic")
	})
	for _, tc := range []struct {
		path, route, body string
		status            int
	}{
		{"/before/token", "/before/{id}", "{\"error\":\"internal_error\"}\n", http.StatusInternalServerError},
		{"/after/token", "/after/{id}", "started", http.StatusAccepted},
	} {
		w := httptest.NewRecorder()
		logRequests(router).ServeHTTP(w, httptest.NewRequest(http.MethodGet, tc.path, nil))
		if w.Code != tc.status || w.Body.String() != tc.body {
			t.Fatalf("status=%d body=%q", w.Code, w.Body.String())
		}
		if strings.Contains(buf.String(), "private-panic") || strings.Contains(buf.String(), tc.path) {
			t.Errorf("request log contains panic or path data")
		}
		records := readRequestLogs(t, buf)
		if len(records) != 1 || records[0]["event"] != "http.request" || records[0]["kind"] != "panic" || records[0]["level"] != "ERROR" ||
			records[0]["route"] != tc.route || records[0]["status"] != float64(tc.status) || records[0]["request_id"] != w.Header().Get("X-Request-Id") {
			t.Fatalf("panic logs = %v", records)
		}
	}

	t.Run("ErrAbortHandler re-panics and logs aborted warning", func(t *testing.T) {
		buf.Reset()
		abortRouter := chi.NewRouter()
		abortRouter.Use(captureRoute)
		abortRouter.Get("/abort/{id}", func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) })
		w := httptest.NewRecorder()
		var panicked any
		func() {
			defer func() { panicked = recover() }()
			logRequests(abortRouter).ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/abort/token", nil))
		}()
		if panicked != http.ErrAbortHandler {
			t.Fatalf("panic = %v, want http.ErrAbortHandler", panicked)
		}
		if w.Body.Len() != 0 {
			t.Fatalf("body = %q, want empty", w.Body.String())
		}
		records := readRequestLogs(t, buf)
		if len(records) != 1 || records[0]["event"] != "http.request" || records[0]["kind"] != "aborted" || records[0]["level"] != "WARN" ||
			records[0]["route"] != "/abort/{id}" || records[0]["request_id"] != w.Header().Get("X-Request-Id") {
			t.Fatalf("aborted logs = %v", records)
		}
	})
}

// A 4xx or 5xx request line carries the API's error code, and the booking id once a handler knows it. A success line
// has no error_code.
func TestRequestLogCarriesErrorCodeAndBookingID(t *testing.T) {
	buf := new(bytes.Buffer)
	old := slog.Default()
	slog.SetDefault(slog.New(reqlog.NewHandler(slog.NewJSONHandler(buf, nil))))
	t.Cleanup(func() { slog.SetDefault(old) })
	router := NewRouter(config.Config{}, nil, nil, nil, nil, nil, nil, bookings.NewMemory(), nil, nil, nil)

	id := strings.Repeat("a", 32)
	for _, path := range []string{"/api/bookings/not-an-id", "/api/bookings/" + id, "/api/health"} {
		router.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, path, nil))
	}
	var lines []map[string]any
	for _, rec := range readRequestLogs(t, buf) {
		if rec["event"] == "http.request" {
			lines = append(lines, rec)
		}
	}
	if len(lines) != 3 {
		t.Fatalf("request lines = %v", lines)
	}
	if lines[0]["status"] != float64(400) || lines[0]["error_code"] != "invalid_booking" || lines[0]["booking_id"] != nil {
		t.Errorf("invalid id line = %v", lines[0])
	}
	if lines[1]["status"] != float64(401) || lines[1]["error_code"] != "verification_required" || lines[1]["booking_id"] != nil {
		t.Errorf("unknown booking line = %v", lines[1])
	}
	if lines[2]["status"] != float64(200) || lines[2]["error_code"] != nil || lines[2]["booking_id"] != nil {
		t.Errorf("health line = %v", lines[2])
	}
}
