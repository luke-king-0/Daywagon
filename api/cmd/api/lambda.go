package main

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"time"

	"github.com/aws/aws-lambda-go/events"

	"github.com/luke-king-0/Daywagon/api/internal/balance"
	"github.com/luke-king-0/Daywagon/api/internal/notify"
)

// balanceJob is the payload of the EventBridge Scheduler target that runs the evening balance and owner reminder sweep.
const (
	balanceJob      = "balance"
	confirmationJob = "confirmation-email"
)

// lambdaHandler routes scheduler payloads separately from API Gateway HTTP requests.
// Jobs may be nil when the stores did not load.
func lambdaHandler(proxy func(context.Context, events.APIGatewayV2HTTPRequest) (events.APIGatewayV2HTTPResponse, error), job *balance.Job, confirmation *notify.ConfirmationJob) func(context.Context, json.RawMessage) (any, error) {
	return func(ctx context.Context, raw json.RawMessage) (any, error) {
		var probe struct {
			Job           string `json:"job"`
			ScheduledTime string `json:"scheduledTime"`
		}
		// An API Gateway event has no top-level "job" key, so it never matches.
		decoded := json.Unmarshal(raw, &probe) == nil
		if decoded && probe.Job == confirmationJob {
			return confirmation.Run(ctx)
		}
		if decoded && probe.Job == balanceJob {
			if job == nil {
				slog.Error("balance job unavailable", "event", "balance.skipped", "reason", "no_job")
				return nil, errors.New("balance job unavailable")
			}
			// Older scheduler payloads remain valid during stack updates,
			// but only a dated scheduled run can send the owner digest.
			if probe.ScheduledTime == "" {
				return job.Run(ctx)
			}
			at, err := time.Parse(time.RFC3339, probe.ScheduledTime)
			if err != nil {
				return nil, errors.New("invalid balance schedule timestamp")
			}
			return job.RunScheduled(ctx, at)
		}
		var req events.APIGatewayV2HTTPRequest
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
		return proxy(ctx, req)
	}
}
