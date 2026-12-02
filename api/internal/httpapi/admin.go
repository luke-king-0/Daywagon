package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"mime"
	"net/http"
	"net/netip"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/luke-king-0/Daywagon/api/internal/admin"
	"github.com/luke-king-0/Daywagon/api/internal/blocks"
	"github.com/luke-king-0/Daywagon/api/internal/bookings"
	"github.com/luke-king-0/Daywagon/api/internal/config"
	"github.com/luke-king-0/Daywagon/api/internal/notify"
	"github.com/luke-king-0/Daywagon/api/internal/payments"
	"github.com/luke-king-0/Daywagon/api/internal/sms"
	"github.com/luke-king-0/Daywagon/api/internal/stock"
)

const (
	adminCookie = "rb_admin"
	// viewerIPHeader is set by a viewer-request CloudFront Function on /api/* from event.viewer.ip (a bare IPv4 or
	// IPv6 address), always replacing a client-sent value. The origin guard means only CloudFront can reach the
	// Lambda, so the header can be trusted. Locally it is absent and per-IP limits are off.
	viewerIPHeader = "X-Rb-Viewer-Ip"
	adminTimeout   = 5 * time.Second
)

type challengeResponse struct {
	ChallengeID string `json:"challengeId"`
	Options     any    `json:"options"`
}

type tokenRequest struct {
	Token string `json:"token"`
}

type enrolFinishRequest struct {
	Token       string          `json:"token"`
	ChallengeID string          `json:"challengeId"`
	Credential  json.RawMessage `json:"credential"`
}

type loginFinishRequest struct {
	ChallengeID string          `json:"challengeId"`
	Credential  json.RawMessage `json:"credential"`
}

type recoveryRequest struct {
	Code string `json:"code"`
}

// adminRoutes mounts the admin API. With no service every route answers 503 admin_unavailable. Nothing here logs
// a token, code, credential id, session id or key: failures log their kind only.
func adminRoutes(svc *admin.Service, cfg config.Config, store bookings.Store, holdStore stock.Store, blk blocks.Store, pay payments.Checkout, notifier notify.Notifier, devSMS *sms.Service) func(chi.Router) {
	return func(r chi.Router) {
		r.Use(adminCommon(svc))
		r.Post("/enrol/begin", enrolBegin(svc))
		r.Post("/enrol/finish", enrolFinish(svc))
		r.Post("/login/begin", loginBegin(svc))
		r.Post("/login/finish", loginFinish(svc))
		r.Post("/login/recovery", loginRecovery(svc))
		r.Post("/logout", logout(svc))
		r.Group(func(r chi.Router) {
			r.Use(requireSession(svc))
			if devSMS != nil && (cfg.Stage == "local" || cfg.Stage == "dev") {
				r.Get("/dev/sms-outbox", adminSMSOutbox(devSMS))
			}
			r.Get("/me", me(svc))
			r.Post("/devices/invite", invite(svc))
			r.Post("/recovery-codes/regenerate", regenerateCodes(svc))
			r.Get("/devices", listDevices(svc))
			r.Delete("/devices/{id}", removeDevice(svc))
			r.Get("/week", adminWeek(cfg, store))
			r.Get("/day", adminDay(cfg, store))
			r.Get("/upcoming", adminUpcoming(cfg, store))
			r.Get("/handoff-reminders", adminHandoffReminders(store))
			r.Get("/bookings/{id}", adminBooking(cfg, store))
			r.Post("/bookings/{id}/delivered", adminDelivered(store, pay, notifier))
			r.Post("/bookings/{id}/collected", adminCollected(cfg, store, holdStore))
			r.Post("/bookings/{id}/decline", adminDecline(store, holdStore))
			r.Post("/bookings/{id}/approve", adminApprove(cfg, store, pay))
			r.Post("/bookings/{id}/cancel", adminCancel(store, holdStore, pay))
			r.Post("/bookings/{id}/refund", adminRefund(store, pay))
			r.Post("/bookings/{id}/refund-balance", adminBalanceRefund(store, pay))
			r.Post("/bookings/{id}/charge-balance", adminChargeBalance(store, pay, notifier))
			r.Post("/bookings/{id}/settle-balance", adminSettleBalance(store, pay))
			r.Post("/bookings/{id}/charges", adminAddCharge(store, pay))
			r.Get("/blocks", adminBlocksList(cfg, blk))
			r.Post("/blocks", adminBlockAdd(cfg, store, blk))
			r.Delete("/blocks/{date}", adminBlockDelete(blk))
		})
	}
}

// adminCommon sets no-store, answers 503 without a service, and refuses a state-changing request whose Origin is
// missing or not the site, or whose Content-Type is not application/json (layers behind SameSite=Strict). Browsers
// always send Origin on a POST or DELETE, so a request without one is a script, never the admin page.
func adminCommon(svc *admin.Service) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Cache-Control", "no-store")
			if svc == nil {
				writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "admin_unavailable"})
				return
			}
			if r.Method != http.MethodGet && r.Method != http.MethodHead {
				if r.Header.Get("Origin") != svc.Origin() {
					writeJSON(w, http.StatusForbidden, map[string]string{"error": "forbidden"})
					return
				}
				// Bodyless POSTs and DELETEs too: a cross-site form can't send application/json.
				if mt, _, err := mime.ParseMediaType(r.Header.Get("Content-Type")); err != nil || mt != "application/json" {
					writeJSON(w, http.StatusUnsupportedMediaType, map[string]string{"error": "unsupported_media_type"})
					return
				}
			}
			next.ServeHTTP(w, r)
		})
	}
}

func requireSession(svc *admin.Service) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ctx, cancel := context.WithTimeout(r.Context(), adminTimeout)
			defer cancel()
			if _, err := svc.Session(ctx, sessionID(r)); err != nil {
				adminError(ctx, w, "admin session lookup failed", err)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

func sessionID(r *http.Request) string {
	c, err := r.Cookie(adminCookie)
	if err != nil {
		return ""
	}
	return c.Value
}

func setSession(w http.ResponseWriter, id string) {
	http.SetCookie(w, &http.Cookie{
		Name: adminCookie, Value: id, Path: "/api/admin", MaxAge: int(admin.SessionTTL / time.Second),
		HttpOnly: true, Secure: true, SameSite: http.SameSiteStrictMode,
	})
}

func clearSession(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{
		Name: adminCookie, Value: "", Path: "/api/admin", MaxAge: -1,
		HttpOnly: true, Secure: true, SameSite: http.SameSiteStrictMode,
	})
}

// clientIP is the visitor's address from x-rb-viewer-ip, or "" when it is absent or malformed. IPv6 addresses are cut
// to their /64 so rotating the low bits doesn't dodge the limit.
func clientIP(r *http.Request) string {
	addr, err := netip.ParseAddr(strings.TrimSpace(r.Header.Get(viewerIPHeader)))
	if err != nil {
		return ""
	}
	addr = addr.Unmap().WithZone("")
	if addr.Is6() {
		p, err := addr.Prefix(64)
		if err != nil {
			return ""
		}
		return p.String()
	}
	return addr.String()
}

// adminError answers an error from the admin service. Sign-in failures all look the same on the wire.
func adminError(ctx context.Context, w http.ResponseWriter, msg string, err error) {
	switch {
	case errors.Is(err, admin.ErrInvalid):
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid_credentials"})
	case errors.Is(err, admin.ErrTooManyAttempts):
		w.Header().Set("Retry-After", "900")
		writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": "too_many_attempts"})
	case errors.Is(err, admin.ErrUnauthorized):
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
	case errors.Is(err, admin.ErrCodesChanged):
		writeJSON(w, http.StatusConflict, map[string]string{"error": "codes_changed"})
	case errors.Is(err, admin.ErrLastCredential):
		writeJSON(w, http.StatusConflict, map[string]string{"error": "last_device"})
	case errors.Is(err, admin.ErrNotFound):
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "not_found"})
	default:
		logErrorKind(ctx, msg, err)
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "admin_unavailable"})
	}
}

func enrolBegin(svc *admin.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var req tokenRequest
		if !decodeJSON(w, r, maxBody, &req) {
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), adminTimeout)
		defer cancel()
		opts, id, err := svc.EnrolBegin(ctx, req.Token, clientIP(r))
		if err != nil {
			adminError(ctx, w, "admin enrol begin failed", err)
			return
		}
		writeJSON(w, http.StatusOK, challengeResponse{ChallengeID: id, Options: opts})
	}
}

func enrolFinish(svc *admin.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var req enrolFinishRequest
		if !decodeJSON(w, r, maxBody, &req) {
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), adminTimeout)
		defer cancel()
		res, err := svc.EnrolFinish(ctx, req.Token, req.ChallengeID, req.Credential, clientIP(r))
		if err != nil {
			adminError(ctx, w, "admin enrol finish failed", err)
			return
		}
		setSession(w, res.SessionID)
		body := map[string]any{"status": "enrolled"}
		if len(res.RecoveryCodes) > 0 {
			body["recoveryCodes"] = res.RecoveryCodes
		}
		writeJSON(w, http.StatusOK, body)
	}
}

func loginBegin(svc *admin.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), adminTimeout)
		defer cancel()
		opts, id, err := svc.LoginBegin(ctx, clientIP(r))
		if err != nil {
			adminError(ctx, w, "admin login begin failed", err)
			return
		}
		writeJSON(w, http.StatusOK, challengeResponse{ChallengeID: id, Options: opts})
	}
}

func loginFinish(svc *admin.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var req loginFinishRequest
		if !decodeJSON(w, r, maxBody, &req) {
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), adminTimeout)
		defer cancel()
		id, err := svc.LoginFinish(ctx, req.ChallengeID, req.Credential, clientIP(r))
		if err != nil {
			adminError(ctx, w, "admin login finish failed", err)
			return
		}
		setSession(w, id)
		writeJSON(w, http.StatusOK, map[string]string{"status": "signed_in"})
	}
}

func loginRecovery(svc *admin.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var req recoveryRequest
		if !decodeJSON(w, r, maxBody, &req) {
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), adminTimeout)
		defer cancel()
		id, remaining, err := svc.RecoverySignIn(ctx, req.Code, clientIP(r))
		if err != nil {
			adminError(ctx, w, "admin recovery sign-in failed", err)
			return
		}
		setSession(w, id)
		writeJSON(w, http.StatusOK, map[string]any{"status": "signed_in", "method": "recovery", "recoveryCodesRemaining": remaining})
	}
}

// logout deletes the session item and clears the cookie, whether or not the session was still live.
func logout(svc *admin.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), adminTimeout)
		defer cancel()
		if err := svc.Logout(ctx, sessionID(r)); err != nil {
			adminError(ctx, w, "admin logout failed", err)
			return
		}
		clearSession(w)
		writeJSON(w, http.StatusOK, map[string]string{"status": "signed_out"})
	}
}

func me(svc *admin.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), adminTimeout)
		defer cancel()
		sess, err := svc.Session(ctx, sessionID(r))
		if err != nil {
			adminError(ctx, w, "admin me failed", err)
			return
		}
		devices, err := svc.Devices(ctx)
		if err != nil {
			adminError(ctx, w, "admin me failed", err)
			return
		}
		codes, err := svc.RecoveryCodesRemaining(ctx)
		if err != nil {
			adminError(ctx, w, "admin me failed", err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"method": sess.Method, "expiresAt": sess.Expires.UTC().Format(time.RFC3339),
			"devices": len(devices), "recoveryCodesRemaining": codes,
		})
	}
}

func invite(svc *admin.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), adminTimeout)
		defer cancel()
		inv, err := svc.Invite(ctx)
		if err != nil {
			adminError(ctx, w, "admin invite failed", err)
			return
		}
		writeJSON(w, http.StatusCreated, map[string]string{"link": inv.Link, "expiresAt": inv.Expires.UTC().Format(time.RFC3339)})
	}
}

// regenerateCodes replaces all recovery codes and shows the new ones once.
func regenerateCodes(svc *admin.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), adminTimeout)
		defer cancel()
		codes, err := svc.RegenerateRecoveryCodes(ctx, sessionID(r))
		if err != nil {
			adminError(ctx, w, "admin recovery code regeneration failed", err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"recoveryCodes": codes})
	}
}

type deviceJSON struct {
	ID         string  `json:"id"`
	CreatedAt  string  `json:"createdAt"`
	LastUsedAt *string `json:"lastUsedAt"`
	Current    bool    `json:"current"`
}

func listDevices(svc *admin.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), adminTimeout)
		defer cancel()
		sess, err := svc.Session(ctx, sessionID(r))
		if err != nil {
			adminError(ctx, w, "admin devices failed", err)
			return
		}
		devices, err := svc.Devices(ctx)
		if err != nil {
			adminError(ctx, w, "admin devices failed", err)
			return
		}
		cur := sess.DeviceID()
		out := make([]deviceJSON, len(devices))
		for i, d := range devices {
			out[i] = deviceJSON{
				ID:        d.ID,
				CreatedAt: d.CreatedAt.UTC().Format(time.RFC3339),
				Current:   cur != "" && d.ID == cur,
			}
			if !d.LastUsedAt.IsZero() {
				used := d.LastUsedAt.UTC().Format(time.RFC3339)
				out[i].LastUsedAt = &used
			}
		}
		writeJSON(w, http.StatusOK, map[string]any{"devices": out})
	}
}

func removeDevice(svc *admin.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), adminTimeout)
		defer cancel()
		if err := svc.RemoveDevice(ctx, chi.URLParam(r, "id"), sessionID(r)); err != nil {
			adminError(ctx, w, "admin device removal failed", err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"status": "removed"})
	}
}
