// Package notify renders and delivers booking notifications.
package notify

import (
	"context"

	"github.com/luke-king-0/Daywagon/api/internal/bookings"
	"github.com/luke-king-0/Daywagon/api/internal/reqlog"
)

// Notifier receives balance failures after a charge attempt.
type Notifier interface {
	// BalanceFailed tells the owner that a balance charge was declined or needs the customer, so the customer should
	// be asked to pay from their manage link.
	BalanceFailed(ctx context.Context, b bookings.Booking)
}

// Noop logs the notification kind and nothing else. Contact details, addresses and ids stay out of the log.
type Noop struct{}

var _ Notifier = Noop{}

// BalanceFailed implements Notifier.
func (Noop) BalanceFailed(ctx context.Context, _ bookings.Booking) {
	reqlog.Logger(ctx).InfoContext(ctx, "notification skipped", "event", "notification.skipped", "kind", "balance_failed")
}
