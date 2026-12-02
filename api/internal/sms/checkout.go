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
