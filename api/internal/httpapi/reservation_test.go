package httpapi

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/luke-king-0/Daywagon/api/internal/bookings"
	"github.com/luke-king-0/Daywagon/api/internal/config"
	"github.com/luke-king-0/Daywagon/api/internal/payments"
	"github.com/luke-king-0/Daywagon/api/internal/sms"
)

var textCode = regexp.MustCompile(`\b[0-9]{6}\b`)

func reservationRequest(h http.Handler, method, path, body string, cookies ...*http.Cookie) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.Header.Set(viewerIPHeader, "203.0.113.2")
	if body != "" {
		r.Header.Set("Content-Type", "application/json")
	}
	for _, c := range cookies {
		r.AddCookie(c)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func TestReservationLinkRequiresSeparateSMSForReadsAndAllActions(t *testing.T) {
	e := newManageEnv(t)
	id := e.seed(bookings.StatusConfirmed, 14, nil)
	other := e.seed(bookings.StatusConfirmed, 15, nil)
	token, otherToken := e.token(id), e.token(other)
	path, otherPath := "/api/manage/"+token, "/api/manage/"+otherToken
	clock := time.Now()
	fake := sms.NewFake()
	svc := sms.NewService(sms.NewMemory(), e.store, fake, func() time.Time { return clock })
	h := NewRouter(config.Config{Stage: "dev", PublicBaseURL: "https://rent.example.test"},
		nil, nil, nil, nil, newMem(), payments.NewDevFake(), e.store, nil, nil, nil, WithReservationSMS(svc, true))

	// A forwarded or saved link contains a booking id, but neither it nor the original token authorizes anything.
	for _, route := range []struct{ method, suffix string }{
		{"GET", ""}, {"GET", "/availability"}, {"POST", "/reschedule"}, {"POST", "/cancel"}, {"POST", "/pay-balance"}, {"POST", "/pay-balance/fake"},
	} {
		w := reservationRequest(h, route.method, path+route.suffix, `{}`)
		wantStatus(t, w, http.StatusUnauthorized, "verification_required")
		if w.Header().Get("Cache-Control") != "no-store" || strings.Contains(w.Body.String(), "Main St") {
			t.Fatalf("bad unauthenticated reply for %s: %v", route.suffix, w.Result())
		}
	}
	wantStatus(t, reservationRequest(h, "GET", "/api/bookings/"+id, ""), http.StatusUnauthorized, "verification_required")
	if len(fake.Sent()) != 0 {
		t.Fatal("opening a link sent a text")
	}

	phone := `{"phone":"5135550100"}`
	w := reservationRequest(h, "POST", path+"/send-code", phone)
	wantStatus(t, w, http.StatusAccepted, "")
	c := w.Result().Cookies()
	if len(c) != 1 || c[0].Name != reservationBrowserCookie || !c[0].HttpOnly ||
		!c[0].Secure || c[0].SameSite != http.SameSiteStrictMode || c[0].Path != path {
		t.Fatalf("browser cookie attributes: %v", c)
	}
	msg, ok := fake.Last()
	challenge, _ := decode(t, w)["challengeId"].(string)
	code := textCode.FindString(msg.Body)
	if !ok || msg.To != "+15135550100" || challenge == "" || code == "" || strings.Contains(w.Body.String(), c[0].Value) {
		t.Fatal("send did not isolate the SMS code and browser secret")
	}
	verify := fmt.Sprintf(`{"phone":"5135550100","challengeId":%q,"code":%q}`, challenge, code)
	wantStatus(t, reservationRequest(h, "POST", path+"/verify-code", verify), http.StatusUnauthorized, "invalid_code")
	wantStatus(t, reservationRequest(h, "POST", otherPath+"/verify-code", verify, c[0]), http.StatusUnauthorized, "invalid_code")

	good := reservationRequest(h, "POST", path+"/verify-code", verify, c[0])
	wantStatus(t, good, http.StatusNoContent, "")
	session := good.Result().Cookies()
	if len(session) != 1 || session[0].Name != reservationSessionCookie || !session[0].HttpOnly || !session[0].Secure || session[0].Path != path {
		t.Fatalf("session cookie attributes: %v", session)
	}
	wantStatus(t, reservationRequest(h, "GET", path, "", session...), http.StatusOK, "")
	wantStatus(t, reservationRequest(h, "POST", path+"/verify-code", verify, c[0]), http.StatusUnauthorized, "invalid_code")
	wantStatus(t, reservationRequest(h, "GET", otherPath, "", session...), http.StatusUnauthorized, "verification_required")
	wantStatus(t, reservationRequest(h, "POST", otherPath+"/pay-balance", `{}`, session...), http.StatusUnauthorized, "verification_required")
	wantStatus(t, reservationRequest(h, "GET", path, ""), http.StatusUnauthorized, "verification_required")

	r := httptest.NewRequest("POST", path+"/cancel", strings.NewReader(`{"confirm":true}`))
	r.Header.Set("Sec-Fetch-Site", "same-site")
	r.AddCookie(session[0])
	foreign := httptest.NewRecorder()
	h.ServeHTTP(foreign, r)
	wantStatus(t, foreign, http.StatusForbidden, "cross_origin")

	clock = clock.Add(sms.SessionTTL)
	wantStatus(t, reservationRequest(h, "GET", path, "", session...), http.StatusUnauthorized, "verification_required")
}

func TestReservationDirectoryDoesNotConfirmMatchAndOutboxIsPrivate(t *testing.T) {
	e := newDayEnv(t)
	e2 := newManageEnv(t)
	id := e2.seed(bookings.StatusConfirmed, 14, nil)
	other := e2.seed(bookings.StatusConfirmed, 15, func(b *bookings.Booking) { b.Contact.Phone = "5135550190" })
	state := sms.NewMemory()
	s := sms.NewService(state, e2.store, sms.NewDevOTP(state, nil), nil)
	makeRouter := func(stage string) http.Handler {
		return NewRouter(config.Config{Stage: stage, PublicBaseURL: "https://rent.example.test"}, nil, nil, nil, nil,
			nil, nil, e2.store, nil, nil, nil, WithAdmin(e.svc), WithReservationSMS(s, true))
	}
	h := makeRouter("dev")
	const path = "/api/reservations"
	const phone = `{"phone":"5135550100"}`
	wantStatus(t, reservationRequest(h, "GET", path+"/results", ""), http.StatusUnauthorized, "verification_required")
	matched := reservationRequest(h, "POST", path+"/send-code", phone)
	unknown := reservationRequest(h, "POST", path+"/send-code", `{"phone":"5135550199"}`)
	wantStatus(t, matched, http.StatusAccepted, "")
	wantStatus(t, unknown, http.StatusAccepted, "")
	known, decoy := decode(t, matched), decode(t, unknown)
	if known["simulated"] != true || decoy["simulated"] != true || len(known) != len(decoy) || known["expiresIn"] != decoy["expiresIn"] || known["resendAfter"] != decoy["resendAfter"] ||
		len(known["challengeId"].(string)) != len(decoy["challengeId"].(string)) {
		t.Fatal("lookup exposed whether a number matched")
	}
	rows, err := s.DevOutbox(t.Context(), 30)
	if err != nil || len(rows) != 1 || strings.Contains(rows[0].Body, e2.token(id)) || textCode.FindString(rows[0].Body) == "" {
		t.Fatal("expected just one private code, not a texted booking link")
	}
	filled := fmt.Sprintf(`{"phone":"5135550100","challengeId":%q,"code":%q}`, known["challengeId"], textCode.FindString(rows[0].Body))
	browser := matched.Result().Cookies()
	wantStatus(t, reservationRequest(h, "POST", path+"/verify-code", filled), http.StatusUnauthorized, "invalid_code")
	verified := reservationRequest(h, "POST", path+"/verify-code", filled, browser...)
	wantStatus(t, verified, http.StatusNoContent, "")
	grant := verified.Result().Cookies()
	if len(grant) != 1 || grant[0].Name != directorySessionCookie || grant[0].Path != path || !grant[0].HttpOnly || !grant[0].Secure {
		t.Fatal("directory cookie was not isolated")
	}
	list := reservationRequest(h, "GET", path+"/results", "", grant...)
	wantStatus(t, list, http.StatusOK, "")
	if !strings.Contains(list.Body.String(), e2.token(id)) || strings.Contains(list.Body.String(), e2.token(other)) {
		t.Fatal("directory results were not scoped to the verified phone")
	}
	wantStatus(t, reservationRequest(h, "POST", path+"/open", fmt.Sprintf(`{"token":%q}`, e2.token(other)), grant...), http.StatusUnauthorized, "verification_required")
	wantStatus(t, reservationRequest(h, "GET", "/api/manage/"+e2.token(id), "", grant...), http.StatusUnauthorized, "verification_required")
	tokenBody := fmt.Sprintf(`{"token":%q}`, e2.token(id))
	opened := reservationRequest(h, "POST", path+"/open", tokenBody, grant...)
	wantStatus(t, opened, http.StatusNoContent, "")
	wantStatus(t, reservationRequest(h, "GET", "/api/manage/"+e2.token(id), "", opened.Result().Cookies()...), http.StatusOK, "")
	wantStatus(t, reservationRequest(h, "POST", path+"/open", tokenBody, grant...), http.StatusUnauthorized, "verification_required")
	outbox := "/api/admin/dev/sms-outbox"
	wantStatus(t, reservationRequest(h, "GET", outbox, ""), http.StatusUnauthorized, "")
	wantStatus(t, reservationRequest(makeRouter("prod"), "GET", outbox, ""), http.StatusNotFound, "")
}

func TestCheckoutReceiptRequiresItsOwnSecretAndNeverReturnsDepositLink(t *testing.T) {
	e := newManageEnv(t)
	id := e.seed(bookings.StatusAwaitingPayment, 14, nil)
	path := "/api/bookings/" + id
	h := NewRouter(config.Config{}, nil, nil, nil, nil, nil, nil, e.store, nil, nil, nil)
	w := reservationRequest(h, "GET", path, "")
	wantStatus(t, w, http.StatusUnauthorized, "verification_required")
	r := httptest.NewRequest("GET", path, nil)
	r.Header.Set("X-RB-Checkout-Return", strings.Repeat("e", 64))
	w = httptest.NewRecorder()
	h.ServeHTTP(w, r)
	wantStatus(t, w, http.StatusUnauthorized, "verification_required")
	addFixtureReceipt(r, e.store)
	w = httptest.NewRecorder()
	h.ServeHTTP(w, r)
	wantStatus(t, w, http.StatusOK, "")
	if got := decode(t, w); got["status"] != bookings.StatusAwaitingPayment || got["payLink"] != nil {
		t.Fatalf("receipt fields: %v", got)
	}
}

type unavailableCheck struct {
	sms.OTPProvider
}

func (unavailableCheck) Check(context.Context, string, string, string) (bool, error) {
	return false, sms.ErrUnavailable
}

func TestReservationVerificationDoesNotRevealMatchBeforeValidCode(t *testing.T) {
	e := newManageEnv(t)
	e.seed(bookings.StatusConfirmed, 14, nil)
	for _, tc := range []struct {
		name     string
		provider func(sms.OTPProvider) sms.OTPProvider
	}{
		{"wrong attempts and exhaustion", func(p sms.OTPProvider) sms.OTPProvider { return p }},
		{"provider validation failure", func(p sms.OTPProvider) sms.OTPProvider { return unavailableCheck{p} }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake := sms.NewFake()
			svc := sms.NewService(sms.NewMemory(), e.store, tc.provider(fake), nil)
			h := NewRouter(config.Config{Stage: "dev"}, nil, nil, nil, nil, nil, nil, e.store, nil, nil, nil, WithReservationSMS(svc, false))
			path := "/api/reservations"
			phoneA, phoneB := "5135550100", "5135550199"
			request := func(phone string) *httptest.ResponseRecorder {
				w := reservationRequest(h, "POST", path+"/send-code", fmt.Sprintf(`{"phone":%q}`, phone))
				wantStatus(t, w, http.StatusAccepted, "")
				return w
			}
			matched, unmatched := request(phoneA), request(phoneB)
			msg, ok := fake.Last()
			if !ok || len(fake.Sent()) != 1 {
				t.Fatal("expected only the matched phone to receive a fake code")
			}
			wrong := "000000"
			if textCode.FindString(msg.Body) == wrong {
				wrong = "111111"
			}
			verify := func(phone string, send *httptest.ResponseRecorder) *httptest.ResponseRecorder {
				id := decode(t, send)["challengeId"]
				body := fmt.Sprintf(`{"phone":%q,"challengeId":%q,"code":%q}`, phone, id, wrong)
				return reservationRequest(h, "POST", path+"/verify-code", body, send.Result().Cookies()...)
			}
			for range sms.MaxGuessesPerChallenge {
				a, b := verify(phoneA, matched), verify(phoneB, unmatched)
				wantStatus(t, a, http.StatusUnauthorized, "invalid_code")
				wantStatus(t, b, http.StatusUnauthorized, "invalid_code")
				if a.Body.String() != b.Body.String() || len(a.Result().Cookies()) > 0 || len(b.Result().Cookies()) > 0 {
					t.Fatal("verification leaked whether the phone matched")
				}
			}
		})
	}
}

func TestUnboundReservationChecksDoNotSpendCustomerBudget(t *testing.T) {
	e := newManageEnv(t)
	id := e.seed(bookings.StatusConfirmed, 14, nil)
	fake := sms.NewFake()
	svc := sms.NewService(sms.NewMemory(), e.store, fake, nil)
	h := NewRouter(config.Config{Stage: "dev"}, nil, nil, nil, nil, nil, nil, e.store, nil, nil, nil, WithReservationSMS(svc, false))
	path := "/api/manage/" + e.token(id)
	sent := reservationRequest(h, "POST", path+"/send-code", `{"phone":"5135550100"}`)
	wantStatus(t, sent, http.StatusAccepted, "")
	msg, _ := fake.Last()
	body := fmt.Sprintf(`{"phone":"5135550100","challengeId":%q,"code":%q}`, decode(t, sent)["challengeId"], textCode.FindString(msg.Body))
	for i := range sms.MaxVerifyFailuresPerScope + 1 {
		r := httptest.NewRequest("POST", path+"/verify-code", strings.NewReader(body))
		r.Header.Set(viewerIPHeader, "203.0.113.3")
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if i < sms.MaxVerifyFailuresPerScope {
			wantStatus(t, w, http.StatusUnauthorized, "invalid_code")
		} else {
			wantStatus(t, w, http.StatusTooManyRequests, "too_many_attempts")
		}
	}
	wantStatus(t, reservationRequest(h, "POST", path+"/verify-code", body, sent.Result().Cookies()...), http.StatusNoContent, "")
}

func TestApprovedDepositCheckoutReturnsOnlyToVerifiedBrowser(t *testing.T) {
	e := newMoneyEnv(t, true)
	id, _ := e.seedReview(t, false)
	wantStatus(t, e.act(id, "approve", nil), http.StatusOK, "")
	otherID, _ := e.seedOps(t, moneyDrop().AddDays(30), moneyPick().AddDays(30), bookings.StatusPendingReview)
	token, _, err := e.store.ManageToken(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	fake := sms.NewFake()
	clock := time.Now()
	svc := sms.NewService(sms.NewMemory(), e.store, fake, func() time.Time { return clock })
	h := NewRouter(config.Config{Stage: "dev"}, nil, nil, nil, nil, nil, nil, e.store, nil, nil, nil, WithReservationSMS(svc, false))
	manageAPI := "/api/manage/" + token
	sent := reservationRequest(h, "POST", manageAPI+"/send-code", fmt.Sprintf(`{"phone":%q}`, e.booking(t, id).Contact.Phone))
	wantStatus(t, sent, http.StatusAccepted, "")
	msg, _ := fake.Last()
	verified := reservationRequest(h, "POST", manageAPI+"/verify-code", fmt.Sprintf(`{"phone":%q,"challengeId":%q,"code":%q}`,
		e.booking(t, id).Contact.Phone, decode(t, sent)["challengeId"], textCode.FindString(msg.Body)), sent.Result().Cookies()...)
	wantStatus(t, verified, http.StatusNoContent, "")
	portal := reservationRequest(h, "GET", manageAPI, "", verified.Result().Cookies()...)
	wantStatus(t, portal, http.StatusOK, "")
	if decode(t, portal)["depositPayLink"] != e.booking(t, id).CheckoutURL {
		t.Fatal("verified portal does not show the approved deposit link")
	}
	rc := portal.Result().Cookies()
	if len(rc) != 1 || rc[0].Name != depositReturnCookie || rc[0].Path != checkoutReturnPath(id) ||
		!rc[0].HttpOnly || !rc[0].Secure || rc[0].SameSite != http.SameSiteStrictMode {
		t.Fatal("approved Checkout return did not get a booking-scoped cookie")
	}

	in := e.pay.Inputs()[0]
	for _, tc := range []struct{ outcome, returnURL, bookingStatus string }{
		{"cancel", in.CancelURL, bookings.StatusAwaitingPayment},
		{"success", in.SuccessURL, bookings.StatusConfirmed},
	} {
		t.Run(tc.outcome, func(t *testing.T) {
			if tc.outcome == "success" {
				if err := e.store.Apply(t.Context(), id, bookings.Transition{From: bookings.StatusAwaitingPayment, To: bookings.StatusConfirmed}); err != nil {
					t.Fatal(err)
				}
			}
			u, err := url.Parse(tc.returnURL)
			if err != nil || u.Fragment != "" || u.Query().Get("status") != tc.outcome || u.Query().Get("booking") != id {
				t.Fatal("Stripe return URL changed or contains a credential")
			}
			path := checkoutReturnPath(u.Query().Get("booking"))
			wantStatus(t, reservationRequest(h, "GET", path, ""), http.StatusUnauthorized, "verification_required")
			receipt := reservationRequest(h, "GET", path, "", rc...)
			wantStatus(t, receipt, http.StatusOK, "")
			if got := decode(t, receipt); got["status"] != tc.bookingStatus || got["managePath"] != nil || got["payLink"] != nil {
				t.Fatal("return did not restore this booking or exposed a raw payment link")
			}
		})
	}
	path := checkoutReturnPath(id)
	wantStatus(t, reservationRequest(h, "POST", path+"/open", "{}"), http.StatusUnauthorized, "verification_required")
	opened := reservationRequest(h, "POST", path+"/open", "{}", rc...)
	wantStatus(t, opened, http.StatusOK, "")
	if decode(t, opened)["token"] != token || len(opened.Result().Cookies()) != 0 {
		t.Fatal("approved deposit handoff did not reuse the session without renewing it")
	}
	otherPath := checkoutReturnPath(otherID)
	wantStatus(t, reservationRequest(h, "GET", otherPath, "", rc...), http.StatusUnauthorized, "verification_required")
	wantStatus(t, reservationRequest(h, "POST", otherPath+"/open", "{}", rc...), http.StatusUnauthorized, "verification_required")
	clock = clock.Add(sms.SessionTTL)
	wantStatus(t, reservationRequest(h, "GET", path, "", rc...), http.StatusUnauthorized, "verification_required")
	wantStatus(t, reservationRequest(h, "POST", path+"/open", "{}", rc...), http.StatusUnauthorized, "verification_required")
}
