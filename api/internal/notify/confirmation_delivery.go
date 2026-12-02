package notify

import (
	"context"
	"errors"
	"net/mail"
	"strings"
	"time"

	"github.com/luke-king-0/Daywagon/api/internal/bookings"
	"github.com/luke-king-0/Daywagon/api/internal/reqlog"
)

const (
	confirmationBatchSize  = 20
	confirmationLease      = 2 * time.Minute
	confirmationSendLimit  = 5 * time.Second
	confirmationMaxAttempt = 8
)

// QueuedConfirmations acknowledges the legacy synchronous notification hook without sending
// again. The booking store has already queued that confirmation in its own transaction.
type QueuedConfirmations struct{ Noop }

// BookingConfirmed is a no-op when notification delivery belongs to the outbox.
func (QueuedConfirmations) BookingConfirmed(context.Context, bookings.Booking) {}

type confirmationFailure struct {
	code      string
	retryable bool
}

func (f confirmationFailure) Error() string { return f.code }

// ConfirmationSender makes one send attempt without automatic retries.
type ConfirmationSender interface {
	SendConfirmation(ctx context.Context, recipient string, message Message) (messageID string, err error)
}

// ConfirmationJob renders and delivers receipts without extending payment or webhook response times.
type ConfirmationJob struct {
	Store   bookings.ConfirmationStore
	Sender  ConfirmationSender
	Capture bool // record a single private dev copy instead of sending
	SiteURL string
	Now     func() time.Time
}

// ConfirmationSummary counts outcomes without including customer information.
type ConfirmationSummary struct {
	Sent, Captured, Retried, NeedsAttention, Deferred int
}

// Run processes a bounded batch of due confirmations.
func (j *ConfirmationJob) Run(ctx context.Context) (ConfirmationSummary, error) {
	var summary ConfirmationSummary
	if j == nil || j.Store == nil {
		return summary, errors.New("confirmation outbox unavailable")
	}
	now := j.Now
	if now == nil {
		now = time.Now
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	due, err := j.Store.DueConfirmations(ctx, now(), confirmationBatchSize)
	if err != nil {
		confirmationFailureLog(ctx, "outbox_read")
		return summary, errors.New("confirmation outbox read failed")
	}
	var runErr error
	for _, d := range due {
		if ctx.Err() != nil {
			break
		}
		if d.Sending {
			// A dead invocation may have sent successfully before it could record the answer.
			// Unlike a known SES rejection, an expired claim cannot safely be sent again.
			r := bookings.ConfirmationResult{State: bookings.ConfirmationAttention, Failure: "interrupted_send"}
			if j.Capture && d.Attempt < confirmationMaxAttempt {
				// Dev has no external side effect. A recorded capture and removal of the claim
				// happen in the same DynamoDB transaction, so an abandoned claim is safe to retry.
				r = bookings.ConfirmationResult{State: bookings.ConfirmationPending, Failure: "interrupted_capture", RetryAt: now()}
			}
			if j.finish(ctx, d.BookingID, d.Attempt, now(), r, &summary) != nil {
				runErr = errors.New("confirmation outbox update failed")
			}
			continue
		}
		// Missing site or sender configuration doesn't claim or drop any pending mail.
		if strings.TrimSpace(j.SiteURL) == "" || (!j.Capture && j.Sender == nil) {
			summary.Deferred++
			continue
		}
		deadline, _ := ctx.Deadline()
		if time.Until(deadline) < confirmationSendLimit+3*time.Second {
			break // leave room to record the outcome of a send before the invocation stops
		}
		at := now()
		snapshot, claimed, err := j.Store.ClaimConfirmation(ctx, d, at, at.Add(confirmationLease))
		if err != nil {
			confirmationFailureLog(ctx, "outbox_claim")
			runErr = errors.New("confirmation outbox claim failed")
			continue
		}
		if !claimed {
			continue
		}
		r := j.deliver(ctx, snapshot, d.Attempt+1, now)
		if j.finish(ctx, d.BookingID, d.Attempt+1, now(), r, &summary) != nil {
			runErr = errors.New("confirmation outbox update failed")
		}
	}
	if summary.Deferred != 0 {
		confirmationFailureLog(ctx, "not_configured")
	}
	return summary, runErr
}

func (j *ConfirmationJob) deliver(ctx context.Context, s bookings.ConfirmationSnapshot, attempt int, now func() time.Time) bookings.ConfirmationResult {
	if !plainMailbox(s.Email) {
		return bookings.ConfirmationResult{State: bookings.ConfirmationAttention, Failure: "invalid_recipient"}
	}
	message := Confirmation(s.Booking(), Details{SiteURL: j.SiteURL})
	if j.Capture {
		return bookings.ConfirmationResult{State: bookings.ConfirmationCaptured,
			Capture: &bookings.ConfirmationCapture{To: s.Email, Subject: message.Subject, Body: message.Body}}
	}
	sendCtx, cancel := context.WithTimeout(ctx, confirmationSendLimit)
	defer cancel()
	id, err := j.Sender.SendConfirmation(sendCtx, s.Email, message)
	if err == nil && id != "" {
		return bookings.ConfirmationResult{State: bookings.ConfirmationSent, MessageID: id}
	}
	var failure confirmationFailure
	if !errors.As(err, &failure) {
		return bookings.ConfirmationResult{State: bookings.ConfirmationAttention, Failure: "ambiguous_send"}
	}
	if failure.retryable && attempt < confirmationMaxAttempt {
		backoff := min(time.Minute*time.Duration(1<<(attempt-1)), time.Hour)
		return bookings.ConfirmationResult{State: bookings.ConfirmationPending, Failure: failure.code, RetryAt: now().Add(backoff)}
	}
	return bookings.ConfirmationResult{State: bookings.ConfirmationAttention, Failure: failure.code}
}

func (j *ConfirmationJob) finish(ctx context.Context, id string, attempt int, at time.Time, r bookings.ConfirmationResult, summary *ConfirmationSummary) error {
	// A request timeout during SES need not also cancel its outcome write.
	writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	changed, err := j.Store.FinishConfirmation(writeCtx, id, attempt, at, r)
	if err != nil {
		confirmationFailureLog(ctx, "outbox_finish")
		return err
	}
	if changed {
		switch r.State {
		case bookings.ConfirmationSent:
			summary.Sent++
		case bookings.ConfirmationCaptured:
			summary.Captured++
		case bookings.ConfirmationPending:
			summary.Retried++
		case bookings.ConfirmationAttention:
			summary.NeedsAttention++
			confirmationFailureLog(ctx, r.Failure)
		}
	}
	return nil
}

func confirmationFailureLog(ctx context.Context, reason string) {
	reqlog.Logger(ctx).ErrorContext(ctx, "confirmation email needs attention", "event", "confirmation.email_failed", "reason", reason)
}

func plainMailbox(value string) bool {
	address, err := mail.ParseAddress(value)
	if err != nil || address.Address != value {
		return false
	}
	for _, c := range value {
		if c <= ' ' || c >= 127 {
			return false // SES requires an ASCII mailbox (IDNs must be represented in Punycode)
		}
	}
	return true
}
