package httpapi

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"maps"
	"net/http"
	"net/mail"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"

	"github.com/luke-king-0/ReadyBorrow/api/internal/attribution"
	"github.com/luke-king-0/ReadyBorrow/api/internal/blocks"
	"github.com/luke-king-0/ReadyBorrow/api/internal/bookings"
	"github.com/luke-king-0/ReadyBorrow/api/internal/calendar"
	"github.com/luke-king-0/ReadyBorrow/api/internal/config"
	"github.com/luke-king-0/ReadyBorrow/api/internal/notify"
	"github.com/luke-king-0/ReadyBorrow/api/internal/payments"
	"github.com/luke-king-0/ReadyBorrow/api/internal/places"
	"github.com/luke-king-0/ReadyBorrow/api/internal/pricing"
	"github.com/luke-king-0/ReadyBorrow/api/internal/reqlog"
	"github.com/luke-king-0/ReadyBorrow/api/internal/routes"
	"github.com/luke-king-0/ReadyBorrow/api/internal/stock"
)

const (
	// Checkout sessions live at least 30 minutes, so ask for 31. The hold outlives the session by 10 minutes, so a
	// payment completed at the last moment can still confirm it.
	checkoutSessionLifetime = 31 * time.Minute
	holdSlack               = 10 * time.Minute
	sessionTimeout          = 10 * time.Second

	// maxCheckoutKeys bounds the idempotency keys one retry walks through after cached 5xx answers.
	maxCheckoutKeys = 3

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
	// SubmissionID is the web client's per-attempt UUID v4, kept across retries of one attempt. A retry is a replay
	// only when it carries the same id and the same request fingerprint.
	SubmissionID string `json:"submissionId"`
	HoldID       string `json:"holdId"`
	Plan         string `json:"plan"`
	SelfReturn   bool   `json:"selfReturn"`
	// SelfPickup means the customer collects the kit at the handoff spot. It must equal the hold's, and then
	// Dropoff is not needed and is ignored.
	SelfPickup bool        `json:"selfPickup"`
	AddOns     addOnsJSON  `json:"addOns"`
	Dropoff    *placeRef   `json:"dropoff"`
	Pickup     *placeRef   `json:"pickup"`
	Contact    contactJSON `json:"contact"`
	Notes      string      `json:"notes"`
	// AgreedTerms and TermsVersion record that the customer agreed to the draft of the terms they saw.
	AgreedTerms  bool               `json:"agreedTerms"`
	TermsVersion string             `json:"termsVersion"`
	Source       attribution.Source `json:"source"`
	// The dates are optional. When sent they must equal the hold's, which guards a page showing stale dates. The
	// booking always takes its dates from the hold.
	DropoffDate   string `json:"dropoffDate"`
	DropoffWindow string `json:"dropoffWindow"`
	PickupDate    string `json:"pickupDate"`
	PickupWindow  string `json:"pickupWindow"`
	// Website is the honeypot: hidden on the page, so only a bot fills it.
	Website string `json:"website"`
}

// datesMatch is true for each date or window the request sent that equals the hold's.
func (r bookingRequest) datesMatch(t stock.Trip) bool {
	same := func(sent, held string) bool { return sent == "" || sent == held }
	return same(r.DropoffDate, t.DropoffDate.String()) && same(r.DropoffWindow, t.DropoffWindow) &&
		same(r.PickupDate, t.PickupDate.String()) && same(r.PickupWindow, t.PickupWindow)
}

var submissionIDPattern = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)

// validSubmissionID is a lowercase UUID v4.
func validSubmissionID(id string) bool { return submissionIDPattern.MatchString(id) }

// fingerprint is the SHA-256 (hex) of the normalized request: everything that makes one customer's booking differ
// from another's on the same hold. The contact is normalized the way it is stored, with the email lowercased. The trip
// dates are not hashed as sent: the hold id fixes the held dates and datesMatch has already required any sent date to
// equal them, so a request that spells the dates out and one that omits them are the same request.
func (r bookingRequest) fingerprint(c bookings.Contact, plan string) string {
	var drop, pick string
	if !r.SelfPickup && r.Dropoff != nil {
		drop = r.Dropoff.PlaceID
	}
	if !r.SelfReturn && r.Pickup != nil {
		pick = r.Pickup.PlaceID
	}
	fields := []string{
		r.HoldID, plan,
		strconv.Itoa(r.AddOns.BigTotes), strconv.Itoa(r.AddOns.SmallTotes), strconv.Itoa(r.AddOns.Dollies),
		strconv.FormatBool(r.SelfPickup), strconv.FormatBool(r.SelfReturn),
		drop, pick,
		c.Name, c.Phone, strings.ToLower(c.Email), c.Notes, r.TermsVersion,
	}
	h := sha256.New()
	for _, f := range fields {
		// Length-prefix each field so two different requests never join to the same bytes.
		h.Write([]byte(strconv.Itoa(len(f)) + ":" + f + "|"))
	}
	return hex.EncodeToString(h.Sum(nil))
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
// Origin header, but only if it is https or a localhost address. Anything else is refused. A caller who forges the
// Origin only changes the return URLs of the checkout it starts itself, so it affects nobody else's booking. Prod
// never falls back to the Origin header: without PUBLIC_BASE_URL its payments are unavailable.
func checkoutBase(cfg config.Config, r *http.Request) (string, bool) {
	if cfg.PublicBaseURL != "" {
		return cfg.PublicBaseURL, true
	}
	if cfg.Stage == "prod" {
		return "", false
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

// storeUnavailable answers 503 for an outage of the hold store (hold_unavailable) or booking store
// (booking_unavailable), apart from payments_unavailable, which means payments are off or Stripe failed.
func storeUnavailable(w http.ResponseWriter, code string) {
	writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": code})
}

// checkoutResponse is the 200 or 201 body: where to send the customer to pay.
func checkoutResponse(w http.ResponseWriter, status int, id, url string) {
	writeJSON(w, status, map[string]string{"bookingId": id, "checkoutUrl": url})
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
func createBooking(cfg config.Config, provider places.Provider, rp routes.Provider, holdStore stock.Store, pay payments.Checkout, store bookings.Store, blk blocks.Store, notifier notify.Notifier) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var req bookingRequest
		if !decodeJSON(w, r, maxBody, &req) {
			return
		}
		if honeypotFilled(r.Context(), req.Website, "/api/bookings") {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_request"})
			return
		}
		if !validSubmissionID(req.SubmissionID) {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_submission"})
			return
		}
		cal := calendarFor(cfg)
		if req.SelfPickup && !cal.Handoff.Enabled {
			writeSelfPickupUnavailable(w)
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
		pcfg := pricing.DefaultConfig()
		if !req.AgreedTerms {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "terms_not_accepted"})
			return
		}
		if req.TermsVersion != pcfg.TermsVersion {
			writeJSON(w, http.StatusConflict, map[string]string{"error": "terms_changed"})
			return
		}
		if req.Plan == "" {
			req.Plan = defaultPlan
		}
		addOns := pricing.AddOns{
			BigTotePacks:   req.AddOns.BigTotes,
			SmallTotePacks: req.AddOns.SmallTotes,
			DollyPacks:     req.AddOns.Dollies,
		}
		if err := pricing.Validate(pcfg, req.Plan, addOns); err != nil {
			writeQuoteError(r.Context(), w, err)
			return
		}
		// A drop-off sent with selfPickup is ignored, so it is never looked up or stored.
		if !req.SelfPickup && (req.Dropoff == nil || req.Dropoff.PlaceID == "" || len(req.Dropoff.PlaceID) > maxPlaceIDLen) {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_location"})
			return
		}
		// A pickup sent with selfReturn is ignored, so it is never looked up or stored.
		if !req.SelfReturn {
			if req.Pickup == nil {
				writeQuoteError(r.Context(), w, pricing.ErrPickupRequired)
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
		// Two skipped stops need no place or route lookup at all.
		doorstep := !req.SelfPickup || !req.SelfReturn
		if doorstep && provider == nil {
			lookupUnavailable(w, http.StatusServiceUnavailable)
			return
		}
		if doorstep && rp == nil {
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "route_unavailable"})
			return
		}

		replayKey := replayID{submission: req.SubmissionID, fingerprint: req.fingerprint(contact, req.Plan)}

		// The hold must still be live and be for this very trip.
		now := time.Now()
		ctx, cancel := context.WithTimeout(r.Context(), lookupTimeout)
		hold, err := holdStore.Get(ctx, req.HoldID)
		cancel()
		if err != nil && !errors.Is(err, stock.ErrNotFound) {
			logErrorKind(r.Context(), "hold read failed", err)
			storeUnavailable(w, "hold_unavailable")
			return
		}
		if err != nil || hold.Status != stock.StatusPending || !hold.ExpiresAt.After(now) {
			// A retry after the server already created the booking (the first answer was lost) gets that booking back,
			// as the first success did, but only for the same attempt and the same request. Nothing is created,
			// extended or charged again.
			if replayedBooking(r.Context(), w, store, req.HoldID, replayKey, base, hold, err == nil) {
				return
			}
			writeJSON(w, http.StatusConflict, map[string]string{"error": "hold_expired"})
			return
		}
		need := stock.NeedFor(stock.DefaultConfig(), pcfg, addOns)
		if !maps.Equal(compactNeed(hold.Need), compactNeed(need)) || hold.Trip.Plan != req.Plan || hold.Trip.SelfPickup != req.SelfPickup ||
			hold.Trip.DropoffDate == "" || hold.Trip.PickupDate == "" || !req.datesMatch(hold.Trip) {
			writeJSON(w, http.StatusConflict, map[string]string{"error": "hold_mismatch"})
			return
		}

		// A hold backs at most one live booking. A repeated request for a booking that is still waiting returns its
		// Checkout page. A failed booking gives the hold up.
		replaces, owned, done := existingBooking(r.Context(), w, pay, store, req.HoldID, replayKey, base)
		if done && owned == nil {
			return
		}
		if owned != nil {
			// The same attempt again, whose Stripe session was never saved: send the same Checkout inputs under the
			// same idempotency key, so Stripe returns the session it already made or makes the only one.
			startCheckout(r.Context(), w, cfg, pay, store, holdStore, notifier, *owned, true)
			return
		}

		// The owner may have blocked a day since the hold was made. Nothing is created for it.
		bctx, bcancel := context.WithTimeout(r.Context(), lookupTimeout)
		blocked, err := blockedDays(bctx, blk, hold.Trip.DropoffDate, hold.Trip.PickupDate)
		bcancel()
		if err != nil {
			logErrorKind(r.Context(), "booking blocks read failed", err)
			storeUnavailable(w, "hold_unavailable")
			return
		}
		if blocked[hold.Trip.DropoffDate] || blocked[hold.Trip.PickupDate] {
			writeJSON(w, http.StatusConflict, map[string]string{"error": "date_blocked"})
			return
		}

		var dropPlace places.Place
		var dropoff *pricing.Point
		if !req.SelfPickup {
			p, ok := resolveForStorage(r.Context(), w, provider, req.Dropoff.PlaceID)
			if !ok {
				return
			}
			dropPlace = p
			dropoff = &pricing.Point{Lat: p.Lat, Lng: p.Lng}
		}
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
		if (dropoff != nil && !validPoint(*dropoff)) || (pickup != nil && !validPoint(*pickup)) {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_location"})
			return
		}
		pr, err := priceTrip(r.Context(), cfg.Hub, rp, dropoff, pickup, req.SelfPickup, req.SelfReturn, req.Plan, addOns)
		if err != nil {
			writePriceError(r.Context(), w, err)
			return
		}

		b := bookings.Booking{
			Status:       bookings.StatusPendingPayment,
			Mode:         bookings.ModePayment,
			HoldID:       req.HoldID,
			Trip:         hold.Trip,
			SelfReturn:   req.SelfReturn,
			AddOns:       addOns,
			Contact:      contact,
			SelfPickup:   req.SelfPickup,
			Quote:        pr.res,
			TermsVersion: pcfg.TermsVersion,
			AgreedAt:     now.UTC().Format(time.RFC3339),
			Source:       attribution.Sanitize(req.Source),
			// The Checkout inputs are saved with the booking, before any Stripe call, so every retry sends the same ones.
			SubmissionID:      replayKey.submission,
			Fingerprint:       replayKey.fingerprint,
			CheckoutExpiresAt: now.Add(checkoutSessionLifetime).UTC().Format(time.RFC3339),
			CheckoutBase:      base,
		}
		if pr.res.NeedsReview {
			b.Status, b.Mode = bookings.StatusPendingReview, bookings.ModeSetup
		}
		if req.SelfPickup {
			b.Handoff = &bookings.Handoff{Label: cal.Handoff.Label, Address: cal.Handoff.Address, Instructions: cal.Handoff.Instructions}
		} else {
			b.Dropoff = bookings.Address{PlaceID: dropPlace.PlaceID, Label: dropPlace.Label, Lat: dropPlace.Lat, Lng: dropPlace.Lng}
		}
		if pickPlace != nil {
			b.Pickup = &bookings.Address{PlaceID: pickPlace.PlaceID, Label: pickPlace.Label, Lat: pickPlace.Lat, Lng: pickPlace.Lng}
		}

		// Each store call gets its own deadline, so a slow step does not starve the ones after it.
		ctx, cancel = context.WithTimeout(r.Context(), lookupTimeout)
		id, err := store.Create(ctx, b, replaces)
		cancel()
		reqlog.SetBookingID(r.Context(), id)
		if errors.Is(err, bookings.ErrHoldClaimed) {
			writeJSON(w, http.StatusConflict, map[string]string{"error": "hold_mismatch"})
			return
		}
		if errors.Is(err, bookings.ErrHoldNotPending) {
			writeJSON(w, http.StatusConflict, map[string]string{"error": "hold_expired"})
			return
		}
		if err != nil {
			logOperationError(r.Context(), "booking.transition", "create", "booking create failed", err)
			storeUnavailable(w, "booking_unavailable")
			return
		}
		logOperation(r.Context(), "booking.transition", "create", "created")
		b.ID = id
		startCheckout(r.Context(), w, cfg, pay, store, holdStore, notifier, b, false)
	}
}

// startCheckout extends the hold past the Checkout session, creates the session from the booking's persisted inputs,
// saves it and answers with the Checkout URL: 201 for a new booking, 200 for a retry of one whose session was never
// saved. Only a definite Stripe refusal marks the booking failed. Any other error (a timeout, a network failure, a
// 5xx) leaves it pending with the same inputs and the same idempotency key, so the retry gets the one session
// Stripe may already have made. A retry never replaces the booking on the hold until the booking is failed.
func startCheckout(ctx context.Context, w http.ResponseWriter, cfg config.Config, pay payments.Checkout, store bookings.Store, holdStore stock.Store, notifier notify.Notifier, b bookings.Booking, replay bool) {
	id := b.ID
	// failed marks the booking dead when a later step fails. The hold is left to expire.
	failed := func() {
		fctx, fcancel := context.WithTimeout(context.WithoutCancel(ctx), lookupTimeout)
		defer fcancel()
		if err := store.SetStatus(fctx, id, b.Status, bookings.StatusFailed); err != nil {
			logOperationError(fctx, "booking.transition", "mark_failed", "booking fail mark failed", err)
			return
		}
		logOperation(fctx, "booking.transition", "mark_failed", "marked_failed")
	}
	sessionExpires, perr := time.Parse(time.RFC3339, b.CheckoutExpiresAt)
	if perr != nil || b.CheckoutBase == "" {
		// A booking saved without its Checkout inputs can never start a session.
		logOperationError(ctx, "booking.transition", "checkout_inputs", "booking checkout inputs missing", errors.New("missing checkout inputs"))
		failed()
		unavailable(w, http.StatusServiceUnavailable)
		return
	}
	mode := payments.Mode(b.Mode)

	ectx, cancel := context.WithTimeout(ctx, lookupTimeout)
	err := holdStore.Extend(ectx, b.HoldID, sessionExpires.Add(holdSlack))
	cancel()
	if err != nil {
		// A failed extension never marks the booking failed, whichever request makes it: another request on the same
		// booking may have extended the hold and opened the one Checkout session, and a failed booking would let a
		// third request replace it and open a second. The booking stays pending, and a retry or the expiry event
		// settles it.
		if errors.Is(err, stock.ErrNotPending) {
			logOperation(ctx, "stock.hold", "extend", "hold_expired")
			writeJSON(w, http.StatusConflict, map[string]string{"error": "hold_expired"})
			return
		}
		logOperationError(ctx, "stock.hold", "extend", "hold extend failed", err)
		storeUnavailable(w, "hold_unavailable")
		return
	}
	logOperation(ctx, "stock.hold", "extend", "extended")

	in := payments.SessionInput{
		BookingID:   id,
		Mode:        mode,
		AmountCents: b.Quote.DepositCents,
		Email:       b.Contact.Email,
		ExpiresAt:   sessionExpires,
		SuccessURL:  confirmationURL(b.CheckoutBase, id, "success"),
		CancelURL:   confirmationURL(b.CheckoutBase, id, "cancel"),
	}
	var sess payments.Session
	// Stripe caches a 5xx answer under the idempotency key that made it, so an unchanged retry would get the same error
	// for ever. A retry whose first key answers 5xx moves on to the next key. Every key sends the same inputs, and a
	// session paid twice is refunded as a duplicate.
	for attempt := 0; ; attempt++ {
		if attempt > 0 {
			in.IdempotencyKey = "checkout-" + id + "-" + strconv.Itoa(attempt+1)
		}
		sctx, scancel := context.WithTimeout(ctx, sessionTimeout)
		sess, err = pay.CreateSession(sctx, in)
		scancel()
		if err == nil || !replay || !payments.ServerError(err) || attempt+1 >= maxCheckoutKeys {
			break
		}
	}
	if err != nil {
		logErrorKind(ctx, "checkout session failed", err)
		if payments.DefiniteFailure(err) {
			failed()
		}
		unavailable(w, http.StatusBadGateway)
		return
	}
	if isDevFake(cfg, pay) {
		if !confirmDevFake(ctx, w, pay, store, holdStore, notifier, id, sess.ID, b.HoldID, mode, failed) {
			return
		}
	}
	// The webhook finds the booking by its id, so a failed save here does not stop the customer paying. The
	// session exists now, so the save is not cut short by the client hanging up.
	sctx2, cancel2 := context.WithTimeout(context.WithoutCancel(ctx), lookupTimeout)
	err = store.SetSession(sctx2, id, sess.ID, sess.URL)
	cancel2()
	if err != nil {
		logErrorKind(ctx, "booking session save failed", err)
	}
	status := http.StatusCreated
	if replay {
		status = http.StatusOK
	}
	checkoutResponse(w, status, id, sess.URL)
}

// confirmationURL is the app's own page for a booking: the return page Checkout sends the customer back to.
func confirmationURL(base, id, status string) string {
	return base + "/?booking=" + id + "&status=" + status
}

func isDevFake(cfg config.Config, pay payments.Checkout) bool {
	if !cfg.FakePaymentsEnabled || (cfg.Stage != "dev" && cfg.Stage != "local") {
		return false
	}
	_, ok := pay.(*payments.DevFake)
	return ok
}

// confirmDevFake runs the completion flow inline when dev-only fake payments are active, before SetSession
// stores CheckoutURL so a failed confirmation never leaves an unconfirmed booking retryable to 200.
func confirmDevFake(ctx context.Context, w http.ResponseWriter, pay payments.Checkout, store bookings.Store, holdStore stock.Store, notifier notify.Notifier, id, sessionID, holdID string, mode payments.Mode, failed func()) bool {
	ev := payments.Event{
		ID:         "evt_dev_" + id,
		Type:       payments.EventCompleted,
		BookingID:  id,
		SessionID:  sessionID,
		Mode:       string(mode),
		CustomerID: "cus_dev_" + id,
	}
	if mode == payments.ModePayment {
		ev.PaymentStatus = "paid"
		ev.PaymentIntentID = "pi_dev_" + id
	} else {
		ev.SetupIntentID = "seti_dev_" + id
	}
	wctx, wcancel := context.WithTimeout(context.WithoutCancel(ctx), webhookTimeout)
	defer wcancel()
	if err := processEvent(wctx, ev, pay, store, holdStore, notifier); err != nil {
		logErrorKind(wctx, "dev fake booking confirm failed", err)
		failed()
		if rerr := holdStore.ReleaseConfirmedForBooking(wctx, holdID, id); errors.Is(rerr, stock.ErrNotConfirmed) {
			_ = holdStore.ReleaseForBooking(wctx, holdID, id)
		}
		storeUnavailable(w, "booking_unavailable")
		return false
	}
	if _, err := store.MarkEvent(wctx, ev.ID); err != nil {
		logErrorKind(wctx, "dev fake event mark failed", err)
	}
	return true
}

// replayID is what makes a request the retry of an earlier one: the client's submission id and the request
// fingerprint. Both must match the booking's.
type replayID struct{ submission, fingerprint string }

func (k replayID) matches(b bookings.Booking) bool {
	return k.submission != "" && b.SubmissionID != "" &&
		subtle.ConstantTimeCompare([]byte(k.submission), []byte(b.SubmissionID)) == 1 &&
		subtle.ConstantTimeCompare([]byte(k.fingerprint), []byte(b.Fingerprint)) == 1
}

// holdInUse answers a request on a hold whose booking belongs to another attempt or another request. It never says
// whose, and never carries a booking id or URL.
func holdInUse(w http.ResponseWriter) {
	writeJSON(w, http.StatusConflict, map[string]string{"error": "hold_in_use"})
}

// completedBooking is true once the customer has finished Checkout: the deposit was paid (confirmed and after) or the
// card was saved for a booking in review. The Stripe page is of no use then.
func completedBooking(b bookings.Booking) bool {
	switch b.Status {
	case bookings.StatusConfirmed, bookings.StatusDelivered, bookings.StatusCollected:
		return true
	case bookings.StatusPendingReview:
		return b.CardSaved
	}
	return false
}

// existingBooking checks whether the hold already has a booking. It returns done=true after writing the response.
// A booking of another attempt or another request is 409 hold_in_use. For the same attempt and request: a completed
// booking gets the app's confirmation page (200), a booking waiting for payment or review gets its saved Checkout
// page (200), or, with no page saved yet, is returned as owned (and done) so the caller recreates the session. Any other state
// is 409 hold_mismatch, and 503 is a store failure. replaces is the failed booking whose claim a new booking may take
// over.
func existingBooking(parent context.Context, w http.ResponseWriter, pay payments.Checkout, store bookings.Store, holdID string, key replayID, base string) (replaces string, owned *bookings.Booking, done bool) {
	ctx, cancel := context.WithTimeout(parent, lookupTimeout)
	defer cancel()
	owner, err := store.HoldOwner(ctx, holdID)
	if errors.Is(err, bookings.ErrNotFound) {
		return "", nil, false
	}
	var cur bookings.Booking
	if err == nil {
		reqlog.SetBookingID(ctx, owner)
		cur, err = store.Get(ctx, owner)
	}
	if errors.Is(err, bookings.ErrNotFound) {
		holdInUse(w)
		return "", nil, true
	}
	if err != nil {
		logErrorKind(ctx, "hold booking read failed", err)
		storeUnavailable(w, "booking_unavailable")
		return "", nil, true
	}
	switch {
	case cur.Status == bookings.StatusFailed:
		return owner, nil, false
	case !key.matches(cur):
		// Another attempt may take the hold only once the booking's Checkout session is known to be expired: a customer
		// who changed their details after an unanswered request is not stuck behind a link that can never be paid.
		if cur.SessionID != "" && !completedBooking(cur) && (cur.Status == bookings.StatusPendingPayment || cur.Status == bookings.StatusPendingReview) {
			if sess, rerr := pay.RetrieveSession(ctx, cur.SessionID); rerr == nil && sess.Status == payments.SessionExpired {
				if serr := store.SetStatus(ctx, owner, cur.Status, bookings.StatusFailed); serr == nil {
					logOperation(ctx, "booking.transition", "mark_failed", "marked_failed")
					return owner, nil, false
				}
			}
		}
		holdInUse(w)
	case completedBooking(cur):
		checkoutResponse(w, http.StatusOK, owner, confirmationURL(base, owner, "success"))
	case cur.Status != bookings.StatusPendingPayment && cur.Status != bookings.StatusPendingReview:
		writeJSON(w, http.StatusConflict, map[string]string{"error": "hold_mismatch"})
	case cur.SessionID == "" && cur.CheckoutURL != "":
		checkoutResponse(w, http.StatusOK, owner, cur.CheckoutURL)
	case cur.SessionID != "":
		// Whatever the booking saved, ask Stripe what the session is now: the customer may have paid before the webhook
		// landed, or it may have expired.
		sess, rerr := pay.RetrieveSession(ctx, cur.SessionID)
		if rerr != nil {
			logErrorKind(ctx, "checkout session read failed", rerr)
			unavailable(w, http.StatusBadGateway)
			return "", nil, true
		}
		switch sess.Status {
		case payments.SessionComplete:
			checkoutResponse(w, http.StatusOK, owner, confirmationURL(base, owner, "success"))
		case payments.SessionExpired:
			// A definite failure: the link can never be paid, so the hold is free for a new attempt.
			if serr := store.SetStatus(ctx, owner, cur.Status, bookings.StatusFailed); serr != nil {
				logOperationError(ctx, "booking.transition", "mark_failed", "booking fail mark failed", serr)
				storeUnavailable(w, "booking_unavailable")
				return "", nil, true
			}
			logOperation(ctx, "booking.transition", "mark_failed", "marked_failed")
			return owner, nil, false
		default:
			url := sess.URL
			if url == "" {
				url = cur.CheckoutURL
			}
			if url == "" {
				cur.ID = owner
				return "", &cur, true
			}
			checkoutResponse(w, http.StatusOK, owner, url)
		}
	default:
		cur.ID = owner
		return "", &cur, true
	}
	return "", nil, true
}

// replayedBooking answers a retried request whose hold is no longer live because its own booking already used it
// (confirmed on dev, or paid while the first answer was lost). A booking of another attempt or request is 409
// hold_in_use. For the same attempt and request it writes 200 with the app's confirmation page for a completed
// booking, or for one still waiting whose hold is already confirmed (the webhook has not caught up), or 503 on a store
// failure, and returns true. It returns false when the hold has no live booking (none, failed, cancelled or expired),
// so the caller reports hold_expired. It never returns a Stripe URL.
func replayedBooking(parent context.Context, w http.ResponseWriter, store bookings.Store, holdID string, key replayID, base string, hold stock.Info, holdFound bool) bool {
	ctx, cancel := context.WithTimeout(parent, lookupTimeout)
	defer cancel()
	owner, err := store.HoldOwner(ctx, holdID)
	var cur bookings.Booking
	if err == nil {
		cur, err = store.Get(ctx, owner)
	}
	if errors.Is(err, bookings.ErrNotFound) {
		return false
	}
	if err != nil {
		logErrorKind(ctx, "hold booking read failed", err)
		storeUnavailable(w, "booking_unavailable")
		return true
	}
	if cur.Status == bookings.StatusFailed {
		return false
	}
	if !key.matches(cur) {
		holdInUse(w)
		return true
	}
	waiting := cur.Status == bookings.StatusPendingPayment || cur.Status == bookings.StatusPendingReview
	if completedBooking(cur) || (waiting && holdFound && hold.Status == stock.StatusConfirmed) {
		checkoutResponse(w, http.StatusOK, owner, confirmationURL(base, owner, "success"))
		return true
	}
	return false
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
		logErrorKind(ctx, "place resolve failed", err)
		lookupUnavailable(w, http.StatusBadGateway)
		return places.Place{}, false
	}
	return got, true
}

type bookingStatusJSON struct {
	Status        string `json:"status"`
	DropoffDate   string `json:"dropoffDate"`
	DropoffWindow string `json:"dropoffWindow"`
	// The window labels come from the calendar config, e.g. "Sat 8–11 AM".
	DropoffWindowLabel string `json:"dropoffWindowLabel"`
	PickupDate         string `json:"pickupDate"`
	PickupWindow       string `json:"pickupWindow"`
	PickupWindowLabel  string `json:"pickupWindowLabel"`
	DepositCents       int64  `json:"depositCents"`
	// TotalCents and BalanceCents (the total minus the deposit) let the confirmation page show the money. CancelDeadline
	// is when a free cancel or date change ends (RFC 3339, New York time); it is omitted when the drop-off is unknown.
	TotalCents     int64  `json:"totalCents"`
	BalanceCents   int64  `json:"balanceCents"`
	CancelDeadline string `json:"cancelDeadline,omitempty"`
	// SelfPickup is omitted when false, so a doorstep booking reads exactly as before. When true the handoff fields are set
	// from the booking's snapshot and the drop-off window label is the appointment label.
	SelfPickup bool `json:"selfPickup,omitempty"`
	// SelfReturn is omitted when false: the customer brings the kit back, so the pickup date is a return-by day.
	SelfReturn          bool   `json:"selfReturn,omitempty"`
	HandoffLabel        string `json:"handoffLabel,omitempty"`
	HandoffAddress      string `json:"handoffAddress,omitempty"`
	HandoffInstructions string `json:"handoffInstructions,omitempty"`
	// PayLink is the Checkout page for a booking that is awaiting payment. Like the booking id, it only lets the
	// holder pay the deposit. Refunded is set on a cancelled booking whose deposit was refunded or is being refunded.
	PayLink  string `json:"payLink,omitempty"`
	Refunded bool   `json:"refunded,omitempty"`
	// ManagePath is the customer's private manage link (/?manage=<token>), shown only within two hours of the token
	// being issued, for the return page. The booking id must not stay a cancel or reschedule credential, so later the
	// owner's admin detail is the only place that returns it.
	ManagePath string `json:"managePath,omitempty"`
}

// windowLabel is the calendar's label for a window id, or the id itself when the calendar has no such window.
func windowLabel(ws []calendar.Window, id string) string {
	for _, w := range ws {
		if w.ID == id {
			return w.Label
		}
	}
	return id
}

// getBooking returns a booking's status and dates. The unguessable id is the only secret, so it returns no contact
// details or addresses.
func getBooking(cfg config.Config, store bookings.Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		// The answer can carry the manage link, a credential: keep every answer out of caches.
		w.Header().Set("Cache-Control", "no-store")
		id := chi.URLParam(r, "id")
		if !bookings.ValidID(id) {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_booking"})
			return
		}
		if store == nil {
			unavailable(w, http.StatusServiceUnavailable)
			return
		}
		reqlog.SetBookingID(r.Context(), id)
		ctx, cancel := context.WithTimeout(r.Context(), lookupTimeout)
		defer cancel()
		b, err := store.Get(ctx, id)
		if errors.Is(err, bookings.ErrNotFound) {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "not_found"})
			return
		}
		if err != nil {
			logErrorKind(ctx, "booking read failed", err)
			storeUnavailable(w, "booking_unavailable")
			return
		}
		cal := calendarFor(cfg)
		dropWindows := cal.DropoffWindows(b.SelfPickup)
		out := bookingStatusJSON{
			Status:             b.Status,
			DropoffDate:        b.Trip.DropoffDate.String(),
			DropoffWindow:      b.Trip.DropoffWindow,
			DropoffWindowLabel: windowLabel(dropWindows, b.Trip.DropoffWindow),
			PickupDate:         b.Trip.PickupDate.String(),
			PickupWindow:       b.Trip.PickupWindow,
			PickupWindowLabel:  windowLabel(cal.Windows, b.Trip.PickupWindow),
			DepositCents:       b.Quote.DepositCents,
			TotalCents:         b.Quote.TotalCents,
			BalanceCents:       bookings.BalanceCents(b.Quote),
			SelfPickup:         b.SelfPickup,
			SelfReturn:         b.SelfReturn,
		}
		if b.Status == bookings.StatusAwaitingPayment {
			out.PayLink = b.CheckoutURL
		}
		if at, ok := cancelPolicy().Deadline(cal, b); ok {
			out.CancelDeadline = at.Format(time.RFC3339)
		}
		out.Refunded = b.Status == bookings.StatusCancelled && (b.DepositRefundID != "" || b.DepositRefundFailed)
		if b.SelfPickup && b.Handoff != nil {
			out.HandoffLabel, out.HandoffAddress, out.HandoffInstructions = b.Handoff.Label, b.Handoff.Address, b.Handoff.Instructions
		}
		if bookings.WantsToken(b.Status, b.CardSaved) {
			out.ManagePath = bookingManagePath(ctx, store, id, true)
		}
		writeJSON(w, http.StatusOK, out)
	}
}
