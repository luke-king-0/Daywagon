package notify

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/sesv2"
	"github.com/aws/smithy-go"

	"github.com/luke-king-0/Daywagon/api/internal/bookings"
)

type confirmationSESFixture struct {
	input    *sesv2.SendEmailInput
	attempts int
	calls    atomic.Int32
	err      error
}

func (s *confirmationSESFixture) SendEmail(_ context.Context, input *sesv2.SendEmailInput, options ...func(*sesv2.Options)) (*sesv2.SendEmailOutput, error) {
	s.calls.Add(1)
	opts := sesv2.Options{}
	for _, set := range options {
		set(&opts)
	}
	s.input, s.attempts = input, opts.Retryer.MaxAttempts()
	if s.err != nil {
		return nil, s.err
	}
	return &sesv2.SendEmailOutput{MessageId: aws.String("ses-accepted")}, nil
}

func newConfirmationFixture(t *testing.T) (j *ConfirmationJob, store *bookings.Memory, id string, now *time.Time) {
	t.Helper()
	ctx := context.Background()
	at := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	store = bookings.NewMemory()
	clock := func() time.Time { return at }
	store.SetNow(clock)
	b := party()
	b.Contact.Email = "pat@example.test"
	b.Status = bookings.StatusPendingReview
	b.HoldID = "00000000000000000000000000000000"
	var err error
	id, err = store.Create(ctx, b, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Apply(ctx, id, bookings.Transition{
		From: bookings.StatusPendingReview, To: bookings.StatusConfirmed,
		Payment: &bookings.PaymentFields{DepositPaymentIntentID: "pi_fixture", DepositPaidAt: at.Format(time.RFC3339)},
	}); err != nil {
		t.Fatal(err)
	}
	return &ConfirmationJob{Store: store, SiteURL: "https://example.test", Now: clock}, store, id, &at
}

func TestConfirmationPrivateCaptureAndConfigurationRecovery(t *testing.T) {
	ctx := context.Background()
	j, store, id, now := newConfirmationFixture(t)
	for range 3 {
		sum, err := j.Run(ctx)
		if err != nil || sum != (ConfirmationSummary{Deferred: 1}) {
			t.Fatalf("production without a sender = %+v, %v", sum, err)
		}
		*now = now.Add(time.Minute)
	}
	due, err := store.DueConfirmations(ctx, *now, 1)
	if err != nil || len(due) != 1 || due[0].Sending || due[0].Attempt != 0 {
		t.Fatalf("unconfigured job changed attempts: %+v, %v", due, err)
	}
	j.Capture = true
	sum, err := j.Run(ctx)
	if err != nil || sum != (ConfirmationSummary{Captured: 1}) {
		t.Fatalf("capture: %+v, %v", sum, err)
	}
	if got := store.ConfirmationResult(id); got.Capture == nil || got.Capture.To != "pat@example.test" ||
		!strings.Contains(got.Capture.Subject, "confirmed") || !strings.Contains(got.Capture.Body, j.SiteURL) {
		t.Fatalf("captured message: %+v", got)
	}
	if again, err := j.Run(ctx); again != (ConfirmationSummary{}) || err != nil {
		t.Fatalf("second capture: %+v, %v", again, err)
	}
}

func TestConfirmationSESExactlyOneConcurrentSend(t *testing.T) {
	ctx := context.Background()
	j, store, id, _ := newConfirmationFixture(t)
	transport := &confirmationSESFixture{}
	sender, err := NewSESSender(transport, "reservations@example.test")
	if err != nil {
		t.Fatal(err)
	}
	j.Sender = sender
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			if _, err := j.Run(ctx); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if c := transport.calls.Load(); c != 1 || transport.attempts != 1 {
		t.Fatalf("SES calls = %d, SDK attempts = %d", c, transport.attempts)
	}
	in := transport.input
	if aws.ToString(in.FromEmailAddress) != "reservations@example.test" ||
		len(in.Destination.ToAddresses) != 1 || in.Destination.ToAddresses[0] != "pat@example.test" ||
		aws.ToString(in.Content.Simple.Subject.Charset) != "UTF-8" ||
		!strings.Contains(aws.ToString(in.Content.Simple.Body.Text.Data), "confirmed") {
		t.Fatalf("wrong SES message: %+v", in)
	}
	if r := store.ConfirmationResult(id); r.State != bookings.ConfirmationSent || r.MessageID != "ses-accepted" || r.Capture != nil {
		t.Fatalf("not recorded: %+v", r)
	}
}

func TestConfirmationRetriesOnlyDefiniteThrottles(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name, failure string
		err           error
		retry         bool
	}{
		{"throttled", "ses_throttled", &smithy.GenericAPIError{Code: "TooManyRequestsException"}, true},
		{"timeout", "ambiguous_send", context.DeadlineExceeded, false},
		{"provider server failure", "ambiguous_send", &smithy.GenericAPIError{Code: "InternalServerError"}, false},
		{"permanent SES configuration", "ses_configuration", &smithy.GenericAPIError{Code: "MailFromDomainNotVerifiedException"}, false},
		{"invalid message", "ses_message_rejected", &smithy.GenericAPIError{Code: "MessageRejected", Message: "never log pat@example.test"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			j, store, id, now := newConfirmationFixture(t)
			transport := &confirmationSESFixture{err: tc.err}
			sender, err := NewSESSender(transport, "reservations@example.test")
			if err != nil {
				t.Fatal(err)
			}
			j.Sender = sender
			sum, err := j.Run(ctx)
			result := store.ConfirmationResult(id)
			if err != nil || result.Failure != tc.failure || transport.calls.Load() != 1 {
				t.Fatalf("result: %+v, %v, calls %d", result, err, transport.calls.Load())
			}
			if !tc.retry {
				if sum.NeedsAttention != 1 || result.State != bookings.ConfirmationAttention {
					t.Fatalf("outcome: %+v, result %+v", sum, result)
				}
				*now = now.Add(24 * time.Hour)
				if sum, err = j.Run(ctx); err != nil || sum != (ConfirmationSummary{}) || transport.calls.Load() != 1 {
					t.Fatalf("unsafe automatic repeat: %+v, %v, calls %d", sum, err, transport.calls.Load())
				}
				return
			}
			if sum.Retried != 1 || result.State != bookings.ConfirmationPending || !result.RetryAt.Equal(now.Add(time.Minute)) {
				t.Fatalf("retry state: %+v, %+v", sum, result)
			}
			transport.err = nil
			if sum, err = j.Run(ctx); err != nil || sum != (ConfirmationSummary{}) || transport.calls.Load() != 1 {
				t.Fatalf("retry too early: %+v %v", sum, err)
			}
			*now = now.Add(time.Minute)
			if sum, err = j.Run(ctx); err != nil || sum.Sent != 1 || transport.calls.Load() != 2 {
				t.Fatalf("retry did not send: %+v, %v", sum, err)
			}
		})
	}
}

func TestConfirmationAbandonedSendDoesNotRepeat(t *testing.T) {
	ctx := context.Background()
	j, store, id, now := newConfirmationFixture(t)
	transport := &confirmationSESFixture{}
	sender, err := NewSESSender(transport, "reservations@example.test")
	if err != nil {
		t.Fatal(err)
	}
	j.Sender = sender
	if _, claimed, err := store.ClaimConfirmation(ctx, bookings.ConfirmationDue{BookingID: id}, *now, now.Add(confirmationLease)); err != nil || !claimed {
		t.Fatal(claimed, err)
	}
	*now = now.Add(confirmationLease)
	if sum, err := j.Run(ctx); err != nil || sum.NeedsAttention != 1 || transport.calls.Load() != 0 {
		t.Fatalf("recovered by resending: %+v, %v", sum, err)
	}
	if result := store.ConfirmationResult(id); result.Failure != "interrupted_send" || result.State != bookings.ConfirmationAttention {
		t.Fatalf("missing attention outcome: %+v", result)
	}
}

func TestSESSenderRequiresSingleExplicitMailbox(t *testing.T) {
	for _, address := range []string{"", "Daywagon <r@example.test>", "r@example.test, q@example.test", "r@exámple.test"} {
		if _, err := NewSESSender(&confirmationSESFixture{}, address); err == nil {
			t.Errorf("accepted %q", address)
		}
	}
	sender, err := NewSESSender(&confirmationSESFixture{err: errors.New("secret address")}, "r@example.test")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := sender.SendConfirmation(context.Background(), "pat@example.test", Message{}); err == nil || err.Error() != "ambiguous_send" {
		t.Fatalf("provider error leaked: %v", err)
	}
}
