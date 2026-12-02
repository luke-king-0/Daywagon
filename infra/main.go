// Command infra is the CDK app for Daywagon.
package main

import (
	"fmt"
	"net/mail"
	"os"
	"regexp"
	"strings"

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
	notifyARN, _ := app.Node().TryGetContext(jsii.String("notifyConfigurationArn")).(string)
	policyARN, _ := app.Node().TryGetContext(jsii.String("notifyCodePolicyArn")).(string)
	targetAccount, _ := app.Node().TryGetContext(jsii.String("targetAccount")).(string)
	if notifyARN != "" || policyARN != "" {
		notifyPattern := regexp.MustCompile(`^arn:aws:sms-voice:us-east-2:([0-9]{12}):notify-configuration/(notify-[0-9a-f]{32}|nc-[A-Za-z0-9]+)$`)
		policyPattern := regexp.MustCompile(`^arn:aws:end-user-messaging:us-east-2:([0-9]{12}):notify-code-configuration/cc-[A-Za-z0-9]+$`)
		n, c := notifyPattern.FindStringSubmatch(notifyARN), policyPattern.FindStringSubmatch(policyARN)
		if len(n) == 0 || len(c) == 0 || n[1] != c[1] || (targetAccount != "" && n[1] != targetAccount) || siteOrigin == "" {
			fmt.Fprintln(os.Stderr, "Notify requires both Ohio configuration ARNs in the deployment account plus siteOrigin")
			os.Exit(1)
		}
	}

	if err := ValidateStage(stage); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}

	// Make binds writes to the account checked by STS. Offline synth stays environment-agnostic.
	var env *awscdk.Environment
	if targetAccount != "" {
		env = &awscdk.Environment{Account: jsii.String(targetAccount), Region: jsii.String("us-east-2")}
	}
	ownerReminderEmail := strings.TrimSpace(os.Getenv("OWNER_REMINDER_EMAIL"))
	if ownerReminderEmail != "" {
		addr, err := mail.ParseAddress(ownerReminderEmail)
		if err != nil || addr.Address != ownerReminderEmail {
			fmt.Fprintln(os.Stderr, "OWNER_REMINDER_EMAIL must be a single email address")
			os.Exit(1)
		}
	}
	NewSiteStack(app, StackProps{
		OwnerReminderEmail:     ownerReminderEmail,
		ConfirmationEmailFrom:  strings.TrimSpace(os.Getenv("CONFIRMATION_EMAIL_FROM")),
		ConfirmationIdentity:   strings.TrimSpace(os.Getenv("CONFIRMATION_EMAIL_IDENTITY")),
		Env:                    env,
		Stage:                  stage,
		Version:                version,
		WebACLArn:              webACLArn,
		SiteOrigin:             siteOrigin,
		StripeEnabled:          stripeEnabled == "true",
		NotifyConfigurationARN: notifyARN,
		NotifyCodePolicyARN:    policyARN,
		APIAssetPath:           "../api/dist",
		WebAssetPath:           "../web/dist",
	})

	// Account-wide, deployed once. Synth never needs the email; `make deploy-account` requires ALERT_EMAIL.
	alertEmail, _ := app.Node().TryGetContext(jsii.String("alertEmail")).(string)
	if alertEmail == "" {
		alertEmail = "alertEmail-context-not-set"
	}
	NewAccountStack(app, AccountStackProps{Env: env, AlertEmail: alertEmail})

	app.Synth(nil)
}
