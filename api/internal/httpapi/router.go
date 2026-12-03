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
	"github.com/luke-king-0/Daywagon/api/internal/payments"
	"github.com/luke-king-0/Daywagon/api/internal/places"
	"github.com/luke-king-0/Daywagon/api/internal/routes"
	"github.com/luke-king-0/Daywagon/api/internal/sms"
	"github.com/luke-king-0/Daywagon/api/internal/stock"
	"github.com/luke-king-0/Daywagon/api/internal/waitlist"
)

// RouterDeps holds the services supplied by startup or a test fixture.
type RouterDeps struct {
	Config         config.Config
	Places         places.Provider
	Routes         routes.Provider
	MapKeys        mapkey.Source
	Demand         demand.Recorder
	Stock          stock.Store
	Payments       payments.Checkout
	Bookings       bookings.Store
	Funnel         funnel.Counter
	Waitlist       waitlist.Store
	Admin          *admin.Service
	Blocks         blocks.Store
	SMS            *sms.Service
	PrivateFakeSMS bool
	TaxRehearsal   *TaxRehearsal
	OriginGuard    func(http.Handler) http.Handler
	BalanceJob     func(context.Context) (balance.Summary, error)
}

// NewRouter builds the router shared by the local server and API Gateway.
func NewRouter(d RouterDeps) http.Handler {
	rehearsal := d.TaxRehearsal
	switch d.Payments.(type) {
	case *payments.Fake, *payments.DevFake:
	default:
		rehearsal = nil
	}
	if d.Config.Stage != "dev" && d.Config.Stage != "local" {
		rehearsal = nil
	}
	var devSMS *sms.Service
	if d.PrivateFakeSMS {
		devSMS = d.SMS
	}
	r := chi.NewRouter()
	// no RealIP: chi marks it deprecated (spoofable X-Forwarded-For), and nothing reads the client IP yet.
	r.Use(captureRoute)

	r.Route("/api", func(r chi.Router) {
		r.Get("/health", health(d.Config))
		r.Get("/map-config", mapConfig(d.Config, d.MapKeys))
		r.Get("/places/suggest", suggest(d.Places))
		r.Get("/places/{placeId}", resolve(d.Places))
		r.Get("/pricing", pricingConfig(d.Config, d.Stock))
		r.Post("/quote", quote(d.Config, d.Routes, d.Demand, d.Places, rehearsal))
		r.Get("/availability", availability(d.Config, d.Stock, d.Blocks))
		r.Post("/holds", holds(d.Config, d.Stock, d.Blocks))
		r.Delete("/holds/{id}", releaseHold(d.Stock))
		checkoutPhone := reservationAPI{cfg: d.Config, sms: d.SMS, holds: d.Stock, simulated: devSMS != nil}
		checkoutPhoneRoutes(r, checkoutPhone)
		r.With(checkoutPhone.noStore).Post("/bookings", createBooking(d.Config, d.Places, d.Routes, d.Stock, d.Payments, d.Bookings, d.Blocks, d.SMS, rehearsal))
		r.Get("/bookings/{id}", getBooking(d.Config, d.Bookings, d.SMS))
		manageCfg := d.Config
		fake, fakeActive := d.Payments.(*payments.DevFake)
		manageCfg.FakePaymentsEnabled = fakeActive && (d.Config.Stage == "local" || d.Config.Stage == "dev")
		if d.Payments == nil {
			manageCfg.StripePublishableKey = ""
		}
		reservationRoutes(r, d.Config, d.SMS, devSMS != nil)
		r.Group(func(r chi.Router) {
			r.Use((reservationAPI{cfg: d.Config, sms: d.SMS}).requireSession)
			r.Get("/manage/{token}", manageView(manageCfg))
			r.Get("/manage/{token}/availability", manageAvailability(manageCfg, d.Stock, d.Blocks))
			r.Post("/manage/{token}/reschedule", manageReschedule(manageCfg, d.Bookings, d.Stock, d.Blocks))
			r.Post("/manage/{token}/cancel", manageCancel(manageCfg, d.Bookings, d.Stock, d.Payments))
			r.Post("/manage/{token}/pay-balance", managePayBalance(manageCfg, d.Bookings, d.Payments))
			if manageCfg.FakePaymentsEnabled {
				r.Post("/manage/{token}/pay-balance/fake", manageFakePayBalance(d.Bookings, fake))
			}
		})

		r.Post("/events", recordEvent(d.Funnel))
		r.Post("/waitlist", joinWaitlist(d.Waitlist))
		r.Post("/csp-report", cspReport())
		r.Post("/stripe/webhook", stripeWebhook(d.Payments, d.Bookings, d.Stock))
		if d.Config.Stage == "local" && d.BalanceJob != nil {
			r.Post("/dev/run-balance", devRunBalance(d.BalanceJob))
		}
		r.Route("/admin", adminRoutes(d.Admin, d.Config, d.Bookings, d.Stock, d.Blocks, d.Payments, devSMS))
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
	if d.OriginGuard != nil {
		handler = d.OriginGuard(handler)
	}
	return logRequests(handler)
}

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
