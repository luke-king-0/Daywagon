package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/aws/aws-cdk-go/awscdk/v2"
	"github.com/aws/aws-cdk-go/awscdk/v2/assertions"
	"github.com/aws/jsii-runtime-go"
)

// synth builds the stack against tiny temp asset dirs so tests don't depend on `make build`.
func synth(t *testing.T, stage string) assertions.Template {
	t.Helper()
	return synthProps(t, StackProps{Stage: stage})
}

// synthProps is synth with extra props; the asset paths are filled in.
func synthProps(t *testing.T, p StackProps) assertions.Template {
	t.Helper()
	apiDir, webDir := t.TempDir(), t.TempDir()
	if err := os.WriteFile(filepath.Join(apiDir, "bootstrap"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(webDir, "index.html"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	app := awscdk.NewApp(nil)
	p.APIAssetPath, p.WebAssetPath = apiDir, webDir
	stack := NewSiteStack(app, p)
	return assertions.Template_FromStack(stack, nil)
}

func m(v map[string]any) *map[string]any { return &v }

func TestTable(t *testing.T) {
	tpl := synth(t, "dev")
	tpl.ResourceCountIs(jsii.String("AWS::DynamoDB::Table"), jsii.Number(1))
	tpl.HasResourceProperties(jsii.String("AWS::DynamoDB::Table"), m(map[string]any{
		"BillingMode": "PAY_PER_REQUEST",
		"KeySchema": []any{
			map[string]any{"AttributeName": "pk", "KeyType": "HASH"},
			map[string]any{"AttributeName": "sk", "KeyType": "RANGE"},
		},
		"AttributeDefinitions": []any{
			map[string]any{"AttributeName": "pk", "AttributeType": "S"},
			map[string]any{"AttributeName": "sk", "AttributeType": "S"},
		},
		"TimeToLiveSpecification":          map[string]any{"AttributeName": "ttl", "Enabled": true},
		"PointInTimeRecoverySpecification": map[string]any{"PointInTimeRecoveryEnabled": false},
		"DeletionProtectionEnabled":        false,
	}))
	tpl.HasResource(jsii.String("AWS::DynamoDB::Table"), m(map[string]any{
		"DeletionPolicy": "Delete",
	}))
}

func TestProdTable(t *testing.T) {
	tpl := synth(t, "prod")
	tpl.HasResourceProperties(jsii.String("AWS::DynamoDB::Table"), m(map[string]any{
		"PointInTimeRecoverySpecification": map[string]any{"PointInTimeRecoveryEnabled": true},
		"DeletionProtectionEnabled":        true,
	}))
	tpl.HasResource(jsii.String("AWS::DynamoDB::Table"), m(map[string]any{
		"DeletionPolicy": "Retain",
	}))
}

func TestLambda(t *testing.T) {
	tpl := synth(t, "dev")
	tpl.HasResourceProperties(jsii.String("AWS::Lambda::Function"), m(map[string]any{
		"Runtime":       "provided.al2023",
		"Architectures": []any{"arm64"},
		"Handler":       "bootstrap",
		"MemorySize":    256,
		"Timeout":       25,
		"Environment": map[string]any{
			"Variables": map[string]any{
				"STAGE":               "dev",
				"TABLE_NAME":          assertions.Match_AnyValue(),
				"VERSION":             "dev",
				"MAP_KEY_NAME":        "ReadyBorrow-dev-map",
				"HUB_LAT":             "39.028",
				"HUB_LNG":             "-84.218",
				"ORIGIN_VERIFY_PARAM": "/readyborrow/dev/origin-verify",
			},
		},
	}))
}

func TestPlacesPolicy(t *testing.T) {
	tpl := synth(t, "dev")
	policies := tpl.FindResources(jsii.String("AWS::IAM::Policy"), m(map[string]any{}))
	var found int
	for _, res := range *policies {
		doc := (*res)["Properties"].(map[string]any)["PolicyDocument"].(map[string]any)
		for _, st := range doc["Statement"].([]any) {
			stmt := st.(map[string]any)
			actions, _ := stmt["Action"].([]any)
			for _, a := range actions {
				if s, _ := a.(string); strings.HasPrefix(s, "geo-places:") {
					found++
					want := map[string]any{
						"Effect":   "Allow",
						"Action":   []any{"geo-places:Autocomplete", "geo-places:GetPlace"},
						"Resource": map[string]any{"Fn::Join": []any{"", []any{"arn:aws:geo-places:", map[string]any{"Ref": "AWS::Region"}, "::provider/default"}}},
					}
					if !reflect.DeepEqual(stmt, want) {
						t.Fatalf("places statement = %v, want %v", stmt, want)
					}
				}
			}
		}
	}
	if found != 2 {
		t.Fatalf("found %d geo-places actions, want exactly 2 in one statement", found)
	}
}

func TestRoutesPolicy(t *testing.T) {
	tpl := synth(t, "dev")
	policies := tpl.FindResources(jsii.String("AWS::IAM::Policy"), m(map[string]any{}))
	var found int
	for _, res := range *policies {
		doc := (*res)["Properties"].(map[string]any)["PolicyDocument"].(map[string]any)
		for _, st := range doc["Statement"].([]any) {
			stmt := st.(map[string]any)
			if !strings.Contains(fmt.Sprint(stmt["Action"]), "geo-routes:") {
				continue
			}
			found++
			want := map[string]any{
				"Effect":   "Allow",
				"Action":   "geo-routes:CalculateRoutes",
				"Resource": map[string]any{"Fn::Join": []any{"", []any{"arn:aws:geo-routes:", map[string]any{"Ref": "AWS::Region"}, "::provider/default"}}},
			}
			if !reflect.DeepEqual(stmt, want) {
				t.Fatalf("routes statement = %v, want %v", stmt, want)
			}
		}
	}
	if found != 1 {
		t.Fatalf("found %d geo-routes statements, want 1", found)
	}
}

func TestLogGroup(t *testing.T) {
	tpl := synth(t, "dev")
	tpl.HasResourceProperties(jsii.String("AWS::Logs::LogGroup"), m(map[string]any{
		"RetentionInDays": 14,
	}))
}

func TestHTTPAPI(t *testing.T) {
	tpl := synth(t, "dev")
	tpl.HasResourceProperties(jsii.String("AWS::ApiGatewayV2::Api"), m(map[string]any{
		"ProtocolType": "HTTP",
	}))
	tpl.HasResourceProperties(jsii.String("AWS::ApiGatewayV2::Route"), m(map[string]any{
		"RouteKey": "ANY /api/{proxy+}",
	}))
	tpl.HasResourceProperties(jsii.String("AWS::ApiGatewayV2::Integration"), m(map[string]any{
		"IntegrationType":      "AWS_PROXY",
		"PayloadFormatVersion": "2.0",
	}))
	tpl.HasResourceProperties(jsii.String("AWS::ApiGatewayV2::Stage"), m(map[string]any{
		"DefaultRouteSettings": map[string]any{
			"ThrottlingRateLimit":  10,
			"ThrottlingBurstLimit": 20,
		},
	}))
}

func TestBucket(t *testing.T) {
	tpl := synth(t, "dev")
	tpl.HasResourceProperties(jsii.String("AWS::S3::Bucket"), m(map[string]any{
		"PublicAccessBlockConfiguration": map[string]any{
			"BlockPublicAcls":       true,
			"BlockPublicPolicy":     true,
			"IgnorePublicAcls":      true,
			"RestrictPublicBuckets": true,
		},
	}))
	tpl.HasResourceProperties(jsii.String("Custom::S3AutoDeleteObjects"), m(map[string]any{}))
}

func TestProdBucketKeepsObjects(t *testing.T) {
	tpl := synth(t, "prod")
	tpl.ResourceCountIs(jsii.String("Custom::S3AutoDeleteObjects"), jsii.Number(0))
	tpl.HasResource(jsii.String("AWS::S3::Bucket"), m(map[string]any{"DeletionPolicy": "Retain"}))
}

func TestDistribution(t *testing.T) {
	tpl := synth(t, "dev")
	apiID := tpl.GetResourceId(jsii.String("AWS::ApiGatewayV2::Api"), m(map[string]any{}))
	apiOriginID := assertions.NewCapture(nil)
	tpl.ResourceCountIs(jsii.String("AWS::CloudFront::OriginAccessControl"), jsii.Number(1))
	tpl.HasResourceProperties(jsii.String("AWS::CloudFront::Distribution"), m(map[string]any{
		"DistributionConfig": map[string]any{
			"Origins": assertions.Match_ArrayWith(&[]any{
				assertions.Match_ObjectLike(m(map[string]any{
					"Id": apiOriginID,
					"DomainName": map[string]any{"Fn::Select": []any{2, map[string]any{
						"Fn::Split": []any{"/", map[string]any{"Fn::GetAtt": []any{*apiID, "ApiEndpoint"}}},
					}}},
				})),
			}),
		},
	}))
	tpl.HasResourceProperties(jsii.String("AWS::CloudFront::Distribution"), m(map[string]any{
		"DistributionConfig": map[string]any{
			"DefaultRootObject": "index.html",
			"DefaultCacheBehavior": assertions.Match_ObjectLike(m(map[string]any{
				"ViewerProtocolPolicy": "redirect-to-https",
			})),
			"CacheBehaviors": []any{
				assertions.Match_ObjectLike(m(map[string]any{
					"PathPattern":          "/api/*",
					"TargetOriginId":       *apiOriginID.AsString(),
					"ViewerProtocolPolicy": "redirect-to-https",
				})),
			},
			"CustomErrorResponses": assertions.Match_Absent(),
		},
	}))
}

func TestSecurityHeaders(t *testing.T) {
	for _, stage := range []string{"dev", "prod"} {
		t.Run(stage, func(t *testing.T) {
			tpl := synth(t, stage)
			// The CloudFront Free plan rejects custom response headers policies, so there must be none.
			tpl.ResourceCountIs(jsii.String("AWS::CloudFront::ResponseHeadersPolicy"), jsii.Number(0))
			// The response-headers function, plus the viewer-IP request function (TestViewerIPFunction).
			tpl.ResourceCountIs(jsii.String("AWS::CloudFront::Function"), jsii.Number(2))
			headersFn := m(map[string]any{
				"FunctionConfig": assertions.Match_ObjectLike(m(map[string]any{"Runtime": "cloudfront-js-2.0", "Comment": "Security response headers"})),
			})
			tpl.HasResourceProperties(jsii.String("AWS::CloudFront::Function"), headersFn)
			fnArn := map[string]any{"Fn::GetAtt": []any{*tpl.GetResourceId(jsii.String("AWS::CloudFront::Function"), m(map[string]any{"Properties": headersFn})), "FunctionARN"}}
			assoc := []any{map[string]any{"EventType": "viewer-response", "FunctionARN": fnArn}}
			assocWith := func(a []any) any { return assertions.Match_ArrayWith(&a) }
			tpl.HasResourceProperties(jsii.String("AWS::CloudFront::Distribution"), m(map[string]any{
				"DistributionConfig": map[string]any{
					"DefaultCacheBehavior": assertions.Match_ObjectLike(m(map[string]any{"FunctionAssociations": assoc})),
					"CacheBehaviors": []any{assertions.Match_ObjectLike(m(map[string]any{
						"PathPattern": "/api/*", "FunctionAssociations": assocWith(assoc),
					}))},
				},
			}))

			code := functionCode(t, tpl)
			for _, want := range []string{
				"'strict-transport-security'] = { value: 'max-age=31536000; includeSubDomains' }",
				"'x-content-type-options'] = { value: 'nosniff' }",
				"'referrer-policy'] = { value: 'strict-origin-when-cross-origin' }",
				"'x-frame-options'] = { value: 'DENY' }",
				"'permissions-policy'] = { value: 'camera=(), microphone=(), payment=(), usb=()' }",
				"'content-security-policy']",
				"default-src 'self'",
				"style-src 'self' https://fonts.googleapis.com;",
				"font-src https://fonts.gstatic.com;",
				"img-src 'self' data: blob: https://maps.geo.<region>.amazonaws.com;",
				"connect-src 'self' https://maps.geo.<region>.amazonaws.com;",
				"worker-src 'self' blob:",
				"frame-ancestors 'none'",
				"base-uri 'self'",
				"form-action 'self'",
				"report-uri /api/csp-report",
			} {
				if !strings.Contains(code, want) {
					t.Errorf("function code is missing %q:\n%s", want, code)
				}
			}
			for _, bad := range []string{"unsafe-eval", "unsafe-inline", "stripe", "Report-Only"} {
				if strings.Contains(code, bad) {
					t.Errorf("function code must not contain %q", bad)
				}
			}
		})
	}
}

func TestOutputs(t *testing.T) {
	tpl := synth(t, "dev")
	tpl.HasOutput(jsii.String("SiteUrl"), m(map[string]any{}))
	tpl.HasOutput(jsii.String("ApiUrl"), m(map[string]any{}))
}

func TestInvalidStagePanics(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Fatal("expected panic for invalid stage")
		}
	}()
	NewSiteStack(awscdk.NewApp(nil), StackProps{Stage: "staging"})
}

func TestValidateStage(t *testing.T) {
	for _, s := range []string{"dev", "prod"} {
		if err := ValidateStage(s); err != nil {
			t.Errorf("%s: %v", s, err)
		}
	}
	for _, s := range []string{"", "staging", "DEV"} {
		if err := ValidateStage(s); err == nil {
			t.Errorf("%q: expected error", s)
		}
	}
}

func TestMapKey(t *testing.T) {
	for stage, wantRefs := range map[string]int{"dev": 2, "prod": 1} {
		tpl := synth(t, stage)
		tpl.ResourceCountIs(jsii.String("AWS::Location::APIKey"), jsii.Number(1))
		tpl.HasResourceProperties(jsii.String("AWS::Location::APIKey"), m(map[string]any{
			"KeyName":  "ReadyBorrow-" + stage + "-map",
			"NoExpiry": true,
			"Restrictions": map[string]any{
				"AllowActions":   []any{"geo-maps:*"},
				"AllowResources": []any{map[string]any{"Fn::Join": []any{"", []any{"arn:aws:geo-maps:", map[string]any{"Ref": "AWS::Region"}, "::provider/default"}}}},
				"AllowReferers":  assertions.Match_AnyValue(),
			},
		}))
		keys := tpl.FindResources(jsii.String("AWS::Location::APIKey"), m(map[string]any{}))
		for _, res := range *keys {
			refs := (*res)["Properties"].(map[string]any)["Restrictions"].(map[string]any)["AllowReferers"].([]any)
			if len(refs) != wantRefs {
				t.Fatalf("%s referers = %v, want %d", stage, refs, wantRefs)
			}
			site, _ := json.Marshal(refs[0])
			if !strings.Contains(string(site), "Distribution") || !strings.Contains(string(site), "/*") || !strings.Contains(string(site), "https://") {
				t.Fatalf("%s first referer is not the CloudFront site: %s", stage, site)
			}
			if stage == "dev" && refs[1] != "http://localhost:5173/*" {
				t.Fatalf("dev second referer = %v", refs[1])
			}
		}
	}
}

func TestDescribeKeyPolicy(t *testing.T) {
	tpl := synth(t, "dev")
	policies := tpl.FindResources(jsii.String("AWS::IAM::Policy"), m(map[string]any{}))
	var found int
	for _, res := range *policies {
		doc := (*res)["Properties"].(map[string]any)["PolicyDocument"].(map[string]any)
		for _, st := range doc["Statement"].([]any) {
			stmt := st.(map[string]any)
			if !strings.Contains(fmt.Sprint(stmt["Action"]), "geo:") {
				continue
			}
			found++
			want := map[string]any{
				"Effect": "Allow",
				"Action": "geo:DescribeKey",
				"Resource": map[string]any{"Fn::Join": []any{"", []any{
					"arn:aws:geo:", map[string]any{"Ref": "AWS::Region"}, ":", map[string]any{"Ref": "AWS::AccountId"}, ":api-key/ReadyBorrow-dev-map",
				}}},
			}
			if !reflect.DeepEqual(stmt, want) {
				t.Fatalf("describe key statement = %v, want %v", stmt, want)
			}
		}
	}
	if found != 1 {
		t.Fatalf("found %d geo: statements, want 1", found)
	}
}

// functionCode returns the headers function's code, flattened (the Location host's region becomes <region>).
func functionCode(t *testing.T, tpl assertions.Template) string {
	t.Helper()
	var doc map[string]any
	raw, err := json.Marshal(tpl.ToJSON())
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	var out string
	var walk func(any)
	walk = func(v any) {
		switch x := v.(type) {
		case string:
			out += x
		case map[string]any:
			if j, ok := x["Fn::Join"]; ok {
				for _, part := range j.([]any)[1].([]any) {
					walk(part)
				}
				return
			}
			out += "<region>"
		}
	}
	for _, r := range doc["Resources"].(map[string]any) {
		res := r.(map[string]any)
		if res["Type"] != "AWS::CloudFront::Function" {
			continue
		}
		props := res["Properties"].(map[string]any)
		if props["FunctionConfig"].(map[string]any)["Comment"] == "Security response headers" {
			walk(props["FunctionCode"])
			return out
		}
	}
	t.Fatal("no CloudFront function found")
	return ""
}

// statements returns every IAM policy statement in the template.
func statements(tpl assertions.Template) []map[string]any {
	var out []map[string]any
	policies := tpl.FindResources(jsii.String("AWS::IAM::Policy"), m(map[string]any{}))
	for _, res := range *policies {
		doc := (*res)["Properties"].(map[string]any)["PolicyDocument"].(map[string]any)
		for _, st := range doc["Statement"].([]any) {
			out = append(out, st.(map[string]any))
		}
	}
	return out
}

func TestDynamoPolicyIsScoped(t *testing.T) {
	tpl := synth(t, "dev")
	tableID := tpl.GetResourceId(jsii.String("AWS::DynamoDB::Table"), m(map[string]any{}))
	want := map[string]any{
		"Effect":   "Allow",
		"Action":   []any{"dynamodb:GetItem", "dynamodb:PutItem", "dynamodb:UpdateItem", "dynamodb:DeleteItem", "dynamodb:Query"},
		"Resource": map[string]any{"Fn::GetAtt": []any{*tableID, "Arn"}},
	}
	var found int
	for _, stmt := range statements(tpl) {
		if !strings.Contains(fmt.Sprint(stmt["Action"]), "dynamodb:") {
			continue
		}
		found++
		if !reflect.DeepEqual(stmt, want) {
			t.Fatalf("dynamodb statement = %v, want %v", stmt, want)
		}
	}
	if found != 1 {
		t.Fatalf("found %d dynamodb statements, want 1", found)
	}
	raw, err := json.Marshal(tpl.ToJSON())
	if err != nil {
		t.Fatal(err)
	}
	for _, banned := range []string{"dynamodb:Scan", "dynamodb:BatchWriteItem", "dynamodb:BatchGetItem", "dynamodb:DescribeTable", "dynamodb:*"} {
		if strings.Contains(string(raw), banned) {
			t.Fatalf("template contains %s", banned)
		}
	}
}

func TestOriginVerify(t *testing.T) {
	for _, stage := range []string{"dev", "prod"} {
		t.Run(stage, func(t *testing.T) {
			tpl := synth(t, stage)
			param := "/readyborrow/" + stage + "/origin-verify"
			tpl.HasResourceProperties(jsii.String("AWS::CloudFront::Distribution"), m(map[string]any{
				"DistributionConfig": map[string]any{
					"Origins": assertions.Match_ArrayWith(&[]any{
						assertions.Match_ObjectLike(m(map[string]any{
							"OriginCustomHeaders": []any{
								map[string]any{"HeaderName": "X-Origin-Verify", "HeaderValue": "{{resolve:ssm:" + param + "}}"},
							},
						})),
					}),
				},
			}))
			tpl.HasResourceProperties(jsii.String("AWS::Lambda::Function"), m(map[string]any{
				"Environment": map[string]any{"Variables": assertions.Match_ObjectLike(m(map[string]any{
					"ORIGIN_VERIFY_PARAM": param,
				}))},
			}))
			want := map[string]any{
				"Effect": "Allow",
				"Action": "ssm:GetParameter",
				"Resource": map[string]any{"Fn::Join": []any{"", []any{
					"arn:aws:ssm:", map[string]any{"Ref": "AWS::Region"}, ":", map[string]any{"Ref": "AWS::AccountId"}, ":parameter" + param,
				}}},
			}
			var found int
			for _, stmt := range statements(tpl) {
				if !strings.Contains(fmt.Sprint(stmt["Action"]), "ssm:") {
					continue
				}
				found++
				if !reflect.DeepEqual(stmt, want) {
					t.Fatalf("ssm statement = %v, want %v", stmt, want)
				}
			}
			if found != 1 {
				t.Fatalf("found %d ssm statements, want 1", found)
			}
		})
	}
}

// The CloudFront Free plan attaches a web ACL and refuses its removal, so a deploy must pass the attached one back.
func TestWebACL(t *testing.T) {
	const arn = "arn:aws:wafv2:us-east-1:111122223333:global/webacl/CreatedByCloudFront-test/abc"
	synthProps(t, StackProps{Stage: "dev", WebACLArn: arn}).HasResourceProperties(jsii.String("AWS::CloudFront::Distribution"),
		m(map[string]any{"DistributionConfig": assertions.Match_ObjectLike(m(map[string]any{"WebACLId": arn}))}))
	synth(t, "dev").HasResourceProperties(jsii.String("AWS::CloudFront::Distribution"),
		m(map[string]any{"DistributionConfig": assertions.Match_ObjectLike(m(map[string]any{"WebACLId": assertions.Match_Absent()}))}))
}

func TestSelfPickupEnvOnlyOnDev(t *testing.T) {
	dev := synth(t, "dev")
	dev.HasResourceProperties(jsii.String("AWS::Lambda::Function"), m(map[string]any{
		"Environment": map[string]any{
			"Variables": map[string]any{"SELF_PICKUP_ENABLED": "true"},
		},
	}))
	prod := synth(t, "prod")
	fns := prod.FindResources(jsii.String("AWS::Lambda::Function"), m(map[string]any{}))
	for _, res := range *fns {
		props := (*res)["Properties"].(map[string]any)
		env, _ := props["Environment"].(map[string]any)
		vars, _ := env["Variables"].(map[string]any)
		if _, ok := vars["SELF_PICKUP_ENABLED"]; ok {
			t.Error("prod Lambda sets SELF_PICKUP_ENABLED")
		}
	}
}

func TestFakePaymentsEnvOnlyOnDev(t *testing.T) {
	dev := synth(t, "dev")
	dev.HasResourceProperties(jsii.String("AWS::Lambda::Function"), m(map[string]any{
		"Environment": map[string]any{
			"Variables": map[string]any{"FAKE_PAYMENTS_ENABLED": "true"},
		},
	}))
	prod := synth(t, "prod")
	fns := prod.FindResources(jsii.String("AWS::Lambda::Function"), m(map[string]any{}))
	for _, res := range *fns {
		props := (*res)["Properties"].(map[string]any)
		env, _ := props["Environment"].(map[string]any)
		vars, _ := env["Variables"].(map[string]any)
		if _, ok := vars["FAKE_PAYMENTS_ENABLED"]; ok {
			t.Error("prod Lambda sets FAKE_PAYMENTS_ENABLED")
		}
	}
}

// The passkey origin can't come from the distribution (a dependency cycle), so deploys pass it back in.
func TestAdminOriginEnv(t *testing.T) {
	const origin = "https://d111111abcdef8.cloudfront.net"
	synthProps(t, StackProps{Stage: "dev", SiteOrigin: origin}).HasResourceProperties(jsii.String("AWS::Lambda::Function"), m(map[string]any{
		"Environment": map[string]any{"Variables": map[string]any{"ADMIN_ORIGIN": origin}},
	}))
	fns := synth(t, "dev").FindResources(jsii.String("AWS::Lambda::Function"), m(map[string]any{}))
	for _, res := range *fns {
		props := (*res)["Properties"].(map[string]any)
		env, _ := props["Environment"].(map[string]any)
		vars, _ := env["Variables"].(map[string]any)
		if _, ok := vars["ADMIN_ORIGIN"]; ok {
			t.Error("Lambda sets ADMIN_ORIGIN without a site origin")
		}
	}
}

// The per-visitor limits read x-rb-viewer-ip, which only a viewer-request function on /api/* may set.
func TestViewerIPFunction(t *testing.T) {
	if !strings.Contains(viewerIPFunctionCode, "request.headers['x-rb-viewer-ip'] = { value: event.viewer.ip };") {
		t.Fatalf("function code does not overwrite the header: %s", viewerIPFunctionCode)
	}
	tpl := synth(t, "dev")
	fns := tpl.FindResources(jsii.String("AWS::CloudFront::Function"), m(map[string]any{
		"Properties": map[string]any{"FunctionCode": viewerIPFunctionCode},
	}))
	if len(*fns) != 1 {
		t.Fatalf("viewer ip functions = %d", len(*fns))
	}
	var fnID string
	for id := range *fns {
		fnID = id
	}
	dists := tpl.FindResources(jsii.String("AWS::CloudFront::Distribution"), m(map[string]any{}))
	for _, d := range *dists {
		cfg := (*d)["Properties"].(map[string]any)["DistributionConfig"].(map[string]any)
		api := cfg["CacheBehaviors"].([]any)[0].(map[string]any)
		if got := viewerRequestFns(api); len(got) != 1 || !strings.Contains(got[0], fnID) {
			t.Errorf("/api/* viewer-request functions = %v, want %s", got, fnID)
		}
		if got := viewerRequestFns(cfg["DefaultCacheBehavior"].(map[string]any)); len(got) != 0 {
			t.Errorf("default behaviour has viewer-request functions: %v", got)
		}
		// The existing response-headers function stays on both behaviours.
		for _, b := range []map[string]any{api, cfg["DefaultCacheBehavior"].(map[string]any)} {
			found := false
			for _, a := range b["FunctionAssociations"].([]any) {
				if a.(map[string]any)["EventType"] == "viewer-response" {
					found = true
				}
			}
			if !found {
				t.Error("behaviour lost its viewer-response function")
			}
		}
		if api["OriginRequestPolicyId"] == nil {
			t.Error("api behaviour has no origin request policy")
		}
	}
}

func viewerRequestFns(behaviour map[string]any) []string {
	var out []string
	assocs, _ := behaviour["FunctionAssociations"].([]any)
	for _, a := range assocs {
		am := a.(map[string]any)
		if am["EventType"] == "viewer-request" {
			b, _ := json.Marshal(am["FunctionARN"])
			out = append(out, string(b))
		}
	}
	return out
}
