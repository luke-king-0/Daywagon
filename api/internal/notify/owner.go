package notify

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/sns"
	smithyhttp "github.com/aws/smithy-go/transport/http"

	"github.com/luke-king-0/ReadyBorrow/api/internal/calendar"
)

var (
	// ErrOwnerPublishRejected means SNS confirmed the request was not accepted.
	ErrOwnerPublishRejected = errors.New("owner summary SNS publish rejected")
	// ErrOwnerPublishUnknown means the provider might already have accepted the email.
	ErrOwnerPublishUnknown = errors.New("owner summary SNS publish outcome unknown")
	// ErrOwnerClaimRelease means a failed publish could not safely clear its claim.
	ErrOwnerClaimRelease = errors.New("owner summary claim release failed")
)

// OwnerSummary sends an aggregate-only reminder for one Eastern calendar date.
type OwnerSummary interface {
	Send(ctx context.Context, date calendar.Date, handoffs, balances int) error
}

type summaryClaims interface {
	claim(ctx context.Context, date calendar.Date) (string, error)
	release(ctx context.Context, date calendar.Date, token string) error
}

type snsPublisher interface {
	Publish(context.Context, *sns.PublishInput, ...func(*sns.Options)) (*sns.PublishOutput, error)
}

type snsOwner struct {
	claims          summaryClaims
	client          snsPublisher
	topic, adminURL string
}

// NewSNSOwner configures an SNS owner digest, or returns nil if the topic or admin origin is unavailable.
func NewSNSOwner(claims summaryClaims, client snsPublisher, topic, origin string) OwnerSummary {
	u, err := url.Parse(origin)
	if err != nil || topic == "" || u.Scheme != "https" || u.Host == "" || u.User != nil ||
		(u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" {
		return nil
	}
	u.Path, u.Fragment = "/", "/admin"
	return snsOwner{claims: claims, client: client, topic: topic, adminURL: u.String()}
}

func (s snsOwner) Send(ctx context.Context, date calendar.Date, handoffs, balances int) error {
	if handoffs <= 0 && balances <= 0 {
		return nil
	}
	if !date.Valid() {
		return errors.New("owner summary date is invalid")
	}
	// Claim before publishing so a duplicate invocation or a lost publish response
	// does not trigger another send. Standard SNS has no publish deduplication.
	token, err := s.claims.claim(ctx, date)
	if err != nil || token == "" {
		return err
	}
	body := "Handoffs to confirm: " + strconv.Itoa(handoffs) +
		"\nBalances still outstanding after handoff: " + strconv.Itoa(balances) +
		"\n\nOpen owner admin: " + s.adminURL
	if err := ctx.Err(); err != nil {
		return s.retryable(ctx, date, token, err)
	}
	_, err = s.client.Publish(ctx, &sns.PublishInput{
		TopicArn: aws.String(s.topic), Subject: aws.String("ReadyBorrow owner reminder · " + date.String()),
		Message: aws.String(body),
	}, func(o *sns.Options) { o.Retryer = aws.NopRetryer{} })
	if snsRejected(err) {
		return s.retryable(ctx, date, token, err)
	}
	if err != nil {
		// Do not return provider response details in a Lambda error.
		return ErrOwnerPublishUnknown
	}
	return nil
}

// A confirmed rejection did not send email. Release this exact claim so the
// scheduled invocation can retry. Unknown outcomes keep the claim.
func (s snsOwner) retryable(ctx context.Context, date calendar.Date, token string, cause error) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
	defer cancel()
	if err := s.claims.release(ctx, date, token); err != nil {
		return ErrOwnerClaimRelease
	}
	if errors.Is(cause, context.Canceled) || errors.Is(cause, context.DeadlineExceeded) {
		return cause
	}
	return ErrOwnerPublishRejected
}

func snsRejected(err error) bool {
	var response *smithyhttp.ResponseError
	if !errors.As(err, &response) {
		return false
	}
	switch response.HTTPStatusCode() {
	case http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound, http.StatusTooManyRequests:
		return true
	}
	return false
}
