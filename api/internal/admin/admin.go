// Package admin holds the owner's passkey sign-in: credentials, sessions, enrol tokens, recovery codes, WebAuthn
// ceremonies and attempt counters. Everything is an item in the admin table, using only GetItem, PutItem,
// UpdateItem, DeleteItem and Query. Tokens, codes and session ids are stored as SHA-256 hashes only, and nothing in
// this package logs.
package admin

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"time"
)

// Lifetimes and limits.
const (
	SessionTTL        = 12 * time.Hour
	EnrolTokenTTL     = 15 * time.Minute // links made from a signed-in session; the CLI token lives 1 hour
	CeremonyTTL       = 5 * time.Minute
	AttemptWindow     = 15 * time.Minute
	MaxAttempts       = 10
	RecoveryCodeCount = 10
	// MaxLoginBegins caps login/begin calls per client IP per window.
	MaxLoginBegins = 20
)

var (
	// ErrNotFound means the item is missing or expired.
	ErrNotFound = errors.New("admin item not found")
	// ErrExists means a credential with that id is already stored.
	ErrExists = errors.New("credential already exists")
	// ErrLastCredential means removing the credential would leave none.
	ErrLastCredential = errors.New("cannot remove the last credential")
	// ErrInvalid is any failed sign-in or enrolment. It never says which part failed.
	ErrInvalid = errors.New("invalid credentials")
	// ErrTooManyAttempts means a failure counter reached MaxAttempts inside the window.
	ErrTooManyAttempts = errors.New("too many attempts")
	// ErrCodesChanged means another request replaced the recovery codes first; nothing was changed.
	ErrCodesChanged = errors.New("recovery codes changed concurrently")
	// ErrUnauthorized means there is no live session.
	ErrUnauthorized = errors.New("unauthorized")
)

// Credential is a stored passkey. ID is the base64url credential id and never leaves the server.
type Credential struct {
	ID             string
	PublicKey      []byte
	SignCount      uint32
	Transports     []string
	AAGUID         []byte
	UserVerified   bool
	BackupEligible bool
	BackupState    bool
	CreatedAt      time.Time
	LastUsedAt     time.Time // zero until first used
}

// Session is a signed-in owner. Method is "passkey", "recovery" or "enrol".
type Session struct {
	Method  string
	CredID  string // the passkey it signed in with; empty for a recovery code
	Expires time.Time
}

// Ceremony is the server-side WebAuthn session data between a begin and finish call. Kind is "enrol" or "login".
// TokenHash ties an enrol ceremony to its token.
type Ceremony struct {
	Kind      string
	TokenHash string
	Data      []byte
	Expires   time.Time
}

// Store persists admin state. Faked in tests by Memory. Times are passed in so expiry is checked, not left to
// DynamoDB's lazy TTL deletion.
type Store interface {
	AddCredential(ctx context.Context, c Credential) error
	// Credentials lists all of them in key order.
	Credentials(ctx context.Context) ([]Credential, error)
	CredentialByID(ctx context.Context, id string) (Credential, error)
	// TouchCredential records a successful sign-in.
	TouchCredential(ctx context.Context, id string, signCount uint32, backupState bool, at time.Time) error
	// EnrolCredential spends the enrol token and stores the credential in one atomic write. ErrNotFound when the
	// token is missing or expired (nothing is written), ErrExists when the credential id is taken.
	EnrolCredential(ctx context.Context, tokenHash string, now time.Time, c Credential) error
	// DeleteCredential returns ErrNotFound or ErrLastCredential.
	DeleteCredential(ctx context.Context, id string) error

	PutEnrolToken(ctx context.Context, hash string, expires time.Time) error
	// CheckEnrolToken reads without consuming; ErrNotFound when missing or expired.
	CheckEnrolToken(ctx context.Context, hash string, now time.Time) error
	// ConsumeEnrolToken deletes it conditionally, so only one caller wins; ErrNotFound for the others.
	ConsumeEnrolToken(ctx context.Context, hash string, now time.Time) error

	// ReplaceRecoveryCodes replaces every code with the hashes, or returns ErrCodesChanged without changing the live
	// set when another replacement landed since it was read.
	ReplaceRecoveryCodes(ctx context.Context, hashes []string) error
	// ConsumeRecoveryCode deletes it conditionally; ErrNotFound when it is missing or already used.
	ConsumeRecoveryCode(ctx context.Context, hash string) error
	CountRecoveryCodes(ctx context.Context) (int, error)

	PutSession(ctx context.Context, hash string, s Session) error
	GetSession(ctx context.Context, hash string, now time.Time) (Session, error)
	DeleteSession(ctx context.Context, hash string) error
	// DeleteSessionsExcept ends every session but keepHash, so a leaked one can't outlive a rotation.
	DeleteSessionsExcept(ctx context.Context, keepHash string) error

	PutCeremony(ctx context.Context, hash string, c Ceremony) error
	// TakeCeremony reads and deletes in one conditional delete, so a ceremony is used once.
	TakeCeremony(ctx context.Context, hash string, now time.Time) (Ceremony, error)

	// Attempts is the live failure count for a scope, zero when none or expired.
	Attempts(ctx context.Context, scope string, now time.Time) (int, error)
	// RecordFailure adds one failure and returns the new count. The window starts at the first failure.
	RecordFailure(ctx context.Context, scope string, now time.Time, window time.Duration) (int, error)
	ClearAttempts(ctx context.Context, scope string) error
}

// Hash is the hex SHA-256 used for every stored secret: tokens, session ids, challenge ids, recovery codes, and
// attempt scopes. infra/admin-invite.sh computes the same for the CLI enrol token.
func Hash(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

// randomToken is 256 random bits as base64url without padding.
func randomToken() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

// recoveryAlphabet has 32 symbols, with no I or O, so a masked random byte is unbiased and a printed code is easy to read.
const recoveryAlphabet = "ABCDEFGHJKLMNPQRSTUVWXYZ23456789"

// newRecoveryCode is 16 symbols (80 bits) printed as XXXX-XXXX-XXXX-XXXX.
func newRecoveryCode() (string, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	out := make([]byte, 0, 19)
	for i, v := range b {
		if i > 0 && i%4 == 0 {
			out = append(out, '-')
		}
		out = append(out, recoveryAlphabet[v&31])
	}
	return string(out), nil
}

// normalizeRecoveryCode upper-cases and drops dashes and spaces; ok is false unless 16 symbols of the alphabet remain.
func normalizeRecoveryCode(s string) (string, bool) {
	out := make([]byte, 0, 16)
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c == '-' || c == ' ':
			continue
		case c >= 'a' && c <= 'z':
			c -= 'a' - 'A'
		}
		if !containsByte(recoveryAlphabet, c) {
			return "", false
		}
		out = append(out, c)
	}
	return string(out), len(out) == 16
}

func containsByte(s string, c byte) bool {
	for i := 0; i < len(s); i++ {
		if s[i] == c {
			return true
		}
	}
	return false
}
