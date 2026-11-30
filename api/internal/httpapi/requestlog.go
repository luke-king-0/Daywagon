package httpapi

import (
	"context"
	"crypto/rand"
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
			logger.LogAttrs(ctx, level, "HTTP request", append(attrs, slog.Int("status", status))...)
			if p == http.ErrAbortHandler {
				panic(p)
			}
		}()
		next.ServeHTTP(out, r.WithContext(ctx))
	})
}

func logOperation(ctx context.Context, event, operation, outcome string) {
	RequestLogger(ctx).InfoContext(ctx, event, "event", event, "operation", operation, "outcome", outcome)
}
