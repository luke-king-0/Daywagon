package httpapi

import (
	"encoding/hex"
	"net/http"
	"strings"
	"time"

	"github.com/luke-king-0/ReadyBorrow/api/internal/bookings"
	"github.com/luke-king-0/ReadyBorrow/api/internal/config"
	"github.com/luke-king-0/ReadyBorrow/api/internal/demand"
	"github.com/luke-king-0/ReadyBorrow/api/internal/funnel"
	"github.com/luke-king-0/ReadyBorrow/api/internal/mapkey"
	"github.com/luke-king-0/ReadyBorrow/api/internal/notify"
	"github.com/luke-king-0/ReadyBorrow/api/internal/payments"
	"github.com/luke-king-0/ReadyBorrow/api/internal/places"
	"github.com/luke-king-0/ReadyBorrow/api/internal/routes"
	"github.com/luke-king-0/ReadyBorrow/api/internal/sms"
	"github.com/luke-king-0/ReadyBorrow/api/internal/stock"
	"github.com/luke-king-0/ReadyBorrow/api/internal/waitlist"
)

// fixtureRouter gives behavior tests an already completed verification. Dedicated reservation tests
// use NewRouter directly and obtain their cookies through the real send and verify endpoints.
//
//nolint:unparam // Match NewRouter so behavior tests can exchange the router without changing setup.
func fixtureRouter(cfg config.Config, provider places.Provider, routeProvider routes.Provider, keys mapkey.Source, demandLog demand.Recorder, holdStore stock.Store, pay payments.Checkout, store bookings.Store, notifier notify.Notifier, funnelCounter funnel.Counter, waitlistStore waitlist.Store, opts ...RouterOption) http.Handler {
	if store == nil {
		return NewRouter(cfg, provider, routeProvider, keys, demandLog, holdStore, pay, store, notifier, funnelCounter, waitlistStore, opts...)
	}
	state := sms.NewMemory()
	svc := sms.NewService(state, store, sms.NewFake(), func() time.Time { return manageNow() })
	h := NewRouter(cfg, provider, routeProvider, keys, demandLog, holdStore, pay, store, notifier, funnelCounter, waitlistStore, append(opts, WithReservationSMS(svc, false))...)
	fixtures := store
	if stale, ok := store.(*staleFirstGet); ok {
		fixtures = stale.Store // Preserve the stale read for the handler being tested.
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if path, ok := strings.CutPrefix(r.URL.Path, "/api/manage/"); ok {
			token, _, _ := strings.Cut(path, "/")
			if id, ok := bookings.ParseManageToken(token); ok {
				if b, err := fixtures.Get(r.Context(), id); err == nil {
					sid := hex.EncodeToString([]byte(id))
					_ = state.PutSession(r.Context(), sms.Hash(sid), sms.Session{
						BookingID: id, PhoneHash: bookings.HashPhone(b.Contact.Phone),
						TokenHash: bookings.HashManageToken(token), ExpiresAt: manageNow().Add(time.Hour),
					})
					r.AddCookie(&http.Cookie{Name: reservationSessionCookie, Value: sid, Secure: true, HttpOnly: true, SameSite: http.SameSiteStrictMode})
				}
			}
		}
		addFixtureReceipt(r, fixtures)
		h.ServeHTTP(w, r)
	})
}

// Existing booking tests call the receipt API as the initiating browser.
func addFixtureReceipt(r *http.Request, store bookings.Store) {
	if id, ok := strings.CutPrefix(r.URL.Path, "/api/bookings/"); ok && r.Method == http.MethodGet && bookings.ValidID(id) {
		b, err := store.Get(r.Context(), id)
		if err == nil && b.CheckoutReturnKey != "" {
			r.AddCookie(&http.Cookie{Name: checkoutReturnCookie, Value: b.CheckoutReturnKey, Secure: true, HttpOnly: true, SameSite: http.SameSiteStrictMode})
		}
	}
}
