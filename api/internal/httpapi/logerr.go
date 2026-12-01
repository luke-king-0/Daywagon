package httpapi

import (
	"context"
	"errors"
	"log/slog"

	"github.com/aws/smithy-go"
	"github.com/stripe/stripe-go/v87"

	"github.com/luke-king-0/ReadyBorrow/api/internal/payments"
	"github.com/luke-king-0/ReadyBorrow/api/internal/pricing"
	"github.com/luke-king-0/ReadyBorrow/api/internal/reqlog"
	"github.com/luke-king-0/ReadyBorrow/api/internal/routes"
	"github.com/luke-king-0/ReadyBorrow/api/internal/stock"
)

// logErrorKind logs the error kind only: SDK and pricing errors can echo addresses, place IDs or coordinates. A
// Stripe error also logs stripe_code, stripe_type and stripe_status (Stripe's HTTP status, not ours: http.request owns
// "status"), never its message, which can echo request values.
//
// Request-path logs never carry an "err" key; the kind attributes replace it. The operator CLIs (api/cmd) are
// terminal tools, not CloudWatch sources, so they may print err.
func logErrorKind(ctx context.Context, msg string, err error) {
	RequestLogger(ctx).LogAttrs(ctx, slog.LevelError, msg, append(errorAttrs(err), slog.String("event", "dependency.error"))...)
}

// logWarnKind is logErrorKind for a failure the request survives (a fail-open limiter): Warn, not Error.
func logWarnKind(ctx context.Context, msg string, err error) {
	RequestLogger(ctx).LogAttrs(ctx, slog.LevelWarn, msg, append(errorAttrs(err), slog.String("event", "dependency.error"))...)
}

// logOperationWarn logs an expected business outcome that carries an error (a card decline, no route) at Warn, with
// the same operation and outcome fields as logOperation, so it never reads as an outage.
func logOperationWarn(ctx context.Context, event, operation, outcome, msg string, err error) {
	attrs := append(errorAttrs(err), slog.String("event", event), slog.String("operation", operation), slog.String("outcome", outcome))
	RequestLogger(ctx).LogAttrs(ctx, slog.LevelWarn, msg, attrs...)
}

func logOperationError(ctx context.Context, event, operation, msg string, err error) {
	attrs := append(errorAttrs(err), slog.String("event", event), slog.String("operation", operation), slog.String("outcome", "failed"))
	RequestLogger(ctx).LogAttrs(ctx, slog.LevelError, msg, attrs...)
}

func errorAttrs(err error) []slog.Attr {
	kind := reqlog.TypeName(err)
	var ae smithy.APIError
	var se *stripe.Error
	switch {
	case errors.As(err, &se):
		return []slog.Attr{slog.String("kind", "stripe_error"), slog.String("stripe_code", string(se.Code)),
			slog.String("stripe_type", string(se.Type)), slog.Int("stripe_status", se.HTTPStatusCode)}
	case errors.As(err, &ae):
		kind = ae.ErrorCode()
	case errors.Is(err, context.DeadlineExceeded):
		kind = "timeout"
	case errors.Is(err, context.Canceled):
		kind = "canceled"
	case errors.Is(err, pricing.ErrTotalBelowDeposit):
		kind = "total_below_deposit"
	case errors.Is(err, routes.ErrNoRoute):
		kind = "no_route"
	case errors.Is(err, routes.ErrIncompleteLeg):
		kind = "route_incomplete"
	case errors.Is(err, routes.ErrMalformedPosition):
		kind = "route_malformed"
	case errors.Is(err, payments.ErrCardDeclined):
		kind = "card_declined"
	case errors.Is(err, payments.ErrAuthenticationRequired):
		kind = "authentication_required"
	case errors.Is(err, stock.ErrConflict):
		kind = "hold_conflict"
	case errors.Is(err, pricing.ErrInvalidPlan):
		kind = "invalid_plan"
	case errors.Is(err, pricing.ErrInvalidAddOns):
		kind = "invalid_add_ons"
	case errors.Is(err, pricing.ErrPickupRequired):
		kind = "pickup_required"
	}
	return []slog.Attr{slog.String("kind", kind)}
}
