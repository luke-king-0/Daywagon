package main

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-lambda-go/events"
	"github.com/awslabs/aws-lambda-go-api-proxy/httpadapter"

	"github.com/luke-king-0/ReadyBorrow/api/internal/config"
	"github.com/luke-king-0/ReadyBorrow/api/internal/httpapi"
	"github.com/luke-king-0/ReadyBorrow/api/internal/secrets"
)

func TestLambdaOriginVerification(t *testing.T) {
	const testParam = "/rb/dev/origin-verify"
	const testValue = "test-origin-verification-value"
	for name, tc := range map[string]struct {
		param  string
		loader *fakeLoader
		status int
		calls  int
	}{
		"enabled":           {testParam, &fakeLoader{values: map[string]string{testParam: testValue}}, http.StatusOK, 1},
		"disabled":          {"", &fakeLoader{}, http.StatusOK, 0},
		"loader missing":    {testParam, nil, http.StatusForbidden, 0},
		"parameter empty":   {testParam, &fakeLoader{}, http.StatusForbidden, 1},
		"parameter failure": {testParam, &fakeLoader{err: errors.New(testValue)}, http.StatusForbidden, 1},
	} {
		t.Run(name, func(t *testing.T) {
			var log bytes.Buffer
			old := slog.Default()
			slog.SetDefault(slog.New(slog.NewTextHandler(&log, nil)))
			t.Cleanup(func() { slog.SetDefault(old) })

			ctx := context.Background()
			var loader secrets.Loader
			if tc.loader != nil {
				loader = tc.loader
			}
			handler := httpapi.NewRouter(config.Config{Version: "test"}, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil,
				httpapi.WithOriginGuard(originGuard(ctx, tc.param, loader)))
			adapter := httpadapter.NewV2(handler)
			req := events.APIGatewayV2HTTPRequest{
				Version: "2.0",
				RawPath: "/api/health",
				RequestContext: events.APIGatewayV2HTTPRequestContext{
					HTTP: events.APIGatewayV2HTTPRequestContextHTTPDescription{Method: "GET", Path: "/api/health"},
				},
			}
			for i := range 2 {
				want := tc.status
				if i == 0 && tc.param != "" {
					want = http.StatusForbidden
				}
				if i == 1 {
					req.Headers = map[string]string{"x-origin-verify": testValue}
				}
				res, err := adapter.ProxyWithContext(ctx, req)
				if err != nil || res.StatusCode != want {
					t.Fatalf("request %d returned status %d, error %v, want %d", i, res.StatusCode, err, want)
				}
			}
			if tc.loader != nil && tc.loader.calls != tc.calls {
				t.Errorf("secret loader calls = %d, want %d", tc.loader.calls, tc.calls)
			}
			if strings.Contains(log.String(), testValue) {
				t.Error("startup logged the secret value")
			}
		})
	}
}

// seqLoader answers each Get from a script of (value, error) steps; the last step repeats.
type seqLoader struct {
	steps []struct {
		value string
		err   error
	}
	calls int
}

func (s *seqLoader) Get(context.Context, string) (string, error) {
	i := min(s.calls, len(s.steps)-1)
	s.calls++
	return s.steps[i].value, s.steps[i].err
}

func step(value string, err error) struct {
	value string
	err   error
} {
	return struct {
		value string
		err   error
	}{value, err}
}

func TestOriginGuardRetriesMissingSecret(t *testing.T) {
	const param = "/rb/dev/origin-verify"
	const testValue = "retry-origin-value"
	next := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	status := func(h http.Handler, header string) int {
		r, _ := http.NewRequest(http.MethodGet, "/api/health", nil)
		if header != "" {
			r.Header.Set("X-Origin-Verify", header)
		}
		w := &statusRecorder{header: http.Header{}}
		h.ServeHTTP(w, r)
		return w.code
	}
	for name, tc := range map[string]struct {
		steps []struct {
			value string
			err   error
		}
		header    string
		wantFirst int
		wantLater int
		wantCalls int // after the later request, 31 seconds on
	}{
		"transient failure then success": {[]struct {
			value string
			err   error
		}{step("", errors.New("throttled")), step(testValue, nil)}, testValue, 403, 200, 2},
		"persistent failure": {[]struct {
			value string
			err   error
		}{step("", errors.New("denied"))}, testValue, 403, 403, 2},
		"comma secret": {[]struct {
			value string
			err   error
		}{step("a,b", nil)}, "a,b", 403, 403, 2},
		"padded secret is trimmed": {[]struct {
			value string
			err   error
		}{step("  "+testValue+"\n", nil)}, testValue, 200, 200, 1},
	} {
		t.Run(name, func(t *testing.T) {
			var log bytes.Buffer
			old := slog.Default()
			slog.SetDefault(slog.New(slog.NewTextHandler(&log, nil)))
			t.Cleanup(func() { slog.SetDefault(old) })

			now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
			loader := &seqLoader{steps: tc.steps}
			h := originGuardAt(context.Background(), param, loader, 30*time.Second, func() time.Time { return now })(next)

			if got := status(h, tc.header); got != tc.wantFirst {
				t.Fatalf("first request status %d, want %d", got, tc.wantFirst)
			}
			// Inside the interval a failed load is not retried.
			now = now.Add(29 * time.Second)
			status(h, tc.header)
			status(h, tc.header)
			if tc.wantCalls > 1 && loader.calls != 1 {
				t.Fatalf("loads inside the interval = %d, want 1", loader.calls)
			}
			now = now.Add(2 * time.Second)
			if got := status(h, tc.header); got != tc.wantLater {
				t.Fatalf("later request status %d, want %d", got, tc.wantLater)
			}
			if loader.calls != tc.wantCalls {
				t.Errorf("loader calls = %d, want %d", loader.calls, tc.wantCalls)
			}
			if tc.wantLater == 200 && status(h, "wrong") != 403 {
				t.Error("a wrong header passed once the secret loaded")
			}
			for _, leak := range []string{testValue, "a,b", "throttled"} {
				if strings.Contains(log.String(), leak) {
					t.Errorf("log leaks %q: %s", leak, log.String())
				}
			}
			if name == "comma secret" && !strings.Contains(log.String(), "kind=invalid_secret") {
				t.Errorf("log %q lacks kind=invalid_secret", log.String())
			}
		})
	}
}

type statusRecorder struct {
	header http.Header
	code   int
}

func (s *statusRecorder) Header() http.Header         { return s.header }
func (s *statusRecorder) Write(b []byte) (int, error) { return len(b), nil }
func (s *statusRecorder) WriteHeader(c int)           { s.code = c }

func TestOriginParam(t *testing.T) {
	cfg := config.Config{OriginVerifyParam: "/rb/prod/origin-verify"}
	if got := originParam(cfg, true); got != cfg.OriginVerifyParam {
		t.Errorf("lambda: %q, want %q", got, cfg.OriginVerifyParam)
	}
	if got := originParam(cfg, false); got != "" {
		t.Errorf("local server: %q, want empty", got)
	}
}
