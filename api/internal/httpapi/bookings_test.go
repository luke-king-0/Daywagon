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

	"github.com/luke-king-0/ReadyBorrow/api/internal/bookings"
	"github.com/luke-king-0/ReadyBorrow/api/internal/calendar"
	"github.com/luke-king-0/ReadyBorrow/api/internal/config"
	"github.com/luke-king-0/ReadyBorrow/api/internal/payments"
	"github.com/luke-king-0/ReadyBorrow/api/internal/places"
	"github.com/luke-king-0/ReadyBorrow/api/internal/pricing"
	"github.com/luke-king-0/ReadyBorrow/api/internal/routes"
	"github.com/luke-king-0/ReadyBorrow/api/internal/stock"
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
		"none": {PlaceID: "none", Label: "No Route", Lat: 41, Lng: -84.2},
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
	return &bookingEnv{
		cfg:      config.Config{Hub: testHub, PublicBaseURL: "https://rent.example.test"},
		places:   newFakePlaces(),
		routes:   newFakeRoutes(),
		stock:    newMem(),
		bookings: bookings.NewMemory(),
		pay:      &payments.Fake{},
	}
}

func (e *bookingEnv) router() http.Handler {
	return NewRouter(e.cfg, e.places, e.routes, nil, nil, e.stock, e.pay, e.bookings, nil)
}

func (e *bookingEnv) do(method, target, body string, hdr ...string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	r := httptest.NewRequest(method, target, strings.NewReader(body))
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
	w := e.do(http.MethodPost, "/api/holds", holdBody(sat, sat.AddDays(1), ""))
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
	b := `{"holdId":"` + holdID + `","plan":"1w","selfReturn":false,"addOns":{"bigTotes":0,"smallTotes":0,"dollies":0},` +
		`"dropoff":{"placeId":"` + dropID + `"},"pickup":{"placeId":"` + pickID + `"},"contact":` + contact
	return b + extra + `}`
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
	if si.SuccessURL != "https://rent.example.test/?booking="+out.BookingID+"&status=success" ||
		si.CancelURL != "https://rent.example.test/?booking="+out.BookingID+"&status=cancel" {
		t.Errorf("urls = %q %q", si.SuccessURL, si.CancelURL)
	}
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
	if b.Trip.DropoffDate != sat || b.Trip.PickupDate != sat.AddDays(1) || b.Trip.DropoffWindow != "sat-am" || b.Trip.PickupWindow != "sun-pm" {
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
	holdID, _ := e.hold(t)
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
	if b, _ := e.bookings.Get(context.Background(), out.BookingID); b.Pickup != nil || !b.SelfReturn {
		t.Errorf("booking = %+v", b)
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
	// Valid edge cases pass: a leading 1 on the phone, 80-char name, 500-char notes.
	for _, c := range []string{
		`{"name":"` + long(80) + `","phone":"1-513-555-0100","email":"a@b.co"}`,
	} {
		w := e.do(http.MethodPost, "/api/bookings", bookBody(holdID, "near", "near", c, `,"notes":"`+long(500)+`"`))
		if w.Code != http.StatusCreated {
			t.Errorf("edge case status %d body %s", w.Code, w.Body)
		}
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
		"dropoff date":   dates(sat.AddDays(7).String(), "sat-am", sat.AddDays(1).String(), "sun-pm"),
		"pickup date":    dates(sat.String(), "sat-am", sat.AddDays(8).String(), "sun-pm"),
		"dropoff window": dates(sat.String(), "sat-pm", sat.AddDays(1).String(), "sun-pm"),
		"pickup window":  dates(sat.String(), "sat-am", sat.AddDays(1).String(), "sat-am"),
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
	w := e.do(http.MethodPost, "/api/bookings", bookBody(id, "near", "near", goodContact, dates(sat.String(), "sat-am", sat.AddDays(1).String(), "sun-pm")))
	if w.Code != http.StatusCreated {
		t.Fatalf("matching dates: %d %s", w.Code, w.Body)
	}
}

func TestBookingSessionFailureMarksFailed(t *testing.T) {
	e := newBookingEnv()
	e.pay.CreateErr = errors.New("stripe down")
	holdID, _ := e.hold(t)
	w := e.do(http.MethodPost, "/api/bookings", bookBody(holdID, "near", "near", goodContact, ""))
	if w.Code != http.StatusBadGateway || errCode(t, w) != "payments_unavailable" {
		t.Fatalf("status %d body %s", w.Code, w.Body)
	}
	si := e.pay.Inputs()
	if len(si) != 1 {
		t.Fatalf("sessions = %d", len(si))
	}
	b, err := e.bookings.Get(context.Background(), si[0].BookingID)
	if err != nil || b.Status != bookings.StatusFailed {
		t.Errorf("booking = %+v, %v", b, err)
	}
	// The hold is left to expire, not released.
	if h, _ := e.stock.Get(context.Background(), holdID); h.Status != stock.StatusPending {
		t.Errorf("hold status = %q", h.Status)
	}
}

func TestBookingNilDependencies(t *testing.T) {
	e := newBookingEnv()
	holdID, _ := e.hold(t)
	body := bookBody(holdID, "near", "near", goodContact, "")
	post := func(h http.Handler) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/api/bookings", strings.NewReader(body)))
		return w
	}
	cases := map[string]http.Handler{
		"nil payments": NewRouter(e.cfg, e.places, e.routes, nil, nil, e.stock, nil, e.bookings, nil),
		"nil bookings": NewRouter(e.cfg, e.places, e.routes, nil, nil, e.stock, e.pay, nil, nil),
		"nil holds":    NewRouter(e.cfg, e.places, e.routes, nil, nil, nil, e.pay, e.bookings, nil),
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
	NewRouter(e.cfg, e.places, e.routes, nil, nil, e.stock, nil, nil, nil).ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/bookings/"+strings.Repeat("a", 32), nil))
	if w.Code != http.StatusServiceUnavailable || errCode(t, w) != "payments_unavailable" {
		t.Errorf("get with nil store: %d %s", w.Code, w.Body)
	}
}

func TestBookingBaseURL(t *testing.T) {
	cases := []struct {
		name, origin, base string
		want               string // empty means 503
	}{
		{"configured wins", "https://evil.example", "https://rent.example.test", "https://rent.example.test"},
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

func TestBookingRouteAndPlaceFailures(t *testing.T) {
	e := newBookingEnv()
	holdID, _ := e.hold(t)
	body := bookBody(holdID, "near", "none", goodContact, "")
	if w := e.do(http.MethodPost, "/api/bookings", body); w.Code != http.StatusUnprocessableEntity || errCode(t, w) != "no_route" {
		t.Errorf("no route: %d %s", w.Code, w.Body)
	}
	e.places.known["boom"] = places.Place{PlaceID: "boom", Label: "x", Lat: 12, Lng: 3}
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
	// No booking is saved before pricing succeeds.
	if e.routes == nil {
		t.Fatal("unreachable")
	}
	nr := NewRouter(e.cfg, e.places, nil, nil, nil, e.stock, e.pay, e.bookings, nil)
	w := httptest.NewRecorder()
	nr.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/api/bookings", strings.NewReader(bookBody(holdID, "near", "near", goodContact, ""))))
	if w.Code != http.StatusServiceUnavailable || errCode(t, w) != "route_unavailable" {
		t.Errorf("nil routes: %d %s", w.Code, w.Body)
	}
	nr = NewRouter(e.cfg, nil, e.routes, nil, nil, e.stock, e.pay, e.bookings, nil)
	w = httptest.NewRecorder()
	nr.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/api/bookings", strings.NewReader(bookBody(holdID, "near", "near", goodContact, ""))))
	if w.Code != http.StatusServiceUnavailable || errCode(t, w) != "lookup_unavailable" {
		t.Errorf("nil places: %d %s", w.Code, w.Body)
	}
}

type extendFailStore struct {
	stock.Store
	err error
}

func (s extendFailStore) Extend(context.Context, string, time.Time) error { return s.err }

func TestBookingExtendFailures(t *testing.T) {
	for _, c := range []struct {
		err    error
		status int
		code   string
	}{
		{stock.ErrNotPending, http.StatusConflict, "hold_expired"},
		{errors.New("ddb down"), http.StatusServiceUnavailable, "payments_unavailable"},
	} {
		e := newBookingEnv()
		holdID, _ := e.hold(t)
		e.stock = extendFailStore{e.stock, c.err}
		w := e.do(http.MethodPost, "/api/bookings", bookBody(holdID, "near", "near", goodContact, ""))
		if w.Code != c.status || errCode(t, w) != c.code {
			t.Errorf("%v: %d %s", c.err, w.Code, w.Body)
		}
		if len(e.pay.Inputs()) != 0 {
			t.Errorf("%v: created a session", c.err)
		}
	}
}

func TestBookingDoesNotLogPersonalData(t *testing.T) {
	var buf bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	defer slog.SetDefault(old)

	e := newBookingEnv()
	e.pay.CreateErr = errors.New("stripe said pat@example.com at 1 Near St")
	holdID, _ := e.hold(t)
	e.places.known["boom"] = places.Place{PlaceID: "boom", Label: "7 Secret Ln", Lat: 12, Lng: 3}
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
	want := map[string]any{
		"status": "pending_payment", "dropoffDate": sat.String(), "dropoffWindow": "sat-am",
		"pickupDate": sat.AddDays(1).String(), "pickupWindow": "sun-pm", "depositCents": float64(2500),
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

	if w := e.do(http.MethodGet, "/api/bookings/"+strings.Repeat("a", 32), ""); w.Code != http.StatusNotFound || errCode(t, w) != "not_found" {
		t.Errorf("unknown: %d %s", w.Code, w.Body)
	}
	for _, id := range []string{"short", strings.Repeat("A", 32), strings.Repeat("g", 32)} {
		if w := e.do(http.MethodGet, "/api/bookings/"+id, ""); w.Code != http.StatusBadRequest || errCode(t, w) != "invalid_booking" {
			t.Errorf("%q: %d %s", id, w.Code, w.Body)
		}
	}
}

type failBookings struct {
	bookings.Store
	createErr, getErr error
}

func (f failBookings) Create(ctx context.Context, b bookings.Booking) (string, error) {
	if f.createErr != nil {
		return "", f.createErr
	}
	return f.Store.Create(ctx, b)
}

func (f failBookings) Get(ctx context.Context, id string) (bookings.Booking, error) {
	if f.getErr != nil {
		return bookings.Booking{}, f.getErr
	}
	return f.Store.Get(ctx, id)
}

func TestBookingStoreErrors(t *testing.T) {
	e := newBookingEnv()
	holdID, _ := e.hold(t)
	e.bookings = (failBookings{Store: e.bookings, createErr: errBoom})
	w := e.do(http.MethodPost, "/api/bookings", bookBody(holdID, "near", "near", goodContact, ""))
	if w.Code != http.StatusServiceUnavailable || errCode(t, w) != "payments_unavailable" {
		t.Errorf("create error: %d %s", w.Code, w.Body)
	}
	if len(e.pay.Inputs()) != 0 {
		t.Error("session created without a booking")
	}
	e.bookings = (failBookings{Store: e.bookings, getErr: errBoom})
	w = e.do(http.MethodGet, "/api/bookings/"+strings.Repeat("a", 32), "")
	if w.Code != http.StatusServiceUnavailable || errCode(t, w) != "payments_unavailable" {
		t.Errorf("get error: %d %s", w.Code, w.Body)
	}
}
