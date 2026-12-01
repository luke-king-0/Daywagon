package httpapi

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/fxamacker/cbor/v2"

	"github.com/luke-king-0/ReadyBorrow/api/internal/admin"
	"github.com/luke-king-0/ReadyBorrow/api/internal/config"
)

const adminTestOrigin = "https://admin.example.test"

var b64 = base64.RawURLEncoding

// fakeAuthenticator is a virtual platform authenticator: ES256 keys, "none" attestation, user verification on.
type fakeAuthenticator struct {
	t          *testing.T
	key        *ecdsa.PrivateKey
	credID     []byte
	userHandle []byte
	counter    uint32
}

func newFakeAuthenticator(t *testing.T) *fakeAuthenticator {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	id := make([]byte, 32)
	_, _ = rand.Read(id)
	return &fakeAuthenticator{t: t, key: key, credID: id}
}

func (a *fakeAuthenticator) clientData(typ, challenge string) []byte {
	b, err := json.Marshal(map[string]any{"type": typ, "challenge": challenge, "origin": adminTestOrigin, "crossOrigin": false})
	if err != nil {
		a.t.Fatal(err)
	}
	return b
}

func rpIDHash() []byte {
	h := sha256.Sum256([]byte("admin.example.test"))
	return h[:]
}

// create answers a registration challenge with a credential for the begin response's options.
func (a *fakeAuthenticator) create(options map[string]any) map[string]any {
	pk := options["publicKey"].(map[string]any)
	a.userHandle, _ = b64.DecodeString(pk["user"].(map[string]any)["id"].(string))
	pub := a.key.PublicKey
	raw, err := pub.Bytes() // 0x04 || X || Y
	if err != nil {
		a.t.Fatal(err)
	}
	cose, err := cbor.Marshal(map[int]any{1: 2, 3: -7, -1: 1, -2: raw[1:33], -3: raw[33:65]})
	if err != nil {
		a.t.Fatal(err)
	}
	var auth bytes.Buffer
	auth.Write(rpIDHash())
	auth.WriteByte(0x01 | 0x04 | 0x40) // UP, UV, attested credential data
	_ = binary.Write(&auth, binary.BigEndian, a.counter)
	auth.Write(make([]byte, 16))                          // AAGUID
	_ = binary.Write(&auth, binary.BigEndian, uint16(32)) // credID is 32 bytes
	auth.Write(a.credID)
	auth.Write(cose)
	att, err := cbor.Marshal(map[string]any{"fmt": "none", "attStmt": map[string]any{}, "authData": auth.Bytes()})
	if err != nil {
		a.t.Fatal(err)
	}
	return map[string]any{
		"id": b64.EncodeToString(a.credID), "rawId": b64.EncodeToString(a.credID), "type": "public-key",
		"response": map[string]any{
			"clientDataJSON":    b64.EncodeToString(a.clientData("webauthn.create", pk["challenge"].(string))),
			"attestationObject": b64.EncodeToString(att),
			"transports":        []string{"internal"},
		},
		"clientExtensionResults": map[string]any{},
	}
}

// assert answers a login challenge. signWith overrides the signing key to forge a bad signature.
func (a *fakeAuthenticator) assert(options map[string]any, signWith *ecdsa.PrivateKey) map[string]any {
	pk := options["publicKey"].(map[string]any)
	a.counter++
	var auth bytes.Buffer
	auth.Write(rpIDHash())
	auth.WriteByte(0x01 | 0x04)
	_ = binary.Write(&auth, binary.BigEndian, a.counter)
	cd := a.clientData("webauthn.get", pk["challenge"].(string))
	ch := sha256.Sum256(cd)
	digest := sha256.Sum256(append(append([]byte{}, auth.Bytes()...), ch[:]...))
	key := a.key
	if signWith != nil {
		key = signWith
	}
	sig, err := ecdsa.SignASN1(rand.Reader, key, digest[:])
	if err != nil {
		a.t.Fatal(err)
	}
	return map[string]any{
		"id": b64.EncodeToString(a.credID), "rawId": b64.EncodeToString(a.credID), "type": "public-key",
		"response": map[string]any{
			"clientDataJSON":    b64.EncodeToString(cd),
			"authenticatorData": b64.EncodeToString(auth.Bytes()),
			"signature":         b64.EncodeToString(sig),
			"userHandle":        b64.EncodeToString(a.userHandle),
		},
		"clientExtensionResults": map[string]any{},
	}
}

// adminEnv is the router over a memory store and a controllable clock, with slog captured.
type adminEnv struct {
	t     *testing.T
	h     http.Handler
	store *admin.Memory
	svc   *admin.Service
	log   *bytes.Buffer
	mu    sync.Mutex
	now   time.Time
}

func newAdminEnv(t *testing.T) *adminEnv {
	t.Helper()
	return newAdminEnvStore(t, func(m *admin.Memory) admin.Store { return m })
}

func newAdminEnvStore(t *testing.T, wrap func(*admin.Memory) admin.Store) *adminEnv {
	t.Helper()
	e := &adminEnv{t: t, store: admin.NewMemory(), log: &bytes.Buffer{}, now: time.Now()}
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(e.log, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(old) })
	svc, err := admin.NewService(wrap(e.store), adminTestOrigin, func() time.Time {
		e.mu.Lock()
		defer e.mu.Unlock()
		return e.now
	})
	if err != nil {
		t.Fatal(err)
	}
	e.svc = svc
	e.h = NewRouter(config.Config{}, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, WithAdmin(svc))
	return e
}

func (e *adminEnv) advance(d time.Duration) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.now = e.now.Add(d)
}

type adminReq struct {
	method, path  string
	body          any
	cookie        string
	ip            string
	origin        string // sent as the Origin header; a state-changing request defaults to adminTestOrigin
	noOrigin      bool   // send no Origin header at all
	noContentType bool
}

func (e *adminEnv) do(q adminReq) *httptest.ResponseRecorder {
	e.t.Helper()
	var body *bytes.Reader
	if q.body != nil {
		b, err := json.Marshal(q.body)
		if err != nil {
			e.t.Fatal(err)
		}
		body = bytes.NewReader(b)
	} else {
		body = bytes.NewReader(nil)
	}
	r := httptest.NewRequest(q.method, "/api/admin"+q.path, body)
	if q.method != http.MethodGet && !q.noContentType {
		r.Header.Set("Content-Type", "application/json")
	}
	if q.cookie != "" {
		r.Header.Add("Cookie", adminCookie+"="+q.cookie)
	}
	if q.ip != "" {
		r.Header.Set(viewerIPHeader, q.ip)
	}
	switch {
	case q.noOrigin:
	case q.origin != "":
		r.Header.Set("Origin", q.origin)
	case q.method != http.MethodGet:
		r.Header.Set("Origin", adminTestOrigin)
	}
	w := httptest.NewRecorder()
	e.h.ServeHTTP(w, r)
	return w
}

func (e *adminEnv) post(path string, body any) *httptest.ResponseRecorder {
	e.t.Helper()
	return e.do(adminReq{method: http.MethodPost, path: path, body: body})
}

func decode(t *testing.T, w *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &m); err != nil {
		t.Fatalf("body %q: %v", w.Body, err)
	}
	return m
}

func wantStatus(t *testing.T, w *httptest.ResponseRecorder, status int, errCode string) {
	t.Helper()
	if w.Code != status {
		t.Fatalf("status %d (%s), want %d", w.Code, w.Body, status)
	}
	if errCode != "" {
		if got := decode(t, w)["error"]; got != errCode {
			t.Fatalf("error = %v, want %s", got, errCode)
		}
	}
}

func sessionCookie(t *testing.T, w *httptest.ResponseRecorder) *http.Cookie {
	t.Helper()
	for _, c := range w.Result().Cookies() {
		if c.Name == adminCookie {
			return c
		}
	}
	t.Fatalf("no %s cookie in %v", adminCookie, w.Result().Header["Set-Cookie"])
	return nil
}

// seedToken stores an enrol token the way infra/admin-invite.sh does and returns it.
func (e *adminEnv) seedToken(ttl time.Duration) string {
	e.t.Helper()
	tok := "tok-" + b64.EncodeToString(randBytes(16))
	if err := e.store.PutEnrolToken(context.Background(), admin.Hash(tok), e.now.Add(ttl)); err != nil {
		e.t.Fatal(err)
	}
	return tok
}

func randBytes(n int) []byte {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return b
}

// enrol runs the registration ceremony and returns the finish response.
func (e *adminEnv) enrol(a *fakeAuthenticator, token string) *httptest.ResponseRecorder {
	e.t.Helper()
	begin := e.post("/enrol/begin", map[string]any{"token": token})
	if begin.Code != http.StatusOK {
		return begin
	}
	b := decode(e.t, begin)
	return e.post("/enrol/finish", map[string]any{
		"token": token, "challengeId": b["challengeId"], "credential": a.create(b["options"].(map[string]any)),
	})
}

func (e *adminEnv) login(a *fakeAuthenticator, signWith *ecdsa.PrivateKey, ip string) *httptest.ResponseRecorder {
	e.t.Helper()
	begin := e.do(adminReq{method: http.MethodPost, path: "/login/begin", ip: ip})
	if begin.Code != http.StatusOK {
		return begin
	}
	b := decode(e.t, begin)
	return e.do(adminReq{method: http.MethodPost, path: "/login/finish", ip: ip, body: map[string]any{
		"challengeId": b["challengeId"], "credential": a.assert(b["options"].(map[string]any), signWith),
	}})
}

func (e *adminEnv) me(cookie string) *httptest.ResponseRecorder {
	return e.do(adminReq{method: http.MethodGet, path: "/me", cookie: cookie})
}

// enrolOwner enrols a first device and returns it with its session cookie value and recovery codes.
func (e *adminEnv) enrolOwner() (*fakeAuthenticator, string, []string) {
	e.t.Helper()
	a := newFakeAuthenticator(e.t)
	w := e.enrol(a, e.seedToken(time.Hour))
	wantStatus(e.t, w, http.StatusOK, "")
	var codes []string
	for _, c := range decode(e.t, w)["recoveryCodes"].([]any) {
		codes = append(codes, c.(string))
	}
	return a, sessionCookie(e.t, w).Value, codes
}

func TestAdminUnavailableWithoutOrigin(t *testing.T) {
	h := NewRouter(config.Config{}, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
	for _, rt := range []struct{ method, path string }{
		{"POST", "/enrol/begin"}, {"POST", "/enrol/finish"}, {"POST", "/login/begin"}, {"POST", "/login/finish"},
		{"POST", "/login/recovery"}, {"POST", "/logout"}, {"GET", "/me"}, {"POST", "/devices/invite"},
		{"GET", "/devices"}, {"DELETE", "/devices/abc"}, {"POST", "/recovery-codes/regenerate"},
		{"GET", "/day"}, {"GET", "/upcoming"}, {"GET", "/bookings/abc"},
	} {
		w := httptest.NewRecorder()
		r := httptest.NewRequest(rt.method, "/api/admin"+rt.path, strings.NewReader(`{}`))
		r.Header.Set("Content-Type", "application/json")
		h.ServeHTTP(w, r)
		wantStatus(t, w, http.StatusServiceUnavailable, "admin_unavailable")
		if w.Header().Get("Cache-Control") != "no-store" {
			t.Errorf("%s %s: Cache-Control = %q", rt.method, rt.path, w.Header().Get("Cache-Control"))
		}
	}
}

func TestAdminNeedsSession(t *testing.T) {
	e := newAdminEnv(t)
	for _, rt := range []struct{ method, path string }{
		{"GET", "/me"}, {"GET", "/devices"}, {"POST", "/devices/invite"}, {"DELETE", "/devices/abc"},
	} {
		wantStatus(t, e.do(adminReq{method: rt.method, path: rt.path}), http.StatusUnauthorized, "unauthorized")
		wantStatus(t, e.do(adminReq{method: rt.method, path: rt.path, cookie: "not-a-session"}), http.StatusUnauthorized, "unauthorized")
	}
}

func TestAdminEnrolAndLoginEndToEnd(t *testing.T) {
	e := newAdminEnv(t)
	a := newFakeAuthenticator(t)
	w := e.enrol(a, e.seedToken(time.Hour))
	wantStatus(t, w, http.StatusOK, "")
	body := decode(t, w)
	codes, _ := body["recoveryCodes"].([]any)
	if len(codes) != 10 {
		t.Fatalf("recovery codes = %v", body["recoveryCodes"])
	}
	if w.Header().Get("Cache-Control") != "no-store" {
		t.Errorf("Cache-Control = %q", w.Header().Get("Cache-Control"))
	}
	c := sessionCookie(t, w)
	if !c.HttpOnly || !c.Secure || c.SameSite != http.SameSiteStrictMode || c.Path != "/api/admin" || c.MaxAge != 12*3600 || c.Value == "" {
		t.Fatalf("cookie = %+v", c)
	}
	// The enrol session works, and the response never shows the credential id or codes again.
	me := e.me(c.Value)
	wantStatus(t, me, http.StatusOK, "")
	if m := decode(t, me); m["method"] != "enrol" || m["devices"] != float64(1) || m["recoveryCodesRemaining"] != float64(10) {
		t.Errorf("me = %v", m)
	}
	// Log out, then sign in with the passkey.
	out := e.do(adminReq{method: http.MethodPost, path: "/logout", cookie: c.Value})
	wantStatus(t, out, http.StatusOK, "")
	if cc := sessionCookie(t, out); cc.MaxAge >= 0 {
		t.Errorf("logout cookie MaxAge = %d", cc.MaxAge)
	}
	wantStatus(t, e.me(c.Value), http.StatusUnauthorized, "unauthorized")

	lw := e.login(a, nil, "")
	wantStatus(t, lw, http.StatusOK, "")
	lc := sessionCookie(t, lw)
	if lc.Value == c.Value {
		t.Error("session id reused")
	}
	if m := decode(t, e.me(lc.Value)); m["method"] != "passkey" {
		t.Errorf("me = %v", m)
	}
	// Sign-in recorded the sign count and last-used time.
	devs := decode(t, e.do(adminReq{method: http.MethodGet, path: "/devices", cookie: lc.Value}))["devices"].([]any)
	if d := devs[0].(map[string]any); d["lastUsedAt"] == nil || d["createdAt"] == nil || d["current"] != true || len(d) != 4 {
		t.Errorf("device = %v", d)
	}
}

func TestAdminLoginRejectsBadSignatureAndReplay(t *testing.T) {
	e := newAdminEnv(t)
	a, _, _ := e.enrolOwner()
	other, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	wantStatus(t, e.login(a, other, ""), http.StatusUnauthorized, "invalid_credentials")

	// A ceremony answers once: replaying the same finish fails.
	begin := decode(t, e.post("/login/begin", nil))
	finish := map[string]any{"challengeId": begin["challengeId"], "credential": a.assert(begin["options"].(map[string]any), nil)}
	wantStatus(t, e.post("/login/finish", finish), http.StatusOK, "")
	wantStatus(t, e.post("/login/finish", finish), http.StatusUnauthorized, "invalid_credentials")

	// A ceremony older than five minutes fails even with a good answer.
	begin = decode(t, e.post("/login/begin", nil))
	finish = map[string]any{"challengeId": begin["challengeId"], "credential": a.assert(begin["options"].(map[string]any), nil)}
	e.advance(6 * time.Minute)
	wantStatus(t, e.post("/login/finish", finish), http.StatusUnauthorized, "invalid_credentials")
}

func TestAdminEnrolTokenSingleUse(t *testing.T) {
	e := newAdminEnv(t)
	tok := e.seedToken(time.Hour)
	a, b := newFakeAuthenticator(t), newFakeAuthenticator(t)
	// Two ceremonies start with the same token; only one can finish.
	b1 := decode(t, e.post("/enrol/begin", map[string]any{"token": tok}))
	b2 := decode(t, e.post("/enrol/begin", map[string]any{"token": tok}))
	wantStatus(t, e.post("/enrol/finish", map[string]any{"token": tok, "challengeId": b1["challengeId"], "credential": a.create(b1["options"].(map[string]any))}), http.StatusOK, "")
	wantStatus(t, e.post("/enrol/finish", map[string]any{"token": tok, "challengeId": b2["challengeId"], "credential": b.create(b2["options"].(map[string]any))}), http.StatusUnauthorized, "invalid_credentials")
	wantStatus(t, e.post("/enrol/begin", map[string]any{"token": tok}), http.StatusUnauthorized, "invalid_credentials")
	if devs, _ := e.svc.Devices(context.Background()); len(devs) != 1 {
		t.Errorf("devices = %d", len(devs))
	}
}

func TestAdminEnrolTokenExpiry(t *testing.T) {
	e := newAdminEnv(t)
	tok := e.seedToken(time.Hour)
	e.advance(time.Hour + time.Second)
	wantStatus(t, e.post("/enrol/begin", map[string]any{"token": tok}), http.StatusUnauthorized, "invalid_credentials")
	wantStatus(t, e.post("/enrol/begin", map[string]any{"token": "never-issued"}), http.StatusUnauthorized, "invalid_credentials")
	// A token that expires between begin and finish is refused at finish.
	tok = e.seedToken(10 * time.Minute)
	b := decode(t, e.post("/enrol/begin", map[string]any{"token": tok}))
	cred := newFakeAuthenticator(t).create(b["options"].(map[string]any))
	e.advance(4 * time.Minute)
	e.advance(7 * time.Minute) // ceremony (5 min) and token both gone
	wantStatus(t, e.post("/enrol/finish", map[string]any{"token": tok, "challengeId": b["challengeId"], "credential": cred}), http.StatusUnauthorized, "invalid_credentials")
}

func TestAdminRecoveryCodeSingleUse(t *testing.T) {
	e := newAdminEnv(t)
	_, _, codes := e.enrolOwner()
	// Any case and spacing works.
	sloppy := strings.ToLower(strings.ReplaceAll(codes[0], "-", " "))
	w := e.post("/login/recovery", map[string]string{"code": sloppy})
	wantStatus(t, w, http.StatusOK, "")
	body := decode(t, w)
	if body["method"] != "recovery" || body["recoveryCodesRemaining"] != float64(9) {
		t.Errorf("body = %v", body)
	}
	c := sessionCookie(t, w)
	if m := decode(t, e.me(c.Value)); m["method"] != "recovery" || m["recoveryCodesRemaining"] != float64(9) {
		t.Errorf("me = %v", m)
	}
	wantStatus(t, e.post("/login/recovery", map[string]string{"code": codes[0]}), http.StatusUnauthorized, "invalid_credentials")
	wantStatus(t, e.post("/login/recovery", map[string]string{"code": "AAAA-AAAA-AAAA-AAAA"}), http.StatusUnauthorized, "invalid_credentials")
	wantStatus(t, e.post("/login/recovery", map[string]string{"code": "short"}), http.StatusUnauthorized, "invalid_credentials")
	wantStatus(t, e.post("/login/recovery", map[string]string{"code": codes[1]}), http.StatusOK, "")
}

func TestAdminSessionExpiryAndLogout(t *testing.T) {
	e := newAdminEnv(t)
	_, cookie, _ := e.enrolOwner()
	e.advance(12*time.Hour - time.Minute)
	wantStatus(t, e.me(cookie), http.StatusOK, "")
	e.advance(2 * time.Minute)
	wantStatus(t, e.me(cookie), http.StatusUnauthorized, "unauthorized")

	// Logout removes the item, so the id is dead even inside its lifetime, and logging out twice is fine.
	a2 := newFakeAuthenticator(t)
	w := e.enrol(a2, e.seedToken(time.Hour))
	wantStatus(t, w, http.StatusOK, "")
	c := sessionCookie(t, w).Value
	wantStatus(t, e.do(adminReq{method: http.MethodPost, path: "/logout", cookie: c}), http.StatusOK, "")
	wantStatus(t, e.me(c), http.StatusUnauthorized, "unauthorized")
	wantStatus(t, e.do(adminReq{method: http.MethodPost, path: "/logout", cookie: c}), http.StatusOK, "")
	wantStatus(t, e.do(adminReq{method: http.MethodPost, path: "/logout"}), http.StatusOK, "")
}

func TestAdminBackupDeviceAndLastDevice(t *testing.T) {
	e := newAdminEnv(t)
	first, cookie, _ := e.enrolOwner()
	// The only device can't be removed.
	devs := decode(t, e.do(adminReq{method: http.MethodGet, path: "/devices", cookie: cookie}))["devices"].([]any)
	firstID := devs[0].(map[string]any)["id"].(string)
	wantStatus(t, e.do(adminReq{method: http.MethodDelete, path: "/devices/" + firstID, cookie: cookie}), http.StatusConflict, "last_device")
	wantStatus(t, e.do(adminReq{method: http.MethodDelete, path: "/devices/unknown", cookie: cookie}), http.StatusNotFound, "not_found")

	// Invite a backup phone: a 15-minute link whose token enrols a second credential, with no new codes.
	inv := e.do(adminReq{method: http.MethodPost, path: "/devices/invite", cookie: cookie})
	wantStatus(t, inv, http.StatusCreated, "")
	link := decode(t, inv)["link"].(string)
	u, err := url.Parse(link)
	if err != nil || !strings.HasPrefix(link, adminTestOrigin+"/#/admin/enrol?token=") {
		t.Fatalf("link = %q (%v)", link, err)
	}
	tok := strings.TrimPrefix(u.Fragment, "/admin/enrol?token=")
	e.advance(14 * time.Minute)
	second := newFakeAuthenticator(t)
	w := e.enrol(second, tok)
	wantStatus(t, w, http.StatusOK, "")
	if _, ok := decode(t, w)["recoveryCodes"]; ok {
		t.Error("second enrolment returned recovery codes")
	}
	if n, _ := e.svc.RecoveryCodesRemaining(context.Background()); n != 10 {
		t.Errorf("codes = %d", n)
	}
	// An expired invite is refused.
	inv = e.do(adminReq{method: http.MethodPost, path: "/devices/invite", cookie: cookie})
	late := strings.TrimPrefix(func() string { u, _ := url.Parse(decode(t, inv)["link"].(string)); return u.Fragment }(), "/admin/enrol?token=")
	e.advance(16 * time.Minute)
	cookie = sessionCookie(t, e.login(second, nil, "")).Value
	wantStatus(t, e.post("/enrol/begin", map[string]any{"token": late}), http.StatusUnauthorized, "invalid_credentials")

	// Both phones sign in; removing one leaves the other and then the last is protected.
	wantStatus(t, e.login(first, nil, ""), http.StatusOK, "")
	devs = decode(t, e.do(adminReq{method: http.MethodGet, path: "/devices", cookie: cookie}))["devices"].([]any)
	if len(devs) != 2 {
		t.Fatalf("devices = %v", devs)
	}
	wantStatus(t, e.do(adminReq{method: http.MethodDelete, path: "/devices/" + firstID, cookie: cookie}), http.StatusOK, "")
	wantStatus(t, e.login(first, nil, ""), http.StatusUnauthorized, "invalid_credentials")
	secondID := ""
	for _, d := range decode(t, e.do(adminReq{method: http.MethodGet, path: "/devices", cookie: cookie}))["devices"].([]any) {
		secondID = d.(map[string]any)["id"].(string)
	}
	wantStatus(t, e.do(adminReq{method: http.MethodDelete, path: "/devices/" + secondID, cookie: cookie}), http.StatusConflict, "last_device")
}

func TestAdminAttemptLimitPerIP(t *testing.T) {
	e := newAdminEnv(t)
	_, _, codes := e.enrolOwner()
	const ip = "203.0.113.9"
	for i := range 10 {
		w := e.do(adminReq{method: http.MethodPost, path: "/login/recovery", ip: ip, body: map[string]string{"code": "WRNG-WRNG-WRNG-WR" + string(rune('A'+i))}})
		wantStatus(t, w, http.StatusUnauthorized, "invalid_credentials")
	}
	// The eleventh is refused even with a valid code, and so is every other route from that IP.
	w := e.do(adminReq{method: http.MethodPost, path: "/login/recovery", ip: ip, body: map[string]string{"code": codes[0]}})
	wantStatus(t, w, http.StatusTooManyRequests, "too_many_attempts")
	if w.Header().Get("Retry-After") == "" {
		t.Error("no Retry-After")
	}
	wantStatus(t, e.do(adminReq{method: http.MethodPost, path: "/login/begin", ip: ip}), http.StatusTooManyRequests, "too_many_attempts")
	// Another visitor is unaffected, and the window ends after 15 minutes.
	wantStatus(t, e.do(adminReq{method: http.MethodPost, path: "/login/recovery", ip: "198.51.100.1", body: map[string]string{"code": codes[0]}}), http.StatusOK, "")
	e.advance(15*time.Minute + time.Second)
	wantStatus(t, e.do(adminReq{method: http.MethodPost, path: "/login/recovery", ip: ip, body: map[string]string{"code": codes[1]}}), http.StatusOK, "")
}

func TestAdminAttemptLimitPerCredential(t *testing.T) {
	e := newAdminEnv(t)
	a, _, _ := e.enrolOwner()
	forged, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	// No client IP at all (as behind today's origin request policy): the credential counter still applies.
	for range 10 {
		wantStatus(t, e.login(a, forged, ""), http.StatusUnauthorized, "invalid_credentials")
	}
	wantStatus(t, e.login(a, nil, ""), http.StatusTooManyRequests, "too_many_attempts")
	e.advance(16 * time.Minute)
	wantStatus(t, e.login(a, nil, ""), http.StatusOK, "")
	// A success clears the counter.
	for range 5 {
		wantStatus(t, e.login(a, forged, ""), http.StatusUnauthorized, "invalid_credentials")
	}
	wantStatus(t, e.login(a, nil, ""), http.StatusOK, "")
	for range 9 {
		wantStatus(t, e.login(a, forged, ""), http.StatusUnauthorized, "invalid_credentials")
	}
	wantStatus(t, e.login(a, nil, ""), http.StatusOK, "")
}

func TestAdminUnknownCredentialDoesNotLockOwner(t *testing.T) {
	e := newAdminEnv(t)
	a, _, _ := e.enrolOwner()
	stranger := newFakeAuthenticator(t)
	stranger.userHandle = a.userHandle
	for range 12 {
		w := e.login(stranger, nil, "")
		if w.Code != http.StatusUnauthorized && w.Code != http.StatusTooManyRequests {
			t.Fatalf("%d %s", w.Code, w.Body)
		}
	}
	wantStatus(t, e.login(a, nil, ""), http.StatusOK, "")
}

func TestAdminRejectsForeignOrigin(t *testing.T) {
	e := newAdminEnv(t)
	w := e.do(adminReq{method: http.MethodPost, path: "/login/begin", origin: "https://evil.example"})
	wantStatus(t, w, http.StatusForbidden, "forbidden")
	wantStatus(t, e.do(adminReq{method: http.MethodPost, path: "/login/begin", origin: adminTestOrigin}), http.StatusOK, "")
}

// A state-changing admin request with no Origin header is refused, on a public route and a session-guarded one;
// reads need none.
func TestAdminRejectsMissingOrigin(t *testing.T) {
	e := newAdminEnv(t)
	wantStatus(t, e.do(adminReq{method: http.MethodPost, path: "/login/begin", noOrigin: true}), http.StatusForbidden, "forbidden")
	wantStatus(t, e.do(adminReq{method: http.MethodPost, path: "/blocks", body: map[string]string{"date": "2030-01-05"}, noOrigin: true, cookie: "x"}), http.StatusForbidden, "forbidden")
	wantStatus(t, e.do(adminReq{method: http.MethodDelete, path: "/blocks/2030-01-05", noOrigin: true, cookie: "x"}), http.StatusForbidden, "forbidden")
	wantStatus(t, e.do(adminReq{method: http.MethodGet, path: "/blocks", noOrigin: true}), http.StatusUnauthorized, "")
}

func TestAdminRequiresJSON(t *testing.T) {
	e := newAdminEnv(t)
	r := httptest.NewRequest(http.MethodPost, "/api/admin/login/recovery", strings.NewReader(`code=x`))
	r.Header.Set("Content-Type", "text/plain")
	r.Header.Set("Origin", adminTestOrigin)
	w := httptest.NewRecorder()
	e.h.ServeHTTP(w, r)
	wantStatus(t, w, http.StatusUnsupportedMediaType, "unsupported_media_type")
}

func TestClientIP(t *testing.T) {
	for in, want := range map[string]string{
		"203.0.113.9":                      "203.0.113.9",
		"2001:db8:1:2:aaaa:bbbb:cccc:dddd": "2001:db8:1:2::/64",
		"2001:db8:1:2:1111:2222:3333:4444": "2001:db8:1:2::/64", // same /64, same visitor
		"2001:db8:1:3::1":                  "2001:db8:1:3::/64",
		"::ffff:192.0.2.7":                 "192.0.2.7",
		"203.0.113.9:4444":                 "", // the old CloudFront-Viewer-Address form is not accepted
		"":                                 "",
		"nonsense":                         "",
		"999.1.1.1":                        "",
	} {
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		if in != "" {
			r.Header.Set(viewerIPHeader, in)
		}
		if got := clientIP(r); got != want {
			t.Errorf("clientIP(%q) = %q, want %q", in, got, want)
		}
	}
	// The old header is ignored.
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.Header.Set("CloudFront-Viewer-Address", "203.0.113.9:1")
	if got := clientIP(r); got != "" {
		t.Errorf("CloudFront-Viewer-Address used: %q", got)
	}
}

func TestAdminIPv6LimitGroupsBySlash64(t *testing.T) {
	e := newAdminEnv(t)
	for i := range 10 {
		ip := fmt.Sprintf("2001:db8:1:2::%x", i+1)
		w := e.do(adminReq{method: http.MethodPost, path: "/login/recovery", ip: ip, body: map[string]string{"code": "WRNG-WRNG-WRNG-WRNG"}})
		wantStatus(t, w, http.StatusUnauthorized, "invalid_credentials")
	}
	w := e.do(adminReq{method: http.MethodPost, path: "/login/begin", ip: "2001:db8:1:2:ffff:ffff:ffff:ffff"})
	wantStatus(t, w, http.StatusTooManyRequests, "too_many_attempts")
	wantStatus(t, e.do(adminReq{method: http.MethodPost, path: "/login/begin", ip: "2001:db8:1:3::1"}), http.StatusOK, "")
}

// Every route that takes a secret counts failures per visitor.
func TestAdminIPLimitAppliesToEveryEntryPoint(t *testing.T) {
	e := newAdminEnv(t)
	const ip = "203.0.113.77"
	for range 10 {
		wantStatus(t, e.do(adminReq{method: http.MethodPost, path: "/enrol/begin", ip: ip, body: map[string]string{"token": "bad"}}), http.StatusUnauthorized, "invalid_credentials")
	}
	for _, p := range []struct{ path, body string }{
		{"/enrol/begin", `{"token":"bad"}`}, {"/enrol/finish", `{"token":"bad","challengeId":"x","credential":{}}`},
		{"/login/begin", ``}, {"/login/finish", `{"challengeId":"x","credential":{}}`}, {"/login/recovery", `{"code":"x"}`},
	} {
		var body any
		if p.body != "" {
			body = json.RawMessage(p.body)
		}
		wantStatus(t, e.do(adminReq{method: http.MethodPost, path: p.path, ip: ip, body: body}), http.StatusTooManyRequests, "too_many_attempts")
	}
}

func TestAdminLoginBeginLimitPerIP(t *testing.T) {
	e := newAdminEnv(t)
	_, _, codes := e.enrolOwner()
	const ip = "203.0.113.31"
	for range admin.MaxLoginBegins {
		wantStatus(t, e.do(adminReq{method: http.MethodPost, path: "/login/begin", ip: ip}), http.StatusOK, "")
	}
	wantStatus(t, e.do(adminReq{method: http.MethodPost, path: "/login/begin", ip: ip}), http.StatusTooManyRequests, "too_many_attempts")
	// One visitor's flood doesn't touch anyone else (there is no global cap), or the recovery path.
	wantStatus(t, e.do(adminReq{method: http.MethodPost, path: "/login/begin", ip: "198.51.100.3"}), http.StatusOK, "")
	wantStatus(t, e.do(adminReq{method: http.MethodPost, path: "/login/recovery", ip: ip, body: map[string]string{"code": codes[0]}}), http.StatusOK, "")
	e.advance(16 * time.Minute)
	wantStatus(t, e.do(adminReq{method: http.MethodPost, path: "/login/begin", ip: ip}), http.StatusOK, "")
}

// failingStore makes selected reads fail, to exercise the 503 path and its logging.
type failingStore struct {
	admin.Store
	failCreds bool
	// failCodes, when it points at true, fails the next ReplaceRecoveryCodes and resets itself.
	failCodes *bool
	// failEnrol, when it points at true, fails the next EnrolCredential and resets itself.
	failEnrol *bool
}

func (f failingStore) EnrolCredential(ctx context.Context, th string, now time.Time, c admin.Credential) error {
	if f.failEnrol != nil && *f.failEnrol {
		*f.failEnrol = false
		return errors.New("write failed")
	}
	return f.Store.EnrolCredential(ctx, th, now, c)
}

func (f failingStore) ReplaceRecoveryCodes(ctx context.Context, hashes []string) error {
	if f.failCodes != nil && *f.failCodes {
		*f.failCodes = false
		return errors.New("write failed")
	}
	return f.Store.ReplaceRecoveryCodes(ctx, hashes)
}

func (f failingStore) Credentials(ctx context.Context) ([]admin.Credential, error) {
	if f.failCreds {
		return nil, errors.New("dynamo said: secret-looking value " + "SENSITIVE-ERR-TEXT")
	}
	return f.Store.Credentials(ctx)
}

func TestAdminStoreFailureAnswers503(t *testing.T) {
	e := newAdminEnvStore(t, func(m *admin.Memory) admin.Store { return failingStore{Store: m, failCreds: true} })
	tok := e.seedToken(time.Hour)
	wantStatus(t, e.post("/enrol/begin", map[string]any{"token": tok}), http.StatusServiceUnavailable, "admin_unavailable")
	if !strings.Contains(e.log.String(), "admin enrol begin failed") {
		t.Errorf("no log line: %s", e.log)
	}
	if strings.Contains(e.log.String(), "SENSITIVE-ERR-TEXT") || strings.Contains(e.log.String(), tok) {
		t.Errorf("log leaked: %s", e.log)
	}
}

// The log holds kinds only: never a token, code, credential id, session id, challenge id or key.
func TestAdminLogsNothingSensitive(t *testing.T) {
	e := newAdminEnv(t)
	secrets := map[string]string{}
	tok := e.seedToken(time.Hour)
	secrets["enrol token"] = tok
	a := newFakeAuthenticator(t)
	w := e.enrol(a, tok)
	wantStatus(t, w, http.StatusOK, "")
	secrets["credential id"] = b64.EncodeToString(a.credID)
	raw, _ := a.key.PublicKey.Bytes()
	secrets["public key x"] = b64.EncodeToString(raw[1:33])
	secrets["session id"] = sessionCookie(t, w).Value
	for i, c := range decode(t, w)["recoveryCodes"].([]any) {
		secrets["recovery code "+string(rune('a'+i))] = c.(string)
	}
	// Sign in, fail, recover, invite, list, remove, log out, with a client address.
	forged, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	e.login(a, forged, "203.0.113.50")
	lw := e.login(a, nil, "203.0.113.50")
	cookie := sessionCookie(t, lw).Value
	secrets["login session id"] = cookie
	e.post("/login/recovery", map[string]string{"code": "BAD-CODE-HERE-0000"})
	inv := e.do(adminReq{method: http.MethodPost, path: "/devices/invite", cookie: cookie})
	secrets["invite link"] = decode(t, inv)["link"].(string)
	e.do(adminReq{method: http.MethodGet, path: "/devices", cookie: cookie})
	e.do(adminReq{method: http.MethodDelete, path: "/devices/nope", cookie: cookie})
	e.do(adminReq{method: http.MethodPost, path: "/logout", cookie: cookie})
	e.post("/enrol/begin", map[string]any{"token": "wrong-token-value"})
	secrets["wrong token"] = "wrong-token-value"
	secrets["client ip"] = "203.0.113.50"
	log := e.log.String()
	for name, s := range secrets {
		if strings.Contains(log, s) {
			t.Errorf("log contains the %s", name)
		}
	}
	// Request bodies and cookies are never part of a log line either.
	for _, word := range []string{"attestation", "clientDataJSON", adminCookie} {
		if strings.Contains(log, word) {
			t.Errorf("log contains %q", word)
		}
	}
}

// A failed code write after the token was spent must not leave the owner without codes for good.
func TestAdminRecoveryCodesRepairedByNextEnrolment(t *testing.T) {
	fail := true
	e := newAdminEnvStore(t, func(m *admin.Memory) admin.Store { return failingStore{Store: m, failCodes: &fail} })
	first := newFakeAuthenticator(t)
	tok := e.seedToken(time.Hour)
	w := e.enrol(first, tok)
	wantStatus(t, w, http.StatusServiceUnavailable, "admin_unavailable")
	if n, _ := e.svc.RecoveryCodesRemaining(context.Background()); n != 0 {
		t.Fatalf("codes after failed write = %d", n)
	}
	// The token is spent, so the owner asks for another and enrols again (CLI invite). That creates the codes.
	second := newFakeAuthenticator(t)
	w = e.enrol(second, e.seedToken(time.Hour))
	wantStatus(t, w, http.StatusOK, "")
	if codes, _ := decode(t, w)["recoveryCodes"].([]any); len(codes) != 10 {
		t.Fatalf("retry codes = %v", decode(t, w))
	}
	// With codes live, a further enrolment adds none.
	w = e.enrol(newFakeAuthenticator(t), e.seedToken(time.Hour))
	wantStatus(t, w, http.StatusOK, "")
	if _, ok := decode(t, w)["recoveryCodes"]; ok {
		t.Error("codes returned although some are live")
	}
}

func TestAdminRegenerateRecoveryCodes(t *testing.T) {
	e := newAdminEnv(t)
	wantStatus(t, e.do(adminReq{method: http.MethodPost, path: "/recovery-codes/regenerate"}), http.StatusUnauthorized, "unauthorized")
	_, cookie, old := e.enrolOwner()
	w := e.do(adminReq{method: http.MethodPost, path: "/recovery-codes/regenerate", cookie: cookie, body: map[string]string{}})
	wantStatus(t, w, http.StatusOK, "")
	fresh, _ := decode(t, w)["recoveryCodes"].([]any)
	if len(fresh) != 10 {
		t.Fatalf("codes = %v", fresh)
	}
	for _, c := range old {
		wantStatus(t, e.post("/login/recovery", map[string]string{"code": c}), http.StatusUnauthorized, "invalid_credentials")
	}
	wantStatus(t, e.post("/login/recovery", map[string]string{"code": fresh[0].(string)}), http.StatusOK, "")
	if m := decode(t, e.me(cookie)); m["recoveryCodesRemaining"] != float64(9) {
		t.Errorf("me = %v", m)
	}
}

// A ceremony only completes the call it was begun for, with the token it was begun with.
func TestAdminCeremonyBinding(t *testing.T) {
	e := newAdminEnv(t)
	a := newFakeAuthenticator(t)
	tokA, tokB := e.seedToken(time.Hour), e.seedToken(time.Hour)
	// An enrol challenge begun with token A can't finish under token B.
	b := decode(t, e.post("/enrol/begin", map[string]any{"token": tokA}))
	cred := a.create(b["options"].(map[string]any))
	wantStatus(t, e.post("/enrol/finish", map[string]any{"token": tokB, "challengeId": b["challengeId"], "credential": cred}), http.StatusUnauthorized, "invalid_credentials")

	// A login challenge can't finish an enrolment.
	lb := decode(t, e.post("/login/begin", nil))
	eb := decode(t, e.post("/enrol/begin", map[string]any{"token": tokB}))
	cred = a.create(eb["options"].(map[string]any))
	wantStatus(t, e.post("/enrol/finish", map[string]any{"token": tokB, "challengeId": lb["challengeId"], "credential": cred}), http.StatusUnauthorized, "invalid_credentials")

	// And an enrol challenge can't finish a login, even for a real credential.
	owner, _, _ := e.enrolOwner()
	eb = decode(t, e.post("/enrol/begin", map[string]any{"token": e.seedToken(time.Hour)}))
	lb = decode(t, e.post("/login/begin", nil))
	wantStatus(t, e.post("/login/finish", map[string]any{"challengeId": eb["challengeId"], "credential": owner.assert(lb["options"].(map[string]any), nil)}), http.StatusUnauthorized, "invalid_credentials")
}

func TestAdminRegenerateStoreFailureKeepsOldCodes(t *testing.T) {
	fail := false
	e := newAdminEnvStore(t, func(m *admin.Memory) admin.Store { return failingStore{Store: m, failCodes: &fail} })
	_, cookie, codes := e.enrolOwner()
	fail = true
	wantStatus(t, e.do(adminReq{method: http.MethodPost, path: "/recovery-codes/regenerate", cookie: cookie}), http.StatusServiceUnavailable, "admin_unavailable")
	wantStatus(t, e.post("/login/recovery", map[string]string{"code": codes[0]}), http.StatusOK, "")
}

func TestAdminCloneWarningAndSignCount(t *testing.T) {
	e := newAdminEnv(t)
	a, _, _ := e.enrolOwner()
	wantStatus(t, e.login(a, nil, ""), http.StatusOK, "")
	creds, _ := e.store.Credentials(context.Background())
	if len(creds) != 1 || creds[0].SignCount != 1 || creds[0].LastUsedAt.IsZero() {
		t.Fatalf("stored credential = %+v", creds)
	}
	wantStatus(t, e.login(a, nil, ""), http.StatusOK, "")
	// Presenting an old (here repeated) count looks like a cloned authenticator.
	a.counter = 1
	wantStatus(t, e.login(a, nil, ""), http.StatusUnauthorized, "invalid_credentials")
	creds, _ = e.store.Credentials(context.Background())
	if creds[0].SignCount != 2 {
		t.Errorf("sign count = %d, want 2 (a rejected sign-in must not change it)", creds[0].SignCount)
	}
}

// Removing a device ends the sessions it signed in; a recovery-code session has no device and stays.
func TestAdminRemovingDeviceEndsItsSessions(t *testing.T) {
	e := newAdminEnv(t)
	first, firstCookie, codes := e.enrolOwner()
	e.advance(time.Minute)
	inv := decode(t, e.do(adminReq{method: http.MethodPost, path: "/devices/invite", cookie: firstCookie}))
	u, _ := url.Parse(inv["link"].(string))
	second := newFakeAuthenticator(t)
	w := e.enrol(second, strings.TrimPrefix(u.Fragment, "/admin/enrol?token="))
	wantStatus(t, w, http.StatusOK, "")
	secondCookie := sessionCookie(t, w).Value
	firstLogin := sessionCookie(t, e.login(first, nil, "")).Value
	rw := e.post("/login/recovery", map[string]string{"code": codes[0]})
	wantStatus(t, rw, http.StatusOK, "")
	recoveryCookie := sessionCookie(t, rw).Value

	devs := decode(t, e.do(adminReq{method: http.MethodGet, path: "/devices", cookie: secondCookie}))["devices"].([]any)
	if devs[0].(map[string]any)["current"] != false || devs[1].(map[string]any)["current"] != true {
		t.Errorf("secondCookie current flags = %+v", devs)
	}
	firstDevs := decode(t, e.do(adminReq{method: http.MethodGet, path: "/devices", cookie: firstLogin}))["devices"].([]any)
	if firstDevs[0].(map[string]any)["current"] != true || firstDevs[1].(map[string]any)["current"] != false {
		t.Errorf("firstLogin current flags = %+v", firstDevs)
	}
	recDevs := decode(t, e.do(adminReq{method: http.MethodGet, path: "/devices", cookie: recoveryCookie}))["devices"].([]any)
	if recDevs[0].(map[string]any)["current"] != false || recDevs[1].(map[string]any)["current"] != false {
		t.Errorf("recoveryCookie current flags = %+v", recDevs)
	}
	firstID := devs[0].(map[string]any)["id"].(string) // oldest
	wantStatus(t, e.do(adminReq{method: http.MethodDelete, path: "/devices/" + firstID, cookie: secondCookie}), http.StatusOK, "")

	for name, c := range map[string]string{"enrol session": firstCookie, "passkey session": firstLogin} {
		if w := e.me(c); w.Code != http.StatusUnauthorized {
			t.Errorf("%s of the removed device: %d", name, w.Code)
		}
	}
	wantStatus(t, e.me(secondCookie), http.StatusOK, "")
	wantStatus(t, e.me(recoveryCookie), http.StatusUnauthorized, "unauthorized") // every other session ends too
}

func TestAdminRegenerateEndsOtherSessions(t *testing.T) {
	e := newAdminEnv(t)
	owner, passkey, codes := e.enrolOwner()
	rw := e.post("/login/recovery", map[string]string{"code": codes[0]})
	wantStatus(t, rw, http.StatusOK, "")
	recovery := sessionCookie(t, rw).Value
	wantStatus(t, e.me(recovery), http.StatusOK, "")
	other := sessionCookie(t, e.login(owner, nil, "")).Value

	wantStatus(t, e.do(adminReq{method: http.MethodPost, path: "/recovery-codes/regenerate", cookie: other, body: map[string]string{}}), http.StatusOK, "")
	wantStatus(t, e.me(recovery), http.StatusUnauthorized, "unauthorized")
	wantStatus(t, e.me(passkey), http.StatusUnauthorized, "unauthorized")
	wantStatus(t, e.me(other), http.StatusOK, "")
}

func TestAdminStateChangingRoutesNeedJSONContentType(t *testing.T) {
	e := newAdminEnv(t)
	_, cookie, _ := e.enrolOwner()
	for _, rt := range []struct{ method, path string }{
		{"POST", "/login/begin"}, {"POST", "/logout"}, {"POST", "/devices/invite"},
		{"POST", "/recovery-codes/regenerate"}, {"DELETE", "/devices/abc"},
	} {
		w := e.do(adminReq{method: rt.method, path: rt.path, cookie: cookie, noContentType: true})
		wantStatus(t, w, http.StatusUnsupportedMediaType, "unsupported_media_type")
	}
	// Reads need none.
	wantStatus(t, e.do(adminReq{method: http.MethodGet, path: "/me", cookie: cookie}), http.StatusOK, "")
	// And the session survived all of that.
	wantStatus(t, e.do(adminReq{method: http.MethodPost, path: "/recovery-codes/regenerate", cookie: cookie}), http.StatusOK, "")
}

// If storing the credential fails, the token is still good for a retry.
func TestAdminFailedEnrolmentKeepsToken(t *testing.T) {
	fail := true
	e := newAdminEnvStore(t, func(m *admin.Memory) admin.Store { return failingStore{Store: m, failEnrol: &fail} })
	tok := e.seedToken(time.Hour)
	wantStatus(t, e.enrol(newFakeAuthenticator(t), tok), http.StatusServiceUnavailable, "admin_unavailable")
	wantStatus(t, e.enrol(newFakeAuthenticator(t), tok), http.StatusOK, "")
}
