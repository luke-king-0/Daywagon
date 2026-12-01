package main

import (
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/pinpointsmsvoicev2"

	"github.com/luke-king-0/ReadyBorrow/api/internal/config"
	"github.com/luke-king-0/ReadyBorrow/api/internal/sms"
)

// newSMSDelivery is transport only. A live transport may serve an explicitly verified owner
// without enabling customer lookup, sign-in, or sends to customer numbers.
func newSMSDelivery(cfg config.Config, awsCfg aws.Config, store sms.Store) (sender sms.Sender, fake bool) {
	switch {
	case cfg.SMSOriginationARN != "" && (cfg.Stage == "dev" || cfg.Stage == "prod"):
		s, err := sms.NewAWSSender(pinpointsmsvoicev2.NewFromConfig(awsCfg), cfg.SMSOriginationARN)
		if err == nil {
			return s, false
		}
	case cfg.SMSOriginationARN == "" && cfg.FakeSMSEnabled && store != nil && (cfg.Stage == "dev" || cfg.Stage == "local"):
		return sms.NewDevSender(store, nil), true
	}
	return nil, false
}
