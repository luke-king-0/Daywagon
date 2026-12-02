package main

import (
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"

	"github.com/luke-king-0/Daywagon/api/internal/config"
	"github.com/luke-king-0/Daywagon/api/internal/sms"
)

func TestOTPProviderUsesFakeOnlyInDevAndLocal(t *testing.T) {
	for _, stage := range []string{"dev", "local", "prod", "unknown"} {
		cfg := config.Config{Stage: stage, FakeOTPEnabled: true}
		provider, fake := newOTPProvider(cfg, aws.Config{}, sms.NewMemory())
		if want := stage == "dev" || stage == "local"; fake != want || (provider != nil) != want {
			t.Fatalf("stage %q: provider = %T, fake = %v", stage, provider, fake)
		}
	}
	cfg := config.Config{Stage: "dev", FakeOTPEnabled: true,
		NotifyConfigurationARN: "arn:aws:sms-voice:us-east-2:111122223333:notify-configuration/notify-0123456789abcdef0123456789abcdef"}
	if provider, fake := newOTPProvider(cfg, aws.Config{Region: "us-east-2"}, sms.NewMemory()); provider != nil || fake {
		t.Fatal("partial Notify config silently fell back to fake")
	}
	cfg.NotifyCodePolicyARN = "arn:aws:end-user-messaging:us-east-2:111122223333:notify-code-configuration/cc-fixture"
	if provider, fake := newOTPProvider(cfg, aws.Config{Region: "us-east-2"}, sms.NewMemory()); provider == nil || fake {
		t.Fatal("complete config did not select managed verification")
	}
	if provider, fake := newOTPProvider(cfg, aws.Config{Region: "us-east-1"}, sms.NewMemory()); provider != nil || fake {
		t.Fatal("wrong region did not fail closed")
	}
}
