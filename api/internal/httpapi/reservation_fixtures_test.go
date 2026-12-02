package httpapi

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/luke-king-0/Daywagon/api/internal/bookings"
	"github.com/luke-king-0/Daywagon/api/internal/sms"
	"github.com/luke-king-0/Daywagon/api/internal/stock"
)

// fixtureRouter gives behavior tests an already completed verification. Dedicated verification tests
// use NewRouter directly and obtain their cookies through the real send and verify endpoints.
func fixtureRouter(d RouterDeps) http.Handler {
	if d.Bookings == nil {
		return NewRouter(d)
	}
	state := sms.NewMemory()
	d.SMS = sms.NewService(state, d.Bookings, sms.NewFake(), func() time.Time { return manageNow() })
	d.PrivateFakeSMS = false
	h := NewRouter(d)
	fixtures := d.Bookings
	if stale, ok := d.Bookings.(*staleFirstGet); ok {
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
		addFixtureCheckout(r, state)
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

// Existing booking behavior tests start after phone verification. Dedicated checkout verification
// tests instead use NewRouter and drive the real send, verify and authorize steps.
func addFixtureCheckout(r *http.Request, state sms.Store) {
	if r.URL.Path != "/api/bookings" || r.Method != http.MethodPost || r.Body == nil {
		return
	}
	body, err := io.ReadAll(r.Body)
	_ = r.Body.Close()
	r.Body = io.NopCloser(bytes.NewReader(body))
	var in bookingRequest
	if err != nil || json.Unmarshal(body, &in) != nil || !stock.ValidID(in.HoldID) {
		return
	}
	phone, ok := bookings.NormalizePhone(in.Contact.Phone)
	if !ok {
		return
	}
	id := sms.Hash(in.HoldID + ":" + phone)[:43]
	browser := strings.Repeat("b", 43)
	_ = state.PutSession(r.Context(), sms.Hash(id), sms.Session{
		TokenHash: sms.Hash("checkout-hold:" + in.HoldID), BrowserHash: sms.Hash("browser:" + browser),
		PhoneHash: bookings.HashPhone(phone), ExpiresAt: manageNow().Add(sms.CheckoutGrantTTL),
	})
	r.AddCookie(&http.Cookie{Name: checkoutBrowserCookie, Value: browser, Secure: true, HttpOnly: true, SameSite: http.SameSiteStrictMode})
	r.AddCookie(&http.Cookie{Name: checkoutGrantCookie, Value: id, Secure: true, HttpOnly: true, SameSite: http.SameSiteStrictMode})
}
