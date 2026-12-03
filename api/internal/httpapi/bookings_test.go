package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stripe/stripe-go/v87"

	"github.com/luke-king-0/Daywagon/api/internal/attribution"
	"github.com/luke-king-0/Daywagon/api/internal/blocks"
	"github.com/luke-king-0/Daywagon/api/internal/bookings"
	"github.com/luke-king-0/Daywagon/api/internal/calendar"
	"github.com/luke-king-0/Daywagon/api/internal/config"
	"github.com/luke-king-0/Daywagon/api/internal/payments"
	"github.com/luke-king-0/Daywagon/api/internal/places"
	"github.com/luke-king-0/Daywagon/api/internal/pricing"
	"github.com/luke-king-0/Daywagon/api/internal/routes"
	"github.com/luke-king-0/Daywagon/api/internal/stock"
)

// fakePlaces resolves a place ID to a fixed position and records which lookups used the Storage intent.
type fakePlaces struct {
	known         map[string]places.Place
	err           error
	storageCalls  []string
	singleUseCall int
}

func newFakePlaces() *fakePlaces {
	return &fakePlaces{known: map[string]places.Place{
		"near": {PlaceID: "near", Label: "1 Near St, Amelia, OH", Lat: 39.036, Lng: -84.23},
		"far":  {PlaceID: "far", Label: "9 Far Rd, Dayton, OH", Lat: 40, Lng: -84.2},
		"none": {PlaceID: "none", Label: "No Route", Lat: 39.6, Lng: -84.2},
	}}
}

func (f *fakePlaces) Suggest(context.Context, string) ([]places.Suggestion, error) { return nil, nil }

func (f *fakePlaces) Resolve(context.Context, string) (places.Place, error) {
	f.singleUseCall++
	return places.Place{}, errors.New("booking must resolve for storage")
}

func (f *fakePlaces) ResolveForStorage(_ context.Context, id string) (places.Place, error) {
	f.storageCalls = append(f.storageCalls, id)
	if f.err != nil {
		return places.Place{}, f.err
	}
	p, ok := f.known[id]
	if !ok {
		return places.Place{}, places.ErrNotFound
	}
	return p, nil
}

type bookingEnv struct {
	cfg      config.Config
	places   *fakePlaces
	routes   routes.Provider
	stock    stock.Store
	bookings bookings.Store
	pay      *payments.Fake
}

func newBookingEnv() *bookingEnv {
	m := newMem()
	return &bookingEnv{
		cfg:      config.Config{Hub: testHub, PublicBaseURL: "https://rent.example.test"},
		places:   newFakePlaces(),
		routes:   newFakeRoutes(),
		stock:    m,
		bookings: bookings.NewMemoryWithStock(m),
		pay:      &payments.Fake{},
	}
}

// postBooking is a POST /api/bookings with the JSON content type the API requires.
func postBooking(body string) *http.Request {
	r := httptest.NewRequest(http.MethodPost, "/api/bookings", strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	return r
}

func (e *bookingEnv) router() http.Handler {
	return fixtureRouter(RouterDeps{
		Config:   e.cfg,
		Places:   e.places,
		Routes:   e.routes,
		Stock:    e.stock,
		Payments: e.pay,
		Bookings: e.bookings,
	})
}

func (e *bookingEnv) do(method, target, body string, hdr ...string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	r := httptest.NewRequest(method, target, strings.NewReader(body))
	if body != "" {
		r.Header.Set("Content-Type", "application/json")
	}
	for i := 0; i+1 < len(hdr); i += 2 {
		r.Header.Set(hdr[i], hdr[i+1])
	}
	e.router().ServeHTTP(w, r)
	return w
}

// hold creates a hold through the API, as the page does, and returns its id and trip.
func (e *bookingEnv) hold(t *testing.T) (string, calendar.Date) {
	t.Helper()
	sat := nextSaturday(3)
	w := e.do(http.MethodPost, "/api/holds", holdBody(sat, sat.AddDays(1), false, ""))
	if w.Code != http.StatusCreated {
		t.Fatalf("hold status = %d, body %s", w.Code, w.Body)
	}
	var out struct {
		HoldID string `json:"holdId"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	return out.HoldID, sat
}

const goodContact = `{"name":"Pat Doe","phone":"(513) 555-0100","email":"pat@example.com"}`

func bookBody(holdID, dropID, pickID, contact, extra string) string {
	terms := `,"agreedTerms":true,"termsVersion":"` + pricing.DefaultConfig().TermsVersion + `"`
	return bookBodyWithFields(holdID, dropID, pickID, contact, terms+extra)
}

// definiteStripeErr is a 4xx refusal from Stripe: the request did not happen, so the booking is failed.
func definiteStripeErr() error { return &stripe.Error{HTTPStatusCode: http.StatusBadRequest} }

// testSubmissionID is the submission id every helper body carries: one customer attempt.
const testSubmissionID = "5f0c1d7e-3b1a-4c8e-9a41-2d6f0b7c9e11"

func bookBodyWithFields(holdID, dropID, pickID, contact, fields string) string {
	return `{"submissionId":"` + testSubmissionID + `","holdId":"` + holdID + `","plan":"1w","selfReturn":false,"addOns":{"bigTotes":0,"smallTotes":0,"dollies":0},` +
		`"dropoff":{"placeId":"` + dropID + `"},"pickup":{"placeId":"` + pickID + `"},"contact":` + contact + fields + `}`
}

type bookingResp struct {
	BookingID   string `json:"bookingId"`
	CheckoutURL string `json:"checkoutUrl"`
}

func TestBookingPaymentMode(t *testing.T) {
	e := newBookingEnv()
	holdID, sat := e.hold(t)
	before := time.Now()
	w := e.do(http.MethodPost, "/api/bookings", bookBody(holdID, "near", "near", goodContact, `,"notes":"Gate code 42"`))
	if w.Code != http.StatusCreated {
		t.Fatalf("status = %d, body %s", w.Code, w.Body)
	}
	var out bookingResp
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if !bookings.ValidID(out.BookingID) || out.CheckoutURL != "https://checkout.example.test/cs_fake_"+out.BookingID {
		t.Fatalf("body = %s", w.Body)
	}

	in := e.pay.Inputs()
	if len(in) != 1 {
		t.Fatalf("sessions = %d", len(in))
	}
	si := in[0]
	if si.Mode != payments.ModePayment || si.AmountCents != 2500 || si.BookingID != out.BookingID || si.Email != "pat@example.com" {
		t.Errorf("session input = %+v", si)
	}
	returnPath := "/?booking=" + out.BookingID
	if si.SuccessURL != e.cfg.PublicBaseURL+returnPath+"&status=success" ||
		si.CancelURL != e.cfg.PublicBaseURL+returnPath+"&status=cancel" {
		t.Errorf("Checkout return must not carry a credential, got %q and %q", si.SuccessURL, si.CancelURL)
	}
	receiptPath := checkoutReturnPath(out.BookingID)
	cookies := w.Result().Cookies()
	if len(cookies) != 1 || cookies[0].Name != checkoutReturnCookie || cookies[0].Path != receiptPath ||
		!cookies[0].HttpOnly || !cookies[0].Secure || cookies[0].SameSite != http.SameSiteStrictMode {
		t.Fatal("Checkout did not bind its receipt proof to the original browser")
	}
	hRouter := NewRouter(RouterDeps{
		Config:   e.cfg,
		Places:   e.places,
		Routes:   e.routes,
		Stock:    e.stock,
		Payments: e.pay,
		Bookings: e.bookings,
	})
	wantStatus(t, reservationRequest(hRouter, "GET", receiptPath, ""), http.StatusUnauthorized, "verification_required")
	wantStatus(t, reservationRequest(hRouter, "GET", receiptPath, "", cookies...), http.StatusOK, "")
	if d := si.ExpiresAt.Sub(before); d < 30*time.Minute+50*time.Second || d > 31*time.Minute+10*time.Second {
		t.Errorf("session expires in %v, want about 31m", d)
	}

	// The hold now outlives the session by 10 minutes.
	h, err := e.stock.Get(context.Background(), holdID)
	if err != nil {
		t.Fatal(err)
	}
	if want := si.ExpiresAt.Add(10 * time.Minute); !h.ExpiresAt.Equal(want) {
		t.Errorf("hold expires %v, want %v", h.ExpiresAt, want)
	}
	if h.Status != stock.StatusPending {
		t.Errorf("hold status = %q", h.Status)
	}

	b, err := e.bookings.Get(context.Background(), out.BookingID)
	if err != nil {
		t.Fatal(err)
	}
	if b.Status != bookings.StatusPendingPayment || b.Mode != bookings.ModePayment || b.HoldID != holdID || b.SessionID != "cs_fake_"+out.BookingID {
		t.Errorf("booking = %+v", b)
	}
	if b.Contact.Phone != "5135550100" || b.Contact.Name != "Pat Doe" || b.Contact.Notes != "Gate code 42" {
		t.Errorf("contact = %+v", b.Contact)
	}
	if b.Trip.DropoffDate != sat || b.Trip.PickupDate != sat.AddDays(1) || b.Trip.DropoffWindow != "wke-0800" || b.Trip.PickupWindow != "wke-1400" {
		t.Errorf("trip = %+v", b.Trip)
	}
	if b.Dropoff.Label != "1 Near St, Amelia, OH" || b.Dropoff.Lat != 39.036 || b.Pickup == nil {
		t.Errorf("addresses = %+v / %+v", b.Dropoff, b.Pickup)
	}
	if b.Quote.TotalCents == 0 || b.Quote.DepositCents != 2500 || b.Quote.PricingVersion == "" || len(b.Quote.Lines) == 0 {
		t.Errorf("quote = %+v", b.Quote)
	}
	// Both places were looked up for storage, and never with the single-use call.
	if len(e.places.storageCalls) != 2 || e.places.singleUseCall != 0 {
		t.Errorf("place calls = %v / %d", e.places.storageCalls, e.places.singleUseCall)
	}
}

func TestBookingSetupModeForReview(t *testing.T) {
	e := newBookingEnv()
	holdID, _ := e.hold(t)
	w := e.do(http.MethodPost, "/api/bookings", bookBody(holdID, "far", "near", goodContact, ""))
	if w.Code != http.StatusCreated {
		t.Fatalf("status = %d, body %s", w.Code, w.Body)
	}
	var out bookingResp
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	si := e.pay.Inputs()[0]
	if si.Mode != payments.ModeSetup {
		t.Errorf("mode = %q, want setup", si.Mode)
	}
	b, _ := e.bookings.Get(context.Background(), out.BookingID)
	if b.Status != bookings.StatusPendingReview || b.Mode != bookings.ModeSetup || !b.Quote.NeedsReview {
		t.Errorf("booking = %+v", b)
	}
}

func TestBookingSelfReturnIgnoresPickup(t *testing.T) {
	e := newBookingEnv()
	sat := nextSaturday(3)
	hw := e.do(http.MethodPost, "/api/holds", holdBody(sat, sat.AddDays(1), true, ""))
	if hw.Code != http.StatusCreated {
		t.Fatalf("hold status = %d, body %s", hw.Code, hw.Body)
	}
	var hout struct {
		HoldID string `json:"holdId"`
	}
	_ = json.Unmarshal(hw.Body.Bytes(), &hout)
	holdID := hout.HoldID
	body := strings.Replace(bookBody(holdID, "near", "ignored", goodContact, ""), `"selfReturn":false`, `"selfReturn":true`, 1)
	w := e.do(http.MethodPost, "/api/bookings", body)
	if w.Code != http.StatusCreated {
		t.Fatalf("status = %d, body %s", w.Code, w.Body)
	}
	if len(e.places.storageCalls) != 1 {
		t.Errorf("place calls = %v, want only the drop-off", e.places.storageCalls)
	}
	var out bookingResp
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	if b, _ := e.bookings.Get(context.Background(), out.BookingID); b.Pickup != nil || !b.SelfReturn || b.Trip.PickupWindow != "return-1000" {
		t.Errorf("booking = %+v", b)
	}
	// GET says so, and a doorstep booking omits the field.
	var got map[string]any
	_ = json.Unmarshal(e.do(http.MethodGet, "/api/bookings/"+out.BookingID, "").Body.Bytes(), &got)
	if got["selfReturn"] != true || got["pickupWindowLabel"] != "10–10:30 am" {
		t.Errorf("GET return details = %v, %v", got["selfReturn"], got["pickupWindowLabel"])
	}
	e2 := newBookingEnv()
	h2, _ := e2.hold(t)
	w2 := e2.do(http.MethodPost, "/api/bookings", bookBody(h2, "near", "near", goodContact, ""))
	var out2 bookingResp
	_ = json.Unmarshal(w2.Body.Bytes(), &out2)
	got = nil
	_ = json.Unmarshal(e2.do(http.MethodGet, "/api/bookings/"+out2.BookingID, "").Body.Bytes(), &got)
	if _, has := got["selfReturn"]; has {
		t.Errorf("doorstep GET has selfReturn: %v", got)
	}
}

func TestBookingRepricesOnTheServer(t *testing.T) {
	// Client-supplied totals are unknown fields, so they are rejected rather than trusted.
	e := newBookingEnv()
	holdID, _ := e.hold(t)
	w := e.do(http.MethodPost, "/api/bookings", bookBody(holdID, "near", "near", goodContact, `,"totalCents":1`))
	if w.Code != http.StatusBadRequest || errCode(t, w) != "invalid_json" {
		t.Errorf("status %d body %s", w.Code, w.Body)
	}
}

func TestBookingValidation(t *testing.T) {
	e := newBookingEnv()
	holdID, _ := e.hold(t)
	good := func(contact string) string { return bookBody(holdID, "near", "near", contact, "") }
	long := func(n int) string { return strings.Repeat("a", n) }
	cases := []struct{ name, body, code string }{
		{"bad json", `{`, "invalid_json"},
		{"trailing", good(goodContact) + ` {}`, "invalid_json"},
		{"unknown field", bookBody(holdID, "near", "near", goodContact, `,"x":1`), "invalid_json"},
		{"unknown contact field", good(`{"name":"A","phone":"5135550100","email":"a@b.co","x":1}`), "invalid_json"},
		{"bad hold id", bookBody("nope", "near", "near", goodContact, ""), "invalid_hold"},
		{"empty name", good(`{"name":"  ","phone":"5135550100","email":"a@b.co"}`), "invalid_contact"},
		{"long name", good(`{"name":"` + long(81) + `","phone":"5135550100","email":"a@b.co"}`), "invalid_contact"},
		{"short phone", good(`{"name":"A","phone":"555-0100","email":"a@b.co"}`), "invalid_contact"},
		{"long phone", good(`{"name":"A","phone":"2135550100999","email":"a@b.co"}`), "invalid_contact"},
		{"11 digits not 1", good(`{"name":"A","phone":"25135550100","email":"a@b.co"}`), "invalid_contact"},
		{"no email", good(`{"name":"A","phone":"5135550100","email":""}`), "invalid_contact"},
		{"bad email", good(`{"name":"A","phone":"5135550100","email":"not an email"}`), "invalid_contact"},
		{"email no dot", good(`{"name":"A","phone":"5135550100","email":"a@localhost"}`), "invalid_contact"},
		{"email with name", good(`{"name":"A","phone":"5135550100","email":"Bob <a@b.co>"}`), "invalid_contact"},
		{"long notes", bookBody(holdID, "near", "near", goodContact, `,"notes":"`+long(501)+`"`), "invalid_contact"},
		{"bad plan", strings.Replace(good(goodContact), `"plan":"1w"`, `"plan":"9y"`, 1), "invalid_plan"},
		{"bad add-ons", strings.Replace(good(goodContact), `"bigTotes":0`, `"bigTotes":99`, 1), "invalid_add_ons"},
		{"no dropoff", strings.Replace(good(goodContact), `"dropoff":{"placeId":"near"},`, "", 1), "invalid_location"},
		{"empty dropoff id", bookBody(holdID, "", "near", goodContact, ""), "invalid_location"},
		{"no pickup", strings.Replace(good(goodContact), `"pickup":{"placeId":"near"},`, "", 1), "pickup_required"},
		{"empty pickup id", bookBody(holdID, "near", "", goodContact, ""), "invalid_location"},
		{"unknown place", bookBody(holdID, "ghost", "near", goodContact, ""), "invalid_location"},
	}
	for _, c := range cases {
		w := e.do(http.MethodPost, "/api/bookings", c.body)
		if w.Code != http.StatusBadRequest || errCode(t, w) != c.code {
			t.Errorf("%s: status %d code %q, body %s", c.name, w.Code, errCode(t, w), w.Body)
		}
	}
	if len(e.pay.Inputs()) != 0 {
		t.Error("a rejected request created a Checkout session")
	}
	// A valid edge case passes: a leading 1 on the phone, an 80-char name and 500-char notes.
	edge := `{"name":"` + long(80) + `","phone":"1-513-555-0100","email":"a@b.co"}`
	w := e.do(http.MethodPost, "/api/bookings", bookBody(holdID, "near", "near", edge, `,"notes":"`+long(500)+`"`))
	if w.Code != http.StatusCreated {
		t.Errorf("edge case status %d body %s", w.Code, w.Body)
	}
}

func TestBookingBodyLimit(t *testing.T) {
	e := newBookingEnv()
	holdID, _ := e.hold(t)
	w := e.do(http.MethodPost, "/api/bookings", bookBody(holdID, "near", "near", goodContact, `,"notes":"`+strings.Repeat("x", maxBody)+`"`))
	if w.Code != http.StatusBadRequest || errCode(t, w) != "invalid_json" {
		t.Errorf("status %d body %s", w.Code, w.Body)
	}
}

func TestBookingHoldChecks(t *testing.T) {
	e := newBookingEnv()
	ctx := context.Background()

	// Unknown hold.
	w := e.do(http.MethodPost, "/api/bookings", bookBody(strings.Repeat("a", 32), "near", "near", goodContact, ""))
	if w.Code != http.StatusConflict || errCode(t, w) != "hold_expired" {
		t.Errorf("unknown hold: %d %s", w.Code, w.Body)
	}

	// Released hold.
	id, _ := e.hold(t)
	_ = e.stock.Release(ctx, id)
	w = e.do(http.MethodPost, "/api/bookings", bookBody(id, "near", "near", goodContact, ""))
	if w.Code != http.StatusConflict || errCode(t, w) != "hold_expired" {
		t.Errorf("released hold: %d %s", w.Code, w.Body)
	}

	// Pending but past its expiry.
	id, _ = e.hold(t)
	if err := e.stock.Extend(ctx, id, time.Now().Add(-time.Minute)); err != nil {
		t.Fatal(err)
	}
	w = e.do(http.MethodPost, "/api/bookings", bookBody(id, "near", "near", goodContact, ""))
	if w.Code != http.StatusConflict || errCode(t, w) != "hold_expired" {
		t.Errorf("expired hold: %d %s", w.Code, w.Body)
	}

	// The hold was for the kit; the request adds a pack, so the need differs.
	id, _ = e.hold(t)
	body := strings.Replace(bookBody(id, "near", "near", goodContact, ""), `"bigTotes":0`, `"bigTotes":1`, 1)
	w = e.do(http.MethodPost, "/api/bookings", body)
	if w.Code != http.StatusConflict || errCode(t, w) != "hold_mismatch" {
		t.Errorf("mismatched need: %d %s", w.Code, w.Body)
	}

	// Changing only the fulfillment mode cannot claim the existing hold.
	w = e.do(http.MethodPost, "/api/bookings", pickupBookBody(id, false, true, "near"))
	wantStatus(t, w, http.StatusConflict, "hold_mismatch")
	if _, err := e.bookings.HoldOwner(ctx, id); !errors.Is(err, bookings.ErrNotFound) {
		t.Fatalf("hold owner after mismatch: %v", err)
	}
	// The hold was for the 1w plan.
	body = strings.Replace(bookBody(id, "near", "near", goodContact, ""), `"plan":"1w"`, `"plan":"2w"`, 1)
	w = e.do(http.MethodPost, "/api/bookings", body)
	if w.Code != http.StatusConflict || errCode(t, w) != "hold_mismatch" {
		t.Errorf("mismatched plan: %d %s", w.Code, w.Body)
	}

	// A hold with no recorded dates (made before they were stored) cannot be matched.
	oldID, err := e.stock.Hold(ctx, stock.HoldReq{Days: []calendar.Date{nextSaturday(10)}, Need: stock.NeedFor(stock.DefaultConfig(), pricing.DefaultConfig(), pricing.AddOns{}), ExpiresAt: time.Now().Add(time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	w = e.do(http.MethodPost, "/api/bookings", bookBody(oldID, "near", "near", goodContact, ""))
	if w.Code != http.StatusConflict || errCode(t, w) != "hold_mismatch" {
		t.Errorf("hold without dates: %d %s", w.Code, w.Body)
	}

	if len(e.pay.Inputs()) != 0 || len(e.places.storageCalls) != 0 {
		t.Error("hold checks must run before any place lookup or session")
	}
}

func TestBookingHoldDatesMustMatch(t *testing.T) {
	e := newBookingEnv()
	id, sat := e.hold(t)
	dates := func(drop, dropWin, pick, pickWin string) string {
		return `,"dropoffDate":"` + drop + `","dropoffWindow":"` + dropWin + `","pickupDate":"` + pick + `","pickupWindow":"` + pickWin + `"`
	}
	for name, extra := range map[string]string{
		"dropoff date":   dates(sat.AddDays(7).String(), "wke-0800", sat.AddDays(1).String(), "wke-1400"),
		"pickup date":    dates(sat.String(), "wke-0800", sat.AddDays(8).String(), "wke-1400"),
		"dropoff window": dates(sat.String(), "wke-1000", sat.AddDays(1).String(), "wke-1400"),
		"pickup window":  dates(sat.String(), "wke-0800", sat.AddDays(1).String(), "wke-0800"),
	} {
		w := e.do(http.MethodPost, "/api/bookings", bookBody(id, "near", "near", goodContact, extra))
		if w.Code != http.StatusConflict || errCode(t, w) != "hold_mismatch" {
			t.Errorf("%s: %d %s", name, w.Code, w.Body)
		}
	}
	if len(e.pay.Inputs()) != 0 || len(e.places.storageCalls) != 0 {
		t.Error("a mismatched hold reached places or payments")
	}
	// Matching dates are accepted, and the booking records the hold's dates.
	w := e.do(http.MethodPost, "/api/bookings", bookBody(id, "near", "near", goodContact, dates(sat.String(), "wke-0800", sat.AddDays(1).String(), "wke-1400")))
	if w.Code != http.StatusCreated {
		t.Fatalf("matching dates: %d %s", w.Code, w.Body)
	}
}

func TestBookingSessionFailureMarksFailed(t *testing.T) {
	for _, dropoff := range []string{"near", "far"} { // payment mode, then setup mode
		e := newBookingEnv()
		e.pay.CreateErr = definiteStripeErr()
		holdID, _ := e.hold(t)
		w := e.do(http.MethodPost, "/api/bookings", bookBody(holdID, dropoff, "near", goodContact, ""))
		if w.Code != http.StatusBadGateway || errCode(t, w) != "payments_unavailable" {
			t.Fatalf("%s: status %d body %s", dropoff, w.Code, w.Body)
		}
		si := e.pay.Inputs()
		if len(si) != 1 {
			t.Fatalf("%s: sessions = %d", dropoff, len(si))
		}
		b, err := e.bookings.Get(context.Background(), si[0].BookingID)
		if err != nil || b.Status != bookings.StatusFailed {
			t.Errorf("%s: booking = %+v, %v", dropoff, b, err)
		}
		// The hold is left to expire, not released.
		if h, _ := e.stock.Get(context.Background(), holdID); h.Status != stock.StatusPending {
			t.Errorf("%s: hold status = %q", dropoff, h.Status)
		}
	}
}

func TestBookingSessionSaveFailureStillReturnsCheckout(t *testing.T) {
	e := newBookingEnv()
	holdID, _ := e.hold(t)
	e.bookings = &failBookings{Store: e.bookings, setSessionErr: errBoom}
	w := e.do(http.MethodPost, "/api/bookings", bookBody(holdID, "near", "near", goodContact, ""))
	var out bookingResp
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	if w.Code != http.StatusCreated || out.CheckoutURL != "https://checkout.example.test/cs_fake_"+out.BookingID {
		t.Errorf("status %d body %s", w.Code, w.Body)
	}
}

func TestBookingOmittedPlanDefaultsTo1w(t *testing.T) {
	e := newBookingEnv()
	holdID, _ := e.hold(t)
	body := strings.Replace(bookBody(holdID, "near", "near", goodContact, ""), `"plan":"1w",`, "", 1)
	w := e.do(http.MethodPost, "/api/bookings", body)
	if w.Code != http.StatusCreated {
		t.Fatalf("status %d body %s", w.Code, w.Body)
	}
	var out bookingResp
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	if b, _ := e.bookings.Get(context.Background(), out.BookingID); b.Trip.Plan != "1w" {
		t.Errorf("plan = %q", b.Trip.Plan)
	}
}

func TestBookingRejectsOutOfRangeLocation(t *testing.T) {
	e := newBookingEnv()
	holdID, _ := e.hold(t)
	e.places.known["pole"] = places.Place{PlaceID: "pole", Label: "Nowhere", Lat: 95, Lng: -84.2}
	for _, ids := range [][2]string{{"pole", "near"}, {"near", "pole"}} {
		w := e.do(http.MethodPost, "/api/bookings", bookBody(holdID, ids[0], ids[1], goodContact, ""))
		if w.Code != http.StatusBadRequest || errCode(t, w) != "invalid_location" {
			t.Errorf("%v: %d %s", ids, w.Code, w.Body)
		}
	}
	if len(e.pay.Inputs()) != 0 {
		t.Error("a bad location created a session")
	}
}

// One hold backs one booking.
func TestBookingOneLiveBookingPerHold(t *testing.T) {
	e := newBookingEnv()
	holdID, _ := e.hold(t)
	body := bookBody(holdID, "near", "near", goodContact, "")
	first := e.do(http.MethodPost, "/api/bookings", body)
	if first.Code != http.StatusCreated {
		t.Fatalf("first: %d %s", first.Code, first.Body)
	}
	// The same request again, as a double click or a back button would send it, gets the same checkout page.
	again := e.do(http.MethodPost, "/api/bookings", body)
	if again.Code != http.StatusOK || again.Body.String() != first.Body.String() {
		t.Errorf("repeat: %d %s, want 200 %s", again.Code, again.Body, first.Body)
	}
	if len(e.pay.Inputs()) != 1 {
		t.Errorf("sessions = %d, want 1", len(e.pay.Inputs()))
	}
}

func TestBookingRepeatForOtherStates(t *testing.T) {
	setup := func(t *testing.T, dropoff string) (*bookingEnv, string, string) {
		e := newBookingEnv()
		holdID, _ := e.hold(t)
		w := e.do(http.MethodPost, "/api/bookings", bookBody(holdID, dropoff, "near", goodContact, ""))
		var out bookingResp
		_ = json.Unmarshal(w.Body.Bytes(), &out)
		return e, holdID, out.BookingID
	}
	repeat := func(e *bookingEnv, holdID, dropoff string) *httptest.ResponseRecorder {
		return e.do(http.MethodPost, "/api/bookings", bookBody(holdID, dropoff, "near", goodContact, ""))
	}

	// A review booking waiting for the owner returns its page too.
	e, holdID, id := setup(t, "far")
	if w := repeat(e, holdID, "far"); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), id) {
		t.Errorf("pending review repeat: %d %s", w.Code, w.Body)
	}

	// A booking past waiting is not served again.
	for _, st := range []string{bookings.StatusExpired, bookings.StatusNeedsAttention} {
		e, holdID, id = setup(t, "near")
		if err := e.bookings.SetStatus(context.Background(), id, bookings.StatusPendingPayment, st); err != nil {
			t.Fatal(err)
		}
		if w := repeat(e, holdID, "near"); w.Code != http.StatusConflict || errCode(t, w) != "hold_mismatch" {
			t.Errorf("%s repeat: %d %s", st, w.Code, w.Body)
		}
	}
	// A confirmed booking, on a hold that is still pending, gets the confirmation page, not the Stripe page.
	e, holdID, id = setup(t, "near")
	if err := e.bookings.SetStatus(context.Background(), id, bookings.StatusPendingPayment, bookings.StatusConfirmed); err != nil {
		t.Fatal(err)
	}
	var conf bookingResp
	w := repeat(e, holdID, "near")
	_ = json.Unmarshal(w.Body.Bytes(), &conf)
	if w.Code != http.StatusOK || conf.BookingID != id || conf.CheckoutURL != confirmationURL(e.cfg.PublicBaseURL, e.booking(t, id), "success") {
		t.Errorf("confirmed repeat: %d %s", w.Code, w.Body)
	}

	// The session was never saved (the save failed): the same attempt finds the one session Stripe made, and one exists.
	e = newBookingEnv()
	holdID, _ = e.hold(t)
	fb := &failBookings{Store: e.bookings, setSessionErr: errBoom}
	e.bookings = fb
	first := e.do(http.MethodPost, "/api/bookings", bookBody(holdID, "near", "near", goodContact, ""))
	w = repeat(e, holdID, "near")
	if w.Code != http.StatusOK || w.Body.String() != first.Body.String() {
		t.Errorf("no saved page repeat: %d %s", w.Code, w.Body)
	}
	if got := e.pay.SessionsCreated(); got != 1 {
		t.Errorf("sessions = %d, want 1", got)
	}
	// The retry listed the sessions, found the one the first attempt made, and returned it without creating another.
	if ins := e.pay.Inputs(); len(ins) != 1 {
		t.Errorf("retry created another session: %+v", ins)
	}
}

func TestBookingFailedBookingGivesUpTheHold(t *testing.T) {
	e := newBookingEnv()
	holdID, _ := e.hold(t)
	e.pay.CreateErr = definiteStripeErr()
	body := bookBody(holdID, "near", "near", goodContact, "")
	if w := e.do(http.MethodPost, "/api/bookings", body); w.Code != http.StatusBadGateway {
		t.Fatalf("first: %d %s", w.Code, w.Body)
	}
	e.pay.CreateErr = nil
	w := e.do(http.MethodPost, "/api/bookings", body)
	if w.Code != http.StatusCreated {
		t.Fatalf("retry: %d %s", w.Code, w.Body)
	}
	var out bookingResp
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	if owner, _ := e.bookings.HoldOwner(context.Background(), holdID); owner != out.BookingID {
		t.Errorf("owner = %q, want the new booking", owner)
	}
}

func TestBookingClaimRaceIsAConflict(t *testing.T) {
	e := newBookingEnv()
	holdID, _ := e.hold(t)
	// Another request wins the claim between the owner lookup and the create.
	e.bookings = &failBookings{Store: e.bookings, createErr: bookings.ErrHoldClaimed}
	w := e.do(http.MethodPost, "/api/bookings", bookBody(holdID, "near", "near", goodContact, ""))
	if w.Code != http.StatusConflict || errCode(t, w) != "hold_mismatch" {
		t.Errorf("%d %s", w.Code, w.Body)
	}
	if len(e.pay.Inputs()) != 0 {
		t.Error("a lost claim created a session")
	}
}

func TestBookingNilDependencies(t *testing.T) {
	e := newBookingEnv()
	holdID, _ := e.hold(t)
	body := bookBody(holdID, "near", "near", goodContact, "")
	post := func(h http.Handler) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		r := httptest.NewRequest(http.MethodPost, "/api/bookings", strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		h.ServeHTTP(w, r)
		return w
	}
	cases := map[string]http.Handler{
		"nil payments": NewRouter(RouterDeps{
			Config:   e.cfg,
			Places:   e.places,
			Routes:   e.routes,
			Stock:    e.stock,
			Bookings: e.bookings,
		}),
		"nil bookings": NewRouter(RouterDeps{Config: e.cfg, Places: e.places, Routes: e.routes, Stock: e.stock, Payments: e.pay}),
		"nil holds": NewRouter(RouterDeps{
			Config:   e.cfg,
			Places:   e.places,
			Routes:   e.routes,
			Payments: e.pay,
			Bookings: e.bookings,
		}),
	}
	for name, h := range cases {
		if w := post(h); w.Code != http.StatusServiceUnavailable || errCode(t, w) != "payments_unavailable" {
			t.Errorf("%s: %d %s", name, w.Code, w.Body)
		}
	}
	// Nothing was saved or created.
	if len(e.pay.Inputs()) != 0 {
		t.Error("session created")
	}
	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodGet, "/api/bookings/"+strings.Repeat("a", 32), nil)
	r.AddCookie(&http.Cookie{Name: checkoutReturnCookie, Value: strings.Repeat("b", 64), Secure: true, HttpOnly: true, SameSite: http.SameSiteStrictMode})
	NewRouter(RouterDeps{Config: e.cfg, Places: e.places, Routes: e.routes, Stock: e.stock}).ServeHTTP(w, r)
	if w.Code != http.StatusServiceUnavailable || errCode(t, w) != "payments_unavailable" {
		t.Errorf("get with nil store: %d %s", w.Code, w.Body)
	}
}

func TestBookingBaseURL(t *testing.T) {
	cases := []struct {
		name, origin, base string
		want               string // empty means 503
	}{
		{"configured origin", "https://rent.example.test", "https://rent.example.test", "https://rent.example.test"},
		{"https origin", "https://dev.example.net", "", "https://dev.example.net"},
		{"localhost", "http://localhost:5173", "", "http://localhost:5173"},
		{"127.0.0.1", "http://127.0.0.1:5173", "", "http://127.0.0.1:5173"},
		{"http remote", "http://dev.example.net", "", ""},
		{"no origin", "", "", ""},
		{"junk origin", "javascript:alert(1)", "", ""},
		{"origin with path", "https://dev.example.net/x", "", ""},
		{"origin with userinfo", "https://a@dev.example.net", "", ""},
	}
	for _, c := range cases {
		e := newBookingEnv()
		e.cfg.PublicBaseURL = c.base
		holdID, _ := e.hold(t)
		var hdr []string
		if c.origin != "" {
			hdr = []string{"Origin", c.origin}
		}
		w := e.do(http.MethodPost, "/api/bookings", bookBody(holdID, "near", "near", goodContact, ""), hdr...)
		if c.want == "" {
			if w.Code != http.StatusServiceUnavailable || errCode(t, w) != "payments_unavailable" {
				t.Errorf("%s: %d %s", c.name, w.Code, w.Body)
			}
			if len(e.pay.Inputs()) != 0 {
				t.Errorf("%s: created a session", c.name)
			}
			continue
		}
		if w.Code != http.StatusCreated {
			t.Errorf("%s: %d %s", c.name, w.Code, w.Body)
			continue
		}
		if got := e.pay.Inputs()[0].SuccessURL; !strings.HasPrefix(got, c.want+"/?booking=") {
			t.Errorf("%s: success url %q", c.name, got)
		}
	}
}

// Prod never takes the return URLs from the Origin header, so without PUBLIC_BASE_URL payments are unavailable.
func TestBookingBaseURLProdIgnoresOrigin(t *testing.T) {
	e := newBookingEnv()
	e.cfg.Stage, e.cfg.PublicBaseURL = "prod", ""
	holdID, _ := e.hold(t)
	w := e.do(http.MethodPost, "/api/bookings", bookBody(holdID, "near", "near", goodContact, ""), "Origin", "https://dev.example.net")
	if w.Code != http.StatusServiceUnavailable || errCode(t, w) != "payments_unavailable" || len(e.pay.Inputs()) != 0 {
		t.Fatalf("prod without base url: %d %s", w.Code, w.Body)
	}
	e.cfg.PublicBaseURL = "https://rent.example.test"
	w = e.do(http.MethodPost, "/api/bookings", bookBody(holdID, "near", "near", goodContact, ""))
	if w.Code != http.StatusCreated || !strings.HasPrefix(e.pay.Inputs()[0].SuccessURL, "https://rent.example.test/?booking=") {
		t.Fatalf("prod with base url: %d %s", w.Code, w.Body)
	}
}

func TestBookingOutOfAreaSkipsRoutes(t *testing.T) {
	e := newBookingEnv()
	e.places.known["far"] = places.Place{PlaceID: "far", Label: "Far", Lat: 41, Lng: -84.2}
	holdID, _ := e.hold(t)
	fr := e.routes.(*fakeRoutes)
	w := e.do(http.MethodPost, "/api/bookings", bookBody(holdID, "near", "far", goodContact, ""))
	if w.Code != http.StatusBadRequest || errCode(t, w) != "out_of_area" || len(fr.calls) != 0 || len(e.pay.Inputs()) != 0 {
		t.Fatalf("%d %s, route calls %d", w.Code, w.Body, len(fr.calls))
	}
}

func TestBookingRouteAndPlaceFailures(t *testing.T) {
	e := newBookingEnv()
	holdID, _ := e.hold(t)
	body := bookBody(holdID, "near", "none", goodContact, "")
	if w := e.do(http.MethodPost, "/api/bookings", body); w.Code != http.StatusUnprocessableEntity || errCode(t, w) != "no_route" {
		t.Errorf("no route: %d %s", w.Code, w.Body)
	}
	e.places.known["boom"] = places.Place{PlaceID: "boom", Label: "x", Lat: 39.3, Lng: -84}
	if w := e.do(http.MethodPost, "/api/bookings", bookBody(holdID, "near", "boom", goodContact, "")); w.Code != http.StatusBadGateway || errCode(t, w) != "route_unavailable" {
		t.Errorf("route outage: %d %s", w.Code, w.Body)
	}
	e.places.err = errors.New("location down")
	if w := e.do(http.MethodPost, "/api/bookings", bookBody(holdID, "near", "near", goodContact, "")); w.Code != http.StatusBadGateway || errCode(t, w) != "lookup_unavailable" {
		t.Errorf("places outage: %d %s", w.Code, w.Body)
	}
	if len(e.pay.Inputs()) != 0 {
		t.Error("a failed pricing created a session")
	}
	nr := NewRouter(RouterDeps{
		Config:   e.cfg,
		Places:   e.places,
		Stock:    e.stock,
		Payments: e.pay,
		Bookings: e.bookings,
	})
	w := httptest.NewRecorder()
	nr.ServeHTTP(w, postBooking(bookBody(holdID, "near", "near", goodContact, "")))
	if w.Code != http.StatusServiceUnavailable || errCode(t, w) != "route_unavailable" {
		t.Errorf("nil routes: %d %s", w.Code, w.Body)
	}
	nr = NewRouter(RouterDeps{
		Config:   e.cfg,
		Routes:   e.routes,
		Stock:    e.stock,
		Payments: e.pay,
		Bookings: e.bookings,
	})
	w = httptest.NewRecorder()
	nr.ServeHTTP(w, postBooking(bookBody(holdID, "near", "near", goodContact, "")))
	if w.Code != http.StatusServiceUnavailable || errCode(t, w) != "lookup_unavailable" {
		t.Errorf("nil places: %d %s", w.Code, w.Body)
	}
}

func TestBookingExtendFailures(t *testing.T) {
	for _, c := range []struct {
		err    error
		status int
		code   string
	}{
		{stock.ErrNotPending, http.StatusConflict, "hold_expired"},
		{errors.New("ddb down"), http.StatusServiceUnavailable, "hold_unavailable"},
	} {
		e := newBookingEnv()
		holdID, _ := e.hold(t)
		e.stock = failStore{Store: e.stock, extendErr: c.err}
		fb := &failBookings{Store: e.bookings}
		e.bookings = fb
		w := e.do(http.MethodPost, "/api/bookings", bookBody(holdID, "near", "near", goodContact, ""))
		if w.Code != c.status || errCode(t, w) != c.code {
			t.Errorf("%v: %d %s", c.err, w.Code, w.Body)
		}
		if len(e.pay.Inputs()) != 0 {
			t.Errorf("%v: created a session", c.err)
		}
		if len(fb.created) != 1 {
			t.Fatalf("%v: bookings created = %d", c.err, len(fb.created))
		}
		// A failed extension never marks the booking failed: another request may have opened its session.
		if b := fb.mustGet(t, fb.created[0]); b.Status != bookings.StatusPendingPayment {
			t.Errorf("%v: booking status = %q, want pending_payment", c.err, b.Status)
		}
	}
}

func TestBookingHoldReadFailure(t *testing.T) {
	e := newBookingEnv()
	holdID, _ := e.hold(t)
	e.stock = failStore{Store: e.stock, getErr: errBoom}
	w := e.do(http.MethodPost, "/api/bookings", bookBody(holdID, "near", "near", goodContact, ""))
	if w.Code != http.StatusServiceUnavailable || errCode(t, w) != "hold_unavailable" {
		t.Errorf("%d %s", w.Code, w.Body)
	}
	if len(e.pay.Inputs()) != 0 || len(e.places.storageCalls) != 0 {
		t.Error("a hold outage reached places or payments")
	}
}

func TestBookingDoesNotLogPersonalData(t *testing.T) {
	var buf bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	t.Cleanup(func() { slog.SetDefault(old) })

	e := newBookingEnv()
	e.pay.CreateErr = errors.New("stripe said pat@example.com at 1 Near St")
	holdID, _ := e.hold(t)
	e.places.known["boom"] = places.Place{PlaceID: "boom", Label: "7 Secret Ln", Lat: 39.3, Lng: -84}
	e.do(http.MethodPost, "/api/bookings", bookBody(holdID, "near", "boom", goodContact, ""))
	e.do(http.MethodPost, "/api/bookings", bookBody(holdID, "near", "near", goodContact, ""))
	log := buf.String()
	for _, secret := range []string{"pat@example.com", "Pat Doe", "5135550100", "1 Near St", "7 Secret", holdID, "39.036"} {
		if strings.Contains(log, secret) {
			t.Errorf("log leaks %q:\n%s", secret, log)
		}
	}
	if log == "" {
		t.Error("expected failures to be logged by kind")
	}
}

func TestGetBooking(t *testing.T) {
	e := newBookingEnv()
	holdID, sat := e.hold(t)
	w := e.do(http.MethodPost, "/api/bookings", bookBody(holdID, "near", "near", goodContact, `,"notes":"secret note"`))
	var out bookingResp
	_ = json.Unmarshal(w.Body.Bytes(), &out)

	w = e.do(http.MethodGet, "/api/bookings/"+out.BookingID, "")
	if w.Code != http.StatusOK {
		t.Fatalf("status %d body %s", w.Code, w.Body)
	}
	var got map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	want := map[string]any{ //nolint:gosec // response fields, not credentials
		"status": "pending_payment", "dropoffDate": sat.String(), "dropoffWindow": "wke-0800", "dropoffWindowLabel": "8–10 am",
		"pickupDate": sat.AddDays(1).String(), "pickupWindow": "wke-1400", "pickupWindowLabel": "2–4 pm", "depositCents": float64(2500),
	}
	// 18b: the money and the cancel deadline for the confirmation page (their values are checked in manageoutcome_test.go).
	for _, k := range []string{"totalCents", "balanceCents", "cancelDeadline"} {
		if got[k] == nil {
			t.Errorf("%s missing from %v", k, got)
		}
		want[k] = got[k]
	}
	if len(got) != len(want) {
		t.Errorf("fields = %v, want exactly %v", got, want)
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s = %v, want %v", k, got[k], v)
		}
	}
	for _, leak := range []string{"Pat", "pat@example.com", "5135550100", "Near St", "secret note", holdID} {
		if strings.Contains(w.Body.String(), leak) {
			t.Errorf("response leaks %q", leak)
		}
	}

	if w := e.do(http.MethodGet, "/api/bookings/"+strings.Repeat("a", 32), ""); w.Code != http.StatusUnauthorized || errCode(t, w) != "verification_required" {
		t.Errorf("unknown: %d %s", w.Code, w.Body)
	}
	for _, id := range []string{"short", strings.Repeat("A", 32), strings.Repeat("g", 32)} {
		if w := e.do(http.MethodGet, "/api/bookings/"+id, ""); w.Code != http.StatusBadRequest || errCode(t, w) != "invalid_booking" {
			t.Errorf("%q: %d %s", id, w.Code, w.Body)
		}
	}
}

// failBookings wraps a booking store: each *Err field fails that call, beforeSetStatus runs before SetStatus (to
// play a concurrent update), and created records the ids Create returned.
type failBookings struct {
	bookings.Store
	createErr, getErr, setStatusErr, setSessionErr, setSessionURLErr, holdOwnerErr, hasEventErr, markEventErr error
	beforeSetStatus                                                                                           func()
	created                                                                                                   []string
}

func (f *failBookings) Create(ctx context.Context, b bookings.Booking, replaces string) (string, error) {
	if f.createErr != nil {
		return "", f.createErr
	}
	id, err := f.Store.Create(ctx, b, replaces)
	if err == nil {
		f.created = append(f.created, id)
	}
	return id, err
}

func (f *failBookings) Get(ctx context.Context, id string) (bookings.Booking, error) {
	if f.getErr != nil {
		return bookings.Booking{}, f.getErr
	}
	return f.Store.Get(ctx, id)
}

func (f *failBookings) mustGet(t *testing.T, id string) bookings.Booking {
	t.Helper()
	b, err := f.Store.Get(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func (f *failBookings) SetStatus(ctx context.Context, id, from, to string) error {
	if f.beforeSetStatus != nil {
		f.beforeSetStatus()
	}
	if f.setStatusErr != nil {
		return f.setStatusErr
	}
	return f.Store.SetStatus(ctx, id, from, to)
}

// Apply fails or hooks the deposit confirmation the way SetStatus does: it is the one write that confirms a booking.
func (f *failBookings) Apply(ctx context.Context, id string, t bookings.Transition) error {
	if t.From == bookings.StatusPendingPayment && t.To == bookings.StatusConfirmed {
		if f.beforeSetStatus != nil {
			f.beforeSetStatus()
		}
		if f.setStatusErr != nil {
			return f.setStatusErr
		}
	}
	return f.Store.Apply(ctx, id, t)
}

func (f *failBookings) SetSession(ctx context.Context, id, sessionID, url string) error {
	if f.setSessionErr != nil {
		return f.setSessionErr
	}
	if f.setSessionURLErr != nil && url != "" {
		return f.setSessionURLErr
	}
	return f.Store.SetSession(ctx, id, sessionID, url)
}

func (f *failBookings) HoldOwner(ctx context.Context, holdID string) (string, error) {
	if f.holdOwnerErr != nil {
		return "", f.holdOwnerErr
	}
	return f.Store.HoldOwner(ctx, holdID)
}

func (f *failBookings) HasEvent(ctx context.Context, eventID string) (bool, error) {
	if f.hasEventErr != nil {
		return false, f.hasEventErr
	}
	return f.Store.HasEvent(ctx, eventID)
}

func (f *failBookings) MarkEvent(ctx context.Context, eventID string) (bool, error) {
	if f.markEventErr != nil {
		return false, f.markEventErr
	}
	return f.Store.MarkEvent(ctx, eventID)
}

func TestBookingStoreErrors(t *testing.T) {
	e := newBookingEnv()
	holdID, _ := e.hold(t)
	e.bookings = &failBookings{Store: e.bookings, createErr: errBoom}
	w := e.do(http.MethodPost, "/api/bookings", bookBody(holdID, "near", "near", goodContact, ""))
	if w.Code != http.StatusServiceUnavailable || errCode(t, w) != "booking_unavailable" {
		t.Errorf("create error: %d %s", w.Code, w.Body)
	}
	if len(e.pay.Inputs()) != 0 {
		t.Error("session created without a booking")
	}
	e.bookings = &failBookings{Store: e.bookings, holdOwnerErr: errBoom}
	w = e.do(http.MethodPost, "/api/bookings", bookBody(holdID, "near", "near", goodContact, ""))
	if w.Code != http.StatusServiceUnavailable || errCode(t, w) != "booking_unavailable" {
		t.Errorf("owner lookup error: %d %s", w.Code, w.Body)
	}
	e.bookings = &failBookings{Store: e.bookings, getErr: errBoom}
	w = e.do(http.MethodGet, "/api/bookings/"+strings.Repeat("a", 32), "", "Cookie", checkoutReturnCookie+"="+strings.Repeat("b", 64))
	if w.Code != http.StatusServiceUnavailable || errCode(t, w) != "booking_unavailable" {
		t.Errorf("get error: %d %s", w.Code, w.Body)
	}
}

func TestBookingTermsRequired(t *testing.T) {
	cur := pricing.DefaultConfig().TermsVersion
	for name, tc := range map[string]struct {
		terms string
		code  int
		err   string
	}{
		"omitted":       {``, http.StatusBadRequest, "terms_not_accepted"},
		"not agreed":    {`,"agreedTerms":false,"termsVersion":"` + cur + `"`, http.StatusBadRequest, "terms_not_accepted"},
		"stale version": {`,"agreedTerms":true,"termsVersion":"2020-01-01.old"`, http.StatusConflict, "terms_changed"},
		"no version":    {`,"agreedTerms":true`, http.StatusConflict, "terms_changed"},
	} {
		e := newBookingEnv()
		holdID, _ := e.hold(t)
		w := e.do(http.MethodPost, "/api/bookings", bookBodyWithFields(holdID, "near", "near", goodContact, tc.terms))
		if w.Code != tc.code || errCode(t, w) != tc.err {
			t.Errorf("%s: %d %s", name, w.Code, w.Body)
		}
		if len(e.pay.Inputs()) != 0 {
			t.Errorf("%s: reached payments", name)
		}
		if _, err := e.bookings.HoldOwner(context.Background(), holdID); !errors.Is(err, bookings.ErrNotFound) {
			t.Errorf("%s: booking saved", name)
		}
	}
}

func TestBookingStoresTermsAndSource(t *testing.T) {
	e := newBookingEnv()
	holdID, _ := e.hold(t)
	before := time.Now().Add(-time.Second)
	extra := `,"source":{"utmSource":" flyer ","utmMedium":"bad value","utmCampaign":"` + strings.Repeat("c", 130) + `","referrer":"https://x.test/path"}`
	w := e.do(http.MethodPost, "/api/bookings", bookBody(holdID, "near", "near", goodContact, extra))
	if w.Code != http.StatusCreated {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	var out bookingResp
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	b, err := e.bookings.Get(context.Background(), out.BookingID)
	if err != nil {
		t.Fatal(err)
	}
	if b.TermsVersion != pricing.DefaultConfig().TermsVersion {
		t.Errorf("termsVersion = %q", b.TermsVersion)
	}
	at, err := time.Parse(time.RFC3339, b.AgreedAt)
	if err != nil || at.Before(before) || at.After(time.Now().Add(time.Second)) {
		t.Errorf("agreedAt = %q (%v)", b.AgreedAt, err)
	}
	if want := (attribution.Source{UTMSource: "flyer", UTMCampaign: strings.Repeat("c", 100)}); b.Source != want {
		t.Errorf("source = %+v, want %+v", b.Source, want)
	}
}

func TestBookingWithoutSource(t *testing.T) {
	e := newBookingEnv()
	holdID, _ := e.hold(t)
	w := e.do(http.MethodPost, "/api/bookings", bookBody(holdID, "near", "near", goodContact, ""))
	var out bookingResp
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	b, _ := e.bookings.Get(context.Background(), out.BookingID)
	if w.Code != http.StatusCreated || !b.Source.IsZero() {
		t.Errorf("%d source=%+v", w.Code, b.Source)
	}
}

// A day blocked after the hold was made stops the booking before anything is created or charged.
func TestCreateBookingRefusesABlockedDay(t *testing.T) {
	for _, selector := range []struct {
		pickup bool
		window string
	}{{false, ""}, {true, ""}, {true, "wke-1400"}, {false, "wke-0800"}} {
		e := newBookingEnv()
		holdID, sat := e.hold(t)
		blk := blocks.NewMemory()
		day := sat
		if selector.pickup {
			day = sat.AddDays(1)
		}
		if _, err := blk.Put(context.Background(), blocks.Block{Date: day, WindowID: selector.window}); err != nil {
			t.Fatal(err)
		}
		r := postBooking(bookBody(holdID, "near", "near", goodContact, ""))
		w := httptest.NewRecorder()
		fixtureRouter(RouterDeps{
			Config:   e.cfg,
			Places:   e.places,
			Routes:   e.routes,
			Stock:    e.stock,
			Payments: e.pay,
			Bookings: e.bookings,
			Blocks:   blk,
		}).ServeHTTP(w, r)
		wantStatus(t, w, http.StatusConflict, "date_blocked")
		if len(e.pay.Inputs()) != 0 {
			t.Error("a session was created for a blocked day")
		}
		if _, err := e.bookings.HoldOwner(context.Background(), holdID); !errors.Is(err, bookings.ErrNotFound) {
			t.Errorf("a booking claimed the hold: %v", err)
		}
	}
}

func TestCreateBookingBlocksReadFailureFailsClosed(t *testing.T) {
	e := newBookingEnv()
	holdID, _ := e.hold(t)
	r := postBooking(bookBody(holdID, "near", "near", goodContact, ""))
	w := httptest.NewRecorder()
	fixtureRouter(RouterDeps{
		Config:   e.cfg,
		Places:   e.places,
		Routes:   e.routes,
		Stock:    e.stock,
		Payments: e.pay,
		Bookings: e.bookings,
		Blocks:   failBlocks{},
	}).ServeHTTP(w, r)
	wantStatus(t, w, http.StatusServiceUnavailable, "hold_unavailable")
	if len(e.pay.Inputs()) != 0 {
		t.Error("a session was created on block read failure")
	}
}

func TestDevFakeBookingEndToEnd(t *testing.T) {
	ctx := context.Background()
	setupWith := func(stage string, fakeOn bool, pay payments.Checkout, wrap func(bookings.Store) bookings.Store) (http.Handler, *opsEnv) {
		ops := newOpsEnv(t)
		st := bookings.Store(ops.store)
		if wrap != nil {
			st = wrap(ops.store)
		}
		cfg := config.Config{
			Stage:               stage,
			Hub:                 testHub,
			PublicBaseURL:       "https://rent.example.test",
			FakePaymentsEnabled: fakeOn,
		}
		h := fixtureRouter(RouterDeps{
			Config:   cfg,
			Places:   newFakePlaces(),
			Routes:   newFakeRoutes(),
			Stock:    ops.stock,
			Payments: pay,
			Bookings: st,
			Admin:    ops.svc,
			Blocks:   ops.blocks,
		})
		ops.h = h
		return h, ops
	}
	setup := func(stage string, fakeOn bool) (http.Handler, *opsEnv) {
		return setupWith(stage, fakeOn, payments.NewDevFake(), nil)
	}

	hold := func(t *testing.T, h http.Handler) string {
		t.Helper()
		sat := nextSaturday(3)
		w := httptest.NewRecorder()
		r := httptest.NewRequest(http.MethodPost, "/api/holds", strings.NewReader(holdBody(sat, sat.AddDays(1), false, "")))
		r.Header.Set("Content-Type", "application/json")
		h.ServeHTTP(w, r)
		if w.Code != http.StatusCreated {
			t.Fatalf("hold status = %d %s", w.Code, w.Body)
		}
		var out struct{ HoldID string }
		_ = json.Unmarshal(w.Body.Bytes(), &out)
		return out.HoldID
	}

	t.Run("normal booking confirms immediately and admin can cancel with refund", func(t *testing.T) {
		h, ops := setup("dev", true)
		hid := hold(t, h)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, postBooking(bookBody(hid, "near", "near", goodContact, "")))
		if w.Code != http.StatusCreated {
			t.Fatalf("status = %d %s", w.Code, w.Body)
		}
		var out bookingResp
		_ = json.Unmarshal(w.Body.Bytes(), &out)
		if want := confirmationURL("https://rent.example.test", (&bookingEnv{bookings: ops.store}).booking(t, out.BookingID), "success"); out.CheckoutURL != want {
			t.Errorf("checkoutUrl = %q, want %q", out.CheckoutURL, want)
		}
		if pendingConfirmations(t, ops.store) != 1 {
			t.Errorf("notifications = %d, want 1", pendingConfirmations(t, ops.store))
		}
		if seen, err := ops.store.HasEvent(ctx, "evt_dev_"+out.BookingID); err != nil || !seen {
			t.Errorf("HasEvent = %v, %v", seen, err)
		}
		b, err := ops.store.Get(ctx, out.BookingID)
		if err != nil || b.Status != bookings.StatusConfirmed || b.DepositPaymentIntentID != "pi_dev_"+out.BookingID ||
			b.StripeCustomerID != "cus_dev_"+out.BookingID || b.PaymentMethodID != "pm_dev_pi_dev_"+out.BookingID {
			t.Fatalf("booking = %+v, err=%v", b, err)
		}
		if info, err := ops.stock.Get(ctx, hid); err != nil || info.Status != stock.StatusConfirmed {
			t.Errorf("hold = %+v, err=%v", info, err)
		}
		if got := scheduleFor(t, ops.store, out.BookingID); len(got) != 2 {
			t.Errorf("schedule = %+v", got)
		}
		// Admin cancel with refund succeeds using DevFake.
		cw := ops.act(out.BookingID, "cancel", map[string]any{"refund": true, "reason": "test"})
		wantStatus(t, cw, http.StatusOK, "")
		if b2 := ops.booking(t, out.BookingID); b2.Status != bookings.StatusCancelled || b2.DepositRefundID != "re_dev_pi_dev_"+out.BookingID {
			t.Errorf("after cancel = %+v", b2)
		}
	})

	t.Run("a retry after the booking was created returns it, not hold_expired", func(t *testing.T) {
		h, ops := setup("dev", true)
		hid := hold(t, h)
		body := bookBody(hid, "near", "near", goodContact, "")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, postBooking(body))
		if w.Code != http.StatusCreated {
			t.Fatalf("status = %d %s", w.Code, w.Body)
		}
		var first bookingResp
		_ = json.Unmarshal(w.Body.Bytes(), &first)
		for i := 0; i < 2; i++ {
			rw := httptest.NewRecorder()
			h.ServeHTTP(rw, postBooking(body))
			var again bookingResp
			_ = json.Unmarshal(rw.Body.Bytes(), &again)
			if rw.Code != http.StatusOK || again != first {
				t.Fatalf("retry %d = %d %s, want 200 %+v", i, rw.Code, rw.Body, first)
			}
		}
		if pendingConfirmations(t, ops.store) != 1 {
			t.Errorf("notifications = %d, want 1", pendingConfirmations(t, ops.store))
		}
		if got := scheduleFor(t, ops.store, first.BookingID); len(got) != 2 {
			t.Errorf("schedule = %+v", got)
		}
		if info, err := ops.stock.Get(ctx, hid); err != nil || info.Status != stock.StatusConfirmed {
			t.Errorf("hold = %+v, err=%v", info, err)
		}
		// Once the booking is cancelled the hold is gone: a retry is hold_expired again.
		wantStatus(t, ops.act(first.BookingID, "cancel", map[string]any{"refund": true, "reason": "test"}), http.StatusOK, "")
		rw := httptest.NewRecorder()
		h.ServeHTTP(rw, postBooking(body))
		if rw.Code != http.StatusConflict || errCode(t, rw) != "hold_expired" {
			t.Errorf("after cancel = %d %s", rw.Code, rw.Body)
		}
	})

	t.Run("review booking saves card immediately and admin can approve", func(t *testing.T) {
		h, ops := setup("dev", true)
		hid := hold(t, h)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, postBooking(bookBody(hid, "far", "near", goodContact, "")))
		if w.Code != http.StatusCreated {
			t.Fatalf("status = %d %s", w.Code, w.Body)
		}
		var out bookingResp
		_ = json.Unmarshal(w.Body.Bytes(), &out)
		if pendingConfirmations(t, ops.store) != 0 {
			t.Errorf("review notifications = %d, want 0", pendingConfirmations(t, ops.store))
		}
		if seen, err := ops.store.HasEvent(ctx, "evt_dev_"+out.BookingID); err != nil || !seen {
			t.Errorf("HasEvent = %v, %v", seen, err)
		}
		b, err := ops.store.Get(ctx, out.BookingID)
		if err != nil || b.Status != bookings.StatusPendingReview || !b.CardSaved ||
			b.StripeCustomerID != "cus_dev_"+out.BookingID || b.PaymentMethodID != "pm_dev_seti_dev_"+out.BookingID {
			t.Fatalf("booking = %+v, err=%v", b, err)
		}
		if got := scheduleFor(t, ops.store, out.BookingID); len(got) != 2 {
			t.Errorf("schedule = %+v", got)
		}
		aw := ops.act(out.BookingID, "approve", nil)
		wantStatus(t, aw, http.StatusOK, "")
		if b2 := ops.booking(t, out.BookingID); b2.Status != bookings.StatusConfirmed || b2.DepositPaymentIntentID != "pi_dev_"+out.BookingID {
			t.Errorf("after approve = %+v", b2)
		}
	})

	t.Run("webhook rejects forged requests under DevFake", func(t *testing.T) {
		h, _ := setup("dev", true)
		w := httptest.NewRecorder()
		r := httptest.NewRequest(http.MethodPost, "/api/stripe/webhook", strings.NewReader(`{"id":"evt_1"}`))
		r.Header.Set("Stripe-Signature", "t=1,v1=bad")
		h.ServeHTTP(w, r)
		wantStatus(t, w, http.StatusBadRequest, "invalid_signature")
	})

	t.Run("processEvent failure marks booking failed, frees confirmed hold, and returns 503", func(t *testing.T) {
		var fb2 *failConfirmOnly
		h, ops2 := setupWith("dev", true, payments.NewDevFake(), func(s bookings.Store) bookings.Store {
			fb2 = &failConfirmOnly{Store: s}
			return fb2
		})
		hid := hold(t, h)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, postBooking(bookBody(hid, "near", "near", goodContact, "")))
		wantStatus(t, w, http.StatusServiceUnavailable, "booking_unavailable")
		if b, _ := ops2.store.Get(ctx, fb2.id); b.Status != bookings.StatusFailed || b.CheckoutURL != "" {
			t.Errorf("failed booking = %+v", b)
		}
		if info, _ := ops2.stock.Get(ctx, hid); info.Status != stock.StatusReleased {
			t.Errorf("hold = %+v, want released", info)
		}
	})

	t.Run("guards: stage, flag, and provider type", func(t *testing.T) {
		for _, tc := range []struct {
			name   string
			stage  string
			fakeOn bool
			pay    payments.Checkout
			want   string
		}{
			{"prod ignores flag", "prod", true, payments.NewDevFake(), bookings.StatusPendingPayment},
			{"dev flag off stays pending", "dev", false, payments.NewDevFake(), bookings.StatusPendingPayment},
			{"non-DevFake provider stays pending", "dev", true, &payments.Fake{}, bookings.StatusPendingPayment},
			{"local confirms", "local", true, payments.NewDevFake(), bookings.StatusConfirmed},
		} {
			t.Run(tc.name, func(t *testing.T) {
				h, ops := setupWith(tc.stage, tc.fakeOn, tc.pay, nil)
				hid := hold(t, h)
				w := httptest.NewRecorder()
				h.ServeHTTP(w, postBooking(bookBody(hid, "near", "near", goodContact, "")))
				if w.Code != http.StatusCreated {
					t.Fatalf("status = %d %s", w.Code, w.Body)
				}
				var out bookingResp
				_ = json.Unmarshal(w.Body.Bytes(), &out)
				if b, _ := ops.store.Get(ctx, out.BookingID); b.Status != tc.want {
					t.Errorf("status = %q, want %q", b.Status, tc.want)
				}
			})
		}
	})
}

type failConfirmOnly struct {
	bookings.Store
	id string
}

func (f *failConfirmOnly) Create(ctx context.Context, b bookings.Booking, replaces string) (string, error) {
	id, err := f.Store.Create(ctx, b, replaces)
	f.id = id
	return id, err
}

func (f *failConfirmOnly) Apply(ctx context.Context, id string, t bookings.Transition) error {
	if t.To == bookings.StatusConfirmed {
		return errBoom
	}
	return f.Store.Apply(ctx, id, t)
}

func (f *failConfirmOnly) SetStatus(ctx context.Context, id, from, to string) error {
	if to == bookings.StatusConfirmed {
		return errBoom
	}
	return f.Store.SetStatus(ctx, id, from, to)
}

func TestBookingHoneypot(t *testing.T) {
	var buf bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	t.Cleanup(func() { slog.SetDefault(old) })
	e := newBookingEnv()
	holdID, _ := e.hold(t)
	for _, website := range []string{"example.com", "  x  "} {
		w := e.do(http.MethodPost, "/api/bookings", bookBody(holdID, "near", "near", goodContact, `,"website":"`+website+`"`))
		if w.Code != http.StatusBadRequest || errCode(t, w) != "invalid_request" {
			t.Fatalf("status %d body %s", w.Code, w.Body)
		}
	}
	if len(e.pay.Inputs()) != 0 || len(e.places.storageCalls) != 0 {
		t.Error("a honeypot request reached payments or places")
	}
	if _, err := e.bookings.HoldOwner(context.Background(), holdID); !errors.Is(err, bookings.ErrNotFound) {
		t.Errorf("hold claimed, err %v", err)
	}
	log := buf.String()
	if !strings.Contains(log, "bot.honeypot") || !strings.Contains(log, "/api/bookings") {
		t.Errorf("log = %q", log)
	}
	for _, s := range []string{"example.com", "pat@example.com", "Pat Doe", "5550100", holdID} {
		if strings.Contains(log, s) {
			t.Errorf("log leaks %q: %s", s, log)
		}
	}
	// A blank value counts as empty and the booking goes through as before.
	w := e.do(http.MethodPost, "/api/bookings", bookBody(holdID, "near", "near", goodContact, `,"website":"  "`))
	if w.Code != http.StatusCreated {
		t.Errorf("blank honeypot status %d body %s", w.Code, w.Body)
	}
}
