package httpapi

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/aws/smithy-go"
	"github.com/stripe/stripe-go/v87"

	"github.com/luke-king-0/ReadyBorrow/api/internal/pricing"
	"github.com/luke-king-0/ReadyBorrow/api/internal/routes"
	"github.com/luke-king-0/ReadyBorrow/api/internal/stock"
)

// logErrorKind logs the error kind only: SDK and pricing errors can echo addresses, place IDs or coordinates. A
// Stripe error also logs its code, type and HTTP status, never its message, which can echo request values.
func logErrorKind(ctx context.Context, msg string, err error) {
	RequestLogger(ctx).LogAttrs(ctx, slog.LevelError, msg, append(errorAttrs(err), slog.String("event", "dependency.error"))...)
}

func logOperationError(ctx context.Context, event, operation, msg string, err error) {
	attrs := append(errorAttrs(err), slog.String("event", event), slog.String("operation", operation), slog.String("outcome", "failed"))
	RequestLogger(ctx).LogAttrs(ctx, slog.LevelError, msg, attrs...)
}

func errorAttrs(err error) []slog.Attr {
	kind := fmt.Sprintf("%T", err)
	var ae smithy.APIError
	var se *stripe.Error
	switch {
	case errors.As(err, &se):
		return []slog.Attr{slog.String("kind", "stripe_error"), slog.String("code", string(se.Code)),
			slog.String("type", string(se.Type)), slog.Int("status", se.HTTPStatusCode)}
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
