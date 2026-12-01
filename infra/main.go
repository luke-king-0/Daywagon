// Command infra is the CDK app for ReadyBorrow.
package main

import (
	"fmt"
	"os"
	"regexp"

	"github.com/aws/aws-cdk-go/awscdk/v2"
	"github.com/aws/jsii-runtime-go"
)

func main() {
	defer jsii.Close()

	app := awscdk.NewApp(nil)

	stage, _ := app.Node().TryGetContext(jsii.String("stage")).(string)
	if stage == "" {
		stage = "dev"
	}
	version, _ := app.Node().TryGetContext(jsii.String("version")).(string)
	webACLArn, _ := app.Node().TryGetContext(jsii.String("webAclArn")).(string)
	siteOrigin, _ := app.Node().TryGetContext(jsii.String("siteOrigin")).(string)
	stripeEnabled, _ := app.Node().TryGetContext(jsii.String("stripeEnabled")).(string)
	smsOriginationARN, _ := app.Node().TryGetContext(jsii.String("smsOriginationArn")).(string)
	smsCustomerEnabled, _ := app.Node().TryGetContext(jsii.String("smsCustomerEnabled")).(string)
	if smsOriginationARN != "" && !regexp.MustCompile(`^arn:aws:sms-voice:us-east-2:[0-9]{12}:phone-number/phone-[a-zA-Z0-9]+$`).MatchString(smsOriginationARN) {
		fmt.Fprintln(os.Stderr, "smsOriginationArn must be an AWS SMS phone-number ARN in us-east-2")
		os.Exit(1)
	}
	targetAccount, _ := app.Node().TryGetContext(jsii.String("targetAccount")).(string)

	if err := ValidateStage(stage); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}

	// Make binds writes to the account checked by STS. Offline synth stays environment-agnostic.
	var env *awscdk.Environment
	if targetAccount != "" {
		env = &awscdk.Environment{Account: jsii.String(targetAccount), Region: jsii.String("us-east-2")}
	}
	NewSiteStack(app, StackProps{
		Env:                env,
		Stage:              stage,
		Version:            version,
		WebACLArn:          webACLArn,
		SiteOrigin:         siteOrigin,
		StripeEnabled:      stripeEnabled == "true",
		SMSOriginationARN:  smsOriginationARN,
		SMSCustomerEnabled: smsCustomerEnabled == "true",
		APIAssetPath:       "../api/dist",
		WebAssetPath:       "../web/dist",
	})

	// Account-wide, deployed once. Synth never needs the email; `make deploy-account` requires ALERT_EMAIL.
	alertEmail, _ := app.Node().TryGetContext(jsii.String("alertEmail")).(string)
	if alertEmail == "" {
		alertEmail = "alertEmail-context-not-set"
	}
	NewAccountStack(app, AccountStackProps{Env: env, AlertEmail: alertEmail})

	app.Synth(nil)
}
