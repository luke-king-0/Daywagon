package sms

import (
	"context"
	"errors"
	"time"

	"github.com/luke-king-0/Daywagon/api/internal/bookings"
	"github.com/luke-king-0/Daywagon/api/internal/stock"
)

type checkoutScope struct {
	holds  stock.Store
	holdID string
}

func (c checkoutScope) scopeHash(reservationToken string) string {
	if c.holdID != "" {
		return Hash("checkout-hold:" + c.holdID)
	}
	return reservationTokenHash(reservationToken)
}

func (c checkoutScope) requirePending(ctx context.Context, now func() time.Time) error {
	if c.holds == nil {
		return ErrUnavailable
	}
	h, err := c.holds.Get(ctx, c.holdID)
	if errors.Is(err, stock.ErrNotFound) {
		return ErrHoldExpired
	}
	if err != nil {
		return err
	}
	if h.Status != stock.StatusPending || !h.ExpiresAt.After(now()) {
		return ErrHoldExpired
	}
	return nil
}

// AuthorizeCheckout checks a live grant for this hold, phone, and browser. It does not consume the grant
// or depend on the hold's current status, so an authorized retry can still replay its exact booking.
func (s *Service) AuthorizeCheckout(ctx context.Context, sessionID, browserSecret, holdID, phone string) error {
	if s == nil || s.store == nil || !validBrowserSecret(sessionID) || !validBrowserSecret(browserSecret) || !stock.ValidID(holdID) {
		return ErrUnauthorized
	}
	norm, ok := bookings.NormalizePhone(phone)
	if !ok {
		return ErrUnauthorized
	}
	sess, err := s.store.GetSession(ctx, Hash(sessionID), s.now())
	if errors.Is(err, ErrNotFound) {
		return ErrUnauthorized
	}
	if err != nil {
		return err
	}
	if sess.BookingID != "" || !equal(sess.TokenHash, (checkoutScope{holdID: holdID}).scopeHash("")) ||
		!equal(sess.PhoneHash, bookings.HashPhone(norm)) || !equal(sess.BrowserHash, Hash("browser:"+browserSecret)) {
		return ErrUnauthorized
	}
	return nil
}

// SendCheckoutCode starts a challenge for the entered phone only when the hold is still live.
func (s *Service) SendCheckoutCode(ctx context.Context, holds stock.Store, holdID string, in SendCodeInput) (SendCodeResult, error) {
	if !stock.ValidID(holdID) {
		return SendCodeResult{}, ErrHoldExpired
	}
	return s.sendCode(ctx, in, checkoutScope{holds: holds, holdID: holdID})
}

// VerifyCheckoutCode consumes a code for a live hold and authorizes checkout from that browser.
func (s *Service) VerifyCheckoutCode(ctx context.Context, holds stock.Store, holdID string, in VerifyCodeInput) (VerifyResult, error) {
	if !stock.ValidID(holdID) {
		return VerifyResult{}, ErrHoldExpired
	}
	return s.verifyCode(ctx, in, checkoutScope{holds: holds, holdID: holdID})
}

// OpenReceipt exchanges the original browser's checkout proofs for a session limited to
// this reservation. A forwarded receipt or an expired phone verification returns to sign-in.
func (s *Service) OpenReceipt(ctx context.Context, id, receiptKey, grant, browser string) (string, VerifyResult, error) {
	if s == nil || s.bookings == nil || !bookings.ValidID(id) || len(receiptKey) != 64 || !validBrowserSecret(grant) || !validBrowserSecret(browser) {
		return "", VerifyResult{}, ErrUnauthorized
	}
	b, err := s.bookings.Get(ctx, id)
	if errors.Is(err, bookings.ErrNotFound) {
		return "", VerifyResult{}, ErrUnauthorized
	}
	if err != nil {
		return "", VerifyResult{}, err
	}
	expires, err := time.Parse(time.RFC3339, b.CheckoutExpiresAt)
	if err != nil || !s.now().Before(expires.Add(bookings.ManagePublicWindow)) || !equal(b.CheckoutReturnKey, receiptKey) || !isDiscoverable(b, s.now()) {
		return "", VerifyResult{}, ErrUnauthorized
	}
	if err := s.AuthorizeCheckout(ctx, grant, browser, b.HoldID, b.Contact.Phone); err != nil {
		return "", VerifyResult{}, err
	}
	token, err := s.receiptManageToken(ctx, b)
	if err != nil {
		return "", VerifyResult{}, err
	}
	sessionID, err := randomToken()
	if err != nil {
		return "", VerifyResult{}, err
	}
	now := s.now()
	scope := Session{
		TokenHash: (checkoutScope{holdID: b.HoldID}).scopeHash(""),
		PhoneHash: bookings.HashPhone(b.Contact.Phone), BrowserHash: Hash("browser:" + browser),
	}
	session := Session{BookingID: id, TokenHash: b.ManageTokenHash, PhoneHash: scope.PhoneHash, ExpiresAt: now.Add(SessionTTL)}
	if err := s.store.ExchangeCheckout(ctx, Hash(grant), scope, now, Hash(sessionID), session); err != nil {
		if errors.Is(err, ErrNotFound) {
			return "", VerifyResult{}, ErrUnauthorized
		}
		return "", VerifyResult{}, err
	}
	return token, VerifyResult{SessionID: sessionID, ExpiresAt: session.ExpiresAt}, nil
}

// OpenReceiptSession uses an existing receipt-scoped booking session without renewing it.
func (s *Service) OpenReceiptSession(ctx context.Context, id, sessionID string) (string, error) {
	if s == nil || !bookings.ValidID(id) || !validBrowserSecret(sessionID) {
		return "", ErrUnauthorized
	}
	b, err := s.VerifyCheckoutSession(ctx, sessionID, id)
	if errors.Is(err, ErrNotFound) {
		return "", ErrUnauthorized
	}
	if err != nil {
		return "", err
	}
	return s.receiptManageToken(ctx, b)
}

func (s *Service) receiptManageToken(ctx context.Context, b bookings.Booking) (string, error) {
	token, _, err := s.bookings.ManageToken(ctx, b.ID)
	if errors.Is(err, bookings.ErrNotFound) {
		return "", ErrUnauthorized
	}
	if err != nil {
		return "", err
	}
	if id, ok := bookings.ParseManageToken(token); !ok || id != b.ID || !equal(reservationTokenHash(token), b.ManageTokenHash) {
		return "", ErrUnauthorized
	}
	return token, nil
}
