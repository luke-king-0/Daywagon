package sms

import (
	"context"
	"crypto/subtle"
	"errors"
	"sort"
	"strings"
	"time"

	"github.com/luke-king-0/ReadyBorrow/api/internal/bookings"
	"github.com/luke-king-0/ReadyBorrow/api/internal/calendar"
)

// Service runs customer reservation lookup, phone-verified sign-in codes, session validation,
// opt-out keyword handling, and consent-based confirmations and day-before reminders.
// Nothing in this package logs phone numbers, codes, tokens or session ids.
type Service struct {
	store          Store
	bookings       bookings.Store
	sender         Sender
	now            func() time.Time
	supportContact string
}

// NewService creates a Service over store, bookingStore and sender. now defaults to time.Now.
func NewService(store Store, bookingStore bookings.Store, sender Sender, now func() time.Time) *Service {
	if now == nil {
		now = time.Now
	}
	return &Service{store: store, bookings: bookingStore, sender: sender, now: now}
}

// SetSupportContact configures the contact info included in HELP replies.
func (s *Service) SetSupportContact(contact string) { s.supportContact = contact }

// SetNow overrides the clock for tests.
func (s *Service) SetNow(now func() time.Time) {
	if now == nil {
		now = time.Now
	}
	s.now = now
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

// Lookup finds active reservations for rawPhone and texts one sign-in link message if any exist and the
// number has not opted out. Callers always return a generic success response to prevent enumeration.
func (s *Service) Lookup(ctx context.Context, rawPhone, baseURL, clientIP string) error {
	normPhone, ok := bookings.NormalizePhone(rawPhone)
	if !ok {
		return ErrInvalidPhone
	}
	if s.store == nil || s.bookings == nil || s.sender == nil {
		return ErrUnavailable
	}
	now := s.now()
	phoneHash := bookings.HashPhone(normPhone)
	scopes := lookupScopes(phoneHash, clientIP)
	if err := s.reserveLimits(ctx, scopes, now); err != nil {
		return err
	}
	optedOut, err := s.store.IsOptedOut(ctx, phoneHash)
	if err != nil {
		return err
	}
	if optedOut {
		return nil
	}
	list, err := s.bookings.ListByPhone(ctx, phoneHash)
	if err != nil {
		return err
	}
	links := s.lookupLinks(ctx, list, baseURL, now)
	if len(links) == 0 {
		return nil
	}
	msg := Message{
		To:   E164US(normPhone),
		Body: LookupMessage(links),
		Kind: KindLookup,
	}
	if _, err := s.sender.Send(ctx, msg); err != nil {
		return ErrUnavailable
	}
	return nil
}

func (s *Service) lookupLinks(ctx context.Context, list []bookings.Booking, baseURL string, now time.Time) []LookupLink {
	base := strings.TrimRight(baseURL, "/")
	today := calendar.DefaultConfig().Today(now)
	type candidate struct {
		booking  bookings.Booking
		token    string
		upcoming bool
	}
	var cands []candidate
	for _, b := range list {
		if b.ManageTokenHash == "" || !b.ManageExpiresAt.After(now) {
			continue
		}
		switch b.Status {
		case bookings.StatusPendingPayment, bookings.StatusExpired, bookings.StatusFailed:
			continue
		}
		tok, _, err := s.bookings.ManageToken(ctx, b.ID)
		if err != nil {
			continue
		}
		upcoming := b.Status != bookings.StatusCancelled && b.Status != bookings.StatusDeclined && b.Status != bookings.StatusCollected && b.Trip.PickupDate >= today
		cands = append(cands, candidate{booking: b, token: tok, upcoming: upcoming})
	}
	sort.Slice(cands, func(i, j int) bool {
		if cands[i].upcoming != cands[j].upcoming {
			return cands[i].upcoming
		}
		if cands[i].upcoming {
			return cands[i].booking.Trip.DropoffDate < cands[j].booking.Trip.DropoffDate
		}
		return cands[i].booking.CreatedAt > cands[j].booking.CreatedAt
	})
	if len(cands) > maxLookupLinks {
		cands = cands[:maxLookupLinks]
	}
	links := make([]LookupLink, 0, len(cands))
	for _, c := range cands {
		links = append(links, LookupLink{
			DateLabel: formatDay(c.booking.Trip.DropoffDate.String()),
			URL:       base + "/?manage=" + c.token,
		})
	}
	return links
}

// SendCode binds a new 6-digit single-use SMS code to (browser, phone, reservation) when the token and phone match
// a live booking. Any previous challenge for that browser and booking is overwritten (invalidated). When the token
// or phone does not match, or the number opted out, no SMS is sent and an identical generic result is returned.
func (s *Service) SendCode(ctx context.Context, in SendCodeInput) (SendCodeResult, error) {
	normPhone, ok := bookings.NormalizePhone(in.Phone)
	if !ok {
		return SendCodeResult{}, ErrInvalidPhone
	}
	if s.store == nil || s.bookings == nil || s.sender == nil {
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
	tokenHash := bookings.HashManageToken(in.Token)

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

	b, matched, err := s.matchBookingPhone(ctx, in.Token, tokenHash, normPhone, now)
	if err != nil {
		return SendCodeResult{}, err
	}
	if !matched {
		return generic, nil
	}
	optedOut, err := s.store.IsOptedOut(ctx, phoneHash)
	if err != nil {
		return SendCodeResult{}, err
	}
	if optedOut {
		return generic, nil
	}

	code, err := randomCode()
	if err != nil {
		return SendCodeResult{}, err
	}
	chalKey := challengeKey(b.ID, browserHash)
	chal := Challenge{
		ChallengeIDHash: Hash(challengeID),
		BookingID:       b.ID,
		TokenHash:       tokenHash,
		PhoneHash:       phoneHash,
		BrowserHash:     browserHash,
		CodeHash:        codeDigest(challengeID, b.ID, normPhone, code),
		Guesses:         0,
		MaxGuesses:      MaxGuessesPerChallenge,
		ExpiresAt:       now.Add(ChallengeTTL),
	}
	if err := s.store.PutChallenge(ctx, chalKey, chal); err != nil {
		return SendCodeResult{}, err
	}
	msg := Message{
		To:        E164US(normPhone),
		Body:      OTPMessage(code),
		Kind:      KindOTP,
		BookingID: b.ID,
	}
	if _, err := s.sender.Send(ctx, msg); err != nil {
		// The delivered status of an ambiguous send is unknown. Never accept its code.
		_ = s.store.DeleteChallenge(ctx, chalKey, chal.ChallengeIDHash)
		_ = s.store.ReleaseCooldown(ctx, cdScope, until)
		return generic, ErrUnavailable
	}
	return generic, nil
}

// VerifyCode validates a single-use SMS code against the requesting browser, phone number, and reservation,
// atomically consumes the challenge, and issues an expiring server-validated session.
func (s *Service) VerifyCode(ctx context.Context, in VerifyCodeInput) (VerifyResult, error) {
	normPhone, ok := bookings.NormalizePhone(in.Phone)
	if !ok {
		return VerifyResult{}, ErrInvalidPhone
	}
	normCode, codeOK := NormalizeCode(in.Code)
	if !codeOK || strings.TrimSpace(in.ChallengeID) == "" {
		return VerifyResult{}, ErrInvalidCode
	}
	if s.store == nil || s.bookings == nil {
		return VerifyResult{}, ErrUnavailable
	}
	now := s.now()
	phoneHash := bookings.HashPhone(normPhone)
	tokenHash := bookings.HashManageToken(in.Token)
	scopes := verifyScopes(tokenHash, phoneHash, in.ClientIP)
	if err := s.reserveLimits(ctx, scopes, now); err != nil {
		return VerifyResult{}, err
	}
	fail := func() (VerifyResult, error) {
		return VerifyResult{}, ErrInvalidCode
	}
	if !validBrowserSecret(in.BrowserSecret) {
		return fail()
	}
	b, matched, err := s.matchBookingPhone(ctx, in.Token, tokenHash, normPhone, now)
	if err != nil {
		return VerifyResult{}, err
	}
	if !matched {
		return fail()
	}

	browserHash := Hash("browser:" + in.BrowserSecret)
	chalKey := challengeKey(b.ID, browserHash)
	chal, err := s.store.GetChallenge(ctx, chalKey, now)
	if errors.Is(err, ErrNotFound) {
		return fail()
	}
	if err != nil {
		return VerifyResult{}, err
	}

	cidHash := Hash(in.ChallengeID)
	if subtle.ConstantTimeCompare([]byte(chal.ChallengeIDHash), []byte(cidHash)) != 1 ||
		subtle.ConstantTimeCompare([]byte(chal.BookingID), []byte(b.ID)) != 1 ||
		subtle.ConstantTimeCompare([]byte(chal.TokenHash), []byte(tokenHash)) != 1 ||
		subtle.ConstantTimeCompare([]byte(chal.PhoneHash), []byte(phoneHash)) != 1 ||
		subtle.ConstantTimeCompare([]byte(chal.BrowserHash), []byte(browserHash)) != 1 {
		return fail()
	}
	if chal.Guesses >= chal.MaxGuesses {
		return VerifyResult{}, ErrTooManyAttempts
	}

	wantDigest := codeDigest(in.ChallengeID, b.ID, normPhone, normCode)
	if subtle.ConstantTimeCompare([]byte(chal.CodeHash), []byte(wantDigest)) != 1 {
		guesses, berr := s.store.BumpChallengeGuess(ctx, chalKey, cidHash, now)
		if berr == nil && guesses >= chal.MaxGuesses {
			return VerifyResult{}, ErrTooManyAttempts
		}
		return VerifyResult{}, ErrInvalidCode
	}

	// Single-use atomic consumption prevents concurrent or sequential replay.
	if err := s.store.ConsumeChallenge(ctx, chalKey, cidHash, now); err != nil {
		if errors.Is(err, ErrNotFound) {
			return fail()
		}
		return VerifyResult{}, err
	}

	sessionID, err := randomToken()
	if err != nil {
		return VerifyResult{}, err
	}
	expiresAt := now.Add(SessionTTL)
	sess := Session{
		BookingID: b.ID,
		TokenHash: tokenHash,
		PhoneHash: phoneHash,
		ExpiresAt: expiresAt,
	}
	if err := s.store.PutSession(ctx, Hash(sessionID), sess); err != nil {
		return VerifyResult{}, err
	}
	return VerifyResult{SessionID: sessionID, ExpiresAt: expiresAt}, nil
}

// VerifySession checks that sessionID is a live server-validated session specifically bound to token's booking
// and that booking's current phone number. Any other booking requires its own authorization.
func (s *Service) VerifySession(ctx context.Context, sessionID, token string) (bookings.Booking, error) {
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
	bookingID, ok := bookings.ParseManageToken(token)
	if !ok {
		return bookings.Booking{}, ErrUnauthorized
	}
	tokenHash := bookings.HashManageToken(token)
	if subtle.ConstantTimeCompare([]byte(sess.BookingID), []byte(bookingID)) != 1 ||
		subtle.ConstantTimeCompare([]byte(sess.TokenHash), []byte(tokenHash)) != 1 {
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
		subtle.ConstantTimeCompare([]byte(b.ManageTokenHash), []byte(tokenHash)) != 1 ||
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

// HandleInboundKeyword processes carrier-mandated STOP, START and HELP keywords and returns the reply text
// (empty when the message is not a recognized keyword).
func (s *Service) HandleInboundKeyword(ctx context.Context, rawPhone, body string) (string, error) {
	normPhone, ok := bookings.NormalizePhone(rawPhone)
	if !ok {
		return "", ErrInvalidPhone
	}
	if s.store == nil {
		return "", ErrUnavailable
	}
	kw := strings.ToUpper(strings.TrimSpace(body))
	phoneHash := bookings.HashPhone(normPhone)
	switch kw {
	case "STOP", "STOPALL", "UNSUBSCRIBE", "CANCEL", "END", "QUIT":
		if err := s.store.SetOptOut(ctx, phoneHash, true, s.now()); err != nil {
			return "", err
		}
		return StopReply(), nil
	case "START", "UNSTOP", "YES":
		if err := s.store.SetOptOut(ctx, phoneHash, false, s.now()); err != nil {
			return "", err
		}
		return StartReply(), nil
	case "HELP", "INFO":
		return HelpReply(s.supportContact), nil
	default:
		return "", nil
	}
}

// SendConfirmation texts a booking confirmation only if the customer explicitly opted in (b.SMSUpdates),
// has not opted out, and no confirmation SMS was already sent for this booking.
func (s *Service) SendConfirmation(ctx context.Context, b bookings.Booking, dropWindowLabel, manageURL string) (bool, error) {
	if !b.SMSUpdates || s.store == nil || s.sender == nil {
		return false, nil
	}
	normPhone, ok := bookings.NormalizePhone(b.Contact.Phone)
	if !ok {
		return false, nil
	}
	phoneHash := bookings.HashPhone(normPhone)
	optedOut, err := s.store.IsOptedOut(ctx, phoneHash)
	if err != nil || optedOut {
		return false, err
	}
	now := s.now()
	marker := Hash("confirm:" + b.ID)
	msg := Message{
		To:        E164US(normPhone),
		Body:      ConfirmationMessage(b, dropWindowLabel, manageURL),
		Kind:      KindConfirmation,
		BookingID: b.ID,
	}
	return s.sendNotification(ctx, marker, now, msg)
}

// SendDayBeforeReminder texts a day-before reminder for one stop leg only when the booking opted into SMS updates,
// the number is not opted out, and this (bookingId, leg, date) reminder has not yet been sent.
func (s *Service) SendDayBeforeReminder(ctx context.Context, b bookings.Booking, leg string, stopDate calendar.Date, windowLabel, manageURL string) (bool, error) {
	if !b.SMSUpdates || s.store == nil || s.sender == nil {
		return false, nil
	}
	normPhone, ok := bookings.NormalizePhone(b.Contact.Phone)
	if !ok {
		return false, nil
	}
	phoneHash := bookings.HashPhone(normPhone)
	optedOut, err := s.store.IsOptedOut(ctx, phoneHash)
	if err != nil || optedOut {
		return false, err
	}
	now := s.now()
	marker := Hash("reminder:" + b.ID + ":" + leg + ":" + stopDate.String())
	kind := KindReminderPickup
	if leg == bookings.LegDropoff {
		kind = KindReminderDropoff
	}
	msg := Message{
		To:        E164US(normPhone),
		Body:      ReminderMessage(b, leg, windowLabel, manageURL),
		Kind:      kind,
		BookingID: b.ID,
	}
	return s.sendNotification(ctx, marker, now, msg)
}

// Claim before contacting the provider so overlapping sweeps and webhook deliveries cannot double-send.
func (s *Service) sendNotification(ctx context.Context, marker string, now time.Time, msg Message) (bool, error) {
	claimed, err := s.store.MarkNotificationSent(ctx, marker, now.Add(NotificationMarkerTTL))
	if err != nil || !claimed {
		return false, err
	}
	if _, err := s.sender.Send(ctx, msg); err != nil {
		// Only a definitive rejection may be retried. A timeout may already have delivered a text.
		if errors.Is(err, ErrSendNotAccepted) {
			_ = s.store.ReleaseNotification(ctx, marker)
		}
		return false, err
	}
	return true, nil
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

func lookupScopes(phoneHash, clientIP string) []rateScope {
	scopes := []rateScope{{key: Hash("sms:lookup:phone:" + phoneHash), limit: MaxLookupPerPhone}}
	if clientIP != "" {
		scopes = append(scopes, rateScope{key: Hash("sms:lookup:ip:" + clientIP), limit: MaxLookupPerIP})
	}
	return scopes
}

func sendScopes(tokenHash, phoneHash, clientIP string) []rateScope {
	scopes := []rateScope{
		{key: Hash("sms:send:tok:" + tokenHash), limit: MaxSendsPerBooking},
		{key: Hash("sms:send:phone:" + phoneHash), limit: MaxSendsPerPhone},
	}
	if clientIP != "" {
		scopes = append(scopes, rateScope{key: Hash("sms:send:ip:" + clientIP), limit: MaxSendsPerIP})
	}
	return scopes
}

func verifyScopes(tokenHash, phoneHash, clientIP string) []rateScope {
	scopes := []rateScope{
		{key: Hash("sms:verify:tok:" + tokenHash), limit: MaxVerifyFailuresPerScope},
		{key: Hash("sms:verify:phone:" + phoneHash), limit: MaxVerifyFailuresPerScope},
	}
	if clientIP != "" {
		scopes = append(scopes, rateScope{key: Hash("sms:verify:ip:" + clientIP), limit: MaxVerifyFailuresPerScope})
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
