// Package reqlog carries the request-scoped slog.Logger through context without creating import cycles.
package reqlog

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
)

type loggerKey struct{}

type stateKey struct{}

// state is the per-request data a handler learns part way through and every later log line should carry.
type state struct {
	mu        sync.Mutex
	bookingID string
}

// WithLogger returns a child context carrying logger, and a place to record the booking the request is about.
func WithLogger(ctx context.Context, logger *slog.Logger) context.Context {
	if _, ok := ctx.Value(stateKey{}).(*state); !ok {
		ctx = context.WithValue(ctx, stateKey{}, &state{})
	}
	return context.WithValue(ctx, loggerKey{}, logger)
}

// Logger returns the request-scoped logger stored on ctx, or slog.Default().
func Logger(ctx context.Context) *slog.Logger {
	if logger, ok := ctx.Value(loggerKey{}).(*slog.Logger); ok && logger != nil {
		return logger
	}
	return slog.Default()
}

// SetBookingID records the booking the request is about, so Handler adds booking_id to every later log call that
// passes this context (or a child of it). A request without a state (no WithLogger) ignores it.
func SetBookingID(ctx context.Context, id string) {
	if s, ok := ctx.Value(stateKey{}).(*state); ok && id != "" {
		s.mu.Lock()
		s.bookingID = id
		s.mu.Unlock()
	}
}

// BookingID returns the booking recorded by SetBookingID, or "".
func BookingID(ctx context.Context) string {
	if s, ok := ctx.Value(stateKey{}).(*state); ok {
		s.mu.Lock()
		defer s.mu.Unlock()
		return s.bookingID
	}
	return ""
}

// Handler wraps a slog.Handler to add booking_id from the context when a handler has recorded one. Only calls that
// pass the request context (LogAttrs, InfoContext, ErrorContext and so on) carry it.
type Handler struct{ slog.Handler }

// NewHandler wraps h.
func NewHandler(h slog.Handler) Handler { return Handler{h} }

// Handle implements slog.Handler.
func (h Handler) Handle(ctx context.Context, r slog.Record) error {
	if id := BookingID(ctx); id != "" {
		r.AddAttrs(slog.String("booking_id", id))
	}
	return h.Handler.Handle(ctx, r)
}

// WithAttrs implements slog.Handler.
func (h Handler) WithAttrs(attrs []slog.Attr) slog.Handler {
	return Handler{h.Handler.WithAttrs(attrs)}
}

// WithGroup implements slog.Handler.
func (h Handler) WithGroup(name string) slog.Handler { return Handler{h.Handler.WithGroup(name)} }

// TypeName names the type of err for a log "kind" field without its message. It looks through the standard
// library's plain wrappers (fmt.Errorf with %w, errors.Join) to the first error with a type of its own, such as
// "*net.OpError". An error made with errors.New has no type of its own, so it comes back as "untyped_error": the log
// message and event say where it came from, and callers with a known sentinel name it before calling this.
func TypeName(err error) string {
	for err != nil {
		name := fmt.Sprintf("%T", err)
		switch name {
		case "*errors.errorString":
			return "untyped_error"
		case "*fmt.wrapError":
			err = err.(interface{ Unwrap() error }).Unwrap()
		case "*fmt.wrapErrors", "*errors.joinError":
			errs := err.(interface{ Unwrap() []error }).Unwrap()
			if len(errs) == 0 {
				return "untyped_error"
			}
			err = errs[0]
		default:
			return name
		}
	}
	return "nil"
}
