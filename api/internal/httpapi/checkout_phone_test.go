package httpapi

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/luke-king-0/Daywagon/api/internal/bookings"
	"github.com/luke-king-0/Daywagon/api/internal/payments"
	"github.com/luke-king-0/Daywagon/api/internal/sms"
)

const checkoutTestPhone = `{"phone":"(513) 555-0100"}`

func checkoutPhonePath(holdID, action string) string {
	return checkoutGrantPath + "/holds/" + holdID + "/" + action
}

func startCheckoutVerification(t *testing.T, h http.Handler, fake *sms.FakeOTP, holdID string) (string, *http.Cookie) {
	t.Helper()
	w := reservationRequest(h, "POST", checkoutPhonePath(holdID, "send-code"), checkoutTestPhone)
	wantStatus(t, w, http.StatusAccepted, "")
	msg, ok := fake.Last()
	code := textCode.FindString(msg.Body)
	challengeID, _ := decode(t, w)["challengeId"].(string)
	cookies := w.Result().Cookies()
	if !ok || msg.To != "+15135550100" || code == "" || challengeID == "" || len(cookies) != 1 ||
		cookies[0].Name != checkoutBrowserCookie || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("checkout send did not issue a private browser challenge")
	}
	return fmt.Sprintf(`{"phone":"15135550100","challengeId":%q,"code":%q}`, challengeID, code), cookies[0]
}

func TestCheckoutGrantCoversLatestReceipt(t *testing.T) {
	if sms.CheckoutGrantTTL < holdLifetime+checkoutSessionLifetime+bookings.ManagePublicWindow {
		t.Fatal("phone verification can expire before the checkout receipt window closes")
	}
}

func TestCheckoutPhoneGatesBothBookingModesAndReplay(t *testing.T) {
	for _, tc := range []struct {
		name, dropoff string
		mode          payments.Mode
	}{
		{"immediate", "near", payments.ModePayment},
		{"review", "far", payments.ModeSetup},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newBookingEnv()
			id, day := e.hold(t)
			otherDay := day.AddDays(7)
			otherResponse := e.do("POST", "/api/holds", holdBody(otherDay, otherDay.AddDays(1), false, ""))
			wantStatus(t, otherResponse, http.StatusCreated, "")
			other, _ := decode(t, otherResponse)["holdId"].(string)
			clock := time.Now()
			fake := sms.NewFake()
			svc := sms.NewService(sms.NewMemory(), e.bookings, fake, func() time.Time { return clock })
			h := NewRouter(RouterDeps{
				Config:         e.cfg,
				Places:         e.places,
				Routes:         e.routes,
				Stock:          e.stock,
				Payments:       e.pay,
				Bookings:       e.bookings,
				SMS:            svc,
				PrivateFakeSMS: true,
			})
			body := bookBody(id, tc.dropoff, "near", goodContact, "")
			post := func(body string, cookies ...*http.Cookie) *httptest.ResponseRecorder {
				return reservationRequest(h, "POST", "/api/bookings", body, cookies...)
			}
			wantStatus(t, post(body), http.StatusUnauthorized, "verification_required")
			if len(e.pay.Inputs()) != 0 {
				t.Fatal("unverified checkout reached payment provider")
			}
			if _, err := e.bookings.HoldOwner(context.Background(), id); !errors.Is(err, bookings.ErrNotFound) {
				t.Fatalf("unverified checkout claimed the hold: %v", err)
			}

			verify, browser := startCheckoutVerification(t, h, fake, id)
			wantStatus(t, reservationRequest(h, "POST", checkoutPhonePath(id, "verify-code"), verify), http.StatusUnauthorized, "invalid_code")
			wantStatus(t, reservationRequest(h, "POST", checkoutPhonePath(other, "verify-code"), verify, browser), http.StatusUnauthorized, "invalid_code")
			badPhone := strings.Replace(verify, "15135550100", "15135550101", 1)
			wantStatus(t, reservationRequest(h, "POST", checkoutPhonePath(id, "verify-code"), badPhone, browser), http.StatusUnauthorized, "invalid_code")

			w := reservationRequest(h, "POST", checkoutPhonePath(id, "verify-code"), verify, browser)
			wantStatus(t, w, http.StatusNoContent, "")
			cookies := w.Result().Cookies()
			if len(cookies) != 2 || cookies[0].Name != checkoutBrowserCookie || cookies[0].Value != browser.Value || cookies[1].Name != checkoutGrantCookie {
				t.Fatalf("unexpected verification cookies: %v", cookies)
			}
			for _, c := range cookies {
				if !c.HttpOnly || !c.Secure || c.SameSite != http.SameSiteStrictMode || c.Path != checkoutGrantPath || c.MaxAge != int(sms.CheckoutGrantTTL/time.Second) {
					t.Fatalf("unexpected attributes on %s: %v", c.Name, c)
				}
			}
			wantStatus(t, reservationRequest(h, "POST", checkoutPhonePath(id, "verify-code"), verify, browser), http.StatusUnauthorized, "invalid_code")

			wantStatus(t, post(body, cookies[1]), http.StatusUnauthorized, "verification_required")
			foreignBrowser := &http.Cookie{Name: checkoutBrowserCookie, Value: strings.Repeat("a", 43), Secure: true, HttpOnly: true, SameSite: http.SameSiteStrictMode}
			wantStatus(t, post(body, foreignBrowser, cookies[1]), http.StatusUnauthorized, "verification_required")
			wantStatus(t, post(bookBody(other, tc.dropoff, "near", goodContact, ""), cookies...), http.StatusUnauthorized, "verification_required")
			wantStatus(t, post(strings.Replace(body, "555-0100", "555-0101", 1), cookies...), http.StatusUnauthorized, "verification_required")
			if len(e.pay.Inputs()) != 0 {
				t.Fatal("mismatched checkout grant reached payment provider")
			}

			w = post(body, cookies...)
			wantStatus(t, w, http.StatusCreated, "")
			first := decodeBookingResp(t, w)
			if inputs := e.pay.Inputs(); len(inputs) != 1 || inputs[0].Mode != tc.mode {
				t.Fatalf("payment mode %q not started exactly once: %v", tc.mode, inputs)
			}
			wantStatus(t, post(body), http.StatusUnauthorized, "verification_required")
			w = post(body, cookies...)
			wantStatus(t, w, http.StatusOK, "")
			if got := decodeBookingResp(t, w); got != first || len(e.pay.Inputs()) != 1 {
				t.Fatal("verified replay did not return the original checkout")
			}

			clock = clock.Add(sms.CheckoutGrantTTL)
			wantStatus(t, post(body, cookies...), http.StatusUnauthorized, "verification_required")
		})
	}
}

func TestCheckoutPhoneRefusesStaleHoldsAndCrossOrigin(t *testing.T) {
	e := newBookingEnv()
	id, _ := e.hold(t)
	fake := sms.NewFake()
	clock := time.Now()
	svc := sms.NewService(sms.NewMemory(), e.bookings, fake, func() time.Time { return clock })
	h := NewRouter(RouterDeps{
		Config:         e.cfg,
		Places:         e.places,
		Routes:         e.routes,
		Stock:          e.stock,
		Payments:       e.pay,
		Bookings:       e.bookings,
		SMS:            svc,
		PrivateFakeSMS: true,
	})
	for _, target := range []string{checkoutPhonePath(id, "send-code"), checkoutPhonePath(id, "verify-code"), "/api/bookings"} {
		r := httptest.NewRequest("POST", target, strings.NewReader(checkoutTestPhone))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Origin", "https://other.example")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		wantStatus(t, w, http.StatusForbidden, "cross_origin")
	}
	wantStatus(t, reservationRequest(h, "POST", checkoutPhonePath(strings.Repeat("a", 32), "send-code"), checkoutTestPhone), http.StatusConflict, "hold_expired")
	if len(fake.Sent()) != 0 {
		t.Fatal("unknown hold or cross-origin request sent a code")
	}
	verify, browser := startCheckoutVerification(t, h, fake, id)
	if err := e.stock.Release(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	wantStatus(t, reservationRequest(h, "POST", checkoutPhonePath(id, "verify-code"), verify, browser), http.StatusConflict, "hold_expired")
	wantStatus(t, reservationRequest(h, "POST", checkoutPhonePath(id, "send-code"), checkoutTestPhone), http.StatusConflict, "hold_expired")
	id, _ = e.hold(t)
	clock = clock.Add(holdLifetime + time.Minute)
	wantStatus(t, reservationRequest(h, "POST", checkoutPhonePath(id, "send-code"), checkoutTestPhone), http.StatusConflict, "hold_expired")
	if len(fake.Sent()) != 1 {
		t.Fatal("inactive hold sent a code")
	}
}

func TestCheckoutPhoneProviderFailureCannotIssueGrant(t *testing.T) {
	e := newBookingEnv()
	id, _ := e.hold(t)
	fake := sms.NewFake()
	fake.FailNext(1, errors.New("SMS provider failure"))
	svc := sms.NewService(sms.NewMemory(), e.bookings, fake, nil)
	h := NewRouter(RouterDeps{
		Config:         e.cfg,
		Places:         e.places,
		Routes:         e.routes,
		Stock:          e.stock,
		Payments:       e.pay,
		Bookings:       e.bookings,
		SMS:            svc,
		PrivateFakeSMS: true,
	})
	w := reservationRequest(h, "POST", checkoutPhonePath(id, "send-code"), checkoutTestPhone)
	wantStatus(t, w, http.StatusServiceUnavailable, "sms_unavailable")
	if len(w.Result().Cookies()) != 0 || len(fake.Sent()) != 0 {
		t.Fatal("failed send returned verification credentials or delivered an SMS")
	}
	w = reservationRequest(h, "POST", "/api/bookings", bookBody(id, "near", "near", goodContact, ""))
	wantStatus(t, w, http.StatusUnauthorized, "verification_required")
}

func TestCheckoutPhoneUsesSharedSendBudget(t *testing.T) {
	e := newBookingEnv()
	id, _ := e.hold(t)
	fake := sms.NewFake()
	svc := sms.NewService(sms.NewMemory(), e.bookings, fake, nil)
	h := NewRouter(RouterDeps{
		Config:         e.cfg,
		Places:         e.places,
		Routes:         e.routes,
		Stock:          e.stock,
		Payments:       e.pay,
		Bookings:       e.bookings,
		SMS:            svc,
		PrivateFakeSMS: true,
	})
	// A distinct browser each time avoids cooldown and exercises the shared phone-level cap.
	for range sms.MaxSendsPerPhone {
		wantStatus(t, reservationRequest(h, "POST", "/api/reservations/send-code", checkoutTestPhone), http.StatusAccepted, "")
	}
	w := reservationRequest(h, "POST", checkoutPhonePath(id, "send-code"), checkoutTestPhone)
	wantStatus(t, w, http.StatusTooManyRequests, "too_many_attempts")
	if w.Header().Get("Retry-After") == "" || len(fake.Sent()) != 0 {
		t.Fatal("checkout bypassed the phone send budget")
	}
}

type missingReceiptManageTokenStore struct{ bookings.Store }

func (missingReceiptManageTokenStore) ManageToken(context.Context, string) (string, time.Time, error) {
	return "", time.Time{}, bookings.ErrNotFound
}

func TestVerifiedCustomerCanOpenOnlyTheirCompletedCheckout(t *testing.T) {
	e := newBookingEnv()
	id, _ := e.hold(t)
	fake := sms.NewFake()
	clock := time.Now()
	state := sms.NewMemory()
	svc := sms.NewService(state, e.bookings, fake, func() time.Time { return clock })
	e.cfg.Stage = "dev"
	e.cfg.FakePaymentsEnabled = true
	h := NewRouter(RouterDeps{
		Config:         e.cfg,
		Places:         e.places,
		Routes:         e.routes,
		Stock:          e.stock,
		Payments:       payments.NewDevFake(),
		Bookings:       e.bookings,
		SMS:            svc,
		PrivateFakeSMS: true,
	})
	verify, browser := startCheckoutVerification(t, h, fake, id)
	w := reservationRequest(h, "POST", checkoutPhonePath(id, "verify-code"), verify, browser)
	wantStatus(t, w, 204, "")
	grant := w.Result().Cookies()
	w = reservationRequest(h, "POST", "/api/bookings", bookBody(id, "near", "near", goodContact, ""), grant...)
	wantStatus(t, w, 201, "")
	booking := decodeBookingResp(t, w)
	proof := w.Result().Cookies()[0]
	path := "/api/bookings/" + booking.BookingID + "/open"
	wantStatus(t, reservationRequest(h, "POST", path, "{}", proof), 401, "verification_required")
	wantStatus(t, reservationRequest(h, "POST", path, "{}", grant...), 401, "verification_required")
	cookies := append(grant, proof)
	// The original 30-minute grant expired before a customer could still return from Checkout.
	clock = clock.Add(2 * time.Hour)
	missingTokenSMS := sms.NewService(state, missingReceiptManageTokenStore{e.bookings}, fake, func() time.Time { return clock })
	missingTokenRouter := NewRouter(RouterDeps{
		Config:         e.cfg,
		Places:         e.places,
		Routes:         e.routes,
		Stock:          e.stock,
		Payments:       payments.NewDevFake(),
		Bookings:       e.bookings,
		SMS:            missingTokenSMS,
		PrivateFakeSMS: true,
	})
	wantStatus(t, reservationRequest(missingTokenRouter, "POST", path, "{}", cookies...), 401, "verification_required")

	const requests = 8
	responses := make(chan *httptest.ResponseRecorder, requests)
	for range requests {
		go func() { responses <- reservationRequest(h, "POST", path, "{}", cookies...) }()
	}
	w = nil
	for range requests {
		res := <-responses
		if res.Code != http.StatusOK {
			wantStatus(t, res, http.StatusUnauthorized, "verification_required")
			continue
		}
		if w != nil {
			t.Fatal("one checkout grant created multiple booking sessions")
		}
		w = res
	}
	if w == nil {
		t.Fatal("no checkout grant was redeemed")
	}
	token, ok := decode(t, w)["token"].(string)
	if !ok || !bookings.ValidManageToken(token) {
		t.Fatal("missing reservation token")
	}
	var session, returnSession *http.Cookie
	for _, c := range w.Result().Cookies() {
		switch c.Name {
		case reservationSessionCookie:
			session = c
		case depositReturnCookie:
			returnSession = c
		}
	}
	if session == nil || !session.HttpOnly || session.Path != reservationPath(token) {
		t.Fatal("missing scoped session")
	}
	wantStatus(t, reservationRequest(h, "GET", "/api/manage/"+token, "", session), 200, "")
	wantStatus(t, reservationRequest(h, "POST", path, "{}", cookies...), 401, "verification_required")
	if returnSession == nil || returnSession.Value != session.Value || returnSession.Path != checkoutReturnPath(booking.BookingID) ||
		!returnSession.HttpOnly || !returnSession.Secure || returnSession.SameSite != http.SameSiteStrictMode {
		t.Fatal("handoff did not set a private receipt session")
	}
	wantStatus(t, reservationRequest(h, "GET", checkoutReturnPath(booking.BookingID), "", returnSession), 200, "")
	reopened := reservationRequest(h, "POST", path, "{}", returnSession)
	wantStatus(t, reopened, 200, "")
	if decode(t, reopened)["token"] != token || len(reopened.Result().Cookies()) != 0 {
		t.Fatal("receipt reload did not reuse the session without renewing it")
	}
	otherID := strings.Repeat("a", 32)
	wantStatus(t, reservationRequest(h, "POST", checkoutReturnPath(otherID)+"/open", "{}", returnSession), 401, "verification_required")
	clock = clock.Add(sms.SessionTTL)
	wantStatus(t, reservationRequest(h, "POST", path, "{}", returnSession), 401, "verification_required")
}
