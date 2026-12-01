package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/luke-king-0/ReadyBorrow/api/internal/bookings"
	"github.com/luke-king-0/ReadyBorrow/api/internal/payments"
	"github.com/luke-king-0/ReadyBorrow/api/internal/stock"
)

type preCutoverHold struct{ stock.Store }

func (s preCutoverHold) Get(ctx context.Context, id string) (stock.Info, error) {
	h, err := s.Store.Get(ctx, id)
	h.HasSlotKeys, h.Slots, h.Trip.SelfReturn = false, nil, false
	return h, err
}

func TestLegacySelfReturnCheckoutReplay(t *testing.T) {
	for _, lostReply := range []bool{false, true} {
		e := newBookingEnv()
		e.pay.LoseCreateReply = lostReply
		d := nextSaturday(3)
		hb := strings.Replace(holdBody(d, d.AddDays(1), ""), `"selfReturn":false`, `"selfReturn":true`, 1)
		w := e.do(http.MethodPost, "/api/holds", hb)
		wantStatus(t, w, http.StatusCreated, "")
		var h struct{ HoldID string }
		if err := json.Unmarshal(w.Body.Bytes(), &h); err != nil || h.HoldID == "" {
			t.Fatalf("hold %s, %v", w.Body, err)
		}
		body := strings.Replace(bookBody(h.HoldID, "near", "near", goodContact, ""), `"selfReturn":false`, `"selfReturn":true`, 1)
		w = e.do(http.MethodPost, "/api/bookings", body)
		if lostReply {
			wantStatus(t, w, http.StatusBadGateway, "payments_unavailable")
		} else {
			wantStatus(t, w, http.StatusCreated, "")
		}
		first := e.pay.Inputs()[0].BookingID
		e.stock = preCutoverHold{e.stock}
		w = e.do(http.MethodPost, "/api/bookings", body)
		wantStatus(t, w, http.StatusOK, "")
		if got := decodeBookingResp(t, w); got.BookingID != first || len(e.pay.Inputs()) != 1 {
			t.Fatalf("legacy replay rotated the booking or created another checkout: %+v", got)
		}
		other := strings.Replace(body, testSubmissionID, otherSubmissionID, 1)
		wantStatus(t, e.do(http.MethodPost, "/api/bookings", other), http.StatusConflict, "hold_in_use")
	}
}

func TestLegacyCheckoutCapacityRefundIsRetriedAndNotScheduled(t *testing.T) {
	e := newWebhookEnv()
	id, _ := e.book(t, "near")
	e.stock = failStore{Store: e.stock, confirmErr: stock.ErrLegacyUnavailable}
	e.pay.LoseNextRefundResponse()
	e.event("evt-cutover", payments.EventCompleted, id)
	e.pay.ParseEvent.Mode = string(payments.ModePayment)
	e.pay.ParseEvent.PaymentIntentID = "pi_cutover"
	wantStatus(t, e.hook("{}"), http.StatusInternalServerError, "webhook_failed")
	wantStatus(t, e.hook("{}"), http.StatusOK, "")
	e.pay.ParseEvent.ID = "evt-cutover-duplicate"
	wantStatus(t, e.hook("{}"), http.StatusOK, "")
	b := e.booking(t, id)
	stops, err := e.bookings.Schedule(context.Background(), b.Trip.DropoffDate, b.Trip.PickupDate)
	if b.Status != bookings.StatusFailed || len(stops) != 0 || err != nil || e.notify.n != 0 || e.pay.CreatedRefunds() != 1 || len(e.pay.Refunds()) != 2 {
		t.Fatalf("unavailable checkout settled incorrectly: %s, stops %v, err %v, refunds %d, calls %d", b.Status, stops, err, e.pay.CreatedRefunds(), len(e.pay.Refunds()))
	}
}
