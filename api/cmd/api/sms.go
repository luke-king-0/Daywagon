package main

import (
	"log/slog"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/endusermessaging"

	"github.com/luke-king-0/ReadyBorrow/api/internal/config"
	"github.com/luke-king-0/ReadyBorrow/api/internal/sms"
)

func newOTPProvider(cfg config.Config, awsCfg aws.Config, store sms.Store) (provider sms.OTPProvider, fake bool) {
	if cfg.NotifyConfigurationARN != "" || cfg.NotifyCodePolicyARN != "" {
		if awsCfg.Region == "us-east-2" && (cfg.Stage == "dev" || cfg.Stage == "prod") {
			p, err := sms.NewNotify(endusermessaging.NewFromConfig(awsCfg), cfg.NotifyConfigurationARN, cfg.NotifyCodePolicyARN)
			if err == nil {
				return p, false
			}
		}
		slog.Warn("Notify OTP disabled due to incomplete or invalid configuration", "event", "startup.notify_disabled")
		return nil, false
	}
	if cfg.FakeOTPEnabled && store != nil && (cfg.Stage == "dev" || cfg.Stage == "local") {
		return sms.NewDevOTP(store, nil), true
	}
	return nil, false
}
