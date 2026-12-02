package httpapi

import (
	"context"
	"errors"
	"fmt"
	"math/rand"
	"net/http"
	"slices"
	"testing"

	"github.com/stripe/stripe-go/v87"

	"github.com/luke-king-0/Daywagon/api/internal/bookings"
	"github.com/luke-king-0/Daywagon/api/internal/payments"
	"github.com/luke-king-0/Daywagon/api/internal/stock"
)

func serverErr() error { return &stripe.Error{HTTPStatusCode: http.StatusInternalServerError} }

// paidEvent is the completion of a Checkout session the customer paid. Its PaymentIntent is derived from the session.
func paidEvent(bookingID, sessionID string) payments.Event {
	return payments.Event{
		ID: "evt_paid_" + sessionID, Type: payments.EventCompleted, BookingID: bookingID, SessionID: sessionID,
		Mode: string(payments.ModePayment), PaymentStatus: "paid", PaymentIntentID: "pi_" + sessionID, CustomerID: "cus_1",
	}
}

func expiredSessionEvent(bookingID, sessionID string) payments.Event {
	return payments.Event{ID: "evt_exp_" + sessionID, Type: payments.EventExpired, BookingID: bookingID, SessionID: sessionID,
		Mode: string(payments.ModePayment)}
}

// deliver sends one webhook delivery of ev and returns its status.
func (e *webhookEnv) deliver(ev payments.Event) int {
	e.pay.ParseEvent, e.pay.ParseErr = ev, nil
	return e.hook("{}").Code
}

// Stripe's 500 is indeterminate: the session may exist. The retry must find it, not rotate the key and make another.
func TestCheckoutLostReplyWith5xxIsAdoptedNotRotated(t *testing.T) {
	e := newWebhookEnv()
	e.pay.LoseCreateReply, e.pay.LoseReplyErr = true, serverErr()
	holdID, _ := e.hold(t)
	body := bookBody(holdID, "near", "near", goodContact, "")
	if w := e.do(http.MethodPost, "/api/bookings", body); w.Code != http.StatusBadGateway {
		t.Fatalf("first: %d %s", w.Code, w.Body)
	}
	id := e.pay.Inputs()[0].BookingID
	if got := e.booking(t, id); got.Status != bookings.StatusPendingPayment || got.CheckoutKeysBurned != 1 {
		t.Fatalf("booking after the 5xx = %q, burned %d", got.Status, got.CheckoutKeysBurned)
	}

	// The retry sees the session Stripe made and returns it. No second create, so never two payable sessions.
	e.pay.LoseCreateReply = false
	w := e.do(http.MethodPost, "/api/bookings", body)
	got := decodeBookingResp(t, w)
	if w.Code != http.StatusOK || got.CheckoutURL != "https://checkout.example.test/cs_fake_"+id {
		t.Fatalf("retry: %d %s", w.Code, w.Body)
	}
	if n := len(e.pay.Inputs()); n != 1 {
		t.Errorf("creates = %d, want 1: a key was rotated while the first create was unresolved", n)
	}
	if open := e.pay.OpenSessions(id); len(open) != 1 {
		t.Errorf("open sessions = %v", open)
	}
	if b := e.booking(t, id); b.SessionID != "cs_fake_"+id || b.CheckoutURL != got.CheckoutURL {
		t.Errorf("session not saved: %+v", b)
	}
}

// The reply is lost and the session then expires: every session found is expired, so a new key is allowed, and it is
// not the burned one nor the one that made the expired session.
func TestCheckoutNewKeyOnlyAfterEverySessionFoundIsExpired(t *testing.T) {
	e := newWebhookEnv()
	e.pay.LoseCreateReply, e.pay.LoseReplyErr = true, serverErr()
	holdID, _ := e.hold(t)
	body := bookBody(holdID, "near", "near", goodContact, "")
	e.do(http.MethodPost, "/api/bookings", body)
	id := e.pay.Inputs()[0].BookingID
	e.pay.LoseCreateReply = false

	// The list itself fails: nothing is created and nothing is returned. The booking stays pending.
	e.pay.ListErr = errors.New("stripe list down")
	w := e.do(http.MethodPost, "/api/bookings", body)
	if w.Code != http.StatusServiceUnavailable || len(e.pay.Inputs()) != 1 || e.booking(t, id).Status != bookings.StatusPendingPayment {
		t.Fatalf("failed reconcile: %d %s, creates %d", w.Code, w.Body, len(e.pay.Inputs()))
	}
	e.pay.ListErr = nil

	e.pay.SetSessionStatus("cs_fake_"+id, payments.SessionExpired)
	w = e.do(http.MethodPost, "/api/bookings", body)
	if w.Code != http.StatusOK {
		t.Fatalf("retry: %d %s", w.Code, w.Body)
	}
	ins := e.pay.Inputs()
	if len(ins) != 2 || ins[1].IdempotencyKey != "checkout-"+id+"-3" {
		t.Fatalf("inputs = %+v, want one new create under key -3 (1 burned + 1 found + 1)", ins)
	}
	if open := e.pay.OpenSessions(id); len(open) != 1 || open[0] != "cs_fake_"+id+"-3" {
		t.Errorf("open sessions = %v", open)
	}
}

// A clean 5xx that made no session burns its key. The next request lists, finds none, and uses the next key.
func TestCheckoutCleanFirstFailureRotatesOnlyAfterAListing(t *testing.T) {
	e := newWebhookEnv()
	e.pay.CreateErrDefaultKey = serverErr()
	holdID, _ := e.hold(t)
	body := bookBody(holdID, "near", "near", goodContact, "")
	e.do(http.MethodPost, "/api/bookings", body)
	id := e.pay.Inputs()[0].BookingID
	if len(e.pay.Inputs()) != 1 {
		t.Fatalf("creates = %d", len(e.pay.Inputs()))
	}
	// The list is unavailable: the key must not move.
	e.pay.ListErr = errors.New("down")
	if w := e.do(http.MethodPost, "/api/bookings", body); w.Code != http.StatusServiceUnavailable || len(e.pay.Inputs()) != 1 {
		t.Fatalf("unlisted retry: %d %s, creates %d", w.Code, w.Body, len(e.pay.Inputs()))
	}
	e.pay.ListErr = nil
	w := e.do(http.MethodPost, "/api/bookings", body)
	if w.Code != http.StatusOK || e.pay.Inputs()[1].IdempotencyKey != "checkout-"+id+"-2" {
		t.Fatalf("retry: %d %s, inputs %+v", w.Code, w.Body, e.pay.Inputs())
	}
}

// Extra open sessions (from an older rotation) are expired, and only the booking's own one stays payable.
func TestCheckoutExtraOpenSessionsAreExpired(t *testing.T) {
	e := newWebhookEnv()
	id, holdID := e.book(t, "near")
	for _, k := range []string{"checkout-" + id + "-2", "checkout-" + id + "-3"} {
		if _, err := e.pay.CreateSession(context.Background(), payments.SessionInput{BookingID: id, Mode: payments.ModePayment,
			AmountCents: 2500, IdempotencyKey: k}); err != nil {
			t.Fatal(err)
		}
	}
	if n := len(e.pay.OpenSessions(id)); n != 3 {
		t.Fatalf("setup: open = %d", n)
	}
	w := e.do(http.MethodPost, "/api/bookings", replayBody(holdID, goodContact, testSubmissionID))
	got := decodeBookingResp(t, w)
	if w.Code != http.StatusOK || got.CheckoutURL != "https://checkout.example.test/cs_fake_"+id {
		t.Fatalf("retry: %d %s", w.Code, w.Body)
	}
	if open := e.pay.OpenSessions(id); len(open) != 1 || open[0] != "cs_fake_"+id {
		t.Errorf("open = %v, want only the saved session", open)
	}
	if expired := e.pay.ExpiredSessions(); len(expired) != 2 {
		t.Errorf("expired = %v", expired)
	}
}

// A complete session found by the listing is adopted: the customer paid while the reply was lost.
func TestCheckoutCompleteSessionIsAdopted(t *testing.T) {
	e := newWebhookEnv()
	e.pay.LoseCreateReply, e.pay.LoseReplyErr = true, serverErr()
	holdID, _ := e.hold(t)
	body := bookBody(holdID, "near", "near", goodContact, "")
	e.do(http.MethodPost, "/api/bookings", body)
	id := e.pay.Inputs()[0].BookingID
	e.pay.LoseCreateReply = false
	e.pay.SetSessionStatus("cs_fake_"+id, payments.SessionComplete)
	w := e.do(http.MethodPost, "/api/bookings", body)
	if want := confirmationURL(e.cfg.PublicBaseURL, e.booking(t, id), "success"); w.Code != http.StatusOK || decodeBookingResp(t, w).CheckoutURL != want {
		t.Fatalf("retry: %d %s, want %s", w.Code, w.Body, want)
	}
	if len(e.pay.Inputs()) != 1 {
		t.Errorf("creates = %d", len(e.pay.Inputs()))
	}
}

// Two completions of different sessions read the booking as pending together. B writes first (forced between A's read
// and A's write): exactly one deposit is recorded, and A's payment is refunded.
func TestCheckoutTwoCompletionsRaceOneDepositOneRefund(t *testing.T) {
	e := newWebhookEnv()
	id, _ := e.book(t, "near")
	evA, evB := paidEvent(id, "cs_A"), paidEvent(id, "cs_B")
	store := e.bookings
	raced := false
	e.bookings = &failBookings{Store: store, beforeSetStatus: func() {
		if raced {
			return
		}
		raced = true
		if err := processEvent(context.Background(), evB, e.pay, store, e.stock, nil); err != nil {
			t.Error(err)
		}
	}}
	if code := e.deliver(evA); code != http.StatusOK {
		t.Fatalf("A: %d", code)
	}
	b := e.booking(t, id)
	if b.Status != bookings.StatusConfirmed || b.DepositPaymentIntentID != "pi_cs_B" {
		t.Fatalf("booking = %+v, want confirmed on B's payment", b)
	}
	if r := e.pay.RefundedIntents(); len(r) != 1 || !r["pi_cs_A"] {
		t.Errorf("refunded = %v, want only pi_cs_A", r)
	}
	if pendingConfirmations(t, e.queue) != 1 {
		t.Errorf("notifications = %d", pendingConfirmations(t, e.queue))
	}
}

// The refund of the losing payment fails: the delivery is a 500 and is redelivered, and the refund happens once.
func TestCheckoutLosingPaymentRefundFailureIsRetried(t *testing.T) {
	e := newWebhookEnv()
	id, _ := e.book(t, "near")
	if code := e.deliver(paidEvent(id, "cs_A")); code != http.StatusOK {
		t.Fatalf("A: %d", code)
	}
	e.pay.RefundErr = errors.New("stripe down")
	if code := e.deliver(paidEvent(id, "cs_B")); code != http.StatusInternalServerError {
		t.Fatalf("B with a failing refund: %d, want 500", code)
	}
	e.pay.RefundErr = nil
	if code := e.deliver(paidEvent(id, "cs_B")); code != http.StatusOK {
		t.Fatalf("B redelivered: %d", code)
	}
	if code := e.deliver(paidEvent(id, "cs_B")); code != http.StatusOK {
		t.Fatalf("B redelivered again: %d", code)
	}
	if r := e.pay.RefundedIntents(); len(r) != 1 || !r["pi_cs_B"] || e.pay.CreatedRefunds() != 1 {
		t.Errorf("refunded = %v, created %d", r, e.pay.CreatedRefunds())
	}
	if b := e.booking(t, id); b.DepositPaymentIntentID != "pi_cs_A" || b.Status != bookings.StatusConfirmed {
		t.Errorf("booking = %+v", b)
	}
}

// An orphan session's expiry arrives before the paid session's completion. It must not release the hold.
func TestCheckoutOrphanExpiryBeforePaidCompletionKeepsTheHold(t *testing.T) {
	e := newWebhookEnv()
	id, holdID := e.book(t, "near")
	if code := e.deliver(expiredSessionEvent(id, "cs_orphan")); code != http.StatusOK {
		t.Fatalf("orphan expiry: %d", code)
	}
	if got := e.holdStatus(t, holdID); got != stock.StatusPending {
		t.Fatalf("hold = %q, an orphan's expiry released it", got)
	}
	if got := e.booking(t, id).Status; got != bookings.StatusPendingPayment {
		t.Fatalf("status = %q", got)
	}
	// The paid session's completion then confirms the booking, and the hold is its own.
	if code := e.deliver(paidEvent(id, "cs_paid")); code != http.StatusOK {
		t.Fatalf("completion: %d", code)
	}
	b := e.booking(t, id)
	if b.Status != bookings.StatusConfirmed || b.DepositPaymentIntentID != "pi_cs_paid" || e.holdStatus(t, holdID) != stock.StatusConfirmed {
		t.Errorf("booking = %+v, hold %q", b, e.holdStatus(t, holdID))
	}
	// The saved session's own expiry still releases the hold of a booking that was never paid.
	e2 := newWebhookEnv()
	id2, hold2 := e2.book(t, "near")
	if code := e2.deliver(expiredSessionEvent(id2, e2.booking(t, id2).SessionID)); code != http.StatusOK || e2.holdStatus(t, hold2) != stock.StatusReleased {
		t.Errorf("active expiry: %d, hold %q", code, e2.holdStatus(t, hold2))
	}
}

// Paid after the hold was released: the payment is recorded on the needs-attention booking, so a second payment is seen
// as a duplicate and refunded instead of being kept.
func TestCheckoutNeedsAttentionRecordsThePaymentSoASecondIsRefunded(t *testing.T) {
	e := newWebhookEnv()
	id, _ := e.book(t, "near")
	if err := e.bookings.SetStatus(context.Background(), id, bookings.StatusPendingPayment, bookings.StatusExpired); err != nil {
		t.Fatal(err)
	}
	if code := e.deliver(paidEvent(id, "cs_A")); code != http.StatusOK {
		t.Fatal(code)
	}
	if code := e.deliver(paidEvent(id, "cs_B")); code != http.StatusOK {
		t.Fatal(code)
	}
	b := e.booking(t, id)
	if b.Status != bookings.StatusNeedsAttention || b.DepositPaymentIntentID != "pi_cs_A" || !e.pay.RefundedIntents()["pi_cs_B"] || e.pay.RefundedIntents()["pi_cs_A"] {
		t.Errorf("booking = %+v, refunded %v", b, e.pay.RefundedIntents())
	}
}

// moneyModel drives a booking through random retries, payments, expiries and redeliveries against the fakes, and
// checks after every step that no more than one Checkout session is open and, at the end, that at most one deposit is
// retained.
func TestCheckoutRandomizedRetriesAndWebhooksRetainOneDeposit(t *testing.T) {
	for seed := int64(1); seed <= 120; seed++ {
		t.Run(fmt.Sprintf("seed %d", seed), func(t *testing.T) {
			runMoneyModel(t, seed)
		})
	}
}

func runMoneyModel(t *testing.T, seed int64) {
	rng := rand.New(rand.NewSource(seed)) //nolint:gosec // a seeded generator makes the interleaving reproducible
	e := newWebhookEnv()
	holdID, _ := e.hold(t)
	body := bookBody(holdID, "near", "near", goodContact, "")
	var id string
	var queue []payments.Event // deliveries Stripe still owes us; each may be delivered again
	retry := func() {
		switch rng.Intn(6) {
		case 0:
			e.pay.LoseCreateReply, e.pay.LoseReplyErr = true, serverErr()
		case 1:
			e.pay.LoseCreateReply, e.pay.LoseReplyErr = true, nil
		case 2:
			e.pay.CreateErrDefaultKey = serverErr()
		default:
			e.pay.LoseCreateReply, e.pay.LoseReplyErr, e.pay.CreateErrDefaultKey = false, nil, nil
		}
		if rng.Intn(5) == 0 {
			e.pay.ListErr = errors.New("list down")
		}
		w := e.do(http.MethodPost, "/api/bookings", body)
		e.pay.ListErr = nil
		if id == "" && len(e.pay.Inputs()) > 0 {
			id = e.pay.Inputs()[0].BookingID
		}
		if w.Code == http.StatusCreated && id == "" {
			id = decodeBookingResp(t, w).BookingID
		}
	}
	checkOpen := func(step string) {
		if id != "" && len(e.pay.OpenSessions(id)) > 1 {
			t.Fatalf("seed %d after %s: %d sessions payable at once: %v", seed, step, len(e.pay.OpenSessions(id)), e.pay.OpenSessions(id))
		}
	}
	paid := map[string]bool{} // PaymentIntents the customer paid
	for step := 0; step < 40; step++ {
		switch op := rng.Intn(10); {
		case op < 4:
			retry()
			checkOpen("retry")
		case op < 6 && id != "":
			// The customer pays one open session, and Stripe owes us its completion.
			if open := e.pay.OpenSessions(id); len(open) > 0 {
				s := open[rng.Intn(len(open))]
				e.pay.SetSessionStatus(s, payments.SessionComplete)
				paid["pi_"+s] = true
				queue = append(queue, paidEvent(id, s))
			}
		case op < 7 && id != "":
			// Stripe expires an open session on its own.
			if open := e.pay.OpenSessions(id); len(open) > 0 {
				s := open[rng.Intn(len(open))]
				e.pay.SetSessionStatus(s, payments.SessionExpired)
				queue = append(queue, expiredSessionEvent(id, s))
			}
		default:
			if len(queue) > 0 {
				ev := queue[rng.Intn(len(queue))]
				if rng.Intn(3) == 0 {
					e.pay.RefundErr = errors.New("refund down")
				}
				e.deliver(ev)
				e.pay.RefundErr = nil
			}
		}
		if id != "" {
			checkOpen("step")
		}
	}
	if id == "" {
		return
	}
	// Drain: every owed delivery is retried until Stripe gets a 200, as it does for up to three days.
	e.pay.ListErr, e.pay.RefundErr = nil, nil
	rng.Shuffle(len(queue), func(i, j int) { queue[i], queue[j] = queue[j], queue[i] })
	for _, ev := range queue {
		for try := 0; ; try++ {
			if code := e.deliver(ev); code == http.StatusOK {
				break
			}
			if try > 3 {
				t.Fatalf("seed %d: delivery %s never succeeded", seed, ev.ID)
			}
		}
	}
	refunded := e.pay.RefundedIntents()
	var retained []string
	for pi := range paid {
		if !refunded[pi] {
			retained = append(retained, pi)
		}
	}
	slices.Sort(retained)
	if len(retained) > 1 {
		t.Fatalf("seed %d: %d deposits retained for one booking: %v (refunded %v)", seed, len(retained), retained, refunded)
	}
	b := e.booking(t, id)
	if len(retained) == 1 && b.DepositPaymentIntentID != retained[0] {
		t.Fatalf("seed %d: retained %v but the booking records %q (status %s)", seed, retained, b.DepositPaymentIntentID, b.Status)
	}
	if len(paid) > 0 && len(retained) == 0 {
		t.Fatalf("seed %d: every payment was refunded for a booking that took %d", seed, len(paid))
	}
}

func TestExpiredSavedCheckoutProtectsOtherSession(t *testing.T) {
	for _, status := range []string{payments.SessionOpen, payments.SessionComplete} {
		t.Run(status, func(t *testing.T) {
			e := newWebhookEnv()
			id, hold := e.book(t, "near")
			other, err := e.pay.CreateSession(context.Background(), payments.SessionInput{
				BookingID: id, Mode: payments.ModePayment, AmountCents: 2500, IdempotencyKey: "checkout-" + id + "-2",
			})
			if err != nil {
				t.Fatal(err)
			}
			e.pay.SetSessionStatus(other.ID, status)
			e.pay.SetSessionStatus("cs_fake_"+id, payments.SessionExpired)
			w := e.do(http.MethodPost, "/api/bookings", replayBody(hold, goodContact, "6f0c1d7e-3b1a-4c8e-9a41-2d6f0b7c9e11"))
			if w.Code != http.StatusConflict {
				t.Fatalf("different submission: %d %s", w.Code, w.Body)
			}
			w = e.do(http.MethodPost, "/api/bookings", replayBody(hold, goodContact, testSubmissionID))
			if w.Code != http.StatusOK || e.booking(t, id).SessionID != other.ID || len(e.pay.Inputs()) != 2 {
				t.Fatalf("original submission: %d %s", w.Code, w.Body)
			}
		})
	}
}
