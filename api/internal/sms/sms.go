// Package sms verifies reservation phones through managed one-time codes and issues scoped sessions.
package sms

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Lifetimes and rate limits for customer SMS verification and lookup.
const (
	CodeLength                    = 6
	ChallengeTTL                  = 10 * time.Minute
	SessionTTL                    = 2 * time.Hour
	CheckoutGrantTTL              = 3*time.Hour + 5*time.Minute // Covers the 30m hold, 31m Checkout, and 2h receipt window.
	ResendCooldown                = 30 * time.Second
	RateWindow                    = 15 * time.Minute
	MaxSendsPerBooking            = 5
	MaxSendsPerPhone              = 5
	MaxSendsPerIP                 = 10
	MaxGuessesPerChallenge        = 5
	MaxVerifyFailuresPerScope     = 10
	DirectoryTTL                  = 10 * time.Minute
	DevOutboxTTL                  = 10 * time.Minute
	consentTTL                    = 90 * 24 * time.Hour
	verificationDisclosureVersion = "notify-otp-v1"
)

var (
	// ErrNotFound means the requested challenge, session or booking was not found or has expired.
	ErrNotFound = errors.New("sms item not found")
	// ErrInvalidPhone means the input is not a valid 10-digit US phone number.
	ErrInvalidPhone = errors.New("invalid phone number")
	// ErrHoldExpired means checkout verification cannot start or finish for this hold.
	ErrHoldExpired = errors.New("checkout hold is not pending")
	// ErrInvalidCode means the verification code, challenge or browser binding did not match.
	ErrInvalidCode = errors.New("invalid verification code")
	// ErrTooManyAttempts means a send, lookup or verification limit was reached.
	ErrTooManyAttempts = errors.New("too many attempts")
	// ErrUnauthorized means there is no valid session for the requested booking.
	ErrUnauthorized = errors.New("verification required")
	// ErrUnavailable means the SMS sender or backing store is unavailable.
	ErrUnavailable = errors.New("sms unavailable")
	// ErrCodeCheckUnavailable must look like an invalid code to the unauthenticated caller.
	ErrCodeCheckUnavailable = errors.New("code check unavailable")
)

// CooldownError indicates a code was requested again before the resend cooldown elapsed.
type CooldownError struct {
	RetryAfter time.Duration
}

// Error implements error.
func (e *CooldownError) Error() string {
	return fmt.Sprintf("resend too soon: wait %ds", e.RetryAfterSeconds())
}

// RetryAfterSeconds rounds RetryAfter up to whole seconds (at least 1).
func (e *CooldownError) RetryAfterSeconds() int {
	sec := int((e.RetryAfter + time.Second - 1) / time.Second)
	if sec < 1 {
		return 1
	}
	return sec
}

// OTPProvider delivers and validates a code for one opaque reference and an E.164 number.
type OTPProvider interface {
	Start(ctx context.Context, to, reference string) error
	Check(ctx context.Context, to, reference, code string) (bool, error)
}

// Challenge binds one active OTP to the requesting browser, phone number, and reservation.
type Challenge struct {
	ChallengeIDHash   string
	BookingID         string
	TokenHash         string
	PhoneHash         string
	BrowserHash       string
	ProviderReference string
	Guesses           int
	MaxGuesses        int
	ExpiresAt         time.Time
}

// Session is an expiring grant in one of the phone directory, reservation, or checkout hold scopes.
// Checkout grants have a domain-separated TokenHash, a BrowserHash, and no BookingID.
type Session struct {
	BookingID   string
	TokenHash   string
	PhoneHash   string
	BrowserHash string
	ExpiresAt   time.Time
}

// DevRecord is one fake SMS recorded in dev/local for private admin-only inspection.
type DevRecord struct {
	ID     string `json:"id"`
	To     string `json:"to"`
	Body   string `json:"body"`
	SentAt string `json:"sentAt"`
}

// CodeConsent is a minimal record of the explicit request to text a verification code.
type CodeConsent struct {
	Reference   string
	PhoneHash   string
	Version     string
	RequestedAt time.Time
	ExpiresAt   time.Time
}

// Store persists challenges, sessions, rate limits, and dev-only verification records.
type Store interface {
	PutChallenge(ctx context.Context, key string, c Challenge) error
	GetChallenge(ctx context.Context, key string, now time.Time) (Challenge, error)
	BumpChallengeGuess(ctx context.Context, key, challengeIDHash string, now time.Time) (int, error)
	ConsumeChallenge(ctx context.Context, key, challengeIDHash string, now time.Time) error
	DeleteChallenge(ctx context.Context, key, challengeIDHash string) error

	PutSession(ctx context.Context, sessionHash string, s Session) error
	GetSession(ctx context.Context, sessionHash string, now time.Time) (Session, error)
	DeleteSession(ctx context.Context, sessionHash string) error
	ConsumeDirectory(ctx context.Context, sessionHash string, now time.Time) error
	ExchangeCheckout(ctx context.Context, grantHash string, scope Session, now time.Time, sessionHash string, session Session) error

	CooldownUntil(ctx context.Context, scope string, now time.Time) (time.Time, error)
	ClaimCooldown(ctx context.Context, scope string, now, until time.Time) (bool, error)

	Attempts(ctx context.Context, scope string, now time.Time) (int, error)
	RecordAttempt(ctx context.Context, scope string, now time.Time, window time.Duration) (int, error)
	RecordCodeConsent(ctx context.Context, consent CodeConsent) error
	RecordDevSMS(ctx context.Context, rec DevRecord, expires time.Time) error
	GetDevSMS(ctx context.Context, reference string, now time.Time) (DevRecord, error)
	ListDevSMS(ctx context.Context, now time.Time, limit int) ([]DevRecord, error)
}

// Hash returns the lowercase hex SHA-256 of s.
func Hash(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

// E164US formats a normalized 10-digit US phone number as +1XXXXXXXXXX.
func E164US(digits10 string) string {
	return "+1" + digits10
}

// NormalizeCode strips spaces and hyphens and reports whether exactly CodeLength ASCII digits remain.
func NormalizeCode(raw string) (string, bool) {
	var b strings.Builder
	for i := 0; i < len(raw); i++ {
		c := raw[i]
		if c == ' ' || c == '-' || c == '\t' {
			continue
		}
		if c < '0' || c > '9' {
			return "", false
		}
		b.WriteByte(c)
	}
	s := b.String()
	return s, len(s) == CodeLength
}

// randomToken returns 256 random bits as base64url without padding (43 chars).
func randomToken() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}
