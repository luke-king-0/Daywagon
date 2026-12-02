// Package httpapi holds the HTTP routes shared by the local server and Lambda.
package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"mime"
	"net/http"
	"slices"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/luke-king-0/Daywagon/api/internal/admin"
	"github.com/luke-king-0/Daywagon/api/internal/balance"
	"github.com/luke-king-0/Daywagon/api/internal/blocks"
	"github.com/luke-king-0/Daywagon/api/internal/bookings"
	"github.com/luke-king-0/Daywagon/api/internal/config"
	"github.com/luke-king-0/Daywagon/api/internal/demand"
	"github.com/luke-king-0/Daywagon/api/internal/funnel"
	"github.com/luke-king-0/Daywagon/api/internal/mapkey"
	"github.com/luke-king-0/Daywagon/api/internal/notify"
	"github.com/luke-king-0/Daywagon/api/internal/payments"
	"github.com/luke-king-0/Daywagon/api/internal/places"
	"github.com/luke-king-0/Daywagon/api/internal/routes"
	"github.com/luke-king-0/Daywagon/api/internal/sms"
	"github.com/luke-king-0/Daywagon/api/internal/stock"
	"github.com/luke-king-0/Daywagon/api/internal/waitlist"
)

// NewRouter builds the single router used both locally and behind API Gateway.
// provider, routeProvider and keys may be nil, in which case the places, quote and map-config endpoints answer 503.
// demandLog may be nil, in which case quotes are not logged.
// holdStore may be nil, in which case the availability and hold endpoints answer 503.
// pay and bookingStore may be nil, in which case the booking and webhook endpoints answer 503 payments_unavailable.
// notifier may be nil, in which case notify.Noop is used.
// funnelCounter may be nil, in which case POST /api/events answers 503 events_unavailable.
// waitlistStore may be nil, in which case POST /api/waitlist answers 503 waitlist_unavailable.
// Options come last so existing callers are unchanged. Without WithAdmin, every /api/admin route answers 503
// admin_unavailable.
func NewRouter(cfg config.Config, provider places.Provider, routeProvider routes.Provider, keys mapkey.Source, demandLog demand.Recorder, holdStore stock.Store, pay payments.Checkout, bookingStore bookings.Store, notifier notify.Notifier, funnelCounter funnel.Counter, waitlistStore waitlist.Store, opts ...RouterOption) http.Handler {
	var o routerOptions
	for _, opt := range opts {
		opt(&o)
	}
	if notifier == nil {
		notifier = notify.Noop{}
	}
	r := chi.NewRouter()
	// no RealIP: chi marks it deprecated (spoofable X-Forwarded-For), and nothing reads the client IP yet.
	r.Use(captureRoute)

	r.Route("/api", func(r chi.Router) {
		r.Get("/health", health(cfg))
		r.Get("/map-config", mapConfig(cfg, keys))
		r.Get("/places/suggest", suggest(provider))
		r.Get("/places/{placeId}", resolve(provider))
		r.Get("/pricing", pricingConfig(cfg))
		r.Post("/quote", quote(cfg, routeProvider, demandLog))
		r.Get("/availability", availability(cfg, holdStore, o.blocks))
		r.Post("/holds", holds(cfg, holdStore, o.blocks))
		r.Delete("/holds/{id}", releaseHold(holdStore))
		checkoutPhone := reservationAPI{cfg: cfg, sms: o.sms, holds: holdStore, simulated: o.devSMS != nil}
		checkoutPhoneRoutes(r, checkoutPhone)
		r.With(checkoutPhone.noStore).Post("/bookings", createBooking(cfg, provider, routeProvider, holdStore, pay, bookingStore, o.blocks, notifier, o.sms))
		r.Get("/bookings/{id}", getBooking(cfg, bookingStore, o.sms))
		manageCfg := cfg
		fake, fakeActive := pay.(*payments.DevFake)
		manageCfg.FakePaymentsEnabled = fakeActive && (cfg.Stage == "local" || cfg.Stage == "dev")
		if pay == nil {
			manageCfg.StripePublishableKey = ""
		}
		reservationRoutes(r, cfg, o.sms, o.devSMS != nil)
		r.Group(func(r chi.Router) {
			r.Use((reservationAPI{cfg: cfg, sms: o.sms}).requireSession)
			r.Get("/manage/{token}", manageView(manageCfg))
			r.Get("/manage/{token}/availability", manageAvailability(manageCfg, holdStore, o.blocks))
			r.Post("/manage/{token}/reschedule", manageReschedule(manageCfg, bookingStore, holdStore, o.blocks))
			r.Post("/manage/{token}/cancel", manageCancel(manageCfg, bookingStore, holdStore, pay))
			r.Post("/manage/{token}/pay-balance", managePayBalance(manageCfg, bookingStore, pay))
			if manageCfg.FakePaymentsEnabled {
				r.Post("/manage/{token}/pay-balance/fake", manageFakePayBalance(bookingStore, fake))
			}
		})

		r.Post("/events", recordEvent(funnelCounter))
		r.Post("/waitlist", joinWaitlist(waitlistStore))
		r.Post("/csp-report", cspReport())
		r.Post("/stripe/webhook", stripeWebhook(pay, bookingStore, holdStore, notifier))
		if cfg.Stage == "local" && o.balanceJob != nil {
			r.Post("/dev/run-balance", devRunBalance(o.balanceJob))
		}
		r.Route("/admin", adminRoutes(o.admin, cfg, bookingStore, holdStore, o.blocks, pay, notifier, o.devSMS))
	})

	r.NotFound(func(w http.ResponseWriter, req *http.Request) {
		req.Pattern = ""
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "not_found"})
	})
	// Chi's default handler sets Allow, but a custom handler must find the allowed methods itself.
	methods := make(map[string]struct{})
	_ = chi.Walk(r, func(method, _ string, _ http.Handler, _ ...func(http.Handler) http.Handler) error {
		methods[method] = struct{}{}
		return nil
	})
	registeredMethods := slices.Sorted(maps.Keys(methods))
	r.MethodNotAllowed(func(w http.ResponseWriter, req *http.Request) {
		req.Pattern = ""
		path := req.URL.Path
		if req.URL.RawPath != "" {
			path = req.URL.RawPath
		}
		var allowed []string
		for _, method := range registeredMethods {
			if r.Match(chi.NewRouteContext(), method, path) {
				allowed = append(allowed, method)
			}
		}
		w.Header().Set("Allow", strings.Join(allowed, ", "))
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method_not_allowed"})
	})
	var handler http.Handler = r
	if o.originGuard != nil {
		handler = o.originGuard(handler)
	}
	return logRequests(handler)
}

// RouterOption adds an optional dependency to NewRouter.
type RouterOption func(*routerOptions)

type routerOptions struct {
	admin       *admin.Service
	blocks      blocks.Store
	sms         *sms.Service
	devSMS      *sms.Service
	originGuard func(http.Handler) http.Handler
	balanceJob  func(context.Context) (balance.Summary, error)
}

// WithOriginGuard wraps the routes with origin verification inside the request log.
func WithOriginGuard(guard func(http.Handler) http.Handler) RouterOption {
	return func(o *routerOptions) { o.originGuard = guard }
}

// WithReservationSMS wires phone verification. Missing SMS never re-enables link-only access.
func WithReservationSMS(svc *sms.Service, privateFake bool) RouterOption {
	return func(o *routerOptions) {
		o.sms = svc
		if privateFake {
			o.devSMS = svc
		}
	}
}

// WithBlocks turns on blocked dates: availability, holds and bookings respect them and the admin manages them. Without it
// nothing is blocked and the admin block routes answer 503 blocks_unavailable.
func WithBlocks(s blocks.Store) RouterOption { return func(o *routerOptions) { o.blocks = s } }

// WithBalanceJob gives the local-only POST /api/dev/run-balance route the balance job to run. The route exists only on
// stage "local".
func WithBalanceJob(run func(context.Context) (balance.Summary, error)) RouterOption {
	return func(o *routerOptions) { o.balanceJob = run }
}

// WithAdmin turns on the passkey admin routes under /api/admin.
func WithAdmin(svc *admin.Service) RouterOption { return func(o *routerOptions) { o.admin = svc } }

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	// the status line is already sent, so an encode failure has nowhere to go.
	_ = json.NewEncoder(w).Encode(v)
}

// decodeJSON reads one JSON object of at most limit bytes into dst, rejecting unknown fields and trailing content.
// It answers 415 unsupported_media_type unless the Content-Type is application/json, which keeps a cross-site form
// post (text/plain) from reaching a handler, and 400 invalid_json for a bad body. It reports whether to carry on.
func decodeJSON(w http.ResponseWriter, r *http.Request, limit int64, dst any) bool {
	if mt, _, err := mime.ParseMediaType(r.Header.Get("Content-Type")); err != nil || mt != "application/json" {
		writeJSON(w, http.StatusUnsupportedMediaType, map[string]string{"error": "unsupported_media_type"})
		return false
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, limit))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_json"})
		return false
	}
	// A second decode must hit EOF, otherwise there is trailing content.
	if err := dec.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_json"})
		return false
	}
	return true
}
