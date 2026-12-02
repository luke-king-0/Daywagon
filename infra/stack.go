package main

import (
	"fmt"
	"net/mail"
	"strings"

	"github.com/aws/aws-cdk-go/awscdk/v2"
	"github.com/aws/aws-cdk-go/awscdk/v2/awsapigatewayv2"
	"github.com/aws/aws-cdk-go/awscdk/v2/awsapigatewayv2integrations"
	"github.com/aws/aws-cdk-go/awscdk/v2/awscloudfront"
	"github.com/aws/aws-cdk-go/awscdk/v2/awscloudfrontorigins"
	"github.com/aws/aws-cdk-go/awscdk/v2/awsdynamodb"
	"github.com/aws/aws-cdk-go/awscdk/v2/awsiam"
	"github.com/aws/aws-cdk-go/awscdk/v2/awslambda"
	"github.com/aws/aws-cdk-go/awscdk/v2/awslocation"
	"github.com/aws/aws-cdk-go/awscdk/v2/awslogs"
	"github.com/aws/aws-cdk-go/awscdk/v2/awss3"
	"github.com/aws/aws-cdk-go/awscdk/v2/awss3deployment"
	"github.com/aws/aws-cdk-go/awscdk/v2/awsscheduler"
	"github.com/aws/aws-cdk-go/awscdk/v2/awssns"
	"github.com/aws/aws-cdk-go/awscdk/v2/awssnssubscriptions"
	"github.com/aws/constructs-go/constructs/v10"
	"github.com/aws/jsii-runtime-go"
)

// Placeholder hub (Amelia, OH) until the real one is chosen. Set explicitly so the deployed value is visible.
const (
	hubLat = "39.028"
	hubLng = "-84.218"
)

// StackProps configures the ReadyBorrow stack.
type StackProps struct {
	Env *awscdk.Environment
	// Stage is "dev" or "prod".
	Stage string
	// Version is exposed to the API as VERSION; defaults to "dev".
	Version string
	// APIAssetPath is the directory holding the Lambda "bootstrap" binary.
	APIAssetPath string
	// WebAssetPath is the directory holding the built web app.
	WebAssetPath string
	// WebACLArn is the web ACL already attached to the distribution, if any. The CloudFront Free plan attaches one
	// and refuses its removal, so deploys pass it back in (the Makefile looks it up; empty on a first deploy).
	WebACLArn string
	// SiteOrigin is the existing site's origin (https://<distribution domain>), passed back in because putting the
	// distribution's domain into the Lambda environment would make a CloudFormation cycle (the distribution depends
	// on the API, which depends on the Lambda). The Makefile looks up the stack's SiteUrl output (site-origin.sh).
	// The API takes it as ADMIN_ORIGIN, the WebAuthn origin; empty (a first deploy) leaves it unset, so /api/admin
	// answers 503.
	SiteOrigin             string
	NotifyConfigurationARN string
	NotifyCodePolicyARN    string
	// StripeEnabled provisions access to the stage Stripe parameters.
	StripeEnabled bool
	// OwnerReminderEmail enables the optional stage-specific owner-only digest subscription.
	OwnerReminderEmail string
	// ConfirmationEmailFrom is the exact production sender. ConfirmationIdentity may name its
	// verified domain, otherwise the address itself must be a verified SES identity.
	ConfirmationEmailFrom string
	ConfirmationIdentity  string
}

// notFoundCodeHead and notFoundCodeTail wrap the security headers in the viewer-request function that answers an
// unknown site path (no extension, not "/") with a generated 404 page. Anything else goes on to S3 untouched.
const (
	notFoundCodeHead = `function handler(event) {
  var uri = event.request.uri;
  if (uri === '/' || uri.lastIndexOf('.') > uri.lastIndexOf('/')) {
    return event.request;
  }
`
	notFoundCodeTail = `  h['content-type'] = { value: 'text/html; charset=utf-8' };
  h['cache-control'] = { value: 'no-cache' };
  return {
    statusCode: 404,
    statusDescription: 'Not Found',
    headers: h,
    body: '<!doctype html><html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><title>Page not found | Daywagon Rentals</title><link rel="icon" href="/favicon.svg"></head><body><main><h1>We couldn\'t find that page</h1><p>The link may be old or mistyped.</p><p><a href="/">Go to Daywagon Rentals</a></p></main></body></html>'
  };
}`
)

// viewerIPFunctionCode is the viewer-request function on /api/*. event.viewer.ip is a bare IPv4 or IPv6 address.
// Assigning the header replaces any value the client sent.
const viewerIPFunctionCode = `function handler(event) {
  var request = event.request;
  request.headers['x-rb-viewer-ip'] = { value: event.viewer.ip };
  return request;
}`

// ValidateStage returns an error unless stage is dev or prod.
func ValidateStage(stage string) error {
	if stage != "dev" && stage != "prod" {
		return fmt.Errorf("invalid stage %q: pass -c stage=dev or -c stage=prod", stage)
	}
	return nil
}

func confirmationSenderIdentity(p StackProps) (string, error) {
	if p.ConfirmationEmailFrom == "" && p.ConfirmationIdentity == "" {
		return "", nil
	}
	if p.Stage != "prod" || p.SiteOrigin == "" {
		return "", fmt.Errorf("a live confirmation sender requires prod and siteOrigin")
	}
	from := p.ConfirmationEmailFrom
	addr, err := mail.ParseAddress(from)
	if err != nil || addr.Address != from || strings.ContainsAny(from, "*?${}") || strings.ContainsFunc(from, func(r rune) bool { return r <= ' ' || r >= 127 }) {
		return "", fmt.Errorf("CONFIRMATION_EMAIL_FROM must be a single plain ASCII mailbox")
	}
	identity := p.ConfirmationIdentity
	if identity == "" || identity == from {
		return from, nil
	}
	domain := from[strings.LastIndexByte(from, '@')+1:]
	if identity == strings.ToLower(domain) {
		return identity, nil
	}
	return "", fmt.Errorf("CONFIRMATION_EMAIL_IDENTITY must match the sender or its lowercase domain")
}

// NewSiteStack builds the ReadyBorrow-<stage> stack. It panics on an invalid stage.
func NewSiteStack(scope constructs.Construct, p StackProps) awscdk.Stack {
	if err := ValidateStage(p.Stage); err != nil {
		panic(err)
	}
	confirmationIdentity, err := confirmationSenderIdentity(p)
	if err != nil {
		panic(err)
	}
	version := p.Version
	if version == "" {
		version = "dev"
	}
	isProd := p.Stage == "prod"

	removal := awscdk.RemovalPolicy_DESTROY
	if isProd {
		removal = awscdk.RemovalPolicy_RETAIN
	}

	stack := awscdk.NewStack(scope, jsii.String("ReadyBorrow-"+p.Stage), &awscdk.StackProps{Env: p.Env})

	// A tag-only update on a recently used Location key requires a forced update.
	awscdk.Tags_Of(stack).Add(jsii.String("Project"), jsii.String("Daywagon"), &awscdk.TagProps{
		ExcludeResourceTypes: jsii.Strings("AWS::Location::APIKey"),
	})

	tablePrefix := "readyborrow-" + p.Stage
	tables := map[string]awsdynamodb.Table{}
	for _, spec := range tableSpecs {
		tables[spec.name] = newTable(stack, tablePrefix, spec, removal, isProd)
	}

	logGroup := awslogs.NewLogGroup(stack, jsii.String("ApiLogGroup"), &awslogs.LogGroupProps{
		Retention:     awslogs.RetentionDays_TWO_WEEKS,
		RemovalPolicy: removal,
	})

	mapKeyName := "ReadyBorrow-" + p.Stage + "-map"
	// The origin secret is a plain SSM String created by `make origin-secret`. CloudFront gets a literal dynamic
	// reference that CloudFormation resolves at deploy time, so the template never holds the value. Do not use
	// StringParameter.valueForStringParameter (the value would show in describe-stacks) or valueFromLookup (it
	// would be written to cdk.context.json). ssm-secure references are not supported on CloudFront origin headers.
	originParam := "/readyborrow/" + p.Stage + "/origin-verify"

	fn := awslambda.NewFunction(stack, jsii.String("ApiFunction"), &awslambda.FunctionProps{
		Runtime:      awslambda.Runtime_PROVIDED_AL2023(),
		Architecture: awslambda.Architecture_ARM_64(),
		Handler:      jsii.String("bootstrap"),
		Code:         awslambda.Code_FromAsset(jsii.String(p.APIAssetPath), nil),
		MemorySize:   jsii.Number(256),
		Timeout:      awscdk.Duration_Seconds(jsii.Number(25)),
		LogGroup:     logGroup,
		Environment: &map[string]*string{
			"STAGE": jsii.String(p.Stage),
			// the API builds each table name as <TABLE_PREFIX>-<name>.
			"TABLE_PREFIX": jsii.String(tablePrefix),
			"VERSION":      jsii.String(version),
			// the key value is read at runtime with DescribeKey; CloudFormation never returns it.
			"MAP_KEY_NAME": jsii.String(mapKeyName),
			"HUB_LAT":      jsii.String(hubLat),
			"HUB_LNG":      jsii.String(hubLng),
			// the parameter name only; the Lambda reads the value at cold start.
			"ORIGIN_VERIFY_PARAM": jsii.String(originParam),
		},
	})
	if p.SiteOrigin != "" {
		fn.AddEnvironment(jsii.String("ADMIN_ORIGIN"), jsii.String(p.SiteOrigin), nil)
		fn.AddEnvironment(jsii.String("PUBLIC_BASE_URL"), jsii.String(p.SiteOrigin), nil)
	}
	if confirmationIdentity != "" {
		fn.AddEnvironment(jsii.String("CONFIRMATION_EMAIL_FROM"), jsii.String(p.ConfirmationEmailFrom), nil)
		identityARN := "arn:" + *awscdk.Aws_PARTITION() + ":ses:" + *stack.Region() + ":" + *stack.Account() + ":identity/" + confirmationIdentity
		fn.AddToRolePolicy(awsiam.NewPolicyStatement(&awsiam.PolicyStatementProps{
			Actions:   jsii.Strings("ses:SendEmail"),
			Resources: jsii.Strings(identityARN),
			Conditions: &map[string]any{
				"StringEquals": map[string]string{"ses:FromAddress": p.ConfirmationEmailFrom},
			},
		}))
	}
	if p.OwnerReminderEmail != "" {
		topic := awssns.NewTopic(stack, jsii.String("OwnerReminderTopic"), &awssns.TopicProps{
			TopicName: jsii.String("ReadyBorrow-" + p.Stage + "-owner-reminders"),
		})
		topic.AddSubscription(awssnssubscriptions.NewEmailSubscription(jsii.String(p.OwnerReminderEmail), nil))
		topic.GrantPublish(fn)
		fn.AddEnvironment(jsii.String("OWNER_REMINDER_TOPIC_ARN"), topic.TopicArn(), nil)
	}
	// Scheduled kit pickup is exercised on dev only, using the API's fake dev handoff. Prod stays off until the
	// founder confirms the real handoff values. Fake payments are also dev-only until Stripe SSM params exist.
	// Both are environment variables, not IAM.
	if p.Stage == "dev" {
		fn.AddEnvironment(jsii.String("SELF_PICKUP_ENABLED"), jsii.String("true"), nil)
		fn.AddEnvironment(jsii.String("FAKE_PAYMENTS_ENABLED"), jsii.String("true"), nil)
		if p.SiteOrigin != "" && p.NotifyConfigurationARN == "" && p.NotifyCodePolicyARN == "" {
			fn.AddEnvironment(jsii.String("FAKE_OTP_ENABLED"), jsii.String("true"), nil)
		}
	}
	if p.NotifyConfigurationARN != "" && p.NotifyCodePolicyARN != "" && p.SiteOrigin != "" {
		fn.AddEnvironment(jsii.String("NOTIFY_CONFIGURATION_ARN"), jsii.String(p.NotifyConfigurationARN), nil)
		fn.AddEnvironment(jsii.String("NOTIFY_CODE_POLICY_ARN"), jsii.String(p.NotifyCodePolicyARN), nil)
		for _, grant := range []struct{ action, resource string }{
			{"end-user-messaging:SendNotifyCodeVerification", p.NotifyCodePolicyARN},
			{"sms-voice:SendNotifyTextMessage", p.NotifyConfigurationARN},
		} {
			fn.AddToRolePolicy(awsiam.NewPolicyStatement(&awsiam.PolicyStatementProps{
				Actions:   &[]*string{jsii.String(grant.action)},
				Resources: &[]*string{jsii.String(grant.resource)},
			}))
		}
		// Validate accepts only a destination and reference and exposes no IAM resource scope.
		fn.AddToRolePolicy(awsiam.NewPolicyStatement(&awsiam.PolicyStatementProps{
			Actions:    &[]*string{jsii.String("end-user-messaging:ValidateNotifyCodeVerification")},
			Resources:  &[]*string{jsii.String("*")},
			Conditions: &map[string]any{"StringEquals": map[string]string{"aws:RequestedRegion": "us-east-2"}},
		}))
	}
	// Not GrantReadWriteData: that also grants Scan, BatchGetItem, BatchWriteItem, DescribeTable and more. One
	// statement per table, each with only the calls the API makes on it (tableSpec.actions). TransactWriteItems is
	// authorised per item action (Put, Update, Delete, ConditionCheck), so those are counted into the table they hit.
	// A table's index ARN is added only where it has an index the API queries.
	for _, spec := range tableSpecs {
		t := tables[spec.name]
		resources := []*string{t.TableArn()}
		if len(spec.gsis) > 0 {
			resources = append(resources, jsii.String(*t.TableArn()+"/index/*"))
		}
		var actions []*string
		for _, a := range spec.actions {
			actions = append(actions, jsii.String("dynamodb:"+a))
		}
		fn.AddToRolePolicy(awsiam.NewPolicyStatement(&awsiam.PolicyStatementProps{Actions: &actions, Resources: &resources}))
	}
	// A String parameter needs no KMS permission.
	fn.AddToRolePolicy(awsiam.NewPolicyStatement(&awsiam.PolicyStatementProps{
		Actions:   &[]*string{jsii.String("ssm:GetParameter")},
		Resources: &[]*string{jsii.String("arn:aws:ssm:" + *stack.Region() + ":" + *stack.Account() + ":parameter" + originParam)},
	}))
	if p.StripeEnabled {
		stripeParams := map[string]string{
			"STRIPE_SECRET_PARAM":      "/stripe/secret",
			"STRIPE_WEBHOOK_PARAM":     "/stripe/webhook",
			"STRIPE_PUBLISHABLE_PARAM": "/stripe/publishable",
		}
		var resources []*string
		for _, env := range []string{"STRIPE_SECRET_PARAM", "STRIPE_WEBHOOK_PARAM", "STRIPE_PUBLISHABLE_PARAM"} {
			path := "/readyborrow/" + p.Stage + stripeParams[env]
			fn.AddEnvironment(jsii.String(env), jsii.String(path), nil)
			resources = append(resources, jsii.String("arn:aws:ssm:"+*stack.Region()+":"+*stack.Account()+":parameter"+path))
		}
		fn.AddToRolePolicy(awsiam.NewPolicyStatement(&awsiam.PolicyStatementProps{
			Actions: &[]*string{jsii.String("ssm:GetParameter")}, Resources: &resources,
		}))
	}
	// Places V2 has one default provider; only these two operations are granted.
	fn.AddToRolePolicy(awsiam.NewPolicyStatement(&awsiam.PolicyStatementProps{
		Actions:   &[]*string{jsii.String("geo-places:Autocomplete"), jsii.String("geo-places:GetPlace")},
		Resources: &[]*string{jsii.String("arn:aws:geo-places:" + *stack.Region() + "::provider/default")},
	}))
	// Routes V2 also has one default provider; quotes need only this operation.
	fn.AddToRolePolicy(awsiam.NewPolicyStatement(&awsiam.PolicyStatementProps{
		Actions:   &[]*string{jsii.String("geo-routes:CalculateRoutes")},
		Resources: &[]*string{jsii.String("arn:aws:geo-routes:" + *stack.Region() + "::provider/default")},
	}))
	// Built from the name, not CfnAPIKey.AttrKeyArn: the key refers to the distribution, and the Lambda depends on
	// this policy, so a reference would make a dependency cycle.
	fn.AddToRolePolicy(awsiam.NewPolicyStatement(&awsiam.PolicyStatementProps{
		Actions:   &[]*string{jsii.String("geo:DescribeKey")},
		Resources: &[]*string{jsii.String("arn:aws:geo:" + *stack.Region() + ":" + *stack.Account() + ":api-key/" + mapKeyName)},
	}))

	api := awsapigatewayv2.NewHttpApi(stack, jsii.String("HttpApi"), &awsapigatewayv2.HttpApiProps{
		ApiName: jsii.String("Daywagon-" + p.Stage),
	})
	api.AddRoutes(&awsapigatewayv2.AddRoutesOptions{
		Path:    jsii.String("/api/{proxy+}"),
		Methods: &[]awsapigatewayv2.HttpMethod{awsapigatewayv2.HttpMethod_ANY},
		Integration: awsapigatewayv2integrations.NewHttpLambdaIntegration(
			jsii.String("ApiIntegration"), fn,
			&awsapigatewayv2integrations.HttpLambdaIntegrationProps{
				PayloadFormatVersion: awsapigatewayv2.PayloadFormatVersion_VERSION_2_0(),
			}),
	})
	// The L2 default stage has no throttling option, so set it on the CfnStage (D14).
	cfnStage := api.DefaultStage().Node().DefaultChild().(awsapigatewayv2.CfnStage)
	cfnStage.SetDefaultRouteSettings(&awsapigatewayv2.CfnStage_RouteSettingsProperty{
		ThrottlingRateLimit:  jsii.Number(10),
		ThrottlingBurstLimit: jsii.Number(20),
	})

	bucket := awss3.NewBucket(stack, jsii.String("SiteBucket"), &awss3.BucketProps{
		BlockPublicAccess: awss3.BlockPublicAccess_BLOCK_ALL(),
		EnforceSSL:        jsii.Bool(true),
		RemovalPolicy:     removal,
		AutoDeleteObjects: jsii.Bool(!isProd),
	})

	// api.ApiEndpoint() is "https://<id>.execute-api.<region>.amazonaws.com"; the host is element 2.
	apiDomain := awscdk.Fn_Select(jsii.Number(2), awscdk.Fn_Split(jsii.String("/"), api.ApiEndpoint(), nil))
	apiOrigin := awscloudfrontorigins.NewHttpOrigin(apiDomain, &awscloudfrontorigins.HttpOriginProps{
		ProtocolPolicy: awscloudfront.OriginProtocolPolicy_HTTPS_ONLY,
		CustomHeaders:  &map[string]*string{"X-Origin-Verify": jsii.String("{{resolve:ssm:" + originParam + "}}")},
	})

	// Security headers on both behaviours. The CSP is built from what the web app loads: same-origin fonts (index.html),
	// the Amazon Location Maps V2 host for style, tiles, sprites and glyphs (mapconfig.go), a same-origin MapLibre
	// worker (map.ts setWorkerUrl) plus blob: for its tile workers, and same-origin /api calls. The Stripe Payment
	// Element uses Stripe.js and its hosted payment and authentication frames. MapLibre sets styles through the
	// CSSOM, which a CSP allows, so style-src has no unsafe-inline.
	mapHost := awscdk.Fn_Join(jsii.String(""), &[]*string{jsii.String("https://maps.geo."), stack.Region(), jsii.String(".amazonaws.com")})
	csp := awscdk.Fn_Join(jsii.String(""), &[]*string{
		jsii.String("default-src 'self'; style-src 'self'; font-src 'self'; img-src 'self' data: blob: "),
		mapHost,
		jsii.String("; connect-src 'self' "), mapHost,
		jsii.String(" https://api.stripe.com; script-src 'self' https://js.stripe.com; frame-src https://js.stripe.com https://hooks.stripe.com; worker-src 'self' blob:; object-src 'none'; frame-ancestors 'none'; base-uri 'self'; form-action 'self'"),
	})
	// The headers are set by a viewer-response CloudFront Function, not a response headers policy: the CloudFront
	// Free flat-rate plan (founder, 2026-11-29) does not allow custom response headers policies. The CSP is enforced
	// on every stage, and violations go to /api/csp-report, which logs only the directive and blocked host.
	// headerLines assigns the security headers onto h; the viewer-response function and the generated not-found
	// response share it, because a response a viewer-request function generates skips the viewer-response one.
	headerLines := []*string{
		jsii.String(`  h['strict-transport-security'] = { value: 'max-age=31536000; includeSubDomains' };
  h['x-content-type-options'] = { value: 'nosniff' };
  h['referrer-policy'] = { value: 'strict-origin-when-cross-origin' };
  h['x-frame-options'] = { value: 'DENY' };
  h['permissions-policy'] = { value: 'camera=(), microphone=(), payment=(), usb=()' };
  h['content-security-policy'] = { value: "`),
		csp,
		jsii.String(`; report-uri /api/csp-report" };
`),
	}
	join := func(parts ...[]*string) *string {
		var all []*string
		for _, p := range parts {
			all = append(all, p...)
		}
		return awscdk.Fn_Join(jsii.String(""), &all)
	}
	headersCode := join(
		[]*string{jsii.String("function handler(event) {\n  var h = event.response.headers;\n")},
		headerLines,
		[]*string{jsii.String("  return event.response;\n}")},
	)
	headers := awscloudfront.NewFunction(stack, jsii.String("SecurityHeadersFn"), &awscloudfront.FunctionProps{
		Code:    awscloudfront.FunctionCode_FromInline(headersCode),
		Runtime: awscloudfront.FunctionRuntime_JS_2_0(),
		Comment: jsii.String("Security response headers"),
	})
	// Unknown site paths: the site is one page with hash routes, so every real URL is "/" or a file (it has an
	// extension). Any other path, such as /terms, gets a friendly 404 page generated here instead of the S3
	// AccessDenied XML. A CloudFront error-response mapping would also rewrite the API's own 403 and 404, so this
	// function sits on the default behavior only. The body has no inline style or script: the CSP forbids both.
	notFoundCode := join(
		[]*string{jsii.String(notFoundCodeHead + "  var h = {};\n")},
		headerLines,
		[]*string{jsii.String(notFoundCodeTail)},
	)
	notFound := awscloudfront.NewFunction(stack, jsii.String("SiteNotFoundFn"), &awscloudfront.FunctionProps{
		Code:    awscloudfront.FunctionCode_FromInline(notFoundCode),
		Runtime: awscloudfront.FunctionRuntime_JS_2_0(),
		Comment: jsii.String("Friendly 404 for unknown site paths"),
	})
	headerFns := &[]*awscloudfront.FunctionAssociation{
		{EventType: awscloudfront.FunctionEventType_VIEWER_REQUEST, Function: notFound},
		{EventType: awscloudfront.FunctionEventType_VIEWER_RESPONSE, Function: headers},
	}

	// The API's per-visitor limits need the client IP. CloudFront doesn't forward CloudFront-Viewer-Address through
	// ALL_VIEWER_EXCEPT_HOST_HEADER, but that policy forwards every other viewer header, so a viewer-request function
	// on /api/* only sets x-rb-viewer-ip from event.viewer.ip, always overwriting a client-sent value.
	viewerIP := awscloudfront.NewFunction(stack, jsii.String("ViewerIpFn"), &awscloudfront.FunctionProps{
		Code:    awscloudfront.FunctionCode_FromInline(jsii.String(viewerIPFunctionCode)),
		Runtime: awscloudfront.FunctionRuntime_JS_2_0(),
		Comment: jsii.String("Sets x-rb-viewer-ip for the API"),
	})
	apiFns := &[]*awscloudfront.FunctionAssociation{
		{EventType: awscloudfront.FunctionEventType_VIEWER_REQUEST, Function: viewerIP},
		{EventType: awscloudfront.FunctionEventType_VIEWER_RESPONSE, Function: headers},
	}

	// No error-response mapping (no SPA fallback): it would apply to the API behavior too, and API 403/404 must reach
	// the client unchanged. Unknown site paths are answered by the notFound viewer-request function instead.
	dist := awscloudfront.NewDistribution(stack, jsii.String("Distribution"), &awscloudfront.DistributionProps{
		DefaultRootObject: jsii.String("index.html"),
		WebAclId:          optionalString(p.WebACLArn),
		DefaultBehavior: &awscloudfront.BehaviorOptions{
			Origin:               awscloudfrontorigins.S3BucketOrigin_WithOriginAccessControl(bucket, nil),
			ViewerProtocolPolicy: awscloudfront.ViewerProtocolPolicy_REDIRECT_TO_HTTPS,
			FunctionAssociations: headerFns,
		},
		AdditionalBehaviors: &map[string]*awscloudfront.BehaviorOptions{
			"/api/*": {
				Origin:               apiOrigin,
				ViewerProtocolPolicy: awscloudfront.ViewerProtocolPolicy_REDIRECT_TO_HTTPS,
				AllowedMethods:       awscloudfront.AllowedMethods_ALLOW_ALL(),
				CachePolicy:          awscloudfront.CachePolicy_CACHING_DISABLED(),
				OriginRequestPolicy:  awscloudfront.OriginRequestPolicy_ALL_VIEWER_EXCEPT_HOST_HEADER(),
				FunctionAssociations: apiFns,
			},
		},
	})

	// The key ships to browsers, so it is read-only Maps V2 and limited to this site (and local dev outside prod).
	// geo-maps:* because the style descriptor, sprites and glyphs are separate Maps V2 operations that GetTile alone may not cover.
	referers := []*string{jsii.String("https://" + *dist.DistributionDomainName() + "/*")}
	if !isProd {
		referers = append(referers, jsii.String("http://localhost:5173/*"))
	}
	awslocation.NewCfnAPIKey(stack, jsii.String("MapKey"), &awslocation.CfnAPIKeyProps{
		// Updating the distribution can refresh its domain reference even when the
		// resolved referer is identical. Location requires confirmation on a recently used dev key.
		ForceUpdate: jsii.Bool(!isProd),
		KeyName:     jsii.String(mapKeyName),
		NoExpiry:    jsii.Bool(true),
		Restrictions: &awslocation.CfnAPIKey_ApiKeyRestrictionsProperty{
			AllowActions:   &[]*string{jsii.String("geo-maps:*")},
			AllowResources: &[]*string{jsii.String("arn:aws:geo-maps:" + *stack.Region() + "::provider/default")},
			AllowReferers:  &referers,
		},
	})

	// One deployment per cache class, all from the same asset. Each excludes everything it
	// does not own, which also limits its prune to its own keys, so the deployments never
	// delete each other's files.
	immutable := []awss3deployment.CacheControl{
		awss3deployment.CacheControl_SetPublic(),
		awss3deployment.CacheControl_MaxAge(awscdk.Duration_Days(jsii.Number(365))),
		awss3deployment.CacheControl_Immutable(),
	}
	week := []awss3deployment.CacheControl{
		awss3deployment.CacheControl_SetPublic(),
		awss3deployment.CacheControl_MaxAge(awscdk.Duration_Days(jsii.Number(7))),
	}
	siteSource := []awss3deployment.ISource{awss3deployment.Source_Asset(jsii.String(p.WebAssetPath), nil)}
	hashedAssets := awss3deployment.NewBucketDeployment(stack, jsii.String("SiteAssetsDeployment"), &awss3deployment.BucketDeploymentProps{
		Sources:           &siteSource,
		DestinationBucket: bucket,
		Exclude:           &[]*string{jsii.String("*")},
		Include:           &[]*string{jsii.String("assets/*")},
		CacheControl:      &immutable,
		// Old hashed files stay, so a page loaded before a deploy can still fetch its lazy chunks.
		Prune: jsii.Bool(false),
	})
	// Font filenames are not hashed, so a swapped font must not stay cached for long.
	fonts := awss3deployment.NewBucketDeployment(stack, jsii.String("SiteFontsDeployment"), &awss3deployment.BucketDeploymentProps{
		Sources:           &siteSource,
		DestinationBucket: bucket,
		Exclude:           &[]*string{jsii.String("*")},
		Include:           &[]*string{jsii.String("fonts/*.woff2")},
		CacheControl:      &week,
		ContentType:       jsii.String("font/woff2"),
	})
	// Owns the invalidation, so it must finish after the other uploads.
	shell := awss3deployment.NewBucketDeployment(stack, jsii.String("SiteDeployment"), &awss3deployment.BucketDeploymentProps{
		Sources:           &siteSource,
		DestinationBucket: bucket,
		Exclude:           &[]*string{jsii.String("assets/*"), jsii.String("fonts/*.woff2")},
		CacheControl:      &[]awss3deployment.CacheControl{awss3deployment.CacheControl_NoCache()},
		Distribution:      dist,
		DistributionPaths: &[]*string{jsii.String("/*")},
	})
	shell.Node().AddDependency(hashedAssets)
	shell.Node().AddDependency(fonts)

	addAlarms(stack, p.Stage, fn, api, logGroup)
	addBalanceSchedule(stack, p.Stage, fn)
	addJobSchedule(stack, p.Stage, fn, "ConfirmationEmail", "confirmation-email", "rate(1 minute)", "", `{"job":"confirmation-email"}`)

	awscdk.NewCfnOutput(stack, jsii.String("SiteUrl"), &awscdk.CfnOutputProps{
		Value: jsii.String("https://" + *dist.DistributionDomainName()),
	})
	awscdk.NewCfnOutput(stack, jsii.String("ApiUrl"), &awscdk.CfnOutputProps{
		Value: api.ApiEndpoint(),
	})

	return stack
}

func addBalanceSchedule(stack awscdk.Stack, stage string, fn awslambda.Function) {
	addJobSchedule(stack, stage, fn, "Balance", "balance", "cron(0 21 * * ? *)", "America/New_York",
		`{"job":"balance","scheduledTime":"<aws.scheduler.scheduled-time>"}`)
}

func addJobSchedule(stack awscdk.Stack, stage string, fn awslambda.Function, id, suffix, expression, timezone, input string) {
	name := "ReadyBorrow-" + stage + "-" + suffix
	group := awsscheduler.NewCfnScheduleGroup(stack, jsii.String(id+"ScheduleGroup"), &awsscheduler.CfnScheduleGroupProps{
		Name: jsii.String(name),
	})
	role := awsiam.NewRole(stack, jsii.String(id+"ScheduleRole"), &awsiam.RoleProps{
		AssumedBy: awsiam.NewServicePrincipal(jsii.String("scheduler.amazonaws.com"), &awsiam.ServicePrincipalOpts{
			Conditions: &map[string]any{
				"StringEquals": map[string]any{"aws:SourceAccount": stack.Account(), "aws:SourceArn": group.AttrArn()},
			},
		}),
		InlinePolicies: &map[string]awsiam.PolicyDocument{
			"InvokeApiFunction": awsiam.NewPolicyDocument(&awsiam.PolicyDocumentProps{
				Statements: &[]awsiam.PolicyStatement{awsiam.NewPolicyStatement(&awsiam.PolicyStatementProps{
					Actions:   &[]*string{jsii.String("lambda:InvokeFunction")},
					Resources: &[]*string{fn.FunctionArn()},
				})},
			}),
		},
	})
	awsscheduler.NewCfnSchedule(stack, jsii.String(id+"Schedule"), &awsscheduler.CfnScheduleProps{
		Name:                       jsii.String(name),
		GroupName:                  group.Ref(),
		ScheduleExpression:         jsii.String(expression),
		ScheduleExpressionTimezone: optionalString(timezone),
		FlexibleTimeWindow:         &awsscheduler.CfnSchedule_FlexibleTimeWindowProperty{Mode: jsii.String("OFF")},
		Target: &awsscheduler.CfnSchedule_TargetProperty{
			Arn:         fn.FunctionArn(),
			RoleArn:     role.RoleArn(),
			Input:       jsii.String(input),
			RetryPolicy: &awsscheduler.CfnSchedule_RetryPolicyProperty{MaximumRetryAttempts: jsii.Number(2)},
		},
	})
}

// gsiSpec is a global secondary index. Lookup indexes may project keys only.
type gsiSpec struct {
	name, pk, sk string
	keysOnly     bool
}

// tableSpec is one DynamoDB table; the name is suffixed to readyborrow-<stage>-.
type tableSpec struct {
	name, pk, sk string
	// ttl is the TTL attribute, empty for none.
	ttl string
	// pitr turns on point-in-time recovery (every stage; founder OK'd dev backups 2026-12-01).
	pitr bool
	gsis []gsiSpec
	// actions are the DynamoDB actions (without the "dynamodb:" prefix) the API Lambda uses on this table, derived from
	// the stores in api/internal. A transaction's Put, Update, Delete and ConditionCheck items count as PutItem,
	// UpdateItem, DeleteItem and ConditionCheckItem. The seed-inventory CLI runs under the operator's own identity.
	actions []string
}

// tableSpecs is the 8-table data model (12c DD1). Keys and attributes are plain names, never pk/sk.
var tableSpecs = []tableSpec{
	// inventory: stock reads the row and updates its allocation; rows are seeded by cmd/seed-inventory, never by the API.
	{name: "inventory", pk: "itemId", pitr: true, actions: []string{"GetItem", "UpdateItem"}},
	// reservations: the mirror rows written by stock holds, and queried for usage.
	{name: "reservations", pk: "itemId", sk: "reservationId", pitr: true, actions: []string{"PutItem", "UpdateItem", "DeleteItem", "Query"}},
	// holds: stock holds (Put, Update, ConditionCheck, Get), the booking claim (Update) and the expiry sweep (Query on the index). TTL removes rows.
	{name: "holds", pk: "holdId", ttl: "deleteAfter", pitr: true, gsis: []gsiSpec{
		{name: "pending-by-expiry", pk: "pendingQueue", sk: "expiresAt"},
	}, actions: []string{"GetItem", "PutItem", "UpdateItem", "ConditionCheckItem", "Query"}},
	// bookings: the money queue and phone-based reservation lookup each query their own index.
	{name: "bookings", pk: "bookingId", pitr: true, gsis: []gsiSpec{
		{name: "pending-money", pk: "moneyQueue", sk: "moneyCheckedAt"},
		{name: "by-phone", pk: "phoneHash", sk: "createdAt", keysOnly: true},
	}, actions: []string{"GetItem", "PutItem", "UpdateItem", "ConditionCheckItem", "Query"}},
	// schedule: stops, handoff reminders, availability counters, blocks and private confirmation outbox partitions.
	{name: "schedule", pk: "serviceMonth", sk: "stopId", pitr: true, actions: []string{"GetItem", "PutItem", "UpdateItem", "DeleteItem", "ConditionCheckItem", "Query"}},
	{name: "admin", pk: "kind", sk: "id", ttl: "deleteAfter", pitr: true, actions: []string{"GetItem", "PutItem", "UpdateItem", "DeleteItem", "Query"}},
	// webhooks: event markers and the dev fake intents; rows expire by TTL.
	{name: "webhooks", pk: "eventId", ttl: "deleteAfter", actions: []string{"GetItem", "PutItem"}},
	// analytics: waitlist and demand puts, funnel counter updates; rows expire by TTL.
	{name: "analytics", pk: "kind", sk: "id", ttl: "deleteAfter", actions: []string{"PutItem", "UpdateItem"}},
}

func stringAttr(name string) *awsdynamodb.Attribute {
	return &awsdynamodb.Attribute{Name: jsii.String(name), Type: awsdynamodb.AttributeType_STRING}
}

// newTable adds one on-demand table named <prefix>-<name>, with PITR where the spec asks. Prod keeps it (RETAIN,
// deletion protection); dev tables are destroyed with the stack.
func newTable(scope constructs.Construct, prefix string, spec tableSpec, removal awscdk.RemovalPolicy, isProd bool) awsdynamodb.Table {
	props := &awsdynamodb.TableProps{
		TableName:    jsii.String(prefix + "-" + spec.name),
		PartitionKey: stringAttr(spec.pk),
		BillingMode:  awsdynamodb.BillingMode_PAY_PER_REQUEST,
		PointInTimeRecoverySpecification: &awsdynamodb.PointInTimeRecoverySpecification{
			PointInTimeRecoveryEnabled: jsii.Bool(spec.pitr),
		},
		DeletionProtection: jsii.Bool(isProd),
		RemovalPolicy:      removal,
	}
	if spec.sk != "" {
		props.SortKey = stringAttr(spec.sk)
	}
	if spec.ttl != "" {
		props.TimeToLiveAttribute = jsii.String(spec.ttl)
	}
	t := awsdynamodb.NewTable(scope, jsii.String(strings.ToUpper(spec.name[:1])+spec.name[1:]+"Table"), props)
	for _, g := range spec.gsis {
		projection := awsdynamodb.ProjectionType_ALL
		if g.keysOnly {
			projection = awsdynamodb.ProjectionType_KEYS_ONLY
		}
		gp := &awsdynamodb.GlobalSecondaryIndexProps{
			IndexName:      jsii.String(g.name),
			PartitionKey:   stringAttr(g.pk),
			ProjectionType: projection,
		}
		if g.sk != "" {
			gp.SortKey = stringAttr(g.sk)
		}
		t.AddGlobalSecondaryIndex(gp)
	}
	return t
}

// optionalString returns nil for "", so an unset optional property is left out of the template.
func optionalString(v string) *string {
	if v == "" {
		return nil
	}
	return jsii.String(v)
}
