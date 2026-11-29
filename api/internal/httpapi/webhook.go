package httpapi

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"time"

	"github.com/luke-king-0/ReadyBorrow/api/internal/bookings"
	"github.com/luke-king-0/ReadyBorrow/api/internal/notify"
	"github.com/luke-king-0/ReadyBorrow/api/internal/payments"
	"github.com/luke-king-0/ReadyBorrow/api/internal/stock"
)

// maxWebhookBody caps the raw Stripe payload. Checkout events are a few KB.
const maxWebhookBody = 64 << 10

// stripeWebhook handles Checkout events. It reads the raw body itself, because the signature covers the exact
// bytes, so it avoids the JSON decoding helpers.
//
// Each event id is recorded first with a conditional write, so a duplicate delivery does nothing. If processing
// fails after that, the marker is deleted and the answer is 500, so Stripe retries. Every step below is safe to
// repeat: stock Confirm and Release are idempotent and SetStatus only moves a booking out of the expected status.
func stripeWebhook(pay payments.Checkout, store bookings.Store, holds stock.Store, notifier notify.Notifier) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if pay == nil || store == nil || holds == nil {
			unavailable(w, http.StatusServiceUnavailable)
			return
		}
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxWebhookBody))
		if err != nil {
			var tooBig *http.MaxBytesError
			if errors.As(err, &tooBig) {
				writeJSON(w, http.StatusRequestEntityTooLarge, map[string]string{"error": "payload_too_large"})
				return
			}
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_payload"})
			return
		}
		ev, err := pay.Parse(body, r.Header.Get("Stripe-Signature"))
		switch {
		case errors.Is(err, payments.ErrIgnored):
			w.WriteHeader(http.StatusOK)
			return
		case err != nil || ev.ID == "":
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_signature"})
			return
		}

		ctx, cancel := context.WithTimeout(r.Context(), webhookTimeout)
		defer cancel()
		first, err := store.MarkEvent(ctx, ev.ID)
		if err != nil {
			logErrorKind("webhook marker write failed", err)
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "webhook_failed"})
			return
		}
		if !first {
			w.WriteHeader(http.StatusOK)
			return
		}
		if err := processEvent(ctx, ev, store, holds, notifier); err != nil {
			logErrorKind("webhook processing failed", err)
			// A fresh context: the request's may be the reason processing failed.
			uctx, ucancel := context.WithTimeout(context.WithoutCancel(r.Context()), lookupTimeout)
			defer ucancel()
			if uerr := store.UnmarkEvent(uctx, ev.ID); uerr != nil {
				logErrorKind("webhook marker delete failed", uerr)
			}
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "webhook_failed"})
			return
		}
		w.WriteHeader(http.StatusOK)
	}
}

const webhookTimeout = 20 * time.Second

func processEvent(ctx context.Context, ev payments.Event, store bookings.Store, holds stock.Store, notifier notify.Notifier) error {
	var b bookings.Booking
	if bookings.ValidID(ev.BookingID) {
		var err error
		b, err = store.Get(ctx, ev.BookingID)
		if err != nil && !errors.Is(err, bookings.ErrNotFound) {
			return err
		}
		if err != nil {
			b = bookings.Booking{}
		}
	}
	if b.ID == "" {
		// Retrying would never help, so answer 200 and log the kind only.
		slog.WarnContext(ctx, "webhook for unknown booking", "kind", "unknown_booking")
		return nil
	}
	switch ev.Type {
	case payments.EventCompleted:
		return completed(ctx, ev, b, store, holds, notifier)
	case payments.EventExpired:
		return expired(ctx, b, store, holds)
	}
	return nil
}

func completed(ctx context.Context, ev payments.Event, b bookings.Booking, store bookings.Store, holds stock.Store, notifier notify.Notifier) error {
	if b.Status == bookings.StatusConfirmed || (b.Mode == bookings.ModeSetup && b.CardSaved) {
		return nil // already handled by an earlier delivery
	}
	if err := holds.Confirm(ctx, b.HoldID); err != nil {
		if !errors.Is(err, stock.ErrNotPending) {
			return err
		}
		// The hold was swept before the customer finished. Keep the dates unconfirmed and let the owner decide.
		slog.WarnContext(ctx, "webhook hold gone", "kind", "hold_not_pending")
		return markNeedsAttention(ctx, store, b)
	}
	if b.SessionID == "" && ev.SessionID != "" {
		if err := store.SetSession(ctx, b.ID, ev.SessionID); err != nil {
			return err
		}
	}

	if b.Mode == bookings.ModeSetup {
		if b.Status != bookings.StatusPendingReview {
			return markNeedsAttention(ctx, store, b)
		}
		if err := store.MarkCardSaved(ctx, b.ID); err != nil {
			return err
		}
		notifier.BookingConfirmed(ctx, b)
		return nil
	}

	if b.Status != bookings.StatusPendingPayment {
		// Paid after the booking was expired or failed, but the hold still held: not a normal confirmation.
		return markNeedsAttention(ctx, store, b)
	}
	err := store.SetStatus(ctx, b.ID, bookings.StatusPendingPayment, bookings.StatusConfirmed)
	if errors.Is(err, bookings.ErrWrongStatus) {
		// A concurrent delivery moved it. Re-read to see where it went.
		cur, gerr := store.Get(ctx, b.ID)
		if gerr != nil {
			return gerr
		}
		if cur.Status == bookings.StatusConfirmed {
			return nil
		}
		return markNeedsAttention(ctx, store, cur)
	}
	if err != nil {
		return err
	}
	notifier.BookingConfirmed(ctx, b)
	return nil
}

func expired(ctx context.Context, b bookings.Booking, store bookings.Store, holds stock.Store) error {
	if b.Status == bookings.StatusConfirmed || b.CardSaved {
		return nil // never undo a booking that went through
	}
	if err := holds.Release(ctx, b.HoldID); err != nil {
		return err
	}
	for _, from := range []string{bookings.StatusPendingPayment, bookings.StatusPendingReview} {
		if b.Status != from {
			continue
		}
		if err := store.SetStatus(ctx, b.ID, from, bookings.StatusExpired); err != nil && !errors.Is(err, bookings.ErrWrongStatus) {
			return err
		}
	}
	return nil
}

// markNeedsAttention moves the booking out of its current status. A status that already changed is left alone.
func markNeedsAttention(ctx context.Context, store bookings.Store, b bookings.Booking) error {
	if b.Status == bookings.StatusNeedsAttention {
		return nil
	}
	err := store.SetStatus(ctx, b.ID, b.Status, bookings.StatusNeedsAttention)
	if errors.Is(err, bookings.ErrWrongStatus) {
		return nil
	}
	return err
}
