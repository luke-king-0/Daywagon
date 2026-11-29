// Command infra is the CDK app for ReadyBorrow.
package main

import (
	"fmt"
	"os"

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

	if err := ValidateStage(stage); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}

	NewSiteStack(app, StackProps{
		Stage:        stage,
		Version:      version,
		WebACLArn:    webACLArn,
		SiteOrigin:   siteOrigin,
		APIAssetPath: "../api/dist",
		WebAssetPath: "../web/dist",
	})

	// Account-wide, deployed once. Synth never needs the email; `make deploy-account` requires ALERT_EMAIL.
	alertEmail, _ := app.Node().TryGetContext(jsii.String("alertEmail")).(string)
	if alertEmail == "" {
		alertEmail = "alertEmail-context-not-set"
	}
	NewAccountStack(app, AccountStackProps{AlertEmail: alertEmail})

	app.Synth(nil)
}
