package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-lambda-go/events"
	"github.com/awslabs/aws-lambda-go-api-proxy/httpadapter"
	"github.com/stripe/stripe-go/v87/webhook"

	"github.com/luke-king-0/ReadyBorrow/api/internal/bookings"
	"github.com/luke-king-0/ReadyBorrow/api/internal/config"
	"github.com/luke-king-0/ReadyBorrow/api/internal/payments"
	"github.com/luke-king-0/ReadyBorrow/api/internal/stock"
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

// Stripe-Signature is "t=…,v1=…". The v2 adapter splits header values on commas, so the webhook must rejoin them or
// every real delivery fails verification. This goes through the real adapter with a signed, ignored event type.
func TestLambdaAdapterV2StripeSignature(t *testing.T) {
	const secret = "whsec_adapter_test" //nolint:gosec // fake test value
	router := NewRouter(config.Config{}, nil, nil, nil, nil, stock.NewMemory(map[string]int{}),
		payments.NewStripe("sk_test_adapter", secret), bookings.NewMemory(), nil, nil, nil)
	adapter := httpadapter.NewV2(router)
	payload := []byte(`{"id":"evt_adapter","object":"event","type":"customer.created","data":{"object":{}}}`)
	signed := webhook.GenerateTestSignedPayload(&webhook.UnsignedPayload{Payload: payload, Secret: secret, Timestamp: time.Now()})
	if !strings.Contains(signed.Header, ",") {
		t.Fatalf("test header %q has no comma, so it would not exercise the split", signed.Header)
	}

	for name, tc := range map[string]struct {
		header string
		want   int
	}{
		"valid":   {signed.Header, http.StatusOK},
		"invalid": {strings.Replace(signed.Header, "v1=", "v1=00", 1), http.StatusBadRequest},
	} {
		t.Run(name, func(t *testing.T) {
			res, err := adapter.ProxyWithContext(context.Background(), events.APIGatewayV2HTTPRequest{
				Version:  "2.0",
				RawPath:  "/api/stripe/webhook",
				RouteKey: "POST /api/{proxy+}",
				Headers:  map[string]string{"stripe-signature": tc.header, "content-type": "application/json"},
				Body:     string(payload),
				RequestContext: events.APIGatewayV2HTTPRequestContext{
					HTTP: events.APIGatewayV2HTTPRequestContextHTTPDescription{Method: "POST", Path: "/api/stripe/webhook"},
				},
			})
			if err != nil {
				t.Fatalf("proxy: %v", err)
			}
			if res.StatusCode != tc.want {
				t.Fatalf("status = %d (%s), want %d", res.StatusCode, res.Body, tc.want)
			}
		})
	}
}
