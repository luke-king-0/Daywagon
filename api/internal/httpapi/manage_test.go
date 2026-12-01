package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/luke-king-0/ReadyBorrow/api/internal/admin"
	"github.com/luke-king-0/ReadyBorrow/api/internal/bookings"
	"github.com/luke-king-0/ReadyBorrow/api/internal/calendar"
	"github.com/luke-king-0/ReadyBorrow/api/internal/config"
	"github.com/luke-king-0/ReadyBorrow/api/internal/payments"
	"github.com/luke-king-0/ReadyBorrow/api/internal/pricing"
	"github.com/luke-king-0/ReadyBorrow/api/internal/stock"
)

type manageEnv struct {
	t     *testing.T
	store *bookings.Memory
	h     http.Handler
	holds int
}

func newManageEnv(t *testing.T) *manageEnv {
	t.Helper()
	store := bookings.NewMemory()
	return &manageEnv{t: t, store: store, h: NewRouter(config.Config{PublicBaseURL: "https://rent.example.test"},
		nil, nil, nil, nil, nil, nil, store, nil, nil, nil, WithManageLimiter(admin.NewMemory()))}
}

// seed makes a booking in the given status, dropping off in daysAhead days (window sat-am) and picking up 7 days later.
func (e *manageEnv) seed(status string, daysAhead int, mut func(*bookings.Booking)) string {
	e.t.Helper()
	ctx := context.Background()
	e.holds++
	drop := calendar.Date(time.Now().In(calendar.NewYork()).AddDate(0, 0, daysAhead).Format("2006-01-02"))
	b := bookings.Booking{
		Status: bookings.StatusPendingPayment, Mode: bookings.ModePayment, HoldID: fmt.Sprintf("%032x", e.holds),
		Trip:    stock.Trip{DropoffDate: drop, DropoffWindow: "sat-am", PickupDate: drop.AddDays(7), PickupWindow: "sat-pm", Plan: "1w"},
		AddOns:  pricing.AddOns{BigTotePacks: 1, DollyPacks: 1},
		Contact: bookings.Contact{Name: "Pat Doe", Phone: "5135550100", Email: "pat@example.com", Notes: "Gate code 1"},
		Dropoff: bookings.Address{PlaceID: "p1", Label: "1 Main St", Lat: 39.03, Lng: -84.22},
		Pickup:  &bookings.Address{PlaceID: "p2", Label: "2 Oak Ave", Lat: 39.04, Lng: -84.23},
		Quote: pricing.Result{
			Lines: []pricing.Line{{Code: "kit", Label: "Starter kit", AmountCents: 9900}}, TotalCents: 9900,
			DepositCents: 2500, DueLaterCents: 7400, PricingVersion: "v1",
		},
	}
	if mut != nil {
		mut(&b)
	}
	id, err := e.store.Create(ctx, b, "")
	if err != nil {
		e.t.Fatal(err)
	}
	if err := e.store.SetSession(ctx, id, "cs_secret_1", ""); err != nil {
		e.t.Fatal(err)
	}
	if b.Status == bookings.StatusPendingReview || status == bookings.StatusPendingReview {
		if err := e.store.SetStatus(ctx, id, bookings.StatusPendingPayment, bookings.StatusPendingReview); err != nil {
			e.t.Fatal(err)
		}
		if err := e.store.MarkCardSaved(ctx, id); err != nil {
			e.t.Fatal(err)
		}
	} else if status != bookings.StatusPendingPayment {
		if err := e.store.SetStatus(ctx, id, bookings.StatusPendingPayment, status); err != nil {
			e.t.Fatal(err)
		}
	}
	return id
}

func (e *manageEnv) paid(id string) {
	e.t.Helper()
	err := e.store.SetPayment(context.Background(), id, bookings.PaymentFields{
		StripeCustomerID: "cus_secret", PaymentMethodID: "pm_secret", DepositPaymentIntentID: "pi_secret", DepositPaidAt: "2026-12-01T10:00:00Z",
	})
	if err != nil {
		e.t.Fatal(err)
	}
}

func (e *manageEnv) token(id string) string {
	e.t.Helper()
	tok, _, err := e.store.ManageToken(context.Background(), id)
	if err != nil {
		e.t.Fatalf("no token for %s: %v", id, err)
	}
	return tok
}

func (e *manageEnv) get(token string, hdr ...string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodGet, "/api/manage/"+token, nil)
	for i := 0; i+1 < len(hdr); i += 2 {
		r.Header.Set(hdr[i], hdr[i+1])
	}
	e.h.ServeHTTP(w, r)
	return w
}

func (e *manageEnv) view(id string) map[string]any {
	e.t.Helper()
	w := e.get(e.token(id))
	wantStatus(e.t, w, http.StatusOK, "")
	if w.Header().Get("Cache-Control") != "no-store" {
		e.t.Errorf("cache-control = %q", w.Header().Get("Cache-Control"))
	}
	return decode(e.t, w)
}

func TestManageViewFieldsAndNoPII(t *testing.T) {
	e := newManageEnv(t)
	id := e.seed(bookings.StatusConfirmed, 30, nil)
	e.paid(id)
	tok := e.token(id)
	w := e.get(tok)
	wantStatus(t, w, http.StatusOK, "")
	got := decode(t, w)
	b, _ := e.store.Get(context.Background(), id)
	want := map[string]any{ //nolint:gosec // response fields, not credentials
		"firstName": "Pat", "status": "confirmed", "plan": "1w",
		"dropoffDate": b.Trip.DropoffDate.String(), "dropoffWindow": "sat-am", "dropoffWindowLabel": "Sat 8–11 AM",
		"pickupDate": b.Trip.PickupDate.String(), "pickupWindow": "sat-pm", "pickupWindowLabel": "Sat 1–4 PM",
		"packs":        map[string]any{"bigTotes": float64(10), "smallTotes": float64(0), "dollies": float64(1)},
		"dropoffLabel": "1 Main St", "pickupLabel": "2 Oak Ave", "selfPickup": false, "selfReturn": false,
		"depositCents": float64(2500), "depositPaid": true, "dueLaterCents": float64(7400),
		"reschedulesUsed": float64(0), "reschedulesLeft": float64(2), "canReschedule": true, "canCancel": true,
		"cancelRefundCents": float64(2500), "cancelFreeHours": float64(72),
		"balanceCents": float64(7400), "balanceStatus": "awaiting_handoff", "canPayBalance": false,
		"addOns": nil, "heldDays": nil, "cancelDeadline": nil, // checked below (the deadline in manageoutcome_test.go)
		"cancelPolicyText": "Cancel 72+ hours before delivery for a full $25 refund. Inside 72 hours the deposit is kept.",
	}
	for k, v := range want {
		if k == "packs" || k == "addOns" || k == "heldDays" || k == "cancelDeadline" {
			continue // the unit counts depend on pack sizing; checked below for presence
		}
		if got[k] != v {
			t.Errorf("%s = %v, want %v", k, got[k], v)
		}
	}
	if _, ok := got["packs"].(map[string]any); !ok {
		t.Errorf("packs = %v", got["packs"])
	}
	// addOns are the pack counts as stored (not the kit items in packs); heldDays run drop-off to pickup plus the buffer.
	if a, _ := got["addOns"].(map[string]any); a["bigTotes"] != float64(1) || a["smallTotes"] != float64(0) || a["dollies"] != float64(1) || len(a) != 3 {
		t.Errorf("addOns = %v, want 1 big pack, 0 small, 1 dolly", got["addOns"])
	}
	held, _ := got["heldDays"].([]any)
	wantHeld := calendar.HeldDays(b.Trip.DropoffDate, b.Trip.PickupDate, calendarFor(config.Config{}).BufferDays)
	if len(held) != len(wantHeld) || len(held) < 9 {
		t.Fatalf("heldDays = %v, want %v", held, wantHeld)
	}
	for i, d := range wantHeld {
		if held[i] != d.String() {
			t.Errorf("heldDays[%d] = %v, want %s", i, held[i], d)
		}
	}
	if len(got) != len(want) {
		t.Errorf("fields = %v, want exactly the keys of %v", got, want)
	}
	for _, leak := range []string{
		"pat@example.com", "5135550100", "Doe", "Gate code", "pi_secret", "cus_secret", "pm_secret", "cs_secret", "39.03", "-84.22", "39.04",
		"lat", "lng", "placeId", "p1", "history", "email", "phone", "manageTokenHash", b.ManageTokenHash, b.HoldID, id,
	} {
		if strings.Contains(w.Body.String(), leak) {
			t.Errorf("response leaks %q: %s", leak, w.Body)
		}
	}
}

func TestManageViewSelfPickupHandoff(t *testing.T) {
	e := newManageEnv(t)
	id := e.seed(bookings.StatusConfirmed, 30, func(b *bookings.Booking) {
		b.SelfPickup, b.Trip.SelfPickup, b.Dropoff = true, true, bookings.Address{}
		b.Trip.DropoffWindow = "pickup-sat-am"
		b.Handoff = &bookings.Handoff{Label: "Porch", Address: "9 Hub Rd", Instructions: "Ring twice"}
		b.SelfReturn, b.Pickup = true, nil
	})
	got := e.view(id)
	h, _ := got["handoff"].(map[string]any)
	if got["selfPickup"] != true || got["selfReturn"] != true || h["label"] != "Porch" || h["address"] != "9 Hub Rd" || h["instructions"] != "Ring twice" {
		t.Errorf("view = %v", got)
	}
	if _, ok := got["dropoffLabel"]; ok {
		t.Error("self-pickup view has a drop-off label")
	}
	if got["dropoffWindowLabel"] != "Sat 9–10 AM" && got["dropoffWindowLabel"] != "Sun 9–10 AM" {
		t.Errorf("handoff window label = %v", got["dropoffWindowLabel"])
	}
}

func TestManageViewActionsByStatusAndTime(t *testing.T) {
	e := newManageEnv(t)
	type row struct {
		name                       string
		status                     string
		days                       int
		wantReschedule, wantCancel bool
		wantRefund                 float64
		paid                       bool
		history                    []string
	}
	for _, c := range []row{
		{"confirmed far", bookings.StatusConfirmed, 30, true, true, 2500, true, nil},
		{"confirmed inside 72h", bookings.StatusConfirmed, 1, false, true, 0, true, nil},
		{"confirmed far, deposit not paid", bookings.StatusConfirmed, 30, true, true, 0, false, nil},
		{"two changes used", bookings.StatusConfirmed, 30, false, true, 2500, true, []string{actionRescheduledByCustomer, actionRescheduledByCustomer}},
		{"one change used", bookings.StatusConfirmed, 30, true, true, 2500, true, []string{actionRescheduledByCustomer}},
		{"in review", bookings.StatusPendingReview, 30, false, true, 0, false, nil},
		{"delivered", bookings.StatusDelivered, 30, false, false, 0, true, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			id := e.seed(c.status, c.days, nil)
			if c.paid {
				e.paid(id)
			}
			for _, a := range c.history {
				if err := e.store.Apply(context.Background(), id, bookings.Transition{From: c.status, To: c.status, Entry: bookings.HistoryEntry{Action: a}}); err != nil {
					t.Fatal(err)
				}
			}
			got := e.view(id)
			if got["canReschedule"] != c.wantReschedule || got["canCancel"] != c.wantCancel || got["cancelRefundCents"] != c.wantRefund {
				t.Errorf("canReschedule=%v canCancel=%v refund=%v, want %v %v %v", got["canReschedule"], got["canCancel"], got["cancelRefundCents"], c.wantReschedule, c.wantCancel, c.wantRefund)
			}
			if len(c.history) > 0 && got["reschedulesLeft"] != float64(2-len(c.history)) {
				t.Errorf("reschedulesLeft = %v", got["reschedulesLeft"])
			}
		})
	}
	// An awaiting_payment booking can still be moved, and cancelled.
	id := e.seed(bookings.StatusPendingReview, 30, nil)
	if err := e.store.Apply(context.Background(), id, bookings.Transition{From: bookings.StatusPendingReview, To: bookings.StatusAwaitingPayment}); err != nil {
		t.Fatal(err)
	}
	if got := e.view(id); got["canReschedule"] != true || got["canCancel"] != true || got["depositPaid"] != false {
		t.Errorf("awaiting view = %v", got)
	}
	// A cancelled booking can do neither, but the link still shows it.
	cid := e.seed(bookings.StatusConfirmed, 30, nil)
	if err := e.store.Apply(context.Background(), cid, bookings.Transition{From: bookings.StatusConfirmed, To: bookings.StatusCancelled}); err != nil {
		t.Fatal(err)
	}
	if got := e.view(cid); got["status"] != "cancelled" || got["canReschedule"] != false || got["canCancel"] != false || got["cancelRefundCents"] != float64(0) {
		t.Errorf("cancelled view = %v", got)
	}
}

func TestManageNotFound(t *testing.T) {
	e := newManageEnv(t)
	id := e.seed(bookings.StatusConfirmed, 30, nil)
	good := e.token(id)
	// Tamper the secret while keeping the valid bookingId prefix (constant-time hash compare must reject).
	tampered := good[:len(good)-1] + "A"
	if tampered == good {
		tampered = good[:len(good)-1] + "B"
	}
	// A real booking id, unknown booking id, tampered secret, short/long, and bad chars all answer 404.
	for name, tok := range map[string]string{
		"unknown":    strings.Repeat("a", 32) + "." + strings.Repeat("A", 43),
		"tampered":   tampered,
		"short":      good[:len(good)-1],
		"long":       good + "A",
		"bad chars":  id + "." + strings.Repeat("A", 42) + "!",
		"padded":     good[:len(good)-1] + "=",
		"booking id": id,
	} {
		w := e.get(tok)
		wantStatus(t, w, http.StatusNotFound, "not_found")
		if w.Header().Get("Cache-Control") != "no-store" {
			t.Errorf("%s: cache-control = %q", name, w.Header().Get("Cache-Control"))
		}
	}
	if w := e.get(good); w.Code != http.StatusOK {
		t.Fatalf("good token status = %d", w.Code)
	}
	// The token works through the end of the 30th day after the pickup date, New York time, and not after.
	b, _ := e.store.Get(context.Background(), id)
	pick, _ := time.ParseInLocation("2006-01-02", b.Trip.PickupDate.String(), calendar.NewYork())
	t.Cleanup(func() { manageNow = time.Now })
	manageNow = func() time.Time { return pick.AddDate(0, 0, 31) }
	wantStatus(t, e.get(good), http.StatusNotFound, "not_found")
	manageNow = func() time.Time { return pick.AddDate(0, 0, 30).Add(23*time.Hour + 59*time.Minute) }
	wantStatus(t, e.get(good), http.StatusOK, "")
	// Methods other than GET are not allowed on the path.
	w := httptest.NewRecorder()
	e.h.ServeHTTP(w, httptest.NewRequest(http.MethodDelete, "/api/manage/"+good, nil))
	if w.Code != http.StatusMethodNotAllowed {
		t.Errorf("DELETE = %d", w.Code)
	}
}

func TestManageRateLimitCountsMisses(t *testing.T) {
	e := newManageEnv(t)
	id := e.seed(bookings.StatusConfirmed, 30, nil)
	good := e.token(id)
	ip := []string{viewerIPHeader, "203.0.113.7"}
	for range manageMissLimit {
		// Hits do not count.
		if w := e.get(good, ip...); w.Code != http.StatusOK {
			t.Fatalf("a hit was refused before the misses ran out: %d", w.Code)
		}
		wantStatus(t, e.get(strings.Repeat("B", 43), ip...), http.StatusNotFound, "not_found")
	}
	w := e.get(good, ip...)
	wantStatus(t, w, http.StatusTooManyRequests, "too_many_attempts")
	if w.Header().Get("Cache-Control") != "no-store" {
		t.Errorf("429 cache-control = %q", w.Header().Get("Cache-Control"))
	}
	// Another IP is unaffected, and so is an IPv6 address in a different /64.
	wantStatus(t, e.get(good, viewerIPHeader, "203.0.113.8"), http.StatusOK, "")
	wantStatus(t, e.get(good, viewerIPHeader, "2001:db8::1"), http.StatusOK, "")
	// Malformed tokens count as misses too.
	for range manageMissLimit {
		e.get("bad", viewerIPHeader, "198.51.100.1")
	}
	wantStatus(t, e.get(good, viewerIPHeader, "198.51.100.1"), http.StatusTooManyRequests, "too_many_attempts")
}

// managePathRe is the shape of the manage link path (<bookingId>.<secret>).
var managePathRe = regexp.MustCompile(`^/\?manage=([0-9a-f]{32}\.[A-Za-z0-9_-]{43})$`)

func getManagePath(t *testing.T, e *bookingEnv, id string) string {
	t.Helper()
	w := e.do(http.MethodGet, "/api/bookings/"+id, "")
	wantStatus(t, w, http.StatusOK, "")
	got, _ := decode(t, w)["managePath"].(string)
	return got
}

func TestWebhookCreatesManageTokenOnEveryConfirmPath(t *testing.T) {
	ctx := context.Background()
	tokenOf := func(t *testing.T, e *webhookEnv, id string) string {
		t.Helper()
		tok, _, err := e.bookings.ManageToken(ctx, id)
		if err != nil {
			t.Fatalf("no token: %v", err)
		}
		if h := e.booking(t, id).ManageTokenHash; h != bookings.HashManageToken(tok) {
			t.Errorf("booking hash does not match the stored token")
		}
		return tok
	}
	t.Run("payment confirms", func(t *testing.T) {
		e := newWebhookEnv()
		id, _ := e.book(t, "near")
		if got := getManagePath(t, e.bookingEnv, id); got != "" {
			t.Errorf("pending booking has a manage url %q", got)
		}
		e.event("evt_1", payments.EventCompleted, id)
		e.pay.ParseEvent.PaymentIntentID = "pi_1"
		if w := e.hook("{}"); w.Code != http.StatusOK {
			t.Fatalf("status = %d", w.Code)
		}
		tok := tokenOf(t, e, id)
		m := managePathRe.FindStringSubmatch(getManagePath(t, e.bookingEnv, id))
		if m == nil || m[1] != tok {
			t.Fatalf("public manage url does not carry the token")
		}
		// Retries (the same event, then a new one) keep the first token.
		e.hook("{}")
		e.pay.ParseEvent.ID = "evt_2"
		e.hook("{}")
		if tokenOf(t, e, id) != tok {
			t.Error("a retry replaced the token")
		}
		// The manage view works with it.
		w := e.do(http.MethodGet, "/api/manage/"+tok, "")
		wantStatus(t, w, http.StatusOK, "")
	})
	t.Run("card saved in review", func(t *testing.T) {
		e := newWebhookEnv()
		id, _ := e.book(t, "far")
		e.event("evt_s", payments.EventCompleted, id)
		e.pay.ParseEvent.PaymentStatus, e.pay.ParseEvent.Mode, e.pay.ParseEvent.SetupIntentID = "no_payment_required", "setup", "seti_1"
		if w := e.hook("{}"); w.Code != http.StatusOK {
			t.Fatalf("status = %d", w.Code)
		}
		tok := tokenOf(t, e, id)
		if managePathRe.FindStringSubmatch(getManagePath(t, e.bookingEnv, id)) == nil {
			t.Error("review booking with a saved card has no manage url")
		}
		e.pay.ParseEvent.ID = "evt_s2"
		e.hook("{}")
		if tokenOf(t, e, id) != tok {
			t.Error("a retry replaced the token")
		}
	})
	t.Run("awaiting payment confirms and keeps its token", func(t *testing.T) {
		e := newWebhookEnv()
		id := e.awaitingBooking(t)
		tok := tokenOf(t, e, id) // made when the card was saved
		e.event("evt_paid", payments.EventCompleted, id)
		e.pay.ParseEvent.Mode, e.pay.ParseEvent.PaymentIntentID = "payment", "pi_paid"
		if w := e.hook("{}"); w.Code != http.StatusOK || e.booking(t, id).Status != bookings.StatusConfirmed {
			t.Fatalf("not confirmed: %d", w.Code)
		}
		if tokenOf(t, e, id) != tok {
			t.Error("confirming replaced the token")
		}
	})
	t.Run("a booking that never completes gets none", func(t *testing.T) {
		e := newWebhookEnv()
		id, _ := e.book(t, "near")
		e.expiredEvent(t, "evt_x", id)
		e.hook("{}")
		if _, _, err := e.bookings.ManageToken(ctx, id); err == nil {
			t.Error("an expired booking has a token")
		}
	})
}

func TestDevFakePaymentsCreateManageTokens(t *testing.T) {
	ctx := context.Background()
	for _, dropoff := range []string{"near", "far"} {
		t.Run(dropoff, func(t *testing.T) {
			ops := newOpsEnv(t)
			cfg := config.Config{Stage: "dev", Hub: testHub, PublicBaseURL: "https://rent.example.test", FakePaymentsEnabled: true}
			h := NewRouter(cfg, newFakePlaces(), newFakeRoutes(), nil, nil, ops.stock, payments.NewDevFake(), ops.store, nil, nil, nil, WithAdmin(ops.svc), WithBlocks(ops.blocks))
			sat := nextSaturday(3)
			w := httptest.NewRecorder()
			r := httptest.NewRequest(http.MethodPost, "/api/holds", strings.NewReader(holdBody(sat, sat.AddDays(1), "")))
			r.Header.Set("Content-Type", "application/json")
			h.ServeHTTP(w, r)
			var hold struct{ HoldID string }
			_ = json.Unmarshal(w.Body.Bytes(), &hold)
			w = httptest.NewRecorder()
			h.ServeHTTP(w, postBooking(bookBody(hold.HoldID, dropoff, "near", goodContact, "")))
			if w.Code != http.StatusCreated {
				t.Fatalf("status = %d %s", w.Code, w.Body)
			}
			var out bookingResp
			_ = json.Unmarshal(w.Body.Bytes(), &out)
			tok, _, err := ops.store.ManageToken(ctx, out.BookingID)
			if err != nil {
				t.Fatalf("no token: %v", err)
			}
			// The public status shows the link, and the admin detail does too.
			w = httptest.NewRecorder()
			h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/bookings/"+out.BookingID, nil))
			if m := managePathRe.FindStringSubmatch(decode(t, w)["managePath"].(string)); m == nil || m[1] != tok {
				t.Errorf("public manage url wrong: %s", w.Body)
			}
			w = httptest.NewRecorder()
			h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/manage/"+tok, nil))
			if w.Code != http.StatusOK {
				t.Errorf("manage view with token = %d %s", w.Code, w.Body)
			}
		})
	}
}

func TestPublicBookingHidesManageURLWhenCancelled(t *testing.T) {
	e := newWebhookEnv()
	id, _ := e.book(t, "near")
	e.event("evt_1", payments.EventCompleted, id)
	e.hook("{}")
	if err := e.bookings.Apply(context.Background(), id, bookings.Transition{From: bookings.StatusConfirmed, To: bookings.StatusCancelled}); err != nil {
		t.Fatal(err)
	}
	if got := getManagePath(t, e.bookingEnv, id); got != "" {
		t.Errorf("cancelled booking shows %q", got)
	}
}

func TestAdminBookingDetailShowsManageURL(t *testing.T) {
	e := newDayEnv(t)
	id := e.seed("a0000000000000000000000000000001", bookings.StatusConfirmed, nil)
	tok, _, err := e.store.ManageToken(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	// This router has no PUBLIC_BASE_URL, so the link is relative to the site.
	got := e.get("/bookings/" + id)
	if got["managePath"] != "/?manage="+tok {
		t.Errorf("managePath = %v", got["managePath"])
	}
	pending := e.seed("a0000000000000000000000000000002", bookings.StatusPendingPayment, nil)
	if _, ok := e.get("/bookings/" + pending)["managePath"]; ok {
		t.Error("a pending booking shows a manage url")
	}
}

func TestManagePathOnlyPublicWithinTwoHours(t *testing.T) {
	publicPath := func(e *manageEnv, id string) string {
		w := httptest.NewRecorder()
		e.h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/bookings/"+id, nil))
		wantStatus(t, w, http.StatusOK, "")
		p, _ := decode(t, w)["managePath"].(string)
		return p
	}
	e := newManageEnv(t)
	// Issued just now: shown.
	fresh := e.seed(bookings.StatusConfirmed, 30, nil)
	if got := publicPath(e, fresh); got != "/?manage="+e.token(fresh) {
		t.Errorf("fresh path = %q", got)
	}
	// Issued 1h59m ago: still shown. Issued 2h01m ago: hidden, yet the link itself keeps working.
	for name, c := range map[string]struct {
		age  time.Duration
		want bool
	}{"inside": {119 * time.Minute, true}, "outside": {121 * time.Minute, false}, "days later": {72 * time.Hour, false}} {
		e.store.SetNow(func() time.Time { return time.Now().Add(-c.age) })
		id := e.seed(bookings.StatusConfirmed, 30, nil)
		e.store.SetNow(time.Now)
		got := publicPath(e, id)
		if (got != "") != c.want {
			t.Errorf("%s: public path = %q, want shown=%v", name, got, c.want)
		}
		wantStatus(t, e.get(e.token(id)), http.StatusOK, "")
	}
}

func TestAdminDetailAlwaysShowsManagePath(t *testing.T) {
	e := newDayEnv(t)
	e.store.SetNow(func() time.Time { return time.Now().Add(-72 * time.Hour) })
	id := e.seed("a0000000000000000000000000000001", bookings.StatusConfirmed, nil)
	e.store.SetNow(time.Now)
	tok, _, err := e.store.ManageToken(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	if got := e.get("/bookings/" + id)["managePath"]; got != "/?manage="+tok {
		t.Errorf("managePath = %v", got)
	}
}

// With no viewer IP there is no fair bucket, so the limiter is skipped rather than shared.
func TestManageNoViewerIPSkipsLimiter(t *testing.T) {
	e := newManageEnv(t)
	id := e.seed(bookings.StatusConfirmed, 30, nil)
	for range 2 * manageMissLimit {
		wantStatus(t, e.get(strings.Repeat("C", 43)), http.StatusNotFound, "not_found")
	}
	wantStatus(t, e.get(e.token(id)), http.StatusOK, "")
	// Misses without an IP counted nobody: a real IP is still fresh.
	wantStatus(t, e.get(e.token(id), viewerIPHeader, "203.0.113.9"), http.StatusOK, "")
}
