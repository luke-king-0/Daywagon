package httpapi

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"log/slog"
	"net/http"
	"time"

	"github.com/awslabs/aws-lambda-go-api-proxy/core"
	"github.com/go-chi/chi/v5/middleware"

	"github.com/luke-king-0/ReadyBorrow/api/internal/reqlog"
)

type requestLogKey struct{}

type requestLog struct {
	route string
}

// RequestLogger returns the process logger with a request ID when one is available.
func RequestLogger(ctx context.Context) *slog.Logger {
	return reqlog.Logger(ctx)
}

func logRoute(ctx context.Context, route string) {
	if state, ok := ctx.Value(requestLogKey{}).(*requestLog); ok && route != "" {
		state.route = route
	}
}

// captureRoute copies chi's matched pattern before its routing context is reused.
func captureRoute(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() { logRoute(r.Context(), r.Pattern) }()
		next.ServeHTTP(w, r)
	})
}

// errorBodyCap bounds how much of a response body logRequests keeps to read the error code from. The API's error
// bodies are {"error":"<code>"} and well under this; anything longer is not one.
const errorBodyCap = 512

// headWriter keeps the first errorBodyCap bytes written to it and discards the rest.
type headWriter struct{ buf bytes.Buffer }

func (h *headWriter) Write(p []byte) (int, error) {
	if room := errorBodyCap - h.buf.Len(); room > 0 {
		h.buf.Write(p[:min(room, len(p))])
	}
	return len(p), nil
}

// errorCode returns the "error" field of a {"error":"code"} body, or "" when the body is anything else.
func (h *headWriter) errorCode() string {
	var body struct {
		Error string `json:"error"`
	}
	if h.buf.Len() == 0 || h.buf.Len() >= errorBodyCap || json.Unmarshal(h.buf.Bytes(), &body) != nil {
		return ""
	}
	return body.Error
}

func requestID(ctx context.Context) string {
	if gateway, ok := core.GetAPIGatewayV2ContextFromContext(ctx); ok && gateway.RequestID != "" {
		return gateway.RequestID
	}
	return rand.Text()
}

func requestMethod(method string) string {
	switch method {
	case http.MethodGet, http.MethodHead, http.MethodPost, http.MethodPut, http.MethodPatch,
		http.MethodDelete, http.MethodConnect, http.MethodOptions, http.MethodTrace:
		return method
	default:
		return "OTHER"
	}
}

func logRequests(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := requestID(r.Context())
		logger := slog.Default().With("request_id", id)
		state := &requestLog{route: "unmatched"}
		ctx := reqlog.WithLogger(context.WithValue(r.Context(), requestLogKey{}, state), logger)
		w.Header().Set("X-Request-Id", id)
		out := middleware.NewWrapResponseWriter(w, r.ProtoMajor)
		head := &headWriter{}
		out.Tee(head)
		started := time.Now()
		defer func() {
			p := recover()
			status := out.Status()
			level := slog.LevelInfo
			attrs := []slog.Attr{slog.String("event", "http.request"), slog.String("route", state.route),
				slog.String("method", requestMethod(r.Method)), slog.Int64("duration_ms", time.Since(started).Milliseconds())}
			switch {
			case p == http.ErrAbortHandler:
				level = slog.LevelWarn
				attrs = append(attrs, slog.String("kind", "aborted"))
			case p != nil:
				level = slog.LevelError
				attrs = append(attrs, slog.String("kind", "panic"))
				if status == 0 {
					status = http.StatusInternalServerError
					writeJSON(out, status, map[string]string{"error": "internal_error"})
				}
			case status >= http.StatusInternalServerError:
				level = slog.LevelError
			case status == 0:
				status = http.StatusOK
			}
			if status >= http.StatusBadRequest {
				if code := head.errorCode(); code != "" {
					attrs = append(attrs, slog.String("error_code", code))
				}
			}
			logger.LogAttrs(ctx, level, "HTTP request", append(attrs, slog.Int("status", status))...)
			if p == http.ErrAbortHandler {
				panic(p)
			}
		}()
		next.ServeHTTP(out, r.WithContext(ctx))
	})
}

// logOperation logs one operation result. Rule for the operation and outcome fields, used by every event:
// operation is an imperative verb for what was attempted (confirm, approve, refund, acquire), and outcome is the
// past-tense result or the new state (confirmed, approved, held, needs_attention), or "failed" when logOperationError
// logged it. The level is derived: needs_attention is Warn because it is the one outcome a person has to act on, and
// everything else is Info.
func logOperation(ctx context.Context, event, operation, outcome string) {
	level := slog.LevelInfo
	if outcome == outcomeNeedsAttention {
		level = slog.LevelWarn
	}
	RequestLogger(ctx).LogAttrs(ctx, level, event, slog.String("event", event), slog.String("operation", operation), slog.String("outcome", outcome))
}

const outcomeNeedsAttention = "needs_attention"

// transitionOperations maps a booking history action (past tense, stored on the booking) to the imperative operation
// logged with it. The history action itself is the outcome. An action not listed is its own operation.
var transitionOperations = map[string]string{
	"approved": "approve", "approved_pay_link": "approve_pay_link", "paid": "pay", "declined": "decline",
	"delivered": "deliver", "collected": "collect", "cancelled": "cancel", "refunded": "refund",
	"refund_failed": "refund", "refunded_late": "refund_late", "refunded_duplicate": "refund_duplicate",
	"rescheduled_by_customer": "reschedule_by_customer", "cancelled_by_customer": "cancel_by_customer",
}

func transitionOperation(action string) string {
	if op, ok := transitionOperations[action]; ok {
		return op
	}
	return action
}

// logTransition logs a booking.transition that was stored. Its outcome is the history action.
func logTransition(ctx context.Context, action string) {
	logOperation(ctx, "booking.transition", transitionOperation(action), action)
}
