package main

import (
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"

	"github.com/luke-king-0/ReadyBorrow/api/internal/config"
	"github.com/luke-king-0/ReadyBorrow/api/internal/sms"
)

func TestSMSDeliveryIsFakeOnlyInDevAndLocal(t *testing.T) {
	for _, stage := range []string{"dev", "local", "prod", "unknown"} {
		cfg := config.Config{Stage: stage, FakeSMSEnabled: true}
		sender, fake := newSMSDelivery(cfg, aws.Config{}, sms.NewMemory())
		if want := stage == "dev" || stage == "local"; fake != want || (sender != nil) != want {
			t.Fatalf("stage %q: sender = %T, fake = %v", stage, sender, fake)
		}
	}
	cfg := config.Config{Stage: "dev", FakeSMSEnabled: true, SMSOriginationARN: "invalid"}
	if sender, fake := newSMSDelivery(cfg, aws.Config{}, sms.NewMemory()); sender != nil || fake {
		t.Fatal("invalid live config silently fell back to fake")
	}
	cfg.SMSOriginationARN = "arn:aws:sms-voice:us-east-2:111122223333:phone-number/phone-fixture"
	if sender, fake := newSMSDelivery(cfg, aws.Config{Region: "us-east-2"}, sms.NewMemory()); sender == nil || fake {
		t.Fatal("owner-only setup did not provide a real transport with the customer switch off")
	}
}
