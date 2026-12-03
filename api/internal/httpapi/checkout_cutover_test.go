package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/luke-king-0/Daywagon/api/internal/bookings"
	"github.com/luke-king-0/Daywagon/api/internal/calendar"
	"github.com/luke-king-0/Daywagon/api/internal/payments"
	"github.com/luke-king-0/Daywagon/api/internal/pricing"
	"github.com/luke-king-0/Daywagon/api/internal/stock"
)

type preCutoverHold struct{ stock.Store }

func (s preCutoverHold) Get(ctx context.Context, id string) (stock.Info, error) {
	h, err := s.Store.Get(ctx, id)
	h.HasSlotKeys, h.Slots, h.Trip.SelfReturn = false, nil, false
	h.Trip.PickupWindow = "wke-1400"
	return h, err
}

func TestLegacySelfReturnCheckoutReplay(t *testing.T) {
	for _, lostReply := range []bool{false, true} {
		e := newBookingEnv()
		e.pay.LoseCreateReply = lostReply
		d := nextSaturday(3)
		hb := holdBody(d, d.AddDays(1), true, "")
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
	if b.Status != bookings.StatusFailed || len(stops) != 0 || err != nil || pendingConfirmations(t, e.queue) != 0 || e.pay.CreatedRefunds() != 1 || len(e.pay.Refunds()) != 2 {
		t.Fatalf("unavailable checkout settled incorrectly: %s, stops %v, err %v, refunds %d, calls %d", b.Status, stops, err, e.pay.CreatedRefunds(), len(e.pay.Refunds()))
	}
}

type cutoverRefundProvider struct {
	payments.Checkout
	current []payments.RefundResult
	status  string
}

func (p cutoverRefundProvider) Refund(context.Context, payments.RefundInput) (payments.RefundResult, error) {
	return payments.RefundResult{RefundID: "re_first", Status: p.status}, nil
}
func (p cutoverRefundProvider) ListRefunds(context.Context, string) ([]payments.RefundResult, error) {
	return p.current, nil
}

func TestCutoverRefundRequiresProviderSuccess(t *testing.T) {
	for _, status := range []string{payments.RefundFailed, payments.RefundPending} {
		e := newWebhookEnv()
		id, _ := e.book(t, "near")
		b := e.booking(t, id)
		ev := payments.Event{Mode: string(payments.ModePayment), PaymentStatus: "paid", PaymentIntentID: "pi_first"}
		p := cutoverRefundProvider{Checkout: e.pay, status: status, current: []payments.RefundResult{{RefundID: "re_other", Status: payments.RefundSucceeded}}}
		if err := refundUnavailableCheckout(context.Background(), ev, b, p, e.bookings); err == nil {
			t.Fatal("unsettled refund acknowledged")
		}
		after := e.booking(t, id)
		if after.Status != b.Status || len(after.History) != len(b.History) {
			t.Fatal("unsettled refund changed booking")
		}
		p.current = append(p.current, payments.RefundResult{RefundID: "re_first", Status: payments.RefundSucceeded})
		if err := refundUnavailableCheckout(context.Background(), ev, after, p, e.bookings); err != nil {
			t.Fatal(err)
		}
		if e.booking(t, id).Status != bookings.StatusFailed {
			t.Fatal("settled refund did not close booking")
		}
	}
}

func TestUnclaimedUntimedReturnRequiresDateReselection(t *testing.T) {
	e := newBookingEnv()
	d := nextSaturday(3)
	h, err := e.stock.Hold(context.Background(), stock.HoldReq{
		Days: calendar.HeldDays(d, d.AddDays(1), 1), Need: stock.SelectionNeed(stock.DefaultConfig(), pricing.DefaultConfig(), pricing.Input{Plan: "1w"}),
		ExpiresAt: time.Now().Add(time.Hour),
		Trip:      stock.Trip{DropoffDate: d, DropoffWindow: "wke-0800", PickupDate: d.AddDays(1), PickupWindow: "wke-1400", Plan: "1w", SelfReturn: true},
	})
	if err != nil {
		t.Fatal(err)
	}
	body := strings.Replace(bookBody(h, "near", "ignored", goodContact, ""), `"selfReturn":false`, `"selfReturn":true`, 1)
	wantStatus(t, e.do(http.MethodPost, "/api/bookings", body), http.StatusConflict, "hold_expired")
	if owner, err := e.bookings.HoldOwner(context.Background(), h); owner != "" || !errors.Is(err, bookings.ErrNotFound) || len(e.pay.Inputs()) != 0 {
		t.Fatalf("stale hold was claimed: owner %q, error %v", owner, err)
	}
}
