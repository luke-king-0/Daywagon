package admin

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"time"

	"github.com/go-webauthn/webauthn/protocol"
	"github.com/go-webauthn/webauthn/webauthn"

	"github.com/luke-king-0/ReadyBorrow/api/internal/reqlog"
)

// Service runs the sign-in logic over a Store. Callers log the kind of any error it returns; it logs only failures it
// can't return, such as the session sweep after codes were already replaced.
type Service struct {
	store  Store
	wa     *webauthn.WebAuthn
	origin string
	now    func() time.Time
}

// NewService builds the WebAuthn relying party from the site origin, e.g. https://d123.cloudfront.net. The RP ID is
// the origin's host. now may be nil for time.Now.
func NewService(store Store, origin string, now func() time.Time) (*Service, error) {
	u, err := url.Parse(origin)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Hostname() == "" || u.Path != "" && u.Path != "/" {
		return nil, errors.New("ADMIN_ORIGIN must be an origin such as https://example.com")
	}
	origin = u.Scheme + "://" + u.Host
	wa, err := webauthn.New(&webauthn.Config{
		RPID:          u.Hostname(),
		RPDisplayName: "ReadyBorrow admin",
		RPOrigins:     []string{origin},
	})
	if err != nil {
		return nil, err
	}
	if now == nil {
		now = time.Now
	}
	return &Service{store: store, wa: wa, origin: origin, now: now}, nil
}

// Origin is the normalised site origin the service was built with.
func (s *Service) Origin() string { return s.origin }

// owner is the single admin user. The handle is fixed, so every credential belongs to the same user.
type owner struct{ creds []webauthn.Credential }

var ownerHandle = func() []byte { h := sha256.Sum256([]byte("readyborrow-admin-owner")); return h[:] }()

func (owner) WebAuthnID() []byte                           { return ownerHandle }
func (owner) WebAuthnName() string                         { return "owner" }
func (owner) WebAuthnDisplayName() string                  { return "ReadyBorrow owner" }
func (o owner) WebAuthnCredentials() []webauthn.Credential { return o.creds }

func (c Credential) toWebAuthn() (webauthn.Credential, error) {
	id, err := base64.RawURLEncoding.DecodeString(c.ID)
	if err != nil {
		return webauthn.Credential{}, err
	}
	tr := make([]protocol.AuthenticatorTransport, len(c.Transports))
	for i, t := range c.Transports {
		tr[i] = protocol.AuthenticatorTransport(t)
	}
	return webauthn.Credential{
		ID: id, PublicKey: c.PublicKey, Transport: tr,
		Flags:         webauthn.CredentialFlags{UserPresent: true, UserVerified: c.UserVerified, BackupEligible: c.BackupEligible, BackupState: c.BackupState},
		Authenticator: webauthn.Authenticator{AAGUID: c.AAGUID, SignCount: c.SignCount},
	}, nil
}

func (s *Service) owner(ctx context.Context) (owner, error) {
	creds, err := s.store.Credentials(ctx)
	if err != nil {
		return owner{}, err
	}
	o := owner{}
	for _, c := range creds {
		wc, err := c.toWebAuthn()
		if err != nil {
			return owner{}, err
		}
		o.creds = append(o.creds, wc)
	}
	return o, nil
}

// guard returns ErrTooManyAttempts when any scope already has MaxAttempts failures in the window. A scope is hashed
// before it is stored, so the table holds neither an IP nor a credential id.
func (s *Service) guard(ctx context.Context, scopes []string) error {
	for _, sc := range scopes {
		n, err := s.store.Attempts(ctx, Hash(sc), s.now())
		if err != nil {
			return err
		}
		if n >= MaxAttempts {
			return ErrTooManyAttempts
		}
	}
	return nil
}

// fail counts a failure against each scope and answers ErrInvalid.
func (s *Service) fail(ctx context.Context, scopes []string) error {
	for _, sc := range scopes {
		if _, err := s.store.RecordFailure(ctx, Hash(sc), s.now(), AttemptWindow); err != nil {
			return err
		}
	}
	return ErrInvalid
}

func ipScopes(ip string) []string {
	if ip == "" {
		return nil
	}
	return []string{"ip:" + ip}
}

func (s *Service) newCeremony(ctx context.Context, kind, tokenHash string, sd *webauthn.SessionData) (string, error) {
	id, err := randomToken()
	if err != nil {
		return "", err
	}
	data, err := json.Marshal(sd)
	if err != nil {
		return "", err
	}
	err = s.store.PutCeremony(ctx, Hash(id), Ceremony{Kind: kind, TokenHash: tokenHash, Data: data, Expires: s.now().Add(CeremonyTTL)})
	return id, err
}

func (s *Service) takeCeremony(ctx context.Context, id, kind, tokenHash string) (webauthn.SessionData, error) {
	c, err := s.store.TakeCeremony(ctx, Hash(id), s.now())
	if err != nil {
		return webauthn.SessionData{}, err
	}
	if c.Kind != kind || c.TokenHash != tokenHash {
		return webauthn.SessionData{}, ErrNotFound
	}
	var sd webauthn.SessionData
	if err := json.Unmarshal(c.Data, &sd); err != nil {
		return webauthn.SessionData{}, ErrNotFound
	}
	return sd, nil
}

// EnrolBegin checks the enrol token and starts a registration ceremony. ip may be empty.
func (s *Service) EnrolBegin(ctx context.Context, token, ip string) (*protocol.CredentialCreation, string, error) {
	scopes := ipScopes(ip)
	if err := s.guard(ctx, scopes); err != nil {
		return nil, "", err
	}
	th := Hash(token)
	if err := s.store.CheckEnrolToken(ctx, th, s.now()); err != nil {
		if errors.Is(err, ErrNotFound) {
			return nil, "", s.fail(ctx, scopes)
		}
		return nil, "", err
	}
	o, err := s.owner(ctx)
	if err != nil {
		return nil, "", err
	}
	var exclude []protocol.CredentialDescriptor
	for _, c := range o.creds {
		exclude = append(exclude, protocol.CredentialDescriptor{Type: protocol.PublicKeyCredentialType, CredentialID: c.ID})
	}
	yes := true
	opts, sd, err := s.wa.BeginRegistration(o,
		webauthn.WithAuthenticatorSelection(protocol.AuthenticatorSelection{
			RequireResidentKey: &yes, ResidentKey: protocol.ResidentKeyRequirementRequired, UserVerification: protocol.VerificationRequired,
		}),
		webauthn.WithConveyancePreference(protocol.PreferNoAttestation),
		webauthn.WithExclusions(exclude),
	)
	if err != nil {
		return nil, "", err
	}
	id, err := s.newCeremony(ctx, "enrol", th, sd)
	if err != nil {
		return nil, "", err
	}
	return opts, id, nil
}

// Enrolled is the result of a finished registration: a new session, and the recovery codes on the first one only.
type Enrolled struct {
	SessionID     string
	RecoveryCodes []string
}

// EnrolFinish verifies the registration, consumes the token (only one caller can), stores the credential and signs
// the owner in. The first credential also creates the recovery codes.
func (s *Service) EnrolFinish(ctx context.Context, token, challengeID string, response []byte, ip string) (Enrolled, error) {
	scopes := ipScopes(ip)
	if err := s.guard(ctx, scopes); err != nil {
		return Enrolled{}, err
	}
	th := Hash(token)
	sd, err := s.takeCeremony(ctx, challengeID, "enrol", th)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return Enrolled{}, s.fail(ctx, scopes)
		}
		return Enrolled{}, err
	}
	parsed, err := protocol.ParseCredentialCreationResponseBytes(response)
	if err != nil {
		return Enrolled{}, s.fail(ctx, scopes)
	}
	o, err := s.owner(ctx)
	if err != nil {
		return Enrolled{}, err
	}
	wc, err := s.wa.CreateCredential(o, sd, parsed)
	if err != nil {
		return Enrolled{}, s.fail(ctx, scopes)
	}
	cred := Credential{
		ID:             base64.RawURLEncoding.EncodeToString(wc.ID),
		PublicKey:      wc.PublicKey,
		SignCount:      wc.Authenticator.SignCount,
		AAGUID:         wc.Authenticator.AAGUID,
		UserVerified:   wc.Flags.UserVerified,
		BackupEligible: wc.Flags.BackupEligible,
		BackupState:    wc.Flags.BackupState,
		CreatedAt:      s.now(),
	}
	for _, t := range wc.Transport {
		cred.Transports = append(cred.Transports, string(t))
	}
	// Spending the token and storing the credential are one atomic write, so a failure can't burn the token.
	if err := s.store.EnrolCredential(ctx, th, s.now(), cred); err != nil {
		if errors.Is(err, ErrNotFound) || errors.Is(err, ErrExists) {
			return Enrolled{}, s.fail(ctx, scopes)
		}
		return Enrolled{}, err
	}
	out := Enrolled{}
	// Codes are made whenever none are live, not only for the first credential, so a failed write on an earlier
	// enrolment is repaired by the next one. Losing a race to another writer means codes exist already.
	n, err := s.store.CountRecoveryCodes(ctx)
	if err != nil {
		return Enrolled{}, err
	}
	if n == 0 {
		out.RecoveryCodes, err = s.replaceRecoveryCodes(ctx)
		if err != nil && !errors.Is(err, ErrCodesChanged) {
			return Enrolled{}, err
		}
	}
	out.SessionID, err = s.newSession(ctx, "enrol", cred.ID)
	return out, err
}

// RegenerateRecoveryCodes replaces every recovery code with a new set of ten and returns them. This is the only time
// they are visible. Every session but keepSessionID ends before the replacement, so a failure there happens before
// any new code exists, and again after it, because an old code used in between opens a session the first sweep
// missed. A failed second sweep is logged, not returned: the codes can't be shown twice.
func (s *Service) RegenerateRecoveryCodes(ctx context.Context, keepSessionID string) ([]string, error) {
	keep := Hash(keepSessionID)
	if err := s.store.DeleteSessionsExcept(ctx, keep); err != nil {
		return nil, err
	}
	codes, err := s.replaceRecoveryCodes(ctx)
	if err != nil {
		return nil, err
	}
	if err := s.store.DeleteSessionsExcept(ctx, keep); err != nil {
		reqlog.Logger(ctx).ErrorContext(ctx, "session sweep after recovery code rotation failed", "event", "admin.session_sweep_failed", "kind", fmt.Sprintf("%T", err))
	}
	return codes, nil
}

func (s *Service) replaceRecoveryCodes(ctx context.Context) ([]string, error) {
	codes, hashes, err := newRecoveryCodes()
	if err != nil {
		return nil, err
	}
	if err := s.store.ReplaceRecoveryCodes(ctx, hashes); err != nil {
		return nil, err
	}
	return codes, nil
}

func newRecoveryCodes() (codes, hashes []string, err error) {
	for range RecoveryCodeCount {
		c, err := newRecoveryCode()
		if err != nil {
			return nil, nil, err
		}
		norm, _ := normalizeRecoveryCode(c)
		codes = append(codes, c)
		hashes = append(hashes, Hash(norm))
	}
	return codes, hashes, nil
}

// newSession starts a session. credID is the passkey it signed in with, or "" for a recovery code: removing that
// device ends the session.
func (s *Service) newSession(ctx context.Context, method, credID string) (string, error) {
	id, err := randomToken()
	if err != nil {
		return "", err
	}
	err = s.store.PutSession(ctx, Hash(id), Session{Method: method, CredID: credID, Expires: s.now().Add(SessionTTL)})
	return id, err
}

// LoginBegin starts a discoverable (usernameless) assertion.
func (s *Service) LoginBegin(ctx context.Context, ip string) (*protocol.CredentialAssertion, string, error) {
	if err := s.guard(ctx, ipScopes(ip)); err != nil {
		return nil, "", err
	}
	// Begins are capped per visitor, so a flood from one address can't use up the owner's sign-in. With no known
	// address (local) there is no cap.
	if ip != "" {
		n, err := s.store.RecordFailure(ctx, Hash("begin:ip:"+ip), s.now(), AttemptWindow)
		if err != nil {
			return nil, "", err
		}
		if n > MaxLoginBegins {
			return nil, "", ErrTooManyAttempts
		}
	}
	opts, sd, err := s.wa.BeginDiscoverableLogin(webauthn.WithUserVerification(protocol.VerificationRequired))
	if err != nil {
		return nil, "", err
	}
	id, err := s.newCeremony(ctx, "login", "", sd)
	if err != nil {
		return nil, "", err
	}
	return opts, id, nil
}

// LoginFinish verifies the assertion and starts a session. Any failure is ErrInvalid.
func (s *Service) LoginFinish(ctx context.Context, challengeID string, response []byte, ip string) (string, error) {
	scopes := ipScopes(ip)
	parsed, perr := protocol.ParseCredentialRequestResponseBytes(response)
	// An unknown credential counts against one shared scope, so guessing ids never touches the owner's real one.
	credScope := "cred:unknown"
	if perr == nil && len(parsed.RawID) > 0 {
		if cid := base64.RawURLEncoding.EncodeToString(parsed.RawID); s.credExists(ctx, cid) {
			credScope = "cred:" + cid
		}
	}
	scopes = append(scopes, credScope)
	if err := s.guard(ctx, scopes); err != nil {
		return "", err
	}
	if perr != nil {
		return "", s.fail(ctx, scopes)
	}
	sd, err := s.takeCeremony(ctx, challengeID, "login", "")
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return "", s.fail(ctx, scopes)
		}
		return "", err
	}
	o, err := s.owner(ctx)
	if err != nil {
		return "", err
	}
	wc, err := s.wa.ValidateDiscoverableLogin(func(_, _ []byte) (webauthn.User, error) { return o, nil }, sd, parsed)
	if err != nil || wc.Authenticator.CloneWarning {
		return "", s.fail(ctx, scopes)
	}
	cid := base64.RawURLEncoding.EncodeToString(wc.ID)
	if err := s.store.TouchCredential(ctx, cid, wc.Authenticator.SignCount, wc.Flags.BackupState, s.now()); err != nil {
		if errors.Is(err, ErrNotFound) { // removed while the ceremony ran
			return "", s.fail(ctx, scopes)
		}
		return "", err
	}
	for _, sc := range scopes {
		if err := s.store.ClearAttempts(ctx, Hash(sc)); err != nil {
			return "", err
		}
	}
	return s.newSession(ctx, "passkey", cid)
}

func (s *Service) credExists(ctx context.Context, id string) bool {
	_, err := s.store.CredentialByID(ctx, id)
	return err == nil
}

// RecoverySignIn consumes a recovery code and starts a session. Remaining is how many codes are left.
func (s *Service) RecoverySignIn(ctx context.Context, code, ip string) (sessionID string, remaining int, err error) {
	scopes := ipScopes(ip)
	if err := s.guard(ctx, scopes); err != nil {
		return "", 0, err
	}
	norm, ok := normalizeRecoveryCode(code)
	if !ok {
		return "", 0, s.fail(ctx, scopes)
	}
	if err := s.store.ConsumeRecoveryCode(ctx, Hash(norm)); err != nil {
		if errors.Is(err, ErrNotFound) {
			return "", 0, s.fail(ctx, scopes)
		}
		return "", 0, err
	}
	if remaining, err = s.store.CountRecoveryCodes(ctx); err != nil {
		return "", 0, err
	}
	sessionID, err = s.newSession(ctx, "recovery", "")
	return sessionID, remaining, err
}

// Session looks up a session id from the cookie. ErrUnauthorized when it is empty, unknown or expired.
func (s *Service) Session(ctx context.Context, id string) (Session, error) {
	if id == "" {
		return Session{}, ErrUnauthorized
	}
	sess, err := s.store.GetSession(ctx, Hash(id), s.now())
	if errors.Is(err, ErrNotFound) {
		return Session{}, ErrUnauthorized
	}
	if err != nil {
		return Session{}, err
	}
	// A session signed in with a passkey ends when that device is removed.
	if sess.CredID != "" {
		if _, err := s.store.CredentialByID(ctx, sess.CredID); errors.Is(err, ErrNotFound) {
			return Session{}, ErrUnauthorized
		} else if err != nil {
			return Session{}, err
		}
	}
	return sess, nil
}

// Logout deletes the session item. An unknown id is not an error.
func (s *Service) Logout(ctx context.Context, id string) error {
	if id == "" {
		return nil
	}
	return s.store.DeleteSession(ctx, Hash(id))
}

// Invite is a fresh enrol token and the link to open on the second phone.
type Invite struct {
	Link    string
	Expires time.Time
}

// Invite creates a 15-minute enrol token for a backup phone. Call it only with a live session.
func (s *Service) Invite(ctx context.Context) (Invite, error) {
	token, err := randomToken()
	if err != nil {
		return Invite{}, err
	}
	exp := s.now().Add(EnrolTokenTTL)
	if err := s.store.PutEnrolToken(ctx, Hash(token), exp); err != nil {
		return Invite{}, err
	}
	return Invite{Link: s.origin + "/#/admin/enrol?token=" + url.QueryEscape(token), Expires: exp}, nil
}

// Device is what the owner sees of a credential: an opaque id and two dates.
type Device struct {
	ID         string
	CreatedAt  time.Time
	LastUsedAt time.Time
}

// deviceID is a short hash of the credential id, so the real id never leaves the server.
func deviceID(credID string) string {
	h := sha256.Sum256([]byte("device:" + credID))
	return hex.EncodeToString(h[:8])
}

// DeviceID is the opaque device id of the passkey this session signed in with, or "" for a recovery session.
func (s Session) DeviceID() string {
	if s.CredID == "" {
		return ""
	}
	return deviceID(s.CredID)
}

// Devices lists the credentials, oldest first.
func (s *Service) Devices(ctx context.Context) ([]Device, error) {
	creds, err := s.store.Credentials(ctx)
	if err != nil {
		return nil, err
	}
	slices.SortFunc(creds, func(a, b Credential) int { return a.CreatedAt.Compare(b.CreatedAt) })
	out := make([]Device, len(creds))
	for i, c := range creds {
		out[i] = Device{ID: deviceID(c.ID), CreatedAt: c.CreatedAt, LastUsedAt: c.LastUsedAt}
	}
	return out, nil
}

// RemoveDevice deletes a credential by its device id; ErrNotFound or ErrLastCredential otherwise. Every session but
// keepSessionID ends first, because a recovery session isn't tied to any device and would otherwise survive. The
// sweep comes after the last-credential check so a refused removal signs no one out, and before the delete so a
// failed sweep leaves the device in place for a retry. DeleteCredential repeats the check to stay safe under a race.
func (s *Service) RemoveDevice(ctx context.Context, id, keepSessionID string) error {
	creds, err := s.store.Credentials(ctx)
	if err != nil {
		return err
	}
	for _, c := range creds {
		if deviceID(c.ID) == id {
			if len(creds) <= 1 {
				return ErrLastCredential
			}
			if err := s.store.DeleteSessionsExcept(ctx, Hash(keepSessionID)); err != nil {
				return err
			}
			return s.store.DeleteCredential(ctx, c.ID)
		}
	}
	return ErrNotFound
}

// RecoveryCodesRemaining counts the unused codes.
func (s *Service) RecoveryCodesRemaining(ctx context.Context) (int, error) {
	return s.store.CountRecoveryCodes(ctx)
}
