package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net/http"
	"net/mail"
	"net/url"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"

	"github.com/luke-king-0/ReadyBorrow/api/internal/bookings"
	"github.com/luke-king-0/ReadyBorrow/api/internal/config"
	"github.com/luke-king-0/ReadyBorrow/api/internal/payments"
	"github.com/luke-king-0/ReadyBorrow/api/internal/places"
	"github.com/luke-king-0/ReadyBorrow/api/internal/pricing"
	"github.com/luke-king-0/ReadyBorrow/api/internal/routes"
	"github.com/luke-king-0/ReadyBorrow/api/internal/stock"
)

const (
	// Checkout sessions live at least 30 minutes, so ask for 31. The hold outlives the session by 10 minutes, so a
	// payment completed at the last moment can still confirm it.
	sessionTTL     = 31 * time.Minute
	holdSlack      = 10 * time.Minute
	sessionTimeout = 10 * time.Second

	maxNameRunes  = 80
	maxNotesRunes = 500
	maxEmailLen   = 254
)

type placeRef struct {
	PlaceID string `json:"placeId"`
}

type contactJSON struct {
	Name  string `json:"name"`
	Phone string `json:"phone"`
	Email string `json:"email"`
}

type bookingRequest struct {
	HoldID     string      `json:"holdId"`
	Plan       string      `json:"plan"`
	SelfReturn bool        `json:"selfReturn"`
	AddOns     addOnsJSON  `json:"addOns"`
	Dropoff    *placeRef   `json:"dropoff"`
	Pickup     *placeRef   `json:"pickup"`
	Contact    contactJSON `json:"contact"`
	Notes      string      `json:"notes"`
	// The dates are optional. When sent they must equal the hold's, which guards a page showing stale dates. The
	// booking always takes its dates from the hold.
	DropoffDate   string `json:"dropoffDate"`
	DropoffWindow string `json:"dropoffWindow"`
	PickupDate    string `json:"pickupDate"`
	PickupWindow  string `json:"pickupWindow"`
}

// datesMatch is true for each date or window the request sent that equals the hold's.
func (r bookingRequest) datesMatch(t stock.Trip) bool {
	same := func(sent, held string) bool { return sent == "" || sent == held }
	return same(r.DropoffDate, t.DropoffDate.String()) && same(r.DropoffWindow, t.DropoffWindow) &&
		same(r.PickupDate, t.PickupDate.String()) && same(r.PickupWindow, t.PickupWindow)
}

// validContact checks and normalizes the contact. The phone is returned as 10 digits.
func validContact(c contactJSON, notes string) (bookings.Contact, bool) {
	name := strings.TrimSpace(c.Name)
	if n := utf8.RuneCountInString(name); n < 1 || n > maxNameRunes || strings.ContainsFunc(name, unicode.IsControl) {
		return bookings.Contact{}, false
	}
	var digits strings.Builder
	for _, r := range c.Phone {
		if r >= '0' && r <= '9' {
			digits.WriteRune(r)
		}
	}
	phone := digits.String()
	if len(phone) == 11 && phone[0] == '1' {
		phone = phone[1:]
	}
	if len(phone) != 10 {
		return bookings.Contact{}, false
	}
	email := strings.TrimSpace(c.Email)
	if !plausibleEmail(email) {
		return bookings.Contact{}, false
	}
	notes = strings.TrimSpace(notes)
	if utf8.RuneCountInString(notes) > maxNotesRunes {
		return bookings.Contact{}, false
	}
	return bookings.Contact{Name: name, Phone: phone, Email: email, Notes: notes}, true
}

// plausibleEmail accepts a bare address with a dotted domain. Stripe validates deliverability.
func plausibleEmail(s string) bool {
	if s == "" || len(s) > maxEmailLen {
		return false
	}
	a, err := mail.ParseAddress(s)
	if err != nil || a.Address != s {
		return false
	}
	_, domain, ok := strings.Cut(s, "@")
	return ok && strings.Contains(domain, ".") && !strings.HasSuffix(domain, ".")
}

// checkoutBase is the site origin for Checkout return URLs: PUBLIC_BASE_URL when set, otherwise the request's
// Origin header, but only if it is https or a localhost address. Anything else is refused, so a forged Origin can
// never send a customer off-site after paying.
func checkoutBase(cfg config.Config, r *http.Request) (string, bool) {
	if cfg.PublicBaseURL != "" {
		return cfg.PublicBaseURL, true
	}
	u, err := url.Parse(r.Header.Get("Origin"))
	if err != nil || u.Host == "" || u.User != nil || (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" {
		return "", false
	}
	host := u.Hostname()
	local := host == "localhost" || host == "127.0.0.1" || host == "::1"
	if u.Scheme == "https" || (u.Scheme == "http" && local) {
		return u.Scheme + "://" + u.Host, true
	}
	return "", false
}

func unavailable(w http.ResponseWriter, status int) {
	writeJSON(w, status, map[string]string{"error": "payments_unavailable"})
}

// compactNeed drops zero quantities, so needs compare by content.
func compactNeed(n stock.Need) stock.Need {
	out := stock.Need{}
	for t, q := range n {
		if q != 0 {
			out[t] = q
		}
	}
	return out
}

// createBooking re-prices a held trip on the server, saves the booking, extends the hold past the Checkout
// session and returns the Checkout URL. It never trusts a client total, and never logs contact details,
// addresses, ids or coordinates.
func createBooking(cfg config.Config, provider places.Provider, rp routes.Provider, holdStore stock.Store, pay payments.Checkout, store bookings.Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var req bookingRequest
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBody))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_json"})
			return
		}
		if err := dec.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_json"})
			return
		}
		if !stock.ValidID(req.HoldID) {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_hold"})
			return
		}
		contact, ok := validContact(req.Contact, req.Notes)
		if !ok {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_contact"})
			return
		}
		if req.Plan == "" {
			req.Plan = defaultPlan
		}
		pcfg := pricing.DefaultConfig()
		addOns := pricing.AddOns{
			BigTotePacks:   req.AddOns.BigTotes,
			SmallTotePacks: req.AddOns.SmallTotes,
			DollyPacks:     req.AddOns.Dollies,
		}
		if err := pricing.Validate(pcfg, req.Plan, addOns); err != nil {
			writeQuoteError(w, err)
			return
		}
		if req.Dropoff == nil || req.Dropoff.PlaceID == "" || len(req.Dropoff.PlaceID) > maxPlaceIDLen {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_location"})
			return
		}
		// A pickup sent with selfReturn is ignored, so it is never looked up or stored.
		if !req.SelfReturn {
			if req.Pickup == nil {
				writeQuoteError(w, pricing.ErrPickupRequired)
				return
			}
			if req.Pickup.PlaceID == "" || len(req.Pickup.PlaceID) > maxPlaceIDLen {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_location"})
				return
			}
		}
		if pay == nil || store == nil || holdStore == nil {
			unavailable(w, http.StatusServiceUnavailable)
			return
		}
		base, ok := checkoutBase(cfg, r)
		if !ok {
			unavailable(w, http.StatusServiceUnavailable)
			return
		}
		if provider == nil {
			lookupUnavailable(w, http.StatusServiceUnavailable)
			return
		}
		if rp == nil {
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "route_unavailable"})
			return
		}

		// The hold must still be live and be for this very trip.
		now := time.Now()
		ctx, cancel := context.WithTimeout(r.Context(), lookupTimeout)
		hold, err := holdStore.Get(ctx, req.HoldID)
		cancel()
		if errors.Is(err, stock.ErrNotFound) {
			writeJSON(w, http.StatusConflict, map[string]string{"error": "hold_expired"})
			return
		}
		if err != nil {
			logErrorKind("hold read failed", err)
			unavailable(w, http.StatusServiceUnavailable)
			return
		}
		if hold.Status != stock.StatusPending || !hold.ExpiresAt.After(now) {
			writeJSON(w, http.StatusConflict, map[string]string{"error": "hold_expired"})
			return
		}
		need := stock.NeedFor(stock.DefaultConfig(), pcfg, addOns)
		if !maps.Equal(compactNeed(hold.Need), compactNeed(need)) || hold.Trip.Plan != req.Plan ||
			hold.Trip.DropoffDate == "" || hold.Trip.PickupDate == "" || !req.datesMatch(hold.Trip) {
			writeJSON(w, http.StatusConflict, map[string]string{"error": "hold_mismatch"})
			return
		}

		dropPlace, ok := resolveForStorage(r.Context(), w, provider, req.Dropoff.PlaceID)
		if !ok {
			return
		}
		dropoff := pricing.Point{Lat: dropPlace.Lat, Lng: dropPlace.Lng}
		var pickPlace *places.Place
		var pickup *pricing.Point
		if !req.SelfReturn {
			p, ok := resolveForStorage(r.Context(), w, provider, req.Pickup.PlaceID)
			if !ok {
				return
			}
			pickPlace = &p
			pickup = &pricing.Point{Lat: p.Lat, Lng: p.Lng}
		}
		if !validPoint(dropoff) || (pickup != nil && !validPoint(*pickup)) {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_location"})
			return
		}
		pr, err := priceTrip(r.Context(), cfg.Hub, rp, dropoff, pickup, req.SelfReturn, req.Plan, addOns)
		if err != nil {
			writePriceError(w, err)
			return
		}

		b := bookings.Booking{
			Status:     bookings.StatusPendingPayment,
			Mode:       bookings.ModePayment,
			HoldID:     req.HoldID,
			Trip:       hold.Trip,
			SelfReturn: req.SelfReturn,
			AddOns:     addOns,
			Contact:    contact,
			Dropoff:    bookings.Address{PlaceID: dropPlace.PlaceID, Label: dropPlace.Label, Lat: dropPlace.Lat, Lng: dropPlace.Lng},
			Quote:      pr.res,
		}
		mode := payments.ModePayment
		if pr.res.NeedsReview {
			b.Status, b.Mode, mode = bookings.StatusPendingReview, bookings.ModeSetup, payments.ModeSetup
		}
		if pickPlace != nil {
			b.Pickup = &bookings.Address{PlaceID: pickPlace.PlaceID, Label: pickPlace.Label, Lat: pickPlace.Lat, Lng: pickPlace.Lng}
		}

		ctx, cancel = context.WithTimeout(r.Context(), lookupTimeout)
		defer cancel()
		id, err := store.Create(ctx, b)
		if err != nil {
			logErrorKind("booking create failed", err)
			unavailable(w, http.StatusServiceUnavailable)
			return
		}
		// failed marks the booking dead when a later step fails. The hold is left to expire.
		failed := func() {
			fctx, fcancel := context.WithTimeout(context.WithoutCancel(r.Context()), lookupTimeout)
			defer fcancel()
			if err := store.SetStatus(fctx, id, b.Status, bookings.StatusFailed); err != nil {
				logErrorKind("booking fail mark failed", err)
			}
		}

		sessionExpires := now.Add(sessionTTL).UTC()
		if err := holdStore.Extend(ctx, req.HoldID, sessionExpires.Add(holdSlack)); err != nil {
			failed()
			if errors.Is(err, stock.ErrNotPending) {
				writeJSON(w, http.StatusConflict, map[string]string{"error": "hold_expired"})
				return
			}
			logErrorKind("hold extend failed", err)
			unavailable(w, http.StatusServiceUnavailable)
			return
		}

		sctx, scancel := context.WithTimeout(r.Context(), sessionTimeout)
		defer scancel()
		sess, err := pay.CreateSession(sctx, payments.SessionInput{
			BookingID:   id,
			Mode:        mode,
			AmountCents: pr.res.DepositCents,
			Email:       contact.Email,
			ExpiresAt:   sessionExpires,
			SuccessURL:  base + "/?booking=" + id + "&status=success",
			CancelURL:   base + "/?booking=" + id + "&status=cancel",
		})
		if err != nil {
			logErrorKind("checkout session failed", err)
			failed()
			unavailable(w, http.StatusBadGateway)
			return
		}
		// The webhook finds the booking by its id, so a failed save here does not stop the customer paying.
		if err := store.SetSession(ctx, id, sess.ID); err != nil {
			logErrorKind("booking session save failed", err)
		}
		writeJSON(w, http.StatusCreated, map[string]string{"bookingId": id, "checkoutUrl": sess.URL})
	}
}

// resolveForStorage looks up a place under the Storage intended use and writes the error response on failure.
func resolveForStorage(parent context.Context, w http.ResponseWriter, p places.Provider, id string) (places.Place, bool) {
	ctx, cancel := context.WithTimeout(parent, lookupTimeout)
	defer cancel()
	got, err := p.ResolveForStorage(ctx, id)
	if errors.Is(err, places.ErrNotFound) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_location"})
		return places.Place{}, false
	}
	if err != nil {
		logErrorKind("place resolve failed", err)
		lookupUnavailable(w, http.StatusBadGateway)
		return places.Place{}, false
	}
	return got, true
}

type bookingStatusJSON struct {
	Status        string `json:"status"`
	DropoffDate   string `json:"dropoffDate"`
	DropoffWindow string `json:"dropoffWindow"`
	PickupDate    string `json:"pickupDate"`
	PickupWindow  string `json:"pickupWindow"`
	DepositCents  int64  `json:"depositCents"`
}

// getBooking returns a booking's status and dates. The unguessable id is the only secret, so it returns no contact
// details or addresses.
func getBooking(store bookings.Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id := chi.URLParam(r, "id")
		if !bookings.ValidID(id) {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_booking"})
			return
		}
		if store == nil {
			unavailable(w, http.StatusServiceUnavailable)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), lookupTimeout)
		defer cancel()
		b, err := store.Get(ctx, id)
		if errors.Is(err, bookings.ErrNotFound) {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "not_found"})
			return
		}
		if err != nil {
			logErrorKind("booking read failed", err)
			unavailable(w, http.StatusServiceUnavailable)
			return
		}
		writeJSON(w, http.StatusOK, bookingStatusJSON{
			Status:        b.Status,
			DropoffDate:   b.Trip.DropoffDate.String(),
			DropoffWindow: b.Trip.DropoffWindow,
			PickupDate:    b.Trip.PickupDate.String(),
			PickupWindow:  b.Trip.PickupWindow,
			DepositCents:  b.Quote.DepositCents,
		})
	}
}
