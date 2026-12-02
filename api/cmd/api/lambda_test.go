package main

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/aws/aws-lambda-go/events"

	"github.com/luke-king-0/Daywagon/api/internal/balance"
	"github.com/luke-king-0/Daywagon/api/internal/bookings"
	"github.com/luke-king-0/Daywagon/api/internal/calendar"
	"github.com/luke-king-0/Daywagon/api/internal/config"
	"github.com/luke-king-0/Daywagon/api/internal/notify"
	"github.com/luke-king-0/Daywagon/api/internal/payments"
)

func TestLambdaHandlerRoutesSchedulerAndHTTP(t *testing.T) {
	var proxied []string
	proxy := func(_ context.Context, r events.APIGatewayV2HTTPRequest) (events.APIGatewayV2HTTPResponse, error) {
		proxied = append(proxied, r.RawPath)
		return events.APIGatewayV2HTTPResponse{StatusCode: 200, Body: "ok"}, nil
	}
	job := &balance.Job{Store: bookings.NewMemory(), Pay: &payments.Fake{}, Cal: calendar.DefaultConfig(), Now: time.Now}
	h := lambdaHandler(proxy, job, &notify.ConfirmationJob{Store: bookings.NewMemory(), Capture: true})

	out, err := h(context.Background(), json.RawMessage(`{"job":"balance"}`))
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := out.(balance.Summary); !ok || len(proxied) != 0 {
		t.Fatalf("scheduler event: out = %#v, proxied = %v", out, proxied)
	}

	if _, err := h(context.Background(), json.RawMessage(`{"job":"balance","scheduledTime":"2026-12-08T02:00:00Z"}`)); err != nil {
		t.Fatalf("dated scheduler payload failed: %v", err)
	}
	if _, err := h(context.Background(), json.RawMessage(`{"job":"balance","scheduledTime":"invalid"}`)); err == nil {
		t.Fatal("invalid scheduler time was accepted")
	}
	out, err = h(context.Background(), json.RawMessage(`{"job":"confirmation-email"}`))
	if _, ok := out.(notify.ConfirmationSummary); !ok || len(proxied) != 0 || err != nil {
		t.Fatalf("confirmation scheduler: out = %#v, proxied = %v, err = %v", out, proxied, err)
	}

	out, err = h(context.Background(), json.RawMessage(`{"version":"2.0","rawPath":"/api/health","requestContext":{"http":{"method":"GET","path":"/api/health"}}}`))
	if err != nil {
		t.Fatal(err)
	}
	if res, ok := out.(events.APIGatewayV2HTTPResponse); !ok || res.StatusCode != 200 || len(proxied) != 1 || proxied[0] != "/api/health" {
		t.Fatalf("http event: out = %#v, proxied = %v", out, proxied)
	}

	// Another job name is not ours: it goes to the adapter like any other event.
	if _, err = h(context.Background(), json.RawMessage(`{"job":"other"}`)); err != nil || len(proxied) != 2 {
		t.Fatalf("other job: err = %v, proxied = %v", err, proxied)
	}
}

func TestLambdaHandlerBalanceWithoutJobFails(t *testing.T) {
	h := lambdaHandler(nil, nil, nil)
	if _, err := h(context.Background(), json.RawMessage(`{"job":"balance"}`)); err == nil {
		t.Fatal("want an error so the Lambda reports it")
	}
	if _, err := h(context.Background(), json.RawMessage(`{"job":"confirmation-email"}`)); err == nil {
		t.Fatal("missing mail job did not report an error")
	}
}

func TestConfirmationJobCaptureIsRestrictedToDevAndLocal(t *testing.T) {
	for _, stage := range []string{"dev", "local", "prod", "unknown"} {
		j := newConfirmationJob(config.Config{
			Stage: stage, PublicBaseURL: "https://example.test", ConfirmationEmailFrom: "sender@example.test",
		}, bookings.NewMemory(), nil)
		if j == nil || j.Capture != (stage == "dev" || stage == "local") || j.Sender != nil {
			t.Fatalf("%s capture mode = %+v", stage, j)
		}
	}
}
