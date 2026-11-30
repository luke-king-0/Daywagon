package httpapi

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/luke-king-0/ReadyBorrow/api/internal/admin"
	"github.com/luke-king-0/ReadyBorrow/api/internal/bookings"
	"github.com/luke-king-0/ReadyBorrow/api/internal/calendar"
	"github.com/luke-king-0/ReadyBorrow/api/internal/config"
	"github.com/luke-king-0/ReadyBorrow/api/internal/payments"
	"github.com/luke-king-0/ReadyBorrow/api/internal/stock"
)

func hasOpLog(records []map[string]any, reqID, event, operation, outcome, level string) bool {
	return hasOpLogMsg(records, reqID, event, operation, outcome, level, "")
}

func hasOpLogMsg(records []map[string]any, reqID, event, operation, outcome, level, msg string) bool {
	for _, r := range records {
		if r["request_id"] == reqID && r["event"] == event && r["operation"] == operation && r["outcome"] == outcome {
			if (level == "" || r["level"] == level) && (msg == "" || r["msg"] == msg) {
				return true
			}
		}
	}
	return false
}

func TestAdminApproveOffSessionLogsBookingTransition(t *testing.T) {
	t.Run("stored and notifies", func(t *testing.T) {
		e := newMoneyEnv(t, true)
		buf := requestLogBuffer(t)
		id, _ := e.seedReview(t, true)

		w := e.act(id, "approve", nil)
		wantStatus(t, w, http.StatusOK, "")
		reqID := w.Header().Get("X-Request-Id")
		records := readRequestLogs(t, buf)
		if !hasOpLog(records, reqID, "booking.transition", "approve", "approved", "INFO") {
			t.Fatalf("missing booking.transition approved/stored in %v", records)
		}
		foundNotify := false
		for _, r := range records {
			if r["request_id"] == reqID && r["event"] == "notification.skipped" && r["kind"] == "booking_confirmed" {
				foundNotify = true
				break
			}
		}
		if !foundNotify {
			t.Fatalf("missing notification.skipped in %v", records)
		}
	})

	t.Run("apply failure", func(t *testing.T) {
		e := newMoneyEnv(t, true)
		buf := requestLogBuffer(t)
		id, _ := e.seedReview(t, true)
		fb := &failApply{Store: e.store, fail: true}
		e.h = NewRouter(config.Config{PublicBaseURL: "https://rb.test"}, nil, nil, nil, nil, e.flaky, e.pay, fb, nil, nil, nil, WithAdmin(e.svc), WithBlocks(e.blocks))

		w := e.act(id, "approve", nil)
		wantStatus(t, w, http.StatusServiceUnavailable, "booking_unavailable")
		reqID := w.Header().Get("X-Request-Id")
		records := readRequestLogs(t, buf)
		if !hasOpLog(records, reqID, "booking.transition", "approve", "failed", "ERROR") {
			t.Fatalf("missing booking.transition approved/failed in %v", records)
		}
	})
}

func TestApplyOrFailLogsTransitionActionOnFailure(t *testing.T) {
	e := newOpsEnv(t)
	buf := requestLogBuffer(t)
	id, _ := e.seedOps(t, today().AddDays(3), today().AddDays(10), bookings.StatusConfirmed)
	fb := &failApply{Store: e.store, fail: true}
	e.h = NewRouter(config.Config{}, nil, nil, nil, nil, e.flaky, nil, fb, nil, nil, nil, WithAdmin(e.svc), WithBlocks(e.blocks))

	w := e.act(id, "delivered", nil)
	wantStatus(t, w, http.StatusServiceUnavailable, "booking_unavailable")
	reqID := w.Header().Get("X-Request-Id")
	records := readRequestLogs(t, buf)
	if !hasOpLog(records, reqID, "booking.transition", "deliver", "failed", "ERROR") {
		t.Fatalf("missing booking.transition delivered/failed in %v", records)
	}
}

func TestRefundDepositLogsBookingTransition(t *testing.T) {
	t.Run("stored", func(t *testing.T) {
		e := newMoneyEnv(t, true)
		buf := requestLogBuffer(t)
		id, _ := e.seedPaid(t)

		w := e.act(id, "cancel", map[string]any{"refund": true})
		wantStatus(t, w, http.StatusOK, "")
		reqID := w.Header().Get("X-Request-Id")
		records := readRequestLogs(t, buf)
		if !hasOpLog(records, reqID, "booking.transition", "refund", "refunded", "INFO") {
			t.Fatalf("missing booking.transition refunded/stored in %v", records)
		}
	})

	t.Run("failed", func(t *testing.T) {
		e := newMoneyEnv(t, true)
		buf := requestLogBuffer(t)
		id, _ := e.seedPaid(t)
		wantStatus(t, e.act(id, "cancel", map[string]any{"refund": false}), http.StatusOK, "")
		buf.Reset()

		fb := &failApply{Store: e.store, fail: true}
		e.h = NewRouter(config.Config{PublicBaseURL: "https://rb.test"}, nil, nil, nil, nil, e.flaky, e.pay, fb, nil, nil, nil, WithAdmin(e.svc), WithBlocks(e.blocks))
		w := e.act(id, "cancel", map[string]any{"refund": true})
		wantStatus(t, w, http.StatusServiceUnavailable, "booking_unavailable")
		reqID := w.Header().Get("X-Request-Id")
		records := readRequestLogs(t, buf)
		if !hasOpLog(records, reqID, "booking.transition", "refund", "failed", "ERROR") {
			t.Fatalf("missing booking.transition refunded/failed in %v", records)
		}
	})

	t.Run("ErrRefundRecorded does not log stored", func(t *testing.T) {
		e := newMoneyEnv(t, true)
		buf := requestLogBuffer(t)
		id, _ := e.seedPaid(t)
		wantStatus(t, e.act(id, "cancel", map[string]any{"refund": false}), http.StatusOK, "")
		buf.Reset()

		fb := &failApply{Store: e.store, twin: true}
		e.h = NewRouter(config.Config{PublicBaseURL: "https://rb.test"}, nil, nil, nil, nil, e.flaky, e.pay, fb, nil, nil, nil, WithAdmin(e.svc), WithBlocks(e.blocks))
		w := e.act(id, "cancel", map[string]any{"refund": true})
		wantStatus(t, w, http.StatusOK, "")
		reqID := w.Header().Get("X-Request-Id")
		records := readRequestLogs(t, buf)
		if hasOpLog(records, reqID, "booking.transition", "refund", "refunded", "") || hasOpLog(records, reqID, "booking.transition", "refund", "failed", "") {
			t.Fatalf("unexpected refunded transition log on ErrRefundRecorded: %v", records)
		}
	})
}

func TestAdminCollectedLogsStockHoldFailure(t *testing.T) {
	e := newOpsEnv(t)
	buf := requestLogBuffer(t)
	id, _ := e.seedOps(t, today().AddDays(-2), today().AddDays(5), bookings.StatusDelivered)
	e.flaky.failFree = true
	need := opsNeed()
	body := map[string]int{"bigTotes": need[stock.BigTotes], "smallTotes": need[stock.SmallTotes], "dollies": need[stock.Dollies]}

	w := e.act(id, "collected", body)
	wantStatus(t, w, http.StatusServiceUnavailable, "hold_unavailable")
	reqID := w.Header().Get("X-Request-Id")
	records := readRequestLogs(t, buf)
	if !hasOpLog(records, reqID, "stock.hold", "collection", "failed", "ERROR") {
		t.Fatalf("missing stock.hold collection/failed in %v", records)
	}
}

func TestAdminCollectedLogsStockHoldReleased(t *testing.T) {
	e := newOpsEnv(t)
	id, _ := e.seedOps(t, today().AddDays(-2), today().AddDays(5), bookings.StatusDelivered)
	buf := requestLogBuffer(t)
	need := opsNeed()
	body := map[string]int{"bigTotes": need[stock.BigTotes], "smallTotes": need[stock.SmallTotes], "dollies": need[stock.Dollies]}

	w := e.act(id, "collected", body)
	wantStatus(t, w, http.StatusOK, "")
	reqID := w.Header().Get("X-Request-Id")
	records := readRequestLogs(t, buf)
	if !hasOpLog(records, reqID, "stock.hold", "collection", "released", "INFO") {
		t.Fatalf("missing stock.hold collection/released in %v", records)
	}
}

type rescheduleStockErr struct {
	stock.Store
	err error
}

func (s *rescheduleStockErr) Reschedule(context.Context, string, []calendar.Date, stock.Trip) error {
	return s.err
}

type rescheduleBookingErr struct {
	bookings.Store
	err error
}

func (b *rescheduleBookingErr) Reschedule(context.Context, string, bookings.Reschedule) error {
	return b.err
}

func TestManageRescheduleOperationLogs(t *testing.T) {
	s := nextSaturday(10)

	t.Run("success and release failure on initial and repeat", func(t *testing.T) {
		e := newActEnv(t, true)
		buf := requestLogBuffer(t)
		id, _ := e.seedTrip(bookings.StatusConfirmed, s, s.AddDays(7), "sat-am", true)

		e.flaky.failFree = true
		w := e.reschedule(id, s.AddDays(14), "sat-am", s.AddDays(21), "sat-pm")
		wantStatus(t, w, http.StatusOK, "")
		reqID := w.Header().Get("X-Request-Id")
		records := readRequestLogs(t, buf)
		for _, want := range []struct{ event, op, out, lvl string }{
			{"stock.hold", "reschedule", "moved", "INFO"},
			{"booking.transition", "reschedule_by_customer", "rescheduled_by_customer", "INFO"},
			{"stock.hold", "reschedule_release", "failed", "ERROR"},
		} {
			if !hasOpLog(records, reqID, want.event, want.op, want.out, want.lvl) {
				t.Errorf("missing %+v in %v", want, records)
			}
		}

		buf.Reset()
		e.flaky.failFree = true
		w2 := e.reschedule(id, s.AddDays(14), "sat-am", s.AddDays(21), "sat-pm")
		wantStatus(t, w2, http.StatusOK, "")
		reqID2 := w2.Header().Get("X-Request-Id")
		records2 := readRequestLogs(t, buf)
		if !hasOpLog(records2, reqID2, "stock.hold", "reschedule_release", "failed", "ERROR") {
			t.Errorf("missing repeat reschedule_release/failed in %v", records2)
		}

		buf.Reset()
		e.flaky.failFree = false
		w3 := e.reschedule(id, s.AddDays(14), "sat-am", s.AddDays(21), "sat-pm")
		wantStatus(t, w3, http.StatusOK, "")
		reqID3 := w3.Header().Get("X-Request-Id")
		records3 := readRequestLogs(t, buf)
		if !hasOpLog(records3, reqID3, "stock.hold", "reschedule_release", "released", "INFO") {
			t.Errorf("missing repeat reschedule_release/released in %v", records3)
		}
	})

	t.Run("stock reschedule outcomes", func(t *testing.T) {
		for _, tc := range []struct {
			name, errCode, outcome, level string
			err                           error
			status                        int
		}{
			{"sold out", "sold_out", "sold_out", "INFO", stock.ErrSoldOut, http.StatusConflict},
			{"not found", "hold_unavailable", "failed", "ERROR", stock.ErrNotFound, http.StatusServiceUnavailable},
			{"conflict", "hold_busy", "failed", "ERROR", stock.ErrConflict, http.StatusServiceUnavailable},
			{"other", "hold_unavailable", "failed", "ERROR", errors.New("ddb down"), http.StatusServiceUnavailable},
		} {
			t.Run(tc.name, func(t *testing.T) {
				e := newActEnv(t, true)
				buf := requestLogBuffer(t)
				id, _ := e.seedTrip(bookings.StatusConfirmed, s, s.AddDays(7), "sat-am", true)
				e.h = NewRouter(config.Config{PublicBaseURL: "https://rent.example.test"}, nil, nil, nil, nil,
					&rescheduleStockErr{Store: e.stock, err: tc.err}, e.pay, e.store, nil, nil, nil,
					WithManageLimiter(admin.NewMemory()), WithBlocks(e.blocks))

				w := e.reschedule(id, s.AddDays(14), "sat-am", s.AddDays(21), "sat-pm")
				wantStatus(t, w, tc.status, tc.errCode)
				reqID := w.Header().Get("X-Request-Id")
				records := readRequestLogs(t, buf)
				if !hasOpLog(records, reqID, "stock.hold", "reschedule", tc.outcome, tc.level) {
					t.Errorf("missing stock.hold reschedule/%s in %v", tc.outcome, records)
				}
			})
		}
	})

	t.Run("booking reschedule failure", func(t *testing.T) {
		e := newActEnv(t, true)
		buf := requestLogBuffer(t)
		id, _ := e.seedTrip(bookings.StatusConfirmed, s, s.AddDays(7), "sat-am", true)
		e.h = NewRouter(config.Config{PublicBaseURL: "https://rent.example.test"}, nil, nil, nil, nil,
			e.flaky, e.pay, &rescheduleBookingErr{Store: e.store, err: errors.New("ddb down")}, nil, nil, nil,
			WithManageLimiter(admin.NewMemory()), WithBlocks(e.blocks))

		w := e.reschedule(id, s.AddDays(14), "sat-am", s.AddDays(21), "sat-pm")
		wantStatus(t, w, http.StatusServiceUnavailable, "booking_unavailable")
		reqID := w.Header().Get("X-Request-Id")
		records := readRequestLogs(t, buf)
		if !hasOpLog(records, reqID, "booking.transition", "reschedule_by_customer", "failed", "ERROR") {
			t.Errorf("missing booking.transition reschedule/failed in %v", records)
		}
	})
}

func TestWebhookExpiredOperationLogs(t *testing.T) {
	t.Run("releases hold and marks expired", func(t *testing.T) {
		e := newWebhookEnv()
		buf := requestLogBuffer(t)
		id, _ := e.book(t, "near")
		e.event("evt_exp_1", payments.EventExpired, id)

		w := httptest.NewRecorder()
		NewRouter(e.cfg, nil, nil, nil, nil, e.stock, e.pay, e.bookings, nil, nil, nil).
			ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/api/stripe/webhook", strings.NewReader("{}")))
		if w.Code != http.StatusOK {
			t.Fatalf("status = %d", w.Code)
		}
		reqID := w.Header().Get("X-Request-Id")
		records := readRequestLogs(t, buf)
		if !hasOpLog(records, reqID, "stock.hold", "release", "accepted", "INFO") {
			t.Errorf("missing stock.hold release/accepted in %v", records)
		}
		if !hasOpLog(records, reqID, "booking.transition", "expire", "expired", "INFO") {
			t.Errorf("missing booking.transition expire/expired in %v", records)
		}
	})

	t.Run("ErrWrongStatus skips expired transition log", func(t *testing.T) {
		e := newWebhookEnv()
		buf := requestLogBuffer(t)
		id, _ := e.book(t, "near")
		e.event("evt_exp_race", payments.EventExpired, id)

		w := httptest.NewRecorder()
		NewRouter(e.cfg, nil, nil, nil, nil, e.stock, e.pay, &failBookings{Store: e.bookings, setStatusErr: bookings.ErrWrongStatus}, nil, nil, nil).
			ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/api/stripe/webhook", strings.NewReader("{}")))
		if w.Code != http.StatusOK {
			t.Fatalf("status = %d", w.Code)
		}
		reqID := w.Header().Get("X-Request-Id")
		records := readRequestLogs(t, buf)
		if !hasOpLog(records, reqID, "stock.hold", "release", "accepted", "INFO") {
			t.Errorf("missing stock.hold release/accepted in %v", records)
		}
		if hasOpLog(records, reqID, "booking.transition", "expire", "expired", "") {
			t.Errorf("unexpected booking.transition expire/expired on ErrWrongStatus: %v", records)
		}
	})
}

func TestReleaseBookingStockOperationLogs(t *testing.T) {
	t.Run("accepted", func(t *testing.T) {
		e := newMoneyEnv(t, true)
		id, _ := e.seedPaid(t)
		buf := requestLogBuffer(t)

		w := e.act(id, "cancel", map[string]any{"refund": false})
		wantStatus(t, w, http.StatusOK, "")
		reqID := w.Header().Get("X-Request-Id")
		records := readRequestLogs(t, buf)
		if !hasOpLog(records, reqID, "stock.hold", "release", "accepted", "INFO") {
			t.Fatalf("missing stock.hold release/accepted in %v", records)
		}
	})

	t.Run("failed", func(t *testing.T) {
		e := newMoneyEnv(t, true)
		id, _ := e.seedPaid(t)
		e.flaky.failRelease = true
		buf := requestLogBuffer(t)

		w := e.act(id, "cancel", map[string]any{"refund": false})
		wantStatus(t, w, http.StatusServiceUnavailable, "hold_unavailable")
		reqID := w.Header().Get("X-Request-Id")
		records := readRequestLogs(t, buf)
		if !hasOpLog(records, reqID, "stock.hold", "release", "failed", "ERROR") {
			t.Fatalf("missing stock.hold release/failed in %v", records)
		}
	})
}

type nthRescheduleErr struct {
	stock.Store
	failCall int
	calls    int
	err      error
}

func (s *nthRescheduleErr) Reschedule(ctx context.Context, id string, days []calendar.Date, trip stock.Trip) error {
	s.calls++
	if s.calls == s.failCall {
		return s.err
	}
	return s.Store.Reschedule(ctx, id, days, trip)
}

func TestRealignHoldOperationLogs(t *testing.T) {
	s := nextSaturday(10)

	t.Run("realign reschedule failure", func(t *testing.T) {
		e := newActEnv(t, true)
		id, _ := e.seedTrip(bookings.StatusConfirmed, s, s.AddDays(7), "sat-am", true)
		st := &nthRescheduleErr{Store: e.flaky, failCall: 2, err: errors.New("ddb down")}
		e.h = NewRouter(config.Config{PublicBaseURL: "https://rent.example.test"}, nil, nil, nil, nil,
			st, e.pay, &rescheduleBookingErr{Store: e.store, err: bookings.ErrTripChanged}, nil, nil, nil,
			WithManageLimiter(admin.NewMemory()), WithBlocks(e.blocks))
		buf := requestLogBuffer(t)

		w := e.reschedule(id, s.AddDays(14), "sat-am", s.AddDays(21), "sat-pm")
		wantStatus(t, w, http.StatusConflict, "trip_changed")
		reqID := w.Header().Get("X-Request-Id")
		records := readRequestLogs(t, buf)
		if !hasOpLogMsg(records, reqID, "stock.hold", "reschedule", "failed", "ERROR", "reschedule realign failed") {
			t.Fatalf("missing stock.hold reschedule/failed realign log in %v", records)
		}
	})

	t.Run("realign release failure", func(t *testing.T) {
		e := newActEnv(t, true)
		id, _ := e.seedTrip(bookings.StatusConfirmed, s, s.AddDays(7), "sat-am", true)
		e.flaky.failFree = true
		e.h = NewRouter(config.Config{PublicBaseURL: "https://rent.example.test"}, nil, nil, nil, nil,
			e.flaky, e.pay, &rescheduleBookingErr{Store: e.store, err: bookings.ErrTripChanged}, nil, nil, nil,
			WithManageLimiter(admin.NewMemory()), WithBlocks(e.blocks))
		buf := requestLogBuffer(t)

		w := e.reschedule(id, s.AddDays(14), "sat-am", s.AddDays(21), "sat-pm")
		wantStatus(t, w, http.StatusConflict, "trip_changed")
		reqID := w.Header().Get("X-Request-Id")
		records := readRequestLogs(t, buf)
		if !hasOpLogMsg(records, reqID, "stock.hold", "reschedule_release", "failed", "ERROR", "reschedule realign release failed") {
			t.Fatalf("missing stock.hold reschedule_release/failed realign log in %v", records)
		}
	})
}

func TestCreateBookingExtendOperationLogs(t *testing.T) {
	t.Run("extended", func(t *testing.T) {
		e := newBookingEnv()
		holdID, _ := e.hold(t)
		buf := requestLogBuffer(t)

		w := e.do(http.MethodPost, "/api/bookings", bookBody(holdID, "near", "near", goodContact, ""))
		wantStatus(t, w, http.StatusCreated, "")
		reqID := w.Header().Get("X-Request-Id")
		records := readRequestLogs(t, buf)
		if !hasOpLog(records, reqID, "stock.hold", "extend", "extended", "INFO") {
			t.Fatalf("missing stock.hold extend/extended in %v", records)
		}
	})

	t.Run("hold expired", func(t *testing.T) {
		e := newBookingEnv()
		holdID, _ := e.hold(t)
		e.stock = failStore{Store: e.stock, extendErr: stock.ErrNotPending}
		buf := requestLogBuffer(t)

		w := e.do(http.MethodPost, "/api/bookings", bookBody(holdID, "near", "near", goodContact, ""))
		wantStatus(t, w, http.StatusConflict, "hold_expired")
		reqID := w.Header().Get("X-Request-Id")
		records := readRequestLogs(t, buf)
		if !hasOpLog(records, reqID, "stock.hold", "extend", "hold_expired", "INFO") {
			t.Fatalf("missing stock.hold extend/hold_expired in %v", records)
		}
	})

	t.Run("extend failed", func(t *testing.T) {
		e := newBookingEnv()
		holdID, _ := e.hold(t)
		e.stock = failStore{Store: e.stock, extendErr: errors.New("ddb down")}
		buf := requestLogBuffer(t)

		w := e.do(http.MethodPost, "/api/bookings", bookBody(holdID, "near", "near", goodContact, ""))
		wantStatus(t, w, http.StatusServiceUnavailable, "hold_unavailable")
		reqID := w.Header().Get("X-Request-Id")
		records := readRequestLogs(t, buf)
		if !hasOpLog(records, reqID, "stock.hold", "extend", "failed", "ERROR") {
			t.Fatalf("missing stock.hold extend/failed in %v", records)
		}
	})
}

func TestWebhookDuplicatePaymentOperationLogs(t *testing.T) {
	t.Run("refunded_duplicate stored", func(t *testing.T) {
		e := newWebhookEnv()
		id, _ := e.book(t, "near")
		e.event("evt_1", payments.EventCompleted, id)
		e.pay.ParseEvent.Mode, e.pay.ParseEvent.PaymentIntentID = "payment", "pi_first"
		if w := e.hook("{}"); w.Code != http.StatusOK {
			t.Fatalf("first webhook status = %d", w.Code)
		}

		buf := requestLogBuffer(t)
		e.event("evt_2", payments.EventCompleted, id)
		e.pay.ParseEvent.Mode, e.pay.ParseEvent.PaymentIntentID = "payment", "pi_second"
		w := e.hook("{}")
		if w.Code != http.StatusOK {
			t.Fatalf("duplicate webhook status = %d", w.Code)
		}
		reqID := w.Header().Get("X-Request-Id")
		records := readRequestLogs(t, buf)
		if !hasOpLog(records, reqID, "booking.transition", "refund_duplicate", "refunded_duplicate", "INFO") {
			t.Fatalf("missing booking.transition refunded_duplicate/stored in %v", records)
		}
	})

	t.Run("refund failed and refund_failed stored", func(t *testing.T) {
		e := newWebhookEnv()
		id, _ := e.book(t, "near")
		e.event("evt_1", payments.EventCompleted, id)
		e.pay.ParseEvent.Mode, e.pay.ParseEvent.PaymentIntentID = "payment", "pi_first"
		if w := e.hook("{}"); w.Code != http.StatusOK {
			t.Fatalf("first webhook status = %d", w.Code)
		}

		buf := requestLogBuffer(t)
		e.pay.RefundErr = errors.New("stripe down")
		e.event("evt_2", payments.EventCompleted, id)
		e.pay.ParseEvent.Mode, e.pay.ParseEvent.PaymentIntentID = "payment", "pi_second"
		w := e.hook("{}")
		if w.Code != http.StatusOK {
			t.Fatalf("duplicate webhook status = %d", w.Code)
		}
		reqID := w.Header().Get("X-Request-Id")
		records := readRequestLogs(t, buf)
		if !hasOpLog(records, reqID, "payment.webhook", "refund", "failed", "ERROR") {
			t.Errorf("missing payment.webhook refund/failed in %v", records)
		}
		if !hasOpLog(records, reqID, "booking.transition", "refund", "refund_failed", "INFO") {
			t.Errorf("missing booking.transition refund_failed/stored in %v", records)
		}
	})
}

func TestWebhookLatePaymentOperationLogs(t *testing.T) {
	seedCancelledAwaiting := func(t *testing.T) *webhookEnv {
		t.Helper()
		e := newWebhookEnv()
		id := e.awaitingBooking(t)
		if err := e.bookings.Apply(context.Background(), id, bookings.Transition{
			From: bookings.StatusAwaitingPayment, To: bookings.StatusCancelled, Entry: bookings.HistoryEntry{Action: "cancelled"},
		}); err != nil {
			t.Fatal(err)
		}
		e.event("evt_paid", payments.EventCompleted, id)
		e.pay.ParseEvent.Mode, e.pay.ParseEvent.PaymentIntentID = "payment", "pi_late"
		return e
	}

	t.Run("refunded_late stored", func(t *testing.T) {
		e := seedCancelledAwaiting(t)
		buf := requestLogBuffer(t)

		w := e.hook("{}")
		if w.Code != http.StatusOK {
			t.Fatalf("status = %d", w.Code)
		}
		reqID := w.Header().Get("X-Request-Id")
		records := readRequestLogs(t, buf)
		if !hasOpLog(records, reqID, "booking.transition", "refund_late", "refunded_late", "INFO") {
			t.Fatalf("missing booking.transition refunded_late/stored in %v", records)
		}
	})

	t.Run("refund failed and refund_failed stored", func(t *testing.T) {
		e := seedCancelledAwaiting(t)
		e.pay.RefundErr = errors.New("stripe down")
		buf := requestLogBuffer(t)

		w := e.hook("{}")
		if w.Code != http.StatusOK {
			t.Fatalf("status = %d", w.Code)
		}
		reqID := w.Header().Get("X-Request-Id")
		records := readRequestLogs(t, buf)
		if !hasOpLog(records, reqID, "payment.webhook", "refund", "failed", "ERROR") {
			t.Errorf("missing payment.webhook refund/failed in %v", records)
		}
		if !hasOpLog(records, reqID, "booking.transition", "refund", "refund_failed", "INFO") {
			t.Errorf("missing booking.transition refund_failed/stored in %v", records)
		}
	})

	t.Run("ErrRefundRecorded does not log stored", func(t *testing.T) {
		e := seedCancelledAwaiting(t)
		e.bookings = &failApply{Store: e.bookings, twin: true}
		buf := requestLogBuffer(t)

		w := e.hook("{}")
		if w.Code != http.StatusOK {
			t.Fatalf("status = %d", w.Code)
		}
		reqID := w.Header().Get("X-Request-Id")
		records := readRequestLogs(t, buf)
		if hasOpLog(records, reqID, "booking.transition", "refund_late", "refunded_late", "") ||
			hasOpLog(records, reqID, "booking.transition", "refund_late", "failed", "") {
			t.Fatalf("unexpected refunded_late transition log on ErrRefundRecorded: %v", records)
		}
	})
}

func TestWebhookSetupCardSavedAndInvalidSignatureOperationLogs(t *testing.T) {
	t.Run("setup card_saved stored", func(t *testing.T) {
		e := newWebhookEnv()
		id, _ := e.book(t, "far")
		e.event("evt_setup", payments.EventCompleted, id)
		e.pay.ParseEvent.Mode = string(payments.ModeSetup)
		e.pay.ParseEvent.PaymentStatus = "no_payment_required"
		buf := requestLogBuffer(t)

		w := e.hook("{}")
		if w.Code != http.StatusOK {
			t.Fatalf("status = %d", w.Code)
		}
		reqID := w.Header().Get("X-Request-Id")
		records := readRequestLogs(t, buf)
		if !hasOpLog(records, reqID, "booking.transition", "save_card", "card_saved", "INFO") {
			t.Fatalf("missing booking.transition card_saved/stored in %v", records)
		}
	})

	t.Run("invalid_signature logs WARN", func(t *testing.T) {
		e := newWebhookEnv()
		e.pay.ParseErr = errors.New("bad signature")
		buf := requestLogBuffer(t)

		w := e.hook("{}")
		if w.Code != http.StatusBadRequest {
			t.Fatalf("status = %d", w.Code)
		}
		reqID := w.Header().Get("X-Request-Id")
		records := readRequestLogs(t, buf)
		if !hasOpLog(records, reqID, "payment.webhook", "delivery", "invalid_signature", "WARN") {
			t.Fatalf("missing payment.webhook delivery/invalid_signature WARN in %v", records)
		}
	})
}

func TestLogOperationLevels(t *testing.T) {
	buf := requestLogBuffer(t)
	ctx := context.Background()
	logOperation(ctx, "booking.transition", "confirm", "confirmed")
	logOperation(ctx, "booking.transition", "confirm", "needs_attention")
	records := readRequestLogs(t, buf)
	if len(records) != 2 || records[0]["level"] != "INFO" || records[1]["level"] != "WARN" || records[1]["outcome"] != "needs_attention" {
		t.Fatalf("records = %v", records)
	}
}

func TestTransitionOperationIsImperative(t *testing.T) {
	for action, want := range map[string]string{"approved": "approve", "refunded_late": "refund_late", "cancelled_by_customer": "cancel_by_customer", "confirm": "confirm"} {
		if got := transitionOperation(action); got != want {
			t.Errorf("transitionOperation(%q) = %q, want %q", action, got, want)
		}
	}
}

// An expected card decline is a business outcome, so it logs at Warn with its own event and never as dependency.error.
func TestApproveDeclineLogsWarnNotError(t *testing.T) {
	e := newMoneyEnv(t, true)
	e.pay.ChargeErr = payments.ErrCardDeclined
	buf := requestLogBuffer(t)
	id, _ := e.seedReview(t, true)
	w := e.act(id, "approve", nil)
	wantStatus(t, w, http.StatusOK, "")
	records := readRequestLogs(t, buf)
	if !hasOpLog(records, w.Header().Get("X-Request-Id"), "payment.charge", "approve", "needs_pay_link", "WARN") {
		t.Errorf("missing payment.charge approve/needs_pay_link WARN in %v", records)
	}
	for _, r := range records {
		if r["level"] == "ERROR" {
			t.Errorf("unexpected ERROR record %v", r)
		}
	}
}

func TestQuoteNoRouteLogsWarn(t *testing.T) {
	buf := requestLogBuffer(t)
	w := postQuote(&fakeRecorder{}, `{"dropoff":{"lat":39.6,"lng":-84.2},"selfReturn":true}`)
	if w.Code != http.StatusUnprocessableEntity {
		t.Fatalf("status = %d, body %s", w.Code, w.Body)
	}
	records := readRequestLogs(t, buf)
	if !hasOpLog(records, w.Header().Get("X-Request-Id"), "quote.route", "lookup", "no_route", "WARN") {
		t.Errorf("missing quote.route lookup/no_route WARN in %v", records)
	}
	for _, r := range records {
		if r["level"] == "ERROR" {
			t.Errorf("unexpected ERROR record %v", r)
		}
	}
}

func TestLogWarnKindIsWarn(t *testing.T) {
	buf := requestLogBuffer(t)
	logWarnKind(context.Background(), "manage limiter read failed", errors.New("x"))
	records := readRequestLogs(t, buf)
	if len(records) != 1 || records[0]["level"] != "WARN" || records[0]["event"] != "dependency.error" {
		t.Fatalf("records = %v", records)
	}
}
