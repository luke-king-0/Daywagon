package sms

import (
	"context"
	"regexp"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/endusermessaging"
	"github.com/aws/aws-sdk-go-v2/service/endusermessaging/types"
)

var (
	notifyARN     = regexp.MustCompile(`^arn:aws:sms-voice:us-east-2:[0-9]{12}:notify-configuration/(notify-[0-9a-f]{32}|nc-[A-Za-z0-9]+)$`)
	codePolicyARN = regexp.MustCompile(`^arn:aws:end-user-messaging:us-east-2:[0-9]{12}:notify-code-configuration/cc-[A-Za-z0-9]+$`)
)

// NotifyClient is the subset of the AWS managed-code API used by the reservation flow.
type NotifyClient interface {
	SendNotifyCodeVerification(context.Context, *endusermessaging.SendNotifyCodeVerificationInput, ...func(*endusermessaging.Options)) (*endusermessaging.SendNotifyCodeVerificationOutput, error)
	ValidateNotifyCodeVerification(context.Context, *endusermessaging.ValidateNotifyCodeVerificationInput, ...func(*endusermessaging.Options)) (*endusermessaging.ValidateNotifyCodeVerificationOutput, error)
}

// Notify delegates both generation and validation of customer codes to AWS.
type Notify struct {
	client        NotifyClient
	configuration string
	policy        string
}

// NewNotify accepts a managed Notify configuration and a code policy from Ohio, never a number or pool ARN.
func NewNotify(client NotifyClient, configuration, policy string) (*Notify, error) {
	if client == nil || !notifyARN.MatchString(configuration) || !codePolicyARN.MatchString(policy) {
		return nil, ErrUnavailable
	}
	return &Notify{client: client, configuration: configuration, policy: policy}, nil
}

func noRetry(o *endusermessaging.Options) { o.Retryer = aws.NopRetryer{} }

// Start asks AWS to generate and send one code. No code or custom message body comes back to Daywagon.
func (n *Notify) Start(ctx context.Context, to, reference string) error {
	out, err := n.client.SendNotifyCodeVerification(ctx, &endusermessaging.SendNotifyCodeVerificationInput{
		Channel:                 types.NotifyChannelText,
		DestinationIdentity:     aws.String(to),
		OriginationIdentity:     aws.String(n.configuration),
		NotifyCodeConfiguration: aws.String(n.policy),
		ReferenceId:             aws.String(reference),
		OverrideCodeConfigurationParameters: &types.CodeConfigurationParameters{
			CodeType:              types.CodeTypeNumeric,
			CodeLength:            aws.Int32(CodeLength),
			ValidityPeriodMinutes: aws.Int32(int32(ChallengeTTL / time.Minute)),
			MaxAttempts:           aws.Int32(MaxGuessesPerChallenge),
		},
	}, noRetry)
	// Neither the response nor AWS error details belong in application logs.
	if err != nil || out == nil || aws.ToString(out.VerificationId) == "" {
		return ErrUnavailable
	}
	return nil
}

// Check asks AWS to validate the submitted code against the original recipient and reference.
func (n *Notify) Check(ctx context.Context, to, reference, code string) (bool, error) {
	out, err := n.client.ValidateNotifyCodeVerification(ctx, &endusermessaging.ValidateNotifyCodeVerificationInput{
		DestinationIdentity: aws.String(to),
		ReferenceId:         aws.String(reference),
		Code:                aws.String(code),
	}, noRetry)
	if err != nil || out == nil {
		return false, ErrUnavailable
	}
	switch out.Status {
	case types.VerificationStatusValid:
		return true, nil
	case types.VerificationStatusInvalid:
		return false, nil
	default:
		return false, ErrUnavailable
	}
}
