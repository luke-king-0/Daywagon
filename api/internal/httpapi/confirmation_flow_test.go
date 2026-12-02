package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/luke-king-0/Daywagon/api/internal/bookings"
	"github.com/luke-king-0/Daywagon/api/internal/notify"
	"github.com/luke-king-0/Daywagon/api/internal/payments"
)

func expectConfirmationCapture(t *testing.T, store *bookings.Memory, id string, count int) {
	t.Helper()
	job := &notify.ConfirmationJob{Store: store, Capture: true, SiteURL: "https://rent.example.test"}
	summary, err := job.Run(context.Background())
	if err != nil || summary != (notify.ConfirmationSummary{Captured: count}) {
		t.Fatalf("confirmation worker = %+v %v, want %d capture(s)", summary, err, count)
	}
	if count == 0 {
		return
	}
	capture := store.ConfirmationResult(id).Capture
	if capture == nil || capture.To != "pat@example.com" || !strings.Contains(capture.Subject, "confirmed") ||
		!strings.Contains(capture.Body, "https://rent.example.test") {
		t.Fatalf("wrong receipt capture: %+v", capture)
	}
}

func TestConfirmationCaptureFollowsActualBookingFlows(t *testing.T) {
	t.Run("Stripe webhook", func(t *testing.T) {
		e := newWebhookEnv()
		id, _ := e.book(t, "near")
		store := e.bookings.(*bookings.Memory)
		expectConfirmationCapture(t, store, id, 0)
		e.event("evt_paid", payments.EventCompleted, id)
		e.pay.ParseEvent.PaymentIntentID = "pi_paid"
		wantStatus(t, e.hook("{}"), http.StatusOK, "")
		expectConfirmationCapture(t, store, id, 1)
		e.pay.ParseEvent.ID = "evt_paid_duplicate"
		wantStatus(t, e.hook("{}"), http.StatusOK, "")
		expectConfirmationCapture(t, store, id, 0)
	})

	t.Run("dev fake", func(t *testing.T) {
		e := newBookingEnv()
		e.cfg.Stage, e.cfg.FakePaymentsEnabled = "dev", true
		hold, _ := e.hold(t)
		h := fixtureRouter(RouterDeps{
			Config:   e.cfg,
			Places:   e.places,
			Routes:   e.routes,
			Stock:    e.stock,
			Payments: payments.NewDevFake(),
			Bookings: e.bookings,
		})
		w := httptest.NewRecorder()
		h.ServeHTTP(w, postBooking(bookBody(hold, "near", "near", goodContact, "")))
		wantStatus(t, w, http.StatusCreated, "")
		var out bookingResp
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		expectConfirmationCapture(t, e.bookings.(*bookings.Memory), out.BookingID, 1)
	})

	t.Run("approved review", func(t *testing.T) {
		e := newMoneyEnv(t, true)
		id, _ := e.seedReview(t, true)
		expectConfirmationCapture(t, e.store, id, 0)
		wantStatus(t, e.act(id, "approve", nil), http.StatusOK, "")
		expectConfirmationCapture(t, e.store, id, 1)
	})

	t.Run("reviewed pay link", func(t *testing.T) {
		e := newWebhookEnv()
		id := e.awaitingBooking(t)
		store := e.bookings.(*bookings.Memory)
		expectConfirmationCapture(t, store, id, 0)
		e.event("evt_unpaid", payments.EventCompleted, id)
		e.pay.ParseEvent.PaymentStatus = "unpaid"
		wantStatus(t, e.hook("{}"), http.StatusOK, "")
		expectConfirmationCapture(t, store, id, 0)
		e.event("evt_paid", payments.EventCompleted, id)
		e.pay.ParseEvent.PaymentIntentID = "pi_paid"
		wantStatus(t, e.hook("{}"), http.StatusOK, "")
		expectConfirmationCapture(t, store, id, 1)
	})
}
