package notify

import (
	"context"
	"errors"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/sesv2"
	"github.com/aws/aws-sdk-go-v2/service/sesv2/types"
	"github.com/aws/smithy-go"
)

type sesClient interface {
	SendEmail(ctx context.Context, input *sesv2.SendEmailInput, opts ...func(*sesv2.Options)) (*sesv2.SendEmailOutput, error)
}

// SESSender sends as an explicitly configured SES identity.
type SESSender struct {
	client sesClient
	from   string
}

// NewSESSender doesn't accept display names, multiple addresses, or an empty default sender.
func NewSESSender(client sesClient, from string) (*SESSender, error) {
	if client == nil || !plainMailbox(from) {
		return nil, errors.New("confirmation email needs an explicit SES sender")
	}
	return &SESSender{client: client, from: from}, nil
}

// SendConfirmation implements ConfirmationSender.
func (s *SESSender) SendConfirmation(ctx context.Context, recipient string, message Message) (string, error) {
	out, err := s.client.SendEmail(ctx, &sesv2.SendEmailInput{
		FromEmailAddress: aws.String(s.from),
		Destination:      &types.Destination{ToAddresses: []string{recipient}},
		Content: &types.EmailContent{Simple: &types.Message{
			Subject: &types.Content{Data: aws.String(message.Subject), Charset: aws.String("UTF-8")},
			Body:    &types.Body{Text: &types.Content{Data: aws.String(message.Body), Charset: aws.String("UTF-8")}},
		}},
	}, func(opts *sesv2.Options) {
		// SES has no idempotency key: a timeout or 5xx can follow acceptance, so even the SDK must not retry.
		opts.Retryer = aws.NopRetryer{}
	})
	if err == nil && out != nil {
		return aws.ToString(out.MessageId), nil
	}
	var api smithy.APIError
	if errors.As(err, &api) {
		switch api.ErrorCode() {
		case "TooManyRequestsException", "Throttling", "ThrottlingException":
			return "", confirmationFailure{code: "ses_throttled", retryable: true}
		case "MessageRejected":
			return "", confirmationFailure{code: "ses_message_rejected"}
		case "SendingPausedException", "AccountSuspendedException", "MailFromDomainNotVerifiedException",
			"AccessDeniedException", "AccessDenied", "NotFoundException":
			return "", confirmationFailure{code: "ses_configuration"}
		case "BadRequestException", "LimitExceededException":
			return "", confirmationFailure{code: "ses_request_rejected"}
		}
	}
	return "", confirmationFailure{code: "ambiguous_send"}
}

var _ ConfirmationSender = (*SESSender)(nil)
