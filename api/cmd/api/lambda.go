package main

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"

	"github.com/aws/aws-lambda-go/events"

	"github.com/luke-king-0/ReadyBorrow/api/internal/balance"
	"github.com/luke-king-0/ReadyBorrow/api/internal/notify"
)

// balanceJob is the payload of the EventBridge Scheduler target that runs the daily balance charge.
const (
	balanceJob             = "balance"
	reservationReminderJob = "reservation-reminders"
)

// lambdaHandler routes a raw Lambda event: the scheduler payload {"job":"balance"} runs the balance job, and anything
// else is an API Gateway HTTP API request for the HTTP adapter. job may be nil when the stores did not load.
func lambdaHandler(proxy func(context.Context, events.APIGatewayV2HTTPRequest) (events.APIGatewayV2HTTPResponse, error), job *balance.Job, reminders *notify.ReminderJob) func(context.Context, json.RawMessage) (any, error) {
	return func(ctx context.Context, raw json.RawMessage) (any, error) {
		var probe struct {
			Job string `json:"job"`
		}
		// An API Gateway event has no top-level "job" key, so it never matches.
		if json.Unmarshal(raw, &probe) == nil && probe.Job == balanceJob {
			if job == nil {
				slog.Error("balance job unavailable", "event", "balance.skipped", "reason", "no_job")
				return nil, errors.New("balance job unavailable")
			}
			sum, err := job.Run(ctx)
			return sum, err
		}
		if probe.Job == reservationReminderJob {
			if reminders == nil {
				return nil, errors.New("reservation reminder job unavailable")
			}
			return reminders.Run(ctx)
		}
		var req events.APIGatewayV2HTTPRequest
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
		return proxy(ctx, req)
	}
}
