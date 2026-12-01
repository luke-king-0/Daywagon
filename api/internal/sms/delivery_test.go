package sms

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/pinpointsmsvoicev2"
	"github.com/aws/aws-sdk-go-v2/service/pinpointsmsvoicev2/types"
)

const senderFixtureARN = "arn:aws:sms-voice:us-east-2:111122223333:phone-number/phone-abcd1234"

type textClientFunc func(*pinpointsmsvoicev2.SendTextMessageInput, pinpointsmsvoicev2.Options) (*pinpointsmsvoicev2.SendTextMessageOutput, error)

func (f textClientFunc) SendTextMessage(_ context.Context, in *pinpointsmsvoicev2.SendTextMessageInput, opts ...func(*pinpointsmsvoicev2.Options)) (*pinpointsmsvoicev2.SendTextMessageOutput, error) {
	var o pinpointsmsvoicev2.Options
	for _, opt := range opts {
		opt(&o)
	}
	return f(in, o)
}

func TestAWSTransportUsesExactSenderAndDoesNotRetry(t *testing.T) {
	calls := 0
	s, err := NewAWSSender(textClientFunc(func(in *pinpointsmsvoicev2.SendTextMessageInput, opts pinpointsmsvoicev2.Options) (*pinpointsmsvoicev2.SendTextMessageOutput, error) {
		calls++
		if aws.ToString(in.OriginationIdentity) != senderFixtureARN || aws.ToString(in.DestinationPhoneNumber) != "+15135550100" ||
			in.MessageType != types.MessageTypeTransactional || opts.Retryer.MaxAttempts() != 1 ||
			aws.ToInt32(in.TimeToLive) != int32(ChallengeTTL/time.Second) || len(in.Context) != 0 {
			t.Fatalf("unexpected send input: %+v", in)
		}
		return &pinpointsmsvoicev2.SendTextMessageOutput{MessageId: aws.String("test-send-id")}, nil
	}), senderFixtureARN)
	if err != nil {
		t.Fatal(err)
	}
	id, err := s.Send(t.Context(), Message{To: "+15135550100", Kind: KindOTP, Body: "test message"})
	if err != nil || id != "test-send-id" || calls != 1 {
		t.Fatalf("send = %q, %v, %d calls", id, err, calls)
	}
	if _, err := s.Send(t.Context(), Message{To: "+442012345678", Body: "test message"}); !errors.Is(err, ErrSendNotAccepted) || calls != 1 {
		t.Fatal("non-US delivery was not rejected before calling the provider")
	}
}

func TestAWSTransportDistinguishesRejectionFromUncertainDelivery(t *testing.T) {
	for _, tc := range []struct{ cause, want error }{
		{&types.ThrottlingException{Message: aws.String("sensitive provider details")}, ErrSendNotAccepted},
		{errors.New("sensitive provider details"), ErrUnavailable},
	} {
		s, err := NewAWSSender(textClientFunc(func(*pinpointsmsvoicev2.SendTextMessageInput, pinpointsmsvoicev2.Options) (*pinpointsmsvoicev2.SendTextMessageOutput, error) {
			return nil, tc.cause
		}), senderFixtureARN)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.Send(t.Context(), Message{To: "+15135550100", Body: "test message"}); err != tc.want {
			t.Fatalf("send = %v, want redacted %v", err, tc.want)
		}
	}
}

func TestOwnerTransportOnlyUsesConfiguredRecipient(t *testing.T) {
	fake := NewFake()
	if _, err := NewOwnerSender(fake, "513-555-0100"); !errors.Is(err, ErrUnavailable) {
		t.Fatal("accepted non-canonical owner number")
	}
	owner, err := NewOwnerSender(fake, "+15135550100")
	if err != nil {
		t.Fatal(err)
	}
	if err := owner.Send(t.Context(), "There is an outstanding handoff."); err != nil {
		t.Fatal(err)
	}
	got, ok := fake.Last()
	if !ok || got.Kind != KindOwner || got.To != "+15135550100" || got.BookingID != "" {
		t.Fatalf("owner send = %+v", got)
	}
}
