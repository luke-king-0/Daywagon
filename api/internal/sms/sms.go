// Package sms handles customer reservation lookup by SMS, phone-verified sign-in codes and sessions,
// consent-based confirmations and day-before reminders, and opt-out tracking. Secrets, codes, session ids,
// and phone lookup scopes are stored as SHA-256 hashes only, and nothing in this package logs phone numbers
// or verification codes.
package sms

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"math/big"
	"strings"
	"time"
)

// Lifetimes and rate limits for customer SMS verification and lookup.
const (
	CodeLength                = 6
	ChallengeTTL              = 10 * time.Minute
	SessionTTL                = 2 * time.Hour
	ResendCooldown            = 30 * time.Second
	RateWindow                = 15 * time.Minute
	MaxSendsPerBooking        = 5
	MaxSendsPerPhone          = 5
	MaxSendsPerIP             = 10
	MaxLookupPerPhone         = 5
	MaxLookupPerIP            = 10
	MaxGuessesPerChallenge    = 5
	MaxVerifyFailuresPerScope = 10
	NotificationMarkerTTL     = 90 * 24 * time.Hour
	DevOutboxTTL              = 10 * time.Minute
	// ConsentVersion identifies the SMS opt-in disclosure shown at booking.
	ConsentVersion = "sms-v1"
)

// Message kinds tag outbound SMS for metrics and dev outbox display without logging PII.
const (
	KindLookup          = "lookup"
	KindOTP             = "otp"
	KindConfirmation    = "confirmation"
	KindReminderDropoff = "reminder_dropoff"
	KindReminderPickup  = "reminder_pickup"
	KindStop            = "stop"
	KindStart           = "start"
	KindHelp            = "help"
	KindOwner           = "owner"
)

var (
	// ErrNotFound means the requested challenge, session or booking was not found or has expired.
	ErrNotFound = errors.New("sms item not found")
	// ErrInvalidPhone means the input is not a valid 10-digit US phone number.
	ErrInvalidPhone = errors.New("invalid phone number")
	// ErrInvalidCode means the verification code, challenge or browser binding did not match.
	ErrInvalidCode = errors.New("invalid verification code")
	// ErrTooManyAttempts means a send, lookup or verification limit was reached.
	ErrTooManyAttempts = errors.New("too many attempts")
	// ErrUnauthorized means there is no valid session for the requested booking.
	ErrUnauthorized = errors.New("verification required")
	// ErrUnavailable means the SMS sender or backing store is unavailable.
	ErrUnavailable = errors.New("sms unavailable")
	// ErrSendNotAccepted means the sender knows the message was not accepted. Other send failures may have delivered.
	ErrSendNotAccepted = errors.New("sms not accepted")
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

// Message is one outbound SMS.
type Message struct {
	To        string
	Body      string
	Kind      string
	BookingID string
}

// Sender transmits an SMS message. Production wires AWS End User Messaging SMS; tests and dev use fakes.
type Sender interface {
	Send(ctx context.Context, msg Message) (messageID string, err error)
}

// Challenge binds one active OTP to the requesting browser, phone number, and reservation.
type Challenge struct {
	ChallengeIDHash string
	BookingID       string
	TokenHash       string
	PhoneHash       string
	BrowserHash     string
	CodeHash        string
	Guesses         int
	MaxGuesses      int
	ExpiresAt       time.Time
}

// Session is an expiring server-validated session bound to one booking, its token hash, and its phone hash.
type Session struct {
	BookingID string
	TokenHash string
	PhoneHash string
	ExpiresAt time.Time
}

// DevRecord is one fake SMS recorded in dev/local for private admin-only inspection.
type DevRecord struct {
	ID        string `json:"id"`
	To        string `json:"to"`
	Body      string `json:"body"`
	Kind      string `json:"kind"`
	BookingID string `json:"bookingId,omitempty"`
	SentAt    string `json:"sentAt"`
}

// Store persists challenges, sessions, rate limits, opt-outs, notification idempotency markers, and dev fake records.
type Store interface {
	PutChallenge(ctx context.Context, key string, c Challenge) error
	GetChallenge(ctx context.Context, key string, now time.Time) (Challenge, error)
	BumpChallengeGuess(ctx context.Context, key, challengeIDHash string, now time.Time) (int, error)
	ConsumeChallenge(ctx context.Context, key, challengeIDHash string, now time.Time) error
	DeleteChallenge(ctx context.Context, key, challengeIDHash string) error

	PutSession(ctx context.Context, sessionHash string, s Session) error
	GetSession(ctx context.Context, sessionHash string, now time.Time) (Session, error)
	DeleteSession(ctx context.Context, sessionHash string) error

	CooldownUntil(ctx context.Context, scope string, now time.Time) (time.Time, error)
	ClaimCooldown(ctx context.Context, scope string, now, until time.Time) (bool, error)
	ReleaseCooldown(ctx context.Context, scope string, until time.Time) error

	Attempts(ctx context.Context, scope string, now time.Time) (int, error)
	RecordAttempt(ctx context.Context, scope string, now time.Time, window time.Duration) (int, error)
	ClearAttempts(ctx context.Context, scope string) error

	IsOptedOut(ctx context.Context, phoneHash string) (bool, error)
	SetOptOut(ctx context.Context, phoneHash string, optedOut bool, at time.Time) error

	HasNotificationSent(ctx context.Context, key string, now time.Time) (bool, error)
	MarkNotificationSent(ctx context.Context, key string, expires time.Time) (bool, error)
	ReleaseNotification(ctx context.Context, key string) error

	RecordDevSMS(ctx context.Context, rec DevRecord, expires time.Time) error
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

// randomCode returns an unbiased 6-digit numeric verification code.
func randomCode() (string, error) {
	n, err := rand.Int(rand.Reader, big.NewInt(1_000_000))
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%06d", n.Int64()), nil
}

// codeDigest binds the OTP code to its challenge id, booking id, and normalized phone number.
func codeDigest(challengeID, bookingID, normPhone, code string) string {
	return Hash("otp:" + challengeID + "|" + bookingID + "|" + normPhone + "|" + code)
}
