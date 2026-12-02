package sms

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/endusermessaging"
	"github.com/aws/aws-sdk-go-v2/service/endusermessaging/types"
)

const (
	senderFixtureARN = "arn:aws:sms-voice:us-east-2:111122223333:notify-configuration/notify-0123456789abcdef0123456789abcdef"
	policyFixtureARN = "arn:aws:end-user-messaging:us-east-2:111122223333:notify-code-configuration/cc-fixture"
)

type notifyFixture struct {
	send    *endusermessaging.SendNotifyCodeVerificationInput
	check   *endusermessaging.ValidateNotifyCodeVerificationInput
	status  types.VerificationStatus
	err     error
	retries []int
}

func (f *notifyFixture) retry(opts []func(*endusermessaging.Options)) {
	var o endusermessaging.Options
	for _, opt := range opts {
		opt(&o)
	}
	f.retries = append(f.retries, o.Retryer.MaxAttempts())
}

func (f *notifyFixture) SendNotifyCodeVerification(_ context.Context, in *endusermessaging.SendNotifyCodeVerificationInput, opts ...func(*endusermessaging.Options)) (*endusermessaging.SendNotifyCodeVerificationOutput, error) {
	f.send = in
	f.retry(opts)
	return &endusermessaging.SendNotifyCodeVerificationOutput{VerificationId: aws.String("verification-fixture")}, f.err
}

func (f *notifyFixture) ValidateNotifyCodeVerification(_ context.Context, in *endusermessaging.ValidateNotifyCodeVerificationInput, opts ...func(*endusermessaging.Options)) (*endusermessaging.ValidateNotifyCodeVerificationOutput, error) {
	f.check = in
	f.retry(opts)
	return &endusermessaging.ValidateNotifyCodeVerificationOutput{Status: f.status}, f.err
}

func TestNotifyGeneratesAndValidatesTheCode(t *testing.T) {
	client := &notifyFixture{status: types.VerificationStatusValid}
	n, err := NewNotify(client, senderFixtureARN, policyFixtureARN)
	if err != nil {
		t.Fatal(err)
	}
	phone, ref := "+15135550100", "opaque-reference"
	if err := n.Start(t.Context(), phone, ref); err != nil {
		t.Fatal(err)
	}
	in := client.send
	policy := in.OverrideCodeConfigurationParameters
	if in.Channel != types.NotifyChannelText || aws.ToString(in.OriginationIdentity) != senderFixtureARN ||
		aws.ToString(in.NotifyCodeConfiguration) != policyFixtureARN || aws.ToString(in.DestinationIdentity) != phone ||
		aws.ToString(in.ReferenceId) != ref || in.Context != nil || in.OverrideChannelParameters != nil ||
		policy.CodeType != types.CodeTypeNumeric || aws.ToInt32(policy.CodeLength) != CodeLength ||
		aws.ToInt32(policy.ValidityPeriodMinutes) != int32(ChallengeTTL/time.Minute) ||
		aws.ToInt32(policy.MaxAttempts) != MaxGuessesPerChallenge {
		t.Fatalf("wrong managed request: %+v", in)
	}
	code := "654321"
	if valid, err := n.Check(t.Context(), phone, ref, code); err != nil || !valid {
		t.Fatalf("code check = %v (%v)", valid, err)
	}
	check := client.check
	if aws.ToString(check.DestinationIdentity) != phone || aws.ToString(check.ReferenceId) != ref || aws.ToString(check.Code) != code {
		t.Fatal("check not tied to the original destination and reference")
	}
	if len(client.retries) != 2 || client.retries[0] != 1 || client.retries[1] != 1 {
		t.Fatal("an ambiguous send or validation can automatically be repeated")
	}
	client.status = types.VerificationStatusInvalid
	if valid, err := n.Check(t.Context(), phone, ref, code); err != nil || valid {
		t.Fatalf("invalid check = %v (%v)", valid, err)
	}
	client.err = errors.New("private provider details")
	if err := n.Start(t.Context(), phone, ref); err != ErrUnavailable {
		t.Fatalf("provider failure was not redacted: %v", err)
	}
	if valid, err := n.Check(t.Context(), phone, ref, code); err != ErrUnavailable || valid {
		t.Fatalf("provider failure was not redacted: %v (%v)", valid, err)
	}
}

func TestNotifyRejectsCustomerOwnedOrigination(t *testing.T) {
	if _, err := NewNotify(&notifyFixture{}, "arn:aws:sms-voice:us-east-2:111122223333:phone-number/phone-fixture", policyFixtureARN); !errors.Is(err, ErrUnavailable) {
		t.Fatal("a customer-owned phone number was accepted")
	}
}
