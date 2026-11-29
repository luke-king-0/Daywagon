package main

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"testing"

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
			handler := httpapi.NewRouter(config.Config{Version: "test"}, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
			adapter := httpadapter.NewV2(originGuard(ctx, tc.param, loader)(handler))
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
