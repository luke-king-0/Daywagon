package httpapi

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/luke-king-0/Daywagon/api/internal/bookings"
	"github.com/luke-king-0/Daywagon/api/internal/config"
	"github.com/luke-king-0/Daywagon/api/internal/reqlog"
	"github.com/luke-king-0/Daywagon/api/internal/sms"
	"github.com/luke-king-0/Daywagon/api/internal/stock"
)

const (
	reservationBrowserCookie = "rb_reservation_browser"
	reservationSessionCookie = "rb_reservation_session"
	directorySessionCookie   = "rb_reservation_directory"
	directoryCookiePath      = "/api/reservations"
	reservationTimeout       = 8 * time.Second
	checkoutBrowserCookie    = "rb_checkout_browser"
	checkoutGrantCookie      = "rb_checkout_phone"
	checkoutGrantPath        = "/api/bookings"
)

type reservationKey struct{}

func reservationRoutes(r chi.Router, cfg config.Config, svc *sms.Service, simulated bool) {
	h := reservationAPI{cfg: cfg, sms: svc, simulated: simulated}
	r.With(h.noStore).Post("/reservations/send-code", h.send)
	r.With(h.noStore).Post("/reservations/verify-code", h.verify)
	r.With(h.noStore).Get("/reservations/results", h.directory)
	r.With(h.noStore).Post("/reservations/open", h.open)
	r.With(h.noStore).Post("/reservations/logout", h.directoryLogout)
	r.With(h.noStore).Post("/manage/{token}/send-code", h.send)
	r.With(h.noStore).Post("/manage/{token}/verify-code", h.verify)
	r.With(h.noStore).Post("/manage/{token}/logout", h.logout)
}

func checkoutPhoneRoutes(r chi.Router, h reservationAPI) {
	r.With(h.noStore).Post("/bookings/{id}/open", h.openReceipt)
	r.With(h.noStore).Post("/bookings/holds/{holdID}/send-code", h.send)
	r.With(h.noStore).Post("/bookings/holds/{holdID}/verify-code", h.verify)
}

type reservationAPI struct {
	simulated bool
	cfg       config.Config
	sms       *sms.Service
	holds     stock.Store
}

func (h reservationAPI) noStore(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if r.Method != http.MethodGet {
			site := r.Header.Get("Sec-Fetch-Site")
			origin := r.Header.Get("Origin")
			if (site != "" && site != "same-origin" && site != "none") ||
				(origin != "" && h.cfg.PublicBaseURL != "" && origin != h.cfg.PublicBaseURL) {
				reservationError(w, http.StatusForbidden, "cross_origin")
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

func reservationError(w http.ResponseWriter, status int, code string) {
	writeJSON(w, status, map[string]string{"error": code})
}

func (h reservationAPI) send(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Phone string `json:"phone"`
	}
	if !decodeJSON(w, r, 256, &in) {
		return
	}
	if h.sms == nil {
		reservationError(w, http.StatusServiceUnavailable, "sms_unavailable")
		return
	}
	token := chi.URLParam(r, "token")
	holdID := chi.URLParam(r, "holdID")
	ctx, cancel := context.WithTimeout(r.Context(), reservationTimeout)
	defer cancel()
	input := sms.SendCodeInput{Token: token, Phone: in.Phone, ClientIP: clientIP(r)}
	var out sms.SendCodeResult
	var err error
	if holdID != "" {
		input.BrowserSecret = reservationCookie(r, checkoutBrowserCookie)
		out, err = h.sms.SendCheckoutCode(ctx, h.holds, holdID, input)
	} else {
		input.BrowserSecret = reservationCookie(r, reservationBrowserCookie)
		out, err = h.sms.SendCode(ctx, input)
	}
	if holdID == "" && errors.Is(err, sms.ErrUnavailable) && out.ChallengeID != "" {
		// A provider failure is not a signal that a reservation matched.
		logWarnKind(ctx, "reservation code could not send", err)
		err = nil
	}
	var cooldown *sms.CooldownError
	switch {
	case errors.Is(err, sms.ErrInvalidPhone):
		reservationError(w, http.StatusBadRequest, "invalid_phone")
	case errors.Is(err, sms.ErrHoldExpired):
		reservationError(w, http.StatusConflict, "hold_expired")
	case errors.As(err, &cooldown):
		w.Header().Set("Retry-After", strconv.Itoa(cooldown.RetryAfterSeconds()))
		reservationError(w, http.StatusTooManyRequests, "resend_too_soon")
	case errors.Is(err, sms.ErrTooManyAttempts):
		w.Header().Set("Retry-After", strconv.Itoa(int(sms.RateWindow/time.Second)))
		reservationError(w, http.StatusTooManyRequests, "too_many_attempts")
	case err != nil:
		logWarnKind(ctx, "verification code request failed", err)
		reservationError(w, http.StatusServiceUnavailable, "sms_unavailable")
	default:
		if holdID != "" {
			h.setCookie(w, checkoutGrantPath, checkoutBrowserCookie, out.BrowserSecret, int(sms.CheckoutGrantTTL/time.Second))
		} else if token == "" || bookings.ValidManageToken(token) {
			h.setCookie(w, reservationPath(token), reservationBrowserCookie, out.BrowserSecret, int(sms.ChallengeTTL/time.Second))
		}
		writeJSON(w, http.StatusAccepted, map[string]any{
			"simulated":   h.simulated,
			"challengeId": out.ChallengeID, "expiresIn": int(out.ExpiresIn / time.Second), "resendAfter": int(out.ResendAfter / time.Second),
		})
	}
}

func (h reservationAPI) verify(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Phone       string `json:"phone"`
		Code        string `json:"code"`
		ChallengeID string `json:"challengeId"`
	}
	if !decodeJSON(w, r, 512, &in) {
		return
	}
	if h.sms == nil {
		reservationError(w, http.StatusServiceUnavailable, "sms_unavailable")
		return
	}
	token := chi.URLParam(r, "token")
	holdID := chi.URLParam(r, "holdID")
	ctx, cancel := context.WithTimeout(r.Context(), reservationTimeout)
	defer cancel()
	input := sms.VerifyCodeInput{
		Token: token, Phone: in.Phone, Code: in.Code, ChallengeID: in.ChallengeID, ClientIP: clientIP(r),
	}
	var result sms.VerifyResult
	var err error
	if holdID != "" {
		input.BrowserSecret = reservationCookie(r, checkoutBrowserCookie)
		result, err = h.sms.VerifyCheckoutCode(ctx, h.holds, holdID, input)
	} else {
		input.BrowserSecret = reservationCookie(r, reservationBrowserCookie)
		result, err = h.sms.VerifyCode(ctx, input)
	}
	switch {
	case errors.Is(err, sms.ErrCodeCheckUnavailable):
		logWarnKind(ctx, "verification code check unavailable", err)
		reservationError(w, http.StatusUnauthorized, "invalid_code")
	case errors.Is(err, sms.ErrHoldExpired):
		reservationError(w, http.StatusConflict, "hold_expired")
	case errors.Is(err, sms.ErrInvalidCode), errors.Is(err, sms.ErrInvalidPhone):
		reservationError(w, http.StatusUnauthorized, "invalid_code")
	case errors.Is(err, sms.ErrTooManyAttempts):
		reservationError(w, http.StatusTooManyRequests, "too_many_attempts")
	case err != nil:
		logWarnKind(ctx, "phone verification failed", err)
		reservationError(w, http.StatusServiceUnavailable, "sms_unavailable")
	default:
		if holdID != "" {
			maxAge := int(sms.CheckoutGrantTTL / time.Second)
			h.setCookie(w, checkoutGrantPath, checkoutBrowserCookie, input.BrowserSecret, maxAge)
			h.setCookie(w, checkoutGrantPath, checkoutGrantCookie, result.SessionID, maxAge)
		} else if token == "" {
			h.setCookie(w, directoryCookiePath, directorySessionCookie, result.SessionID, int(sms.DirectoryTTL/time.Second))
		} else {
			h.setCookie(w, reservationPath(token), reservationSessionCookie, result.SessionID, int(sms.SessionTTL/time.Second))
		}
		w.WriteHeader(http.StatusNoContent)
	}
}

func (h reservationAPI) directory(w http.ResponseWriter, r *http.Request) {
	if h.sms == nil {
		reservationError(w, http.StatusServiceUnavailable, "sms_unavailable")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), reservationTimeout)
	defer cancel()
	rows, err := h.sms.Directory(ctx, reservationCookie(r, directorySessionCookie))
	if writeDirectoryError(ctx, w, err) {
		return
	}
	writeJSON(w, http.StatusOK, rows)
}

func (h reservationAPI) openReceipt(w http.ResponseWriter, r *http.Request) {
	var empty struct{}
	if !decodeJSON(w, r, 32, &empty) {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), reservationTimeout)
	defer cancel()
	id := chi.URLParam(r, "id")
	if proof := reservationCookie(r, depositReturnCookie); proof != "" {
		token, err := h.sms.OpenReceiptSession(ctx, id, proof)
		if err == nil {
			writeJSON(w, http.StatusOK, map[string]string{"token": token})
			return
		}
		if !errors.Is(err, sms.ErrUnauthorized) && writeDirectoryError(ctx, w, err) {
			return
		}
	}
	token, session, err := h.sms.OpenReceipt(ctx, id, reservationCookie(r, checkoutReturnCookie), reservationCookie(r, checkoutGrantCookie), reservationCookie(r, checkoutBrowserCookie))
	if writeDirectoryError(ctx, w, err) {
		return
	}
	h.setCookie(w, checkoutGrantPath, checkoutGrantCookie, "", -1)
	maxAge := int(sms.SessionTTL / time.Second)
	h.setCookie(w, reservationPath(token), reservationSessionCookie, session.SessionID, maxAge)
	h.setCookie(w, checkoutReturnPath(id), depositReturnCookie, session.SessionID, maxAge)
	writeJSON(w, http.StatusOK, map[string]string{"token": token})
}

func (h reservationAPI) open(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Token string `json:"token"`
	}
	if !decodeJSON(w, r, 256, &in) {
		return
	}
	if h.sms == nil {
		reservationError(w, http.StatusServiceUnavailable, "sms_unavailable")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), reservationTimeout)
	defer cancel()
	result, err := h.sms.OpenFromDirectory(ctx, reservationCookie(r, directorySessionCookie), in.Token)
	if writeDirectoryError(ctx, w, err) {
		return
	}
	h.setCookie(w, reservationPath(in.Token), reservationSessionCookie, result.SessionID, int(sms.SessionTTL/time.Second))
	w.WriteHeader(http.StatusNoContent)
}

func (h reservationAPI) directoryLogout(w http.ResponseWriter, r *http.Request) {
	var empty struct{}
	if !decodeJSON(w, r, 32, &empty) {
		return
	}
	if h.sms != nil {
		ctx, cancel := context.WithTimeout(r.Context(), lookupTimeout)
		defer cancel()
		if err := h.sms.LogoutDirectory(ctx, reservationCookie(r, directorySessionCookie)); err != nil {
			writeDirectoryError(ctx, w, err)
			return
		}
	}
	h.setCookie(w, directoryCookiePath, directorySessionCookie, "", -1)
	w.WriteHeader(http.StatusNoContent)
}

func writeDirectoryError(ctx context.Context, w http.ResponseWriter, err error) bool {
	switch {
	case err == nil:
		return false
	case errors.Is(err, sms.ErrUnauthorized):
		reservationError(w, http.StatusUnauthorized, "verification_required")
	default:
		logWarnKind(ctx, "reservation directory unavailable", err)
		reservationError(w, http.StatusServiceUnavailable, "booking_unavailable")
	}
	return true
}

func (h reservationAPI) logout(w http.ResponseWriter, r *http.Request) {
	token := chi.URLParam(r, "token")
	if h.sms != nil && bookings.ValidManageToken(token) {
		// Revoke only after proving this cookie belongs to the path (rather than another reservation).
		ctx, cancel := context.WithTimeout(r.Context(), lookupTimeout)
		defer cancel()
		id := reservationCookie(r, reservationSessionCookie)
		_, err := h.sms.VerifySession(ctx, id, token)
		if err == nil {
			err = h.sms.Logout(ctx, id)
		}
		if err != nil && !errors.Is(err, sms.ErrUnauthorized) && !errors.Is(err, sms.ErrNotFound) {
			reservationError(w, http.StatusServiceUnavailable, "sms_unavailable")
			return
		}
		h.setCookie(w, reservationPath(token), reservationSessionCookie, "", -1)
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h reservationAPI) requireSession(next http.Handler) http.Handler {
	return h.noStore(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := reservationCookie(r, reservationSessionCookie)
		if h.sms == nil || id == "" {
			reservationError(w, http.StatusUnauthorized, "verification_required")
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), lookupTimeout)
		b, err := h.sms.VerifySession(ctx, id, chi.URLParam(r, "token"))
		cancel()
		if errors.Is(err, sms.ErrUnauthorized) || errors.Is(err, sms.ErrNotFound) {
			reservationError(w, http.StatusUnauthorized, "verification_required")
			return
		}
		if err != nil {
			logWarnKind(r.Context(), "reservation session check failed", err)
			reservationError(w, http.StatusServiceUnavailable, "booking_unavailable")
			return
		}
		reqlog.SetBookingID(r.Context(), b.ID)
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), reservationKey{}, b)))
	}))
}

func reservationPath(token string) string {
	if token == "" {
		return directoryCookiePath
	}
	return "/api/manage/" + token
}

func (h reservationAPI) setCookie(w http.ResponseWriter, path, name, value string, maxAge int) {
	http.SetCookie(w, &http.Cookie{ // #nosec G124 -- only the local HTTP server makes the cookie non-Secure.
		Name: name, Value: value, Path: path, MaxAge: maxAge,
		HttpOnly: true, Secure: h.cfg.Stage != "local", SameSite: http.SameSiteStrictMode,
	})
}

func reservationCookie(r *http.Request, name string) string {
	c, err := r.Cookie(name)
	if err != nil {
		return ""
	}
	return c.Value
}

func adminSMSOutbox(svc *sms.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), lookupTimeout)
		defer cancel()
		rows, err := svc.DevOutbox(ctx, 30)
		if err != nil {
			logWarnKind(ctx, "dev sms outbox unavailable", err)
			reservationError(w, http.StatusServiceUnavailable, "sms_unavailable")
			return
		}
		writeJSON(w, http.StatusOK, rows)
	}
}
