package notify

import (
	"context"
	"strings"

	"github.com/luke-king-0/ReadyBorrow/api/internal/bookings"
	"github.com/luke-king-0/ReadyBorrow/api/internal/calendar"
	"github.com/luke-king-0/ReadyBorrow/api/internal/reqlog"
	"github.com/luke-king-0/ReadyBorrow/api/internal/sms"
)

// SMSNotifier implements Notifier by sending consent-based SMS booking confirmations while keeping
// email skipped until SES is verified. Failures are logged by kind only and never fail the caller.
type SMSNotifier struct {
	SMS     *sms.Service
	Store   bookings.Store
	Cal     calendar.Config
	SiteURL string
}

var _ Notifier = (*SMSNotifier)(nil)

// BookingConfirmed sends a confirmation SMS only if b.SMSUpdates is true and the number has not opted out.
func (n *SMSNotifier) BookingConfirmed(ctx context.Context, b bookings.Booking) {
	if n == nil || n.SMS == nil || !b.SMSUpdates {
		reqlog.Logger(ctx).InfoContext(ctx, "notification skipped", "event", "notification.skipped", "kind", "booking_confirmed")
		return
	}
	dropLabel := lookupWindowLabel(n.Cal.DropoffWindows(b.SelfPickup), b.Trip.DropoffWindow)
	manageURL := bookingManageURL(ctx, n.Store, n.SiteURL, b)
	sent, err := n.SMS.SendConfirmation(ctx, b, dropLabel, manageURL)
	if err != nil {
		reqlog.Logger(ctx).WarnContext(ctx, "confirmation sms failed", "event", "notification.sms_failed", "kind", "booking_confirmed", "error_kind", reqlog.TypeName(err))
		return
	}
	if sent {
		reqlog.Logger(ctx).InfoContext(ctx, "confirmation sms sent", "event", "notification.sms_sent", "kind", "booking_confirmed")
		return
	}
	reqlog.Logger(ctx).InfoContext(ctx, "notification skipped", "event", "notification.skipped", "kind", "booking_confirmed")
}

// BalanceFailed logs the skipped notification until email or owner SMS is enabled separately.
func (n *SMSNotifier) BalanceFailed(ctx context.Context, _ bookings.Booking) {
	reqlog.Logger(ctx).InfoContext(ctx, "notification skipped", "event", "notification.skipped", "kind", "balance_failed")
}

func lookupWindowLabel(ws []calendar.Window, id string) string {
	if w, ok := calendar.LookupWindow(id, ws, calendar.LegacyWindows); ok {
		return w.Label
	}
	return id
}

func bookingManageURL(ctx context.Context, store bookings.Store, siteURL string, b bookings.Booking) string {
	base := strings.TrimRight(siteURL, "/")
	if base == "" {
		base = strings.TrimRight(b.CheckoutBase, "/")
	}
	if base == "" || store == nil || b.ID == "" {
		return ""
	}
	tok, _, err := store.ManageToken(ctx, b.ID)
	if err != nil || tok == "" {
		return ""
	}
	return base + "/?manage=" + tok
}
