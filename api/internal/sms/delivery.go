package sms

import (
	"context"
	"errors"
	"regexp"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/pinpointsmsvoicev2"
	"github.com/aws/aws-sdk-go-v2/service/pinpointsmsvoicev2/types"
)

var (
	usE164         = regexp.MustCompile(`^\+1[0-9]{10}$`)
	phoneNumberARN = regexp.MustCompile(`^arn:aws:sms-voice:[a-z0-9-]+:[0-9]{12}:phone-number/phone-[a-zA-Z0-9]+$`)
)

// TextClient is the sending operation supported by the AWS End User Messaging client.
type TextClient interface {
	SendTextMessage(context.Context, *pinpointsmsvoicev2.SendTextMessageInput, ...func(*pinpointsmsvoicev2.Options)) (*pinpointsmsvoicev2.SendTextMessageOutput, error)
}

// AWSSender uses one provisioned origination number and leaves carrier opt-outs in force.
type AWSSender struct {
	client TextClient
	origin string
}

// NewAWSSender doesn't register a sender or send a message. The number must already exist in the client's region.
func NewAWSSender(client TextClient, originationARN string) (*AWSSender, error) {
	if client == nil || !phoneNumberARN.MatchString(originationARN) {
		return nil, ErrUnavailable
	}
	return &AWSSender{client: client, origin: originationARN}, nil
}

// Send submits one transactional SMS without retrying a possibly accepted request.
func (s *AWSSender) Send(ctx context.Context, msg Message) (string, error) {
	if !usE164.MatchString(msg.To) || strings.TrimSpace(msg.Body) == "" {
		return "", ErrSendNotAccepted
	}
	ttl := 2 * time.Hour
	if msg.Kind == KindOTP {
		ttl = ChallengeTTL
	}
	out, err := s.client.SendTextMessage(ctx, &pinpointsmsvoicev2.SendTextMessageInput{
		DestinationPhoneNumber: aws.String(msg.To),
		OriginationIdentity:    aws.String(s.origin),
		MessageBody:            aws.String(msg.Body),
		MessageType:            types.MessageTypeTransactional,
		TimeToLive:             aws.Int32(int32(ttl / time.Second)),
	}, func(o *pinpointsmsvoicev2.Options) {
		// The API has no idempotency token. Don't let the SDK retry ambiguous sends.
		o.Retryer = aws.NopRetryer{}
	})
	if err != nil {
		var (
			throttled *types.ThrottlingException
			badInput  *types.ValidationException
			denied    *types.AccessDeniedException
			quota     *types.ServiceQuotaExceededException
		)
		if errors.As(err, &throttled) || errors.As(err, &badInput) || errors.As(err, &denied) || errors.As(err, &quota) {
			return "", ErrSendNotAccepted
		}
		// Provider payloads may contain a phone number. Do not surface them to callers or logs.
		return "", ErrUnavailable
	}
	if out == nil || aws.ToString(out.MessageId) == "" {
		return "", ErrUnavailable
	}
	return aws.ToString(out.MessageId), nil
}

// OwnerSender fixes the destination at startup. The owner number must have been verified out of band
// before being configured. There is no customer or reservation dependency and there is no HTTP endpoint.
type OwnerSender struct {
	sender Sender
	to     string
}

// NewOwnerSender binds a transport to the already-verified owner number.
func NewOwnerSender(sender Sender, verifiedE164 string) (*OwnerSender, error) {
	if sender == nil || !usE164.MatchString(verifiedE164) {
		return nil, ErrUnavailable
	}
	return &OwnerSender{sender: sender, to: verifiedE164}, nil
}

// Send submits an owner-only operational message.
func (s *OwnerSender) Send(ctx context.Context, body string) error {
	_, err := s.sender.Send(ctx, Message{To: s.to, Body: body, Kind: KindOwner})
	return err
}
