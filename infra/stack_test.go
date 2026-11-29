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
	apiDir, webDir := t.TempDir(), t.TempDir()
	if err := os.WriteFile(filepath.Join(apiDir, "bootstrap"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(webDir, "index.html"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	app := awscdk.NewApp(nil)
	stack := NewSiteStack(app, StackProps{Stage: stage, APIAssetPath: apiDir, WebAssetPath: webDir})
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
	}))
	tpl.HasResource(jsii.String("AWS::DynamoDB::Table"), m(map[string]any{
		"DeletionPolicy": "Delete",
	}))
}

func TestProdTable(t *testing.T) {
	tpl := synth(t, "prod")
	tpl.HasResourceProperties(jsii.String("AWS::DynamoDB::Table"), m(map[string]any{
		"PointInTimeRecoverySpecification": map[string]any{"PointInTimeRecoveryEnabled": true},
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
				"STAGE":        "dev",
				"TABLE_NAME":   assertions.Match_AnyValue(),
				"VERSION":      "dev",
				"MAP_KEY_NAME": "ReadyBorrow-dev-map",
				"HUB_LAT":      "39.028",
				"HUB_LNG":      "-84.218",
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
				"FunctionAssociations": assertions.Match_Absent(),
			})),
			"CacheBehaviors": []any{
				assertions.Match_ObjectLike(m(map[string]any{
					"PathPattern":          "/api/*",
					"TargetOriginId":       *apiOriginID.AsString(),
					"ViewerProtocolPolicy": "redirect-to-https",
					"FunctionAssociations": assertions.Match_Absent(),
				})),
			},
			"CustomErrorResponses": assertions.Match_Absent(),
		},
	}))
}

func TestSecurityHeaders(t *testing.T) {
	tpl := synth(t, "dev")
	policyID := tpl.GetResourceId(jsii.String("AWS::CloudFront::ResponseHeadersPolicy"), m(map[string]any{}))
	tpl.ResourceCountIs(jsii.String("AWS::CloudFront::ResponseHeadersPolicy"), jsii.Number(1))
	tpl.HasResourceProperties(jsii.String("AWS::CloudFront::ResponseHeadersPolicy"), m(map[string]any{
		"ResponseHeadersPolicyConfig": map[string]any{
			"SecurityHeadersConfig": map[string]any{
				"StrictTransportSecurity": map[string]any{"AccessControlMaxAgeSec": 31536000, "IncludeSubdomains": true, "Override": true},
				"ContentTypeOptions":      map[string]any{"Override": true},
				"ReferrerPolicy":          map[string]any{"ReferrerPolicy": "strict-origin-when-cross-origin", "Override": true},
				"FrameOptions":            map[string]any{"FrameOption": "DENY", "Override": true},
			},
		},
	}))

	csp, reportOnly := cspOf(t, tpl)
	if !reportOnly || !strings.HasSuffix(csp, "; report-uri /api/csp-report") {
		t.Errorf("dev CSP must be report-only with a report-uri, got reportOnly=%v %q", reportOnly, csp)
	}
	if prodCSP, prodReportOnly := cspOf(t, synth(t, "prod")); prodReportOnly || strings.Contains(prodCSP, "report-uri") ||
		!strings.Contains(prodCSP, "default-src 'self'") {
		t.Errorf("prod CSP must be enforced without a report-uri, got reportOnly=%v %q", prodReportOnly, prodCSP)
	}
	for _, want := range []string{
		"default-src 'self'",
		"style-src 'self' https://fonts.googleapis.com;",
		"font-src https://fonts.gstatic.com;",
		"img-src 'self' data: blob: https://maps.geo.<region>.amazonaws.com;",
		"connect-src 'self' https://maps.geo.<region>.amazonaws.com;",
		"worker-src 'self' blob:",
		"frame-ancestors 'none'",
		"base-uri 'self'",
		"form-action 'self'",
	} {
		if !strings.Contains(csp, want) {
			t.Errorf("CSP %q is missing %q", csp, want)
		}
	}
	for _, bad := range []string{"unsafe-eval", "unsafe-inline", "stripe"} {
		if strings.Contains(csp, bad) {
			t.Errorf("CSP %q must not contain %q", csp, bad)
		}
	}

	tpl.HasResourceProperties(jsii.String("AWS::CloudFront::Distribution"), m(map[string]any{
		"DistributionConfig": map[string]any{
			"DefaultCacheBehavior": assertions.Match_ObjectLike(m(map[string]any{
				"ResponseHeadersPolicyId": map[string]any{"Ref": *policyID},
			})),
			"CacheBehaviors": []any{
				assertions.Match_ObjectLike(m(map[string]any{
					"PathPattern":             "/api/*",
					"ResponseHeadersPolicyId": map[string]any{"Ref": *policyID},
				})),
			},
		},
	}))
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

// cspOf returns the CloudFront CSP, flattened (the Location host's region becomes <region>), and whether it is sent
// as the report-only header.
func cspOf(t *testing.T, tpl assertions.Template) (string, bool) {
	t.Helper()
	var doc map[string]any
	raw, err := json.Marshal(tpl.ToJSON())
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	flatten := func(v any) string {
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
		walk(v)
		return out
	}
	for _, r := range doc["Resources"].(map[string]any) {
		res := r.(map[string]any)
		if res["Type"] != "AWS::CloudFront::ResponseHeadersPolicy" {
			continue
		}
		cfg := res["Properties"].(map[string]any)["ResponseHeadersPolicyConfig"].(map[string]any)
		if sec, ok := cfg["SecurityHeadersConfig"].(map[string]any)["ContentSecurityPolicy"].(map[string]any); ok {
			return flatten(sec["ContentSecurityPolicy"]), false
		}
		if custom, ok := cfg["CustomHeadersConfig"].(map[string]any); ok {
			for _, h := range custom["Items"].([]any) {
				item := h.(map[string]any)
				if item["Header"] == "Content-Security-Policy-Report-Only" {
					return flatten(item["Value"]), true
				}
			}
		}
	}
	t.Fatal("no CSP found")
	return "", false
}
