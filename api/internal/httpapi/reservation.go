package httpapi

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/luke-king-0/ReadyBorrow/api/internal/bookings"
	"github.com/luke-king-0/ReadyBorrow/api/internal/config"
	"github.com/luke-king-0/ReadyBorrow/api/internal/reqlog"
	"github.com/luke-king-0/ReadyBorrow/api/internal/sms"
)

const (
	reservationBrowserCookie = "rb_reservation_browser"
	reservationSessionCookie = "rb_reservation_session"
	reservationTimeout       = 8 * time.Second
)

type reservationKey struct{}

func reservationRoutes(r chi.Router, cfg config.Config, svc *sms.Service) {
	h := reservationAPI{cfg: cfg, sms: svc}
	r.With(h.noStore).Post("/reservations/lookup", h.lookup)
	r.With(h.noStore).Post("/manage/{token}/send-code", h.send)
	r.With(h.noStore).Post("/manage/{token}/verify-code", h.verify)
	r.With(h.noStore).Post("/manage/{token}/logout", h.logout)
}

type reservationAPI struct {
	cfg config.Config
	sms *sms.Service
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

func (h reservationAPI) lookup(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Phone string `json:"phone"`
	}
	if !decodeJSON(w, r, 256, &in) {
		return
	}
	if h.sms == nil || h.cfg.PublicBaseURL == "" {
		reservationError(w, http.StatusServiceUnavailable, "sms_unavailable")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), reservationTimeout)
	defer cancel()
	err := h.sms.Lookup(ctx, in.Phone, h.cfg.PublicBaseURL, clientIP(r))
	if errors.Is(err, sms.ErrInvalidPhone) {
		reservationError(w, http.StatusBadRequest, "invalid_phone")
		return
	}
	// Existing, absent, opted-out, throttled and failed deliveries look alike to anyone at the keyboard.
	if err != nil && !errors.Is(err, sms.ErrTooManyAttempts) {
		logWarnKind(ctx, "reservation lookup could not send", err)
	}
	writeJSON(w, http.StatusAccepted, map[string]bool{"accepted": true})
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
	ctx, cancel := context.WithTimeout(r.Context(), reservationTimeout)
	defer cancel()
	out, err := h.sms.SendCode(ctx, sms.SendCodeInput{
		Token: token, Phone: in.Phone, BrowserSecret: reservationCookie(r, reservationBrowserCookie), ClientIP: clientIP(r),
	})
	if errors.Is(err, sms.ErrUnavailable) && out.ChallengeID != "" {
		// A provider failure is not a signal that a reservation matched.
		logWarnKind(ctx, "reservation code could not send", err)
		err = nil
	}
	var cooldown *sms.CooldownError
	switch {
	case errors.Is(err, sms.ErrInvalidPhone):
		reservationError(w, http.StatusBadRequest, "invalid_phone")
	case errors.As(err, &cooldown):
		w.Header().Set("Retry-After", strconv.Itoa(cooldown.RetryAfterSeconds()))
		reservationError(w, http.StatusTooManyRequests, "resend_too_soon")
	case errors.Is(err, sms.ErrTooManyAttempts):
		w.Header().Set("Retry-After", strconv.Itoa(int(sms.RateWindow/time.Second)))
		reservationError(w, http.StatusTooManyRequests, "too_many_attempts")
	case err != nil:
		logWarnKind(ctx, "reservation code request failed", err)
		reservationError(w, http.StatusServiceUnavailable, "sms_unavailable")
	default:
		if bookings.ValidManageToken(token) {
			h.setCookie(w, token, reservationBrowserCookie, out.BrowserSecret, int(sms.ChallengeTTL/time.Second))
		}
		writeJSON(w, http.StatusAccepted, map[string]any{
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
	ctx, cancel := context.WithTimeout(r.Context(), reservationTimeout)
	defer cancel()
	result, err := h.sms.VerifyCode(ctx, sms.VerifyCodeInput{
		Token: token, Phone: in.Phone, Code: in.Code, ChallengeID: in.ChallengeID,
		BrowserSecret: reservationCookie(r, reservationBrowserCookie), ClientIP: clientIP(r),
	})
	switch {
	case errors.Is(err, sms.ErrInvalidCode), errors.Is(err, sms.ErrInvalidPhone):
		reservationError(w, http.StatusUnauthorized, "invalid_code")
	case errors.Is(err, sms.ErrTooManyAttempts):
		reservationError(w, http.StatusTooManyRequests, "too_many_attempts")
	case err != nil:
		logWarnKind(ctx, "reservation verification failed", err)
		reservationError(w, http.StatusServiceUnavailable, "sms_unavailable")
	default:
		h.setCookie(w, token, reservationSessionCookie, result.SessionID, int(sms.SessionTTL/time.Second))
		w.WriteHeader(http.StatusNoContent)
	}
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
		h.setCookie(w, token, reservationSessionCookie, "", -1)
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

func (h reservationAPI) setCookie(w http.ResponseWriter, token, name, value string, maxAge int) {
	http.SetCookie(w, &http.Cookie{ // #nosec G124 -- only the local HTTP server makes the cookie non-Secure.
		Name: name, Value: value, Path: "/api/manage/" + token, MaxAge: maxAge,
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
