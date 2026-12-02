package sms

import (
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/luke-king-0/Daywagon/api/internal/bookings"
)

// Service binds managed verification to the requesting browser and requested reservation or directory.
type Service struct {
	store    Store
	bookings bookings.Store
	otp      OTPProvider
	now      func() time.Time
}

// NewService creates a Service over store, bookingStore and a code provider. now defaults to time.Now.
func NewService(store Store, bookingStore bookings.Store, otp OTPProvider, now func() time.Time) *Service {
	if now == nil {
		now = time.Now
	}
	return &Service{store: store, bookings: bookingStore, otp: otp, now: now}
}

// SendCodeInput is one request to text a verification code for a reservation link.
type SendCodeInput struct {
	Token         string
	Phone         string
	BrowserSecret string
	ClientIP      string
}

// SendCodeResult is returned by SendCode. It is intentionally identical whether the token/phone matched or not.
type SendCodeResult struct {
	ChallengeID   string
	BrowserSecret string
	ExpiresIn     time.Duration
	ResendAfter   time.Duration
}

// VerifyCodeInput is one attempt to verify an SMS sign-in code.
type VerifyCodeInput struct {
	Token         string
	Phone         string
	ChallengeID   string
	Code          string
	BrowserSecret string
	ClientIP      string
}

// VerifyResult is returned after a valid one-time code is atomically consumed.
type VerifyResult struct {
	SessionID string
	ExpiresAt time.Time
}

// SendCode starts a browser-bound challenge only for a matched reservation or indexed booking phone.
// An empty token is the phone directory scope. An unmatched phone gets a decoy challenge and no text.
func (s *Service) SendCode(ctx context.Context, in SendCodeInput) (SendCodeResult, error) {
	return s.sendCode(ctx, in, checkoutScope{})
}

func (s *Service) sendCode(ctx context.Context, in SendCodeInput, checkout checkoutScope) (SendCodeResult, error) {
	normPhone, ok := bookings.NormalizePhone(in.Phone)
	if !ok {
		return SendCodeResult{}, ErrInvalidPhone
	}
	if s.store == nil || s.bookings == nil || s.otp == nil {
		return SendCodeResult{}, ErrUnavailable
	}
	now := s.now()
	browserSecret := in.BrowserSecret
	if !validBrowserSecret(browserSecret) {
		var err error
		browserSecret, err = randomToken()
		if err != nil {
			return SendCodeResult{}, err
		}
	}
	browserHash := Hash("browser:" + browserSecret)
	phoneHash := bookings.HashPhone(normPhone)
	tokenHash := checkout.scopeHash(in.Token)

	// Check cooldown and send caps before revealing anything about token/phone match.
	cdScope := Hash("sms:cd:" + tokenHash + ":" + browserHash)
	until := now.Add(ResendCooldown)
	claimed, err := s.store.ClaimCooldown(ctx, cdScope, now, until)
	if err != nil {
		return SendCodeResult{}, err
	}
	if !claimed {
		active, err := s.store.CooldownUntil(ctx, cdScope, now)
		if err != nil {
			return SendCodeResult{}, err
		}
		return SendCodeResult{}, &CooldownError{RetryAfter: active.Sub(now)}
	}
	scopes := sendScopes(tokenHash, phoneHash, in.ClientIP)
	if err := s.reserveLimits(ctx, scopes, now); err != nil {
		return SendCodeResult{}, err
	}

	challengeID, err := randomToken()
	if err != nil {
		return SendCodeResult{}, err
	}
	generic := SendCodeResult{
		ChallengeID:   challengeID,
		BrowserSecret: browserSecret,
		ExpiresIn:     ChallengeTTL,
		ResendAfter:   ResendCooldown,
	}

	var b bookings.Booking
	matched := true
	if checkout.holdID != "" {
		if err := checkout.requirePending(ctx, s.now); err != nil {
			return SendCodeResult{}, err
		}
	} else {
		b, matched, err = s.eligibleSend(ctx, in.Token, tokenHash, normPhone, phoneHash, now)
		if err != nil {
			return generic, ErrUnavailable
		}
	}

	chalKey := challengeKey(tokenHash, browserHash)
	chal := Challenge{
		ChallengeIDHash:   Hash(challengeID),
		BookingID:         b.ID,
		TokenHash:         tokenHash,
		PhoneHash:         phoneHash,
		BrowserHash:       browserHash,
		ProviderReference: fmt.Sprintf("%012d-%s", now.Unix(), Hash("notify:"+challengeID)),
		MaxGuesses:        MaxGuessesPerChallenge,
		ExpiresAt:         now.Add(ChallengeTTL),
	}
	if !matched {
		chal.ProviderReference = ""
	}
	if err := s.store.PutChallenge(ctx, chalKey, chal); err != nil {
		return generic, ErrUnavailable
	}
	if !matched {
		return generic, nil
	}
	if err := s.store.RecordCodeConsent(ctx, CodeConsent{
		Reference: chal.ProviderReference, PhoneHash: phoneHash, Version: verificationDisclosureVersion,
		RequestedAt: now, ExpiresAt: now.Add(consentTTL),
	}); err != nil {
		_ = s.store.DeleteChallenge(ctx, chalKey, chal.ChallengeIDHash)
		return generic, ErrUnavailable
	}
	if err := s.otp.Start(ctx, E164US(normPhone), chal.ProviderReference); err != nil {
		// Fail closed on an uncertain send. Conditional cleanup cannot delete a newer challenge.
		_ = s.store.DeleteChallenge(ctx, chalKey, chal.ChallengeIDHash)
		return generic, ErrUnavailable
	}
	return generic, nil
}

// VerifyCode validates a single-use SMS code against the requesting browser, phone number, and reservation,
// atomically consumes the challenge, and issues an expiring server-validated session.
func (s *Service) VerifyCode(ctx context.Context, in VerifyCodeInput) (VerifyResult, error) {
	return s.verifyCode(ctx, in, checkoutScope{})
}

func (s *Service) verifyCode(ctx context.Context, in VerifyCodeInput, checkout checkoutScope) (VerifyResult, error) {
	normPhone, ok := bookings.NormalizePhone(in.Phone)
	if !ok {
		return VerifyResult{}, ErrInvalidPhone
	}
	normCode, codeOK := NormalizeCode(in.Code)
	if !codeOK || strings.TrimSpace(in.ChallengeID) == "" {
		return VerifyResult{}, ErrInvalidCode
	}
	if s.store == nil || s.bookings == nil || s.otp == nil {
		return VerifyResult{}, ErrUnavailable
	}
	now := s.now()
	phoneHash := bookings.HashPhone(normPhone)
	tokenHash := checkout.scopeHash(in.Token)
	if in.ClientIP != "" {
		ipScope := rateScope{key: Hash("sms:verify:ip:" + in.ClientIP), limit: MaxVerifyFailuresPerScope}
		if err := s.reserveLimits(ctx, []rateScope{ipScope}, now); err != nil {
			return VerifyResult{}, err
		}
	}
	fail := func() (VerifyResult, error) {
		return VerifyResult{}, ErrInvalidCode
	}
	if !validBrowserSecret(in.BrowserSecret) {
		return fail()
	}
	browserHash := Hash("browser:" + in.BrowserSecret)
	chalKey := challengeKey(tokenHash, browserHash)
	chal, err := s.store.GetChallenge(ctx, chalKey, now)
	if errors.Is(err, ErrNotFound) {
		return fail()
	}
	if err != nil {
		return VerifyResult{}, err
	}
	cidHash := Hash(in.ChallengeID)
	if !equal(chal.ChallengeIDHash, cidHash) || !equal(chal.TokenHash, tokenHash) ||
		!equal(chal.PhoneHash, phoneHash) || !equal(chal.BrowserHash, browserHash) {
		return fail()
	}
	// Only requests bound to this browser, phone and challenge can charge the shared budgets.
	if err := s.reserveLimits(ctx, verifyScopes(tokenHash, phoneHash), now); err != nil {
		return VerifyResult{}, err
	}
	// Reserve guesses for real and decoy challenges alike. Per-challenge exhaustion is always
	// an invalid code on the wire. Only the shared request limits can return a throttle.
	if _, err := s.store.BumpChallengeGuess(ctx, chalKey, cidHash, now); err != nil {
		if errors.Is(err, ErrNotFound) {
			return fail()
		}
		return VerifyResult{}, err
	}
	if chal.ProviderReference == "" {
		return fail()
	}
	if checkout.holdID != "" {
		if err := checkout.requirePending(ctx, s.now); err != nil {
			return VerifyResult{}, err
		}
	} else if in.Token != "" {
		b, matched, err := s.matchBookingPhone(ctx, in.Token, tokenHash, normPhone, now)
		if err != nil {
			return VerifyResult{}, ErrCodeCheckUnavailable
		}
		if !matched || !equal(chal.BookingID, b.ID) {
			return fail()
		}
	}
	valid, err := s.otp.Check(ctx, E164US(normPhone), chal.ProviderReference, normCode)
	if err != nil {
		return VerifyResult{}, ErrCodeCheckUnavailable
	}
	if !valid {
		return fail()
	}
	// Only one caller can consume this challenge, including if the provider accepts simultaneous checks.
	if err := s.store.ConsumeChallenge(ctx, chalKey, cidHash, s.now()); err != nil {
		if errors.Is(err, ErrNotFound) {
			return fail()
		}
		return VerifyResult{}, err
	}

	sess := Session{BookingID: chal.BookingID, TokenHash: tokenHash, PhoneHash: phoneHash}
	ttl := SessionTTL
	if checkout.holdID != "" {
		if err := checkout.requirePending(ctx, s.now); err != nil {
			return VerifyResult{}, err
		}
		sess.BrowserHash = browserHash
		ttl = CheckoutGrantTTL
	} else if in.Token == "" {
		ttl = DirectoryTTL
	}
	return s.issueSession(ctx, sess, ttl)
}

func (s *Service) issueSession(ctx context.Context, sess Session, ttl time.Duration) (VerifyResult, error) {
	id, err := randomToken()
	if err != nil {
		return VerifyResult{}, err
	}
	sess.ExpiresAt = s.now().Add(ttl)
	if err := s.store.PutSession(ctx, Hash(id), sess); err != nil {
		return VerifyResult{}, err
	}
	return VerifyResult{SessionID: id, ExpiresAt: sess.ExpiresAt}, nil
}

// DirectoryEntry lists an existing reservation for a verified phone. Selection creates its own booking session.
type DirectoryEntry struct {
	Token   string `json:"token"`
	Date    string `json:"date"`
	Product string `json:"product"`
}

// Directory returns the reservations authorized by the verified directory cookie, never by phone input alone.
func (s *Service) Directory(ctx context.Context, sessionID string) ([]DirectoryEntry, error) {
	sess, err := s.directorySession(ctx, sessionID)
	if err != nil {
		return nil, err
	}
	return s.directoryEntries(ctx, sess.PhoneHash, s.now())
}

// OpenFromDirectory exchanges a phone-directory grant for a single reservation session after a fresh phone check.
func (s *Service) OpenFromDirectory(ctx context.Context, sessionID, token string) (VerifyResult, error) {
	sess, err := s.directorySession(ctx, sessionID)
	if err != nil {
		return VerifyResult{}, err
	}
	id, ok := bookings.ParseManageToken(token)
	if !ok {
		return VerifyResult{}, ErrUnauthorized
	}
	b, err := s.bookings.Get(ctx, id)
	if errors.Is(err, bookings.ErrNotFound) {
		return VerifyResult{}, ErrUnauthorized
	}
	if err != nil {
		return VerifyResult{}, err
	}
	tokenHash := reservationTokenHash(token)
	if !isDiscoverable(b, s.now()) || !equal(b.ManageTokenHash, tokenHash) || !equal(bookings.HashPhone(b.Contact.Phone), sess.PhoneHash) {
		return VerifyResult{}, ErrUnauthorized
	}
	if err := s.store.ConsumeDirectory(ctx, Hash(sessionID), s.now()); err != nil {
		if errors.Is(err, ErrNotFound) {
			return VerifyResult{}, ErrUnauthorized
		}
		return VerifyResult{}, err
	}
	return s.issueSession(ctx, Session{BookingID: id, TokenHash: tokenHash, PhoneHash: sess.PhoneHash}, SessionTTL)
}

func (s *Service) directorySession(ctx context.Context, id string) (Session, error) {
	if !validBrowserSecret(id) || s.store == nil || s.bookings == nil {
		return Session{}, ErrUnauthorized
	}
	sess, err := s.store.GetSession(ctx, Hash(id), s.now())
	if errors.Is(err, ErrNotFound) {
		return Session{}, ErrUnauthorized
	}
	if err != nil {
		return Session{}, err
	}
	if sess.BookingID != "" || sess.TokenHash != "" || sess.PhoneHash == "" {
		return Session{}, ErrUnauthorized
	}
	return sess, nil
}

// LogoutDirectory revokes only a directory grant, never an unrelated booking session.
func (s *Service) LogoutDirectory(ctx context.Context, sessionID string) error {
	_, err := s.directorySession(ctx, sessionID)
	if errors.Is(err, ErrUnauthorized) {
		return nil
	}
	if err != nil {
		return err
	}
	return s.Logout(ctx, sessionID)
}

func (s *Service) directoryEntries(ctx context.Context, phoneHash string, now time.Time) ([]DirectoryEntry, error) {
	list, err := s.bookings.ListByPhone(ctx, phoneHash)
	if err != nil {
		return nil, err
	}
	out := make([]DirectoryEntry, 0, len(list))
	for _, b := range list {
		if !isDiscoverable(b, now) || !equal(bookings.HashPhone(b.Contact.Phone), phoneHash) {
			continue
		}
		token, _, err := s.bookings.ManageToken(ctx, b.ID)
		if errors.Is(err, bookings.ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if equal(reservationTokenHash(token), b.ManageTokenHash) {
			out = append(out, DirectoryEntry{Token: token, Date: b.Trip.DropoffDate.String(), Product: b.Product})
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Date < out[j].Date })
	return out, nil
}

func (s *Service) eligibleSend(ctx context.Context, token, tokenHash, normPhone, phoneHash string, now time.Time) (bookings.Booking, bool, error) {
	if token != "" {
		return s.matchBookingPhone(ctx, token, tokenHash, normPhone, now)
	}
	list, err := s.bookings.ListByPhone(ctx, phoneHash)
	if err != nil {
		return bookings.Booking{}, false, err
	}
	for _, b := range list {
		if isDiscoverable(b, now) && equal(bookings.HashPhone(b.Contact.Phone), phoneHash) {
			return bookings.Booking{}, true, nil
		}
	}
	return bookings.Booking{}, false, nil
}

func isDiscoverable(b bookings.Booking, now time.Time) bool {
	if b.ManageTokenHash == "" || !b.ManageExpiresAt.After(now) {
		return false
	}
	switch b.Status {
	case bookings.StatusPendingPayment, bookings.StatusExpired, bookings.StatusFailed:
		return false
	}
	return true
}

func equal(a, b string) bool {
	return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}

func reservationTokenHash(token string) string {
	if token == "" {
		return ""
	}
	return bookings.HashManageToken(token)
}

// VerifySession checks that sessionID is a live server-validated session specifically bound to token's booking
// and that booking's current phone number. Any other booking requires its own authorization.
func (s *Service) VerifySession(ctx context.Context, sessionID, token string) (bookings.Booking, error) {
	bookingID, ok := bookings.ParseManageToken(token)
	if !ok {
		return bookings.Booking{}, ErrUnauthorized
	}
	return s.verifyBookingSession(ctx, sessionID, bookingID, bookings.HashManageToken(token))
}

// VerifyCheckoutSession validates a booking session presented only to the booking receipt endpoint.
// A directory grant or a session for another booking cannot authorize the receipt.
func (s *Service) VerifyCheckoutSession(ctx context.Context, sessionID, bookingID string) (bookings.Booking, error) {
	return s.verifyBookingSession(ctx, sessionID, bookingID, "")
}

func (s *Service) verifyBookingSession(ctx context.Context, sessionID, bookingID, tokenHash string) (bookings.Booking, error) {
	if s.store == nil || s.bookings == nil {
		return bookings.Booking{}, ErrUnavailable
	}
	if strings.TrimSpace(sessionID) == "" {
		return bookings.Booking{}, ErrUnauthorized
	}
	now := s.now()
	sess, err := s.store.GetSession(ctx, Hash(sessionID), now)
	if errors.Is(err, ErrNotFound) {
		return bookings.Booking{}, ErrUnauthorized
	}
	if err != nil {
		return bookings.Booking{}, err
	}
	if !equal(sess.BookingID, bookingID) || sess.TokenHash == "" || sess.BrowserHash != "" ||
		(tokenHash != "" && !equal(sess.TokenHash, tokenHash)) {
		return bookings.Booking{}, ErrUnauthorized
	}
	b, err := s.bookings.Get(ctx, bookingID)
	if errors.Is(err, bookings.ErrNotFound) {
		return bookings.Booking{}, ErrNotFound
	}
	if err != nil {
		return bookings.Booking{}, err
	}
	if b.ManageTokenHash == "" ||
		!equal(b.ManageTokenHash, sess.TokenHash) ||
		!b.ManageExpiresAt.After(now) {
		return bookings.Booking{}, ErrNotFound
	}
	if subtle.ConstantTimeCompare([]byte(bookings.HashPhone(b.Contact.Phone)), []byte(sess.PhoneHash)) != 1 {
		return bookings.Booking{}, ErrUnauthorized
	}
	return b, nil
}

// Logout ends a customer manage session on the server.
func (s *Service) Logout(ctx context.Context, sessionID string) error {
	if s.store == nil || strings.TrimSpace(sessionID) == "" {
		return nil
	}
	return s.store.DeleteSession(ctx, Hash(sessionID))
}

// DevOutbox lists recent fake SMS messages stored in dev/local. Callers must gate this behind admin auth
// and non-production stage checks.
func (s *Service) DevOutbox(ctx context.Context, limit int) ([]DevRecord, error) {
	if s.store == nil {
		return nil, ErrUnavailable
	}
	return s.store.ListDevSMS(ctx, s.now(), limit)
}

func (s *Service) matchBookingPhone(ctx context.Context, token, tokenHash, normPhone string, now time.Time) (bookings.Booking, bool, error) {
	bookingID, ok := bookings.ParseManageToken(token)
	if !ok {
		return bookings.Booking{}, false, nil
	}
	b, err := s.bookings.Get(ctx, bookingID)
	if errors.Is(err, bookings.ErrNotFound) {
		return bookings.Booking{}, false, nil
	}
	if err != nil {
		return bookings.Booking{}, false, err
	}
	if b.ManageTokenHash == "" ||
		subtle.ConstantTimeCompare([]byte(b.ManageTokenHash), []byte(tokenHash)) != 1 ||
		!b.ManageExpiresAt.After(now) {
		return bookings.Booking{}, false, nil
	}
	bookingPhone, ok := bookings.NormalizePhone(b.Contact.Phone)
	if !ok || subtle.ConstantTimeCompare([]byte(bookingPhone), []byte(normPhone)) != 1 {
		return bookings.Booking{}, false, nil
	}
	return b, true, nil
}

type rateScope struct {
	key   string
	limit int
}

func sendScopes(tokenHash, phoneHash, clientIP string) []rateScope {
	scopes := []rateScope{{key: Hash("sms:send:phone:" + phoneHash), limit: MaxSendsPerPhone}}
	if tokenHash != "" {
		scopes = append(scopes, rateScope{key: Hash("sms:send:tok:" + tokenHash), limit: MaxSendsPerBooking})
	}
	if clientIP != "" {
		scopes = append(scopes, rateScope{key: Hash("sms:send:ip:" + clientIP), limit: MaxSendsPerIP})
	}
	return scopes
}

func verifyScopes(tokenHash, phoneHash string) []rateScope {
	scopes := []rateScope{{key: Hash("sms:verify:phone:" + phoneHash), limit: MaxVerifyFailuresPerScope}}
	if tokenHash != "" {
		scopes = append(scopes, rateScope{key: Hash("sms:verify:tok:" + tokenHash), limit: MaxVerifyFailuresPerScope})
	}
	return scopes
}

// reserveLimits counts before any send or check. Racing requests only proceed when their atomic count is in bounds.
func (s *Service) reserveLimits(ctx context.Context, scopes []rateScope, now time.Time) error {
	for i := len(scopes) - 1; i >= 0; i-- {
		sc := scopes[i]
		n, err := s.store.Attempts(ctx, sc.key, now)
		if err != nil {
			return err
		}
		if n >= sc.limit {
			return ErrTooManyAttempts
		}
		n, err = s.store.RecordAttempt(ctx, sc.key, now, RateWindow)
		if err != nil {
			return err
		}
		if n > sc.limit {
			return ErrTooManyAttempts
		}
	}
	return nil
}

func challengeKey(bookingID, browserHash string) string {
	return Hash("chal:" + bookingID + ":" + browserHash)
}

func validBrowserSecret(s string) bool {
	if len(s) != 43 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', c == '-', c == '_':
		default:
			return false
		}
	}
	return true
}
