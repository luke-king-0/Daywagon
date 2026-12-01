package httpapi

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/luke-king-0/ReadyBorrow/api/internal/bookings"
	"github.com/luke-king-0/ReadyBorrow/api/internal/config"
)

// 18b B2: the manage view names the cancel/change deadline as a moment.
func TestManageViewCancelDeadline(t *testing.T) {
	e := newManageEnv(t)
	id := e.seed(bookings.StatusConfirmed, 30, nil)
	e.paid(id)
	got := e.view(id)
	b, _ := e.store.Get(context.Background(), id)
	start, _ := bookings.DropoffStart(calendarFor(config.Config{}), b)
	want := start.Add(-72 * time.Hour).Format(time.RFC3339)
	if got["cancelDeadline"] != want {
		t.Errorf("cancelDeadline = %v, want %v", got["cancelDeadline"], want)
	}
}

// 18b B4: a self-pickup booking's policy sentence counts from pick-up.
func TestManageViewSelfPickupPolicyWording(t *testing.T) {
	e := newManageEnv(t)
	id := e.seed(bookings.StatusConfirmed, 30, func(b *bookings.Booking) {
		b.SelfPickup, b.Trip.SelfPickup, b.Dropoff = true, true, bookings.Address{}
		b.Trip.DropoffWindow = "pickup-sat-am"
	})
	got := e.view(id)
	text, _ := got["cancelPolicyText"].(string)
	if !strings.Contains(text, "before pick-up") || strings.Contains(text, "delivery") {
		t.Errorf("cancelPolicyText = %q", text)
	}
}

// 18b B3: a cancelled booking's view says how its deposit ended.
func TestManageViewRefundOutcome(t *testing.T) {
	e := newActEnv(t, true)
	s := nextSaturday(10)
	id, _ := e.seedTrip(bookings.StatusConfirmed, s, s.AddDays(7), "sat-am", true)
	if v := e.view(id); v["refund"] != nil {
		t.Errorf("a live booking has refund = %v", v["refund"])
	}
	wantStatus(t, e.post(e.token(id), "cancel", map[string]bool{"confirm": true}), http.StatusOK, "")
	r, _ := e.view(id)["refund"].(map[string]any)
	if r["cents"] != float64(2500) || r["kept"] != false || r["failed"] != false {
		t.Errorf("full refund outcome = %v", r)
	}

	late, _ := e.seedTrip(bookings.StatusConfirmed, today().AddDays(1), today().AddDays(8), "sat-am", true)
	wantStatus(t, e.post(e.token(late), "cancel", map[string]bool{"confirm": true}), http.StatusOK, "")
	r, _ = e.view(late)["refund"].(map[string]any)
	if r["cents"] != float64(0) || r["kept"] != true || r["failed"] != false {
		t.Errorf("kept outcome = %v", r)
	}

	unpaid, _ := e.seedTrip(bookings.StatusConfirmed, s, s.AddDays(7), "sat-am", false)
	wantStatus(t, e.post(e.token(unpaid), "cancel", map[string]bool{"confirm": true}), http.StatusOK, "")
	if v := e.view(unpaid); v["refund"] != nil {
		t.Errorf("an unpaid booking has refund = %v", v["refund"])
	}
}

// 18b B1: the booking read model carries the total, the balance and the cancel deadline for the confirmation page.
func TestBookingReadModelHasMoneyAndDeadline(t *testing.T) {
	e := newManageEnv(t)
	id := e.seed(bookings.StatusConfirmed, 30, nil)
	w := httptest.NewRecorder()
	e.h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/bookings/"+id, nil))
	wantStatus(t, w, http.StatusOK, "")
	got := decode(t, w)
	if got["totalCents"] != float64(9900) || got["balanceCents"] != float64(7400) || got["depositCents"] != float64(2500) {
		t.Errorf("money = %v", got)
	}
	if d, _ := got["cancelDeadline"].(string); !strings.HasSuffix(d, "-05:00") && !strings.HasSuffix(d, "-04:00") {
		t.Errorf("cancelDeadline = %v", got["cancelDeadline"])
	}
}
