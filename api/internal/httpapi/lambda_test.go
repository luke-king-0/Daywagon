package httpapi

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/aws/aws-lambda-go/events"
	"github.com/awslabs/aws-lambda-go-api-proxy/httpadapter"

	"github.com/luke-king-0/ReadyBorrow/api/internal/config"
)

func TestLambdaAdapterV2Health(t *testing.T) {
	adapter := httpadapter.NewV2(NewRouter(config.Config{Version: "abc123"}, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil))

	req := events.APIGatewayV2HTTPRequest{
		Version:  "2.0",
		RawPath:  "/api/health",
		RouteKey: "GET /api/{proxy+}",
		RequestContext: events.APIGatewayV2HTTPRequestContext{
			HTTP: events.APIGatewayV2HTTPRequestContextHTTPDescription{
				Method: "GET",
				Path:   "/api/health",
			},
		},
	}
	res, err := adapter.ProxyWithContext(context.Background(), req)
	if err != nil {
		t.Fatalf("proxy: %v", err)
	}
	if res.StatusCode != 200 {
		t.Fatalf("status = %d, want 200", res.StatusCode)
	}
	if ct := res.Headers["Content-Type"]; ct != "application/json" {
		t.Fatalf("content type = %q, want application/json", ct)
	}
	var body map[string]string
	if err := json.Unmarshal([]byte(res.Body), &body); err != nil {
		t.Fatalf("body is not JSON: %v", err)
	}
	if body["status"] != "ok" || body["version"] != "abc123" {
		t.Fatalf("body = %v", body)
	}
}
