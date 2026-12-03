package main

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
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

// tableByName returns the synthesized properties of the table named name.
func tableByName(t *testing.T, tpl assertions.Template, name string) map[string]any {
	t.Helper()
	for _, r := range *tpl.FindResources(jsii.String("AWS::DynamoDB::Table"), nil) {
		props := (*r)["Properties"].(map[string]any)
		if props["TableName"] == name {
			return props
		}
	}
	t.Fatalf("no table %q", name)
	return nil
}

func keySchema(pk, sk string) []any {
	ks := []any{map[string]any{"AttributeName": pk, "KeyType": "HASH"}}
	if sk != "" {
		ks = append(ks, map[string]any{"AttributeName": sk, "KeyType": "RANGE"})
	}
	return ks
}

func TestTables(t *testing.T) {
	tpl := synth(t, "dev")
	tpl.ResourceCountIs(jsii.String("AWS::DynamoDB::Table"), jsii.Number(8))
	want := map[string]struct{ pk, sk, ttl string }{
		"inventory":    {"itemId", "", ""},
		"reservations": {"itemId", "reservationId", ""},
		"holds":        {"holdId", "", "deleteAfter"},
		"bookings":     {"bookingId", "", ""},
		"schedule":     {"serviceMonth", "stopId", ""},
		"admin":        {"kind", "id", "deleteAfter"},
		"webhooks":     {"eventId", "", "deleteAfter"},
		"analytics":    {"kind", "id", "deleteAfter"},
	}
	for name, w := range want {
		props := tableByName(t, tpl, "readyborrow-dev-"+name)
		if props["BillingMode"] != "PAY_PER_REQUEST" {
			t.Errorf("%s billing = %v", name, props["BillingMode"])
		}
		if !reflect.DeepEqual(props["KeySchema"], keySchema(w.pk, w.sk)) {
			t.Errorf("%s key schema = %v", name, props["KeySchema"])
		}
		ttl, has := props["TimeToLiveSpecification"]
		if w.ttl == "" && has {
			t.Errorf("%s has TTL %v, want none", name, ttl)
		}
		if w.ttl != "" && !reflect.DeepEqual(ttl, map[string]any{"AttributeName": w.ttl, "Enabled": true}) {
			t.Errorf("%s TTL = %v", name, ttl)
		}
		if props["DeletionProtectionEnabled"] != false {
			t.Errorf("%s deletion protection in dev", name)
		}
		if got := props["PointInTimeRecoverySpecification"].(map[string]any)["PointInTimeRecoveryEnabled"]; got != (name != "webhooks" && name != "analytics") {
			t.Errorf("%s PITR = %v in dev", name, got)
		}
	}
	tpl.AllResources(jsii.String("AWS::DynamoDB::Table"), m(map[string]any{"DeletionPolicy": "Delete"}))
}

func TestTableIndexes(t *testing.T) {
	tpl := synth(t, "dev")
	holds := tableByName(t, tpl, "readyborrow-dev-holds")
	wantHolds := []any{map[string]any{
		"IndexName":  "pending-by-expiry",
		"KeySchema":  keySchema("pendingQueue", "expiresAt"),
		"Projection": map[string]any{"ProjectionType": "ALL"},
	}}
	if !reflect.DeepEqual(holds["GlobalSecondaryIndexes"], wantHolds) {
		t.Errorf("holds GSIs = %v", holds["GlobalSecondaryIndexes"])
	}
	bookings := tableByName(t, tpl, "readyborrow-dev-bookings")
	wantBookings := []any{
		map[string]any{"IndexName": "pending-money", "KeySchema": keySchema("moneyQueue", "moneyCheckedAt"), "Projection": map[string]any{"ProjectionType": "ALL"}},
		map[string]any{"IndexName": "by-phone", "KeySchema": keySchema("phoneHash", "createdAt"), "Projection": map[string]any{"ProjectionType": "KEYS_ONLY"}},
	}
	if !reflect.DeepEqual(bookings["GlobalSecondaryIndexes"], wantBookings) {
		t.Errorf("bookings GSIs = %v", bookings["GlobalSecondaryIndexes"])
	}
	for _, name := range []string{"inventory", "reservations", "schedule", "admin", "webhooks", "analytics"} {
		if _, has := tableByName(t, tpl, "readyborrow-dev-"+name)["GlobalSecondaryIndexes"]; has {
			t.Errorf("%s has a GSI", name)
		}
	}
}

func TestProdTables(t *testing.T) {
	tpl := synth(t, "prod")
	tpl.ResourceCountIs(jsii.String("AWS::DynamoDB::Table"), jsii.Number(8))
	tpl.AllResources(jsii.String("AWS::DynamoDB::Table"), m(map[string]any{"DeletionPolicy": "Retain"}))
	pitr := map[string]bool{"inventory": true, "reservations": true, "holds": true, "bookings": true, "schedule": true,
		"admin": true, "webhooks": false, "analytics": false}
	for name, want := range pitr {
		props := tableByName(t, tpl, "readyborrow-prod-"+name)
		if got := props["PointInTimeRecoverySpecification"].(map[string]any)["PointInTimeRecoveryEnabled"]; got != want {
			t.Errorf("%s PITR = %v, want %v", name, got, want)
		}
		if props["DeletionProtectionEnabled"] != true {
			t.Errorf("%s deletion protection off in prod", name)
		}
	}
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
				"TABLE_PREFIX":        "readyborrow-dev",
				"VERSION":             "dev",
				"MAP_KEY_NAME":        "ReadyBorrow-dev-map",
				"HUB_LAT":             "39.072735",
				"HUB_LNG":             "-84.338062",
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

func TestSiteDeployments(t *testing.T) {
	tpl := synth(t, "dev")
	deployments := *tpl.FindResources(jsii.String("Custom::CDKBucketDeployment"), nil)
	if len(deployments) != 3 {
		t.Fatalf("got %d bucket deployments, want 3", len(deployments))
	}
	const immutable = "public, max-age=31536000, immutable"
	want := []struct {
		name         string
		exclude      []any
		include      any
		systemMeta   map[string]any
		invalidation bool
		prune        bool
	}{
		{"assets", []any{"*"}, []any{"assets/*"}, map[string]any{"cache-control": immutable}, false, false},
		{"fonts", []any{"*"}, []any{"fonts/*.woff2"}, map[string]any{"cache-control": "public, max-age=604800", "content-type": "font/woff2"}, false, true},
		{"shell", []any{"assets/*", "fonts/*.woff2"}, nil, map[string]any{"cache-control": "no-cache"}, true, true},
	}
	invalidating := 0
	for _, r := range deployments {
		props := (*r)["Properties"].(map[string]any)
		var matched bool
		for _, w := range want {
			if !reflect.DeepEqual(props["Exclude"], w.exclude) || !reflect.DeepEqual(props["Include"], w.include) {
				continue
			}
			matched = true
			if !reflect.DeepEqual(props["SystemMetadata"], w.systemMeta) {
				t.Errorf("%s SystemMetadata = %v, want %v", w.name, props["SystemMetadata"], w.systemMeta)
			}
			// Each filter set excludes what it does not own, so pruning stays inside it. Hashed
			// assets are never pruned, so pages loaded before a deploy keep their lazy chunks.
			if props["Prune"] != w.prune {
				t.Errorf("%s Prune = %v, want %v", w.name, props["Prune"], w.prune)
			}
			if _, has := props["DistributionId"]; has != w.invalidation {
				t.Errorf("%s has DistributionId = %v, want %v", w.name, has, w.invalidation)
			}
			if has := props["DistributionPaths"] != nil; has != w.invalidation {
				t.Errorf("%s has DistributionPaths = %v, want %v", w.name, has, w.invalidation)
			}
			if w.invalidation {
				invalidating++
				// The invalidation must run after every other upload.
				deps, _ := (*r)["DependsOn"].([]any)
				for _, other := range []string{"SiteAssetsDeploymentCustomResource", "SiteFontsDeploymentCustomResource"} {
					if !slices.ContainsFunc(deps, func(d any) bool { return strings.HasPrefix(d.(string), other) }) {
						t.Errorf("invalidating deployment does not depend on %s: %v", other, deps)
					}
				}
			}
		}
		if !matched {
			t.Errorf("unexpected deployment filters: exclude=%v include=%v", props["Exclude"], props["Include"])
		}
	}
	if invalidating != 1 {
		t.Errorf("%d deployments invalidate the cache, want 1", invalidating)
	}
}

func TestSecurityHeaders(t *testing.T) {
	for _, stage := range []string{"dev", "prod"} {
		t.Run(stage, func(t *testing.T) {
			tpl := synth(t, stage)
			// The CloudFront Free plan rejects custom response headers policies, so there must be none.
			tpl.ResourceCountIs(jsii.String("AWS::CloudFront::ResponseHeadersPolicy"), jsii.Number(0))
			// The response-headers function, the viewer-IP request function (TestViewerIPFunction) and the unknown-path
			// 404 function (TestUnknownSitePathsGetFriendly404).
			tpl.ResourceCountIs(jsii.String("AWS::CloudFront::Function"), jsii.Number(3))
			headersFn := m(map[string]any{
				"FunctionConfig": assertions.Match_ObjectLike(m(map[string]any{"Runtime": "cloudfront-js-2.0", "Comment": "Security response headers"})),
			})
			tpl.HasResourceProperties(jsii.String("AWS::CloudFront::Function"), headersFn)
			fnArn := map[string]any{"Fn::GetAtt": []any{*tpl.GetResourceId(jsii.String("AWS::CloudFront::Function"), m(map[string]any{"Properties": headersFn})), "FunctionARN"}}
			assoc := []any{map[string]any{"EventType": "viewer-response", "FunctionARN": fnArn}}
			assocWith := func(a []any) any { return assertions.Match_ArrayWith(&a) }
			tpl.HasResourceProperties(jsii.String("AWS::CloudFront::Distribution"), m(map[string]any{
				"DistributionConfig": map[string]any{
					"DefaultCacheBehavior": assertions.Match_ObjectLike(m(map[string]any{"FunctionAssociations": assocWith(assoc)})),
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
				"style-src 'self';",
				"font-src 'self';",
				"img-src 'self' data: blob: https://maps.geo.<region>.amazonaws.com;",
				"connect-src 'self' https://maps.geo.<region>.amazonaws.com https://api.stripe.com;",
				"script-src 'self' https://js.stripe.com;",
				"frame-src https://js.stripe.com https://hooks.stripe.com;",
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
			for _, bad := range []string{"unsafe-eval", "unsafe-inline", "Report-Only"} {
				if strings.Contains(code, bad) {
					t.Errorf("function code must not contain %q", bad)
				}
			}
		})
	}
}

// An unknown site path (no extension, not "/") is answered by a viewer-request function on the default behavior with
// a generated 404 page carrying the security headers. The API behavior must not get it, and the distribution must
// keep no error-response mapping (TestDistribution), because that would rewrite the API's own 403 and 404.
func TestUnknownSitePathsGetFriendly404(t *testing.T) {
	for _, stage := range []string{"dev", "prod"} {
		t.Run(stage, func(t *testing.T) {
			tpl := synth(t, stage)
			fn := m(map[string]any{"FunctionConfig": assertions.Match_ObjectLike(m(map[string]any{"Comment": "Friendly 404 for unknown site paths"}))})
			tpl.HasResourceProperties(jsii.String("AWS::CloudFront::Function"), fn)
			arn := map[string]any{"Fn::GetAtt": []any{*tpl.GetResourceId(jsii.String("AWS::CloudFront::Function"), m(map[string]any{"Properties": fn})), "FunctionARN"}}
			want := []any{map[string]any{"EventType": "viewer-request", "FunctionARN": arn}}
			tpl.HasResourceProperties(jsii.String("AWS::CloudFront::Distribution"), m(map[string]any{
				"DistributionConfig": map[string]any{
					"DefaultCacheBehavior": assertions.Match_ObjectLike(m(map[string]any{"FunctionAssociations": assertions.Match_ArrayWith(&want)})),
					"CustomErrorResponses": assertions.Match_Absent(),
				},
			}))
			tpl.HasResourceProperties(jsii.String("AWS::CloudFront::Distribution"), m(map[string]any{
				"DistributionConfig": map[string]any{
					"CacheBehaviors": []any{assertions.Match_ObjectLike(m(map[string]any{
						"PathPattern":          "/api/*",
						"FunctionAssociations": assertions.Match_Not(assertions.Match_ArrayWith(&want)),
					}))},
				},
			}))
			code := functionCodeFor(t, tpl, "Friendly 404 for unknown site paths")
			for _, w := range []string{"statusCode: 404", "'content-security-policy']", "'strict-transport-security']", "default-src 'self'", "text/html"} {
				if !strings.Contains(code, w) {
					t.Errorf("not-found function is missing %q:\n%s", w, code)
				}
			}
			for _, bad := range []string{"<style", "<script", "style=", "unsafe-inline"} {
				if strings.Contains(code, bad) {
					t.Errorf("not-found page must not use %q: the CSP forbids it", bad)
				}
			}
			runNotFoundFunction(t, code)
		})
	}
}

// runNotFoundFunction runs the function in Node (when available) over real paths: "/" and files go on to S3
// unchanged; anything else is a 404 page with the security headers.
func runNotFoundFunction(t *testing.T, code string) {
	t.Helper()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Log("node not found: skipping the behavioural check")
		return
	}
	script := code + `
const out = {};
for (const uri of ['/', '/index.html', '/assets/index-abc123.js', '/fonts/x.woff2', '/favicon.svg', '/terms', '/terms/', '/privacy', '/a/b/c', '/some.dir/page']) {
  const r = handler({ request: { uri, headers: {} } });
  out[uri] = r.statusCode ? { status: r.statusCode, csp: !!(r.headers['content-security-policy']), type: r.headers['content-type'].value, hasBody: r.body.indexOf('find that page') > 0 } : 'passthrough';
}
console.log(JSON.stringify(out));`
	res, err := exec.Command(node, "-e", script).Output() //nolint:gosec // node from LookPath, script from our own synthesized function code
	if err != nil {
		t.Fatalf("node: %v\n%s", err, res)
	}
	var got map[string]any
	if err := json.Unmarshal(res, &got); err != nil {
		t.Fatal(err)
	}
	page := map[string]any{"status": float64(404), "csp": true, "type": "text/html; charset=utf-8", "hasBody": true}
	for uri, want := range map[string]any{
		"/": "passthrough", "/index.html": "passthrough", "/assets/index-abc123.js": "passthrough", "/fonts/x.woff2": "passthrough",
		"/favicon.svg": "passthrough", "/terms": page, "/terms/": page, "/privacy": page, "/a/b/c": page, "/some.dir/page": page,
	} {
		if !reflect.DeepEqual(got[uri], want) {
			t.Errorf("%s: got %v, want %v", uri, got[uri], want)
		}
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
			"ForceUpdate": stage == "dev",
			"KeyName":     "ReadyBorrow-" + stage + "-map",
			"NoExpiry":    true,
			"Tags":        assertions.Match_Absent(),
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
	return functionCodeFor(t, tpl, "Security response headers")
}

// functionCodeFor returns the code of the CloudFront function with the given comment, with every token as <region>.
func functionCodeFor(t *testing.T, tpl assertions.Template, comment string) string {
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
		if props["FunctionConfig"].(map[string]any)["Comment"] == comment {
			walk(props["FunctionCode"])
			return out
		}
	}
	t.Fatalf("no CloudFront function with comment %q", comment)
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

// wantTableActions is the DynamoDB calls the API Lambda makes on each table, read from the stores in api/internal (a
// transaction's Put, Update, Delete and ConditionCheck items count as the matching action). Kept apart from
// tableSpecs on purpose: a change to either has to be made twice. A table's index is covered only where it has one.
var wantTableActions = map[string][]string{
	"inventory":    {"GetItem", "UpdateItem"},
	"reservations": {"PutItem", "UpdateItem", "DeleteItem", "Query"},
	"holds":        {"GetItem", "PutItem", "UpdateItem", "ConditionCheckItem", "Query"},
	"bookings":     {"GetItem", "PutItem", "UpdateItem", "ConditionCheckItem", "Query"},
	"schedule":     {"GetItem", "PutItem", "UpdateItem", "DeleteItem", "ConditionCheckItem", "Query"},
	"admin":        {"GetItem", "PutItem", "UpdateItem", "DeleteItem", "Query"},
	"webhooks":     {"GetItem", "PutItem"},
	"analytics":    {"PutItem", "UpdateItem"},
}

func TestDynamoPolicyIsScopedPerTable(t *testing.T) {
	tpl := synth(t, "dev")
	got := map[string]map[string]any{} // table name -> statement
	for _, stmt := range statements(tpl) {
		if !strings.Contains(fmt.Sprint(stmt["Action"]), "dynamodb:") {
			continue
		}
		res, ok := stmt["Resource"].([]any)
		if !ok || len(res) == 0 {
			// a lone resource is serialised as a bare value
			res = []any{stmt["Resource"]}
		}
		for _, spec := range tableSpecs {
			id := tpl.GetResourceId(jsii.String("AWS::DynamoDB::Table"), m(map[string]any{"Properties": map[string]any{"TableName": "readyborrow-dev-" + spec.name}}))
			arn := map[string]any{"Fn::GetAtt": []any{*id, "Arn"}}
			if !slices.ContainsFunc(res, func(r any) bool { return reflect.DeepEqual(r, arn) }) {
				continue
			}
			if got[spec.name] != nil {
				t.Fatalf("%s appears in two dynamodb statements", spec.name)
			}
			got[spec.name] = stmt
			idx := map[string]any{"Fn::Join": []any{"", []any{arn, "/index/*"}}}
			hasIdx := slices.ContainsFunc(res, func(r any) bool { return reflect.DeepEqual(r, idx) })
			if want := len(spec.gsis) > 0; hasIdx != want {
				t.Errorf("%s: index ARN present = %v, want %v (resources %v)", spec.name, hasIdx, want, res)
			}
			wantLen := 1
			if hasIdx {
				wantLen = 2
			}
			if len(res) != wantLen {
				t.Errorf("%s: %d resources, want %d: %v", spec.name, len(res), wantLen, res)
			}
		}
	}
	for _, spec := range tableSpecs {
		stmt := got[spec.name]
		if stmt == nil {
			t.Errorf("%s: no dynamodb statement", spec.name)
			continue
		}
		var want []any
		for _, a := range wantTableActions[spec.name] {
			want = append(want, "dynamodb:"+a)
		}
		if stmt["Effect"] != "Allow" || !reflect.DeepEqual(stmt["Action"], want) {
			t.Errorf("%s: statement = %v, want actions %v", spec.name, stmt, want)
		}
	}
	if len(got) != len(wantTableActions) || len(tableSpecs) != len(wantTableActions) {
		t.Errorf("tables with a statement = %d, specs = %d, want %d", len(got), len(tableSpecs), len(wantTableActions))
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

func TestStripeParameterPathsAndPolicy(t *testing.T) {
	for _, stage := range []string{"dev", "prod"} {
		t.Run(stage, func(t *testing.T) {
			tpl := synthProps(t, StackProps{Stage: stage, StripeEnabled: true})
			prefix := "/readyborrow/" + stage + "/stripe/"
			vars := map[string]any{
				"STRIPE_SECRET_PARAM": prefix + "secret", "STRIPE_WEBHOOK_PARAM": prefix + "webhook",
				"STRIPE_PUBLISHABLE_PARAM": prefix + "publishable",
			}
			tpl.HasResourceProperties(jsii.String("AWS::Lambda::Function"), m(map[string]any{
				"Environment": map[string]any{"Variables": vars},
			}))
			var resources []any
			for _, key := range []string{"secret", "webhook", "publishable"} {
				resources = append(resources, map[string]any{"Fn::Join": []any{"", []any{
					"arn:aws:ssm:", map[string]any{"Ref": "AWS::Region"}, ":", map[string]any{"Ref": "AWS::AccountId"}, ":parameter" + prefix + key,
				}}})
			}
			for _, stmt := range statements(tpl) {
				if stmt["Action"] == "ssm:GetParameter" && reflect.DeepEqual(stmt["Resource"], resources) {
					return
				}
			}
			t.Fatal("missing policy for the three Stripe parameters")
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

func TestDevOnlyLambdaEnvVars(t *testing.T) {
	dev := synth(t, "dev")
	prod := synth(t, "prod")
	fns := prod.FindResources(jsii.String("AWS::Lambda::Function"), m(map[string]any{}))
	for _, key := range []string{"SELF_PICKUP_ENABLED", "FAKE_PAYMENTS_ENABLED"} {
		dev.HasResourceProperties(jsii.String("AWS::Lambda::Function"), m(map[string]any{
			"Environment": map[string]any{
				"Variables": map[string]any{key: "true"},
			},
		}))
		for _, res := range *fns {
			props := (*res)["Properties"].(map[string]any)
			env, _ := props["Environment"].(map[string]any)
			vars, _ := env["Variables"].(map[string]any)
			if _, ok := vars[key]; ok {
				t.Errorf("prod Lambda sets %s", key)
			}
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
		// The default behaviour has only the unknown-path 404 function (TestUnknownSitePathsGetFriendly404), never this one.
		if got := viewerRequestFns(cfg["DefaultCacheBehavior"].(map[string]any)); len(got) != 1 || strings.Contains(got[0], fnID) || !strings.Contains(got[0], "SiteNotFoundFn") {
			t.Errorf("default behaviour viewer-request functions = %v, want only SiteNotFoundFn", got)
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

// siteStack builds the site stack with the given Env, for the account and region it resolves to.
func siteStack(t *testing.T, env *awscdk.Environment) awscdk.Stack {
	t.Helper()
	apiDir, webDir := t.TempDir(), t.TempDir()
	if err := os.WriteFile(filepath.Join(apiDir, "bootstrap"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(webDir, "index.html"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	return NewSiteStack(awscdk.NewApp(nil), StackProps{Stage: "dev", Env: env, APIAssetPath: apiDir, WebAssetPath: webDir})
}

func TestStackEnv(t *testing.T) {
	env := &awscdk.Environment{Account: jsii.String("707729288322"), Region: jsii.String("us-east-2")}
	for name, stack := range map[string]awscdk.Stack{
		"site":    siteStack(t, env),
		"account": NewAccountStack(awscdk.NewApp(nil), AccountStackProps{AlertEmail: testAlertEmail, Env: env}),
	} {
		if got := *stack.Account(); got != "707729288322" {
			t.Errorf("%s account = %q", name, got)
		}
		if got := *stack.Region(); got != "us-east-2" {
			t.Errorf("%s region = %q", name, got)
		}
	}
	for name, stack := range map[string]awscdk.Stack{
		"site":    siteStack(t, nil),
		"account": NewAccountStack(awscdk.NewApp(nil), AccountStackProps{AlertEmail: testAlertEmail}),
	} {
		if !*awscdk.Token_IsUnresolved(stack.Account()) || !*awscdk.Token_IsUnresolved(stack.Region()) {
			t.Errorf("%s without Env resolved to %q in %q", name, *stack.Account(), *stack.Region())
		}
	}
}

func TestBalanceSchedule(t *testing.T) {
	for _, stage := range []string{"dev", "prod"} {
		t.Run(stage, func(t *testing.T) {
			tpl := synth(t, stage)
			fnID := tpl.GetResourceId(jsii.String("AWS::Lambda::Function"), m(map[string]any{
				"Properties": map[string]any{"Handler": "bootstrap"},
			}))
			fnArn := map[string]any{"Fn::GetAtt": []any{*fnID, "Arn"}}
			groupID := tpl.GetResourceId(jsii.String("AWS::Scheduler::ScheduleGroup"), m(map[string]any{
				"Properties": map[string]any{"Name": "ReadyBorrow-" + stage + "-balance"},
			}))
			groupArn := map[string]any{"Fn::GetAtt": []any{*groupID, "Arn"}}
			roleID := tpl.GetResourceId(jsii.String("AWS::IAM::Role"), m(map[string]any{
				"Properties": assertions.Match_Exact(map[string]any{
					"Tags": []any{map[string]any{"Key": "Project", "Value": "Daywagon"}},
					"AssumeRolePolicyDocument": map[string]any{
						"Version": "2012-10-17",
						"Statement": []any{map[string]any{
							"Action":    "sts:AssumeRole",
							"Effect":    "Allow",
							"Principal": map[string]any{"Service": "scheduler.amazonaws.com"},
							"Condition": map[string]any{"StringEquals": map[string]any{
								"aws:SourceAccount": map[string]any{"Ref": "AWS::AccountId"},
								"aws:SourceArn":     groupArn,
							}},
						}},
					},
					"Policies": []any{map[string]any{
						"PolicyName": "InvokeApiFunction",
						"PolicyDocument": map[string]any{
							"Version": "2012-10-17",
							"Statement": []any{map[string]any{
								"Action": "lambda:InvokeFunction", "Effect": "Allow", "Resource": fnArn,
							}},
						},
					}},
				}),
			}))
			tpl.ResourcePropertiesCountIs(jsii.String("AWS::IAM::Policy"), m(map[string]any{
				"Roles": assertions.Match_ArrayWith(&[]any{map[string]any{"Ref": *roleID}}),
			}), jsii.Number(0))
			tpl.ResourceCountIs(jsii.String("AWS::Scheduler::Schedule"), jsii.Number(2))
			tpl.HasResourceProperties(jsii.String("AWS::Scheduler::Schedule"), m(map[string]any{
				"Name":                       "ReadyBorrow-" + stage + "-balance",
				"GroupName":                  map[string]any{"Ref": *groupID},
				"ScheduleExpression":         "cron(0 21 * * ? *)",
				"ScheduleExpressionTimezone": "America/New_York",
				"FlexibleTimeWindow":         map[string]any{"Mode": "OFF"},
				"Target": map[string]any{
					"Arn":         fnArn,
					"RoleArn":     map[string]any{"Fn::GetAtt": []any{*roleID, "Arn"}},
					"Input":       `{"job":"balance","scheduledTime":"<aws.scheduler.scheduled-time>"}`,
					"RetryPolicy": map[string]any{"MaximumRetryAttempts": 2},
				},
			}))
		})
	}
}

func TestConfirmationScheduleAndProductionSESPermission(t *testing.T) {
	const site = "https://rent.example.test"
	const from = "reservations@example.test"
	for _, stage := range []string{"dev", "prod"} {
		t.Run(stage, func(t *testing.T) {
			tpl := synthProps(t, StackProps{Stage: stage, SiteOrigin: site})
			tpl.HasResourceProperties(jsii.String("AWS::Scheduler::Schedule"), m(map[string]any{
				"Name":               "ReadyBorrow-" + stage + "-confirmation-email",
				"ScheduleExpression": "rate(1 minute)",
				"FlexibleTimeWindow": map[string]any{"Mode": "OFF"},
				"Target":             map[string]any{"Input": `{"job":"confirmation-email"}`},
			}))
			rendered, err := json.Marshal(tpl.ToJSON())
			if err != nil || strings.Contains(string(rendered), "ses:SendEmail") || strings.Contains(string(rendered), "CONFIRMATION_EMAIL_FROM") {
				t.Fatal("unconfigured deployment has active SES send permissions")
			}
		})
	}
	tpl := synthProps(t, StackProps{Stage: "prod", SiteOrigin: site, ConfirmationEmailFrom: from, ConfirmationIdentity: "example.test",
		Env: &awscdk.Environment{Account: jsii.String("111122223333"), Region: jsii.String("us-east-2")}})
	tpl.HasResourceProperties(jsii.String("AWS::Lambda::Function"), m(map[string]any{
		"Handler": "bootstrap",
		"Environment": map[string]any{"Variables": map[string]any{
			"CONFIRMATION_EMAIL_FROM": from,
		}},
	}))
	found := false
	for _, statement := range statements(tpl) {
		if statement["Action"] == "ses:SendEmail" {
			resource := fmt.Sprint(statement["Resource"])
			if !strings.Contains(resource, "ses:us-east-2:111122223333:identity/example.test") || strings.Contains(resource, "*") ||
				!reflect.DeepEqual(statement["Condition"], map[string]any{"StringEquals": map[string]any{"ses:FromAddress": from}}) {
				t.Fatalf("SES permission is not scoped to the configured identity and exact sender: %+v", statement)
			}
			found = true
		}
	}
	if !found {
		t.Fatal("no SES send grant")
	}
}

func TestConfirmationSenderValidation(t *testing.T) {
	const site = "https://rent.example.test"
	for _, p := range []StackProps{
		{Stage: "dev", SiteOrigin: site, ConfirmationEmailFrom: "reservations@example.test"},
		{Stage: "prod", ConfirmationEmailFrom: "reservations@example.test"},
		{Stage: "prod", SiteOrigin: site, ConfirmationIdentity: "example.test"},
		{Stage: "prod", SiteOrigin: site, ConfirmationEmailFrom: "Daywagon <reservations@example.test>"},
		{Stage: "prod", SiteOrigin: site, ConfirmationEmailFrom: "reserv*ations@example.test"},
		{Stage: "prod", SiteOrigin: site, ConfirmationEmailFrom: "reservations@example.test", ConfirmationIdentity: "other.test"},
	} {
		if _, err := confirmationSenderIdentity(p); err == nil {
			t.Fatalf("accepted invalid live sender configuration %+v", p)
		}
	}
	if s, err := confirmationSenderIdentity(StackProps{Stage: "prod", SiteOrigin: site, ConfirmationEmailFrom: "r@example.test"}); err != nil || s != "r@example.test" {
		t.Fatalf("default identity wasn't the exact configured sender: %q, %v", s, err)
	}
}

func TestAlarms(t *testing.T) {
	tpl := synth(t, "dev")
	tpl.ResourceCountIs(jsii.String("AWS::CloudWatch::Alarm"), jsii.Number(7))
	tpl.ResourceCountIs(jsii.String("AWS::Logs::MetricFilter"), jsii.Number(4))
	for _, name := range []string{"lambda-errors", "lambda-throttles", "http-5xx", "dynamodb-throttles", "hold-sweep-failed", "balance-charge-failed", "confirmation-email-failed"} {
		alarms := tpl.FindResources(jsii.String("AWS::CloudWatch::Alarm"), m(map[string]any{
			"Properties": map[string]any{"AlarmName": "ReadyBorrow-dev-" + name},
		}))
		if len(*alarms) != 1 {
			t.Fatalf("alarm %s: found %d", name, len(*alarms))
		}
		for _, a := range *alarms {
			props := (*a)["Properties"].(map[string]any)
			if props["TreatMissingData"] != "notBreaching" || props["ComparisonOperator"] != "GreaterThanOrEqualToThreshold" {
				t.Errorf("alarm %s props = %v", name, props)
			}
			acts, ok := props["AlarmActions"].([]any)
			if !ok || len(acts) != 1 || !strings.Contains(fmt.Sprint(acts[0]), ":ReadyBorrow-alerts") {
				t.Errorf("alarm %s actions = %v", name, props["AlarmActions"])
			}
		}
	}
	tpl.HasResourceProperties(jsii.String("AWS::Logs::MetricFilter"), m(map[string]any{
		"FilterPattern": `{ $.level = "ERROR" && $.operation = "sweep_expired" }`,
	}))
	tpl.HasResourceProperties(jsii.String("AWS::Logs::MetricFilter"), m(map[string]any{
		"FilterPattern": `{ $.level = "ERROR" && $.event = "confirmation.email_failed" }`,
	}))
	tpl.HasResourceProperties(jsii.String("AWS::Logs::MetricFilter"), m(map[string]any{
		"FilterPattern": `{ $.level = "ERROR" && ($.event = "balance.charge" || $.event = "extra.charge" || $.event = "balance.reconcile" || $.event = "balance.run" || $.event = "balance.skipped") }`,
		"MetricTransformations": []any{map[string]any{
			"MetricName": "ReadyBorrow-dev-balance-charge-failed", "MetricNamespace": "ReadyBorrow", "MetricValue": "1",
		}},
	}))
	tpl.HasResourceProperties(jsii.String("AWS::CloudWatch::Alarm"), m(map[string]any{
		"AlarmName":        "ReadyBorrow-dev-balance-charge-failed",
		"AlarmDescription": "Balance or extra payment error or reconciliation mismatch in 5 min",
		"MetricName":       "ReadyBorrow-dev-balance-charge-failed",
		"Namespace":        "ReadyBorrow",
		"Period":           300,
		"Threshold":        1,
	}))
}

func TestReservationNotifyDeployModes(t *testing.T) {
	const site = "https://rent.example.test"
	const sender = "arn:aws:sms-voice:us-east-2:111122223333:notify-configuration/notify-0123456789abcdef0123456789abcdef"
	const policy = "arn:aws:end-user-messaging:us-east-2:111122223333:notify-code-configuration/cc-fixture"
	envVars := func(t *testing.T, p StackProps) map[string]any {
		t.Helper()
		tpl := synthProps(t, p)
		for _, resource := range *tpl.FindResources(jsii.String("AWS::Lambda::Function"), nil) {
			props := (*resource)["Properties"].(map[string]any)
			if props["Handler"] == "bootstrap" {
				return props["Environment"].(map[string]any)["Variables"].(map[string]any)
			}
		}
		t.Fatal("no API lambda")
		return nil
	}
	dev := envVars(t, StackProps{Stage: "dev", SiteOrigin: site})
	if dev["FAKE_OTP_ENABLED"] != "true" || dev["PUBLIC_BASE_URL"] != site || dev["NOTIFY_CONFIGURATION_ARN"] != nil {
		t.Fatalf("default dev OTP config = %v", dev)
	}
	prod := envVars(t, StackProps{Stage: "prod", SiteOrigin: site})
	if prod["FAKE_OTP_ENABLED"] != nil || prod["NOTIFY_CONFIGURATION_ARN"] != nil || prod["NOTIFY_CODE_POLICY_ARN"] != nil {
		t.Fatalf("default prod OTP config = %v", prod)
	}
	partial := envVars(t, StackProps{Stage: "dev", SiteOrigin: site, NotifyConfigurationARN: sender})
	if partial["NOTIFY_CONFIGURATION_ARN"] != nil || partial["FAKE_OTP_ENABLED"] != nil {
		t.Fatalf("partial Notify fell back to fake: %v", partial)
	}
	p := StackProps{Stage: "prod", SiteOrigin: site, NotifyConfigurationARN: sender, NotifyCodePolicyARN: policy}
	live := envVars(t, p)
	if live["NOTIFY_CONFIGURATION_ARN"] != sender || live["NOTIFY_CODE_POLICY_ARN"] != policy || live["FAKE_OTP_ENABLED"] != nil {
		t.Fatalf("live OTP config = %v", live)
	}
	tpl := synthProps(t, p)
	tpl.HasResourceProperties(jsii.String("AWS::IAM::Policy"), m(map[string]any{
		"PolicyDocument": map[string]any{
			"Statement": assertions.Match_ArrayWith(&[]any{
				map[string]any{"Action": "end-user-messaging:SendNotifyCodeVerification", "Effect": "Allow", "Resource": policy},
				map[string]any{"Action": "sms-voice:SendNotifyTextMessage", "Effect": "Allow", "Resource": sender},
				map[string]any{"Action": "end-user-messaging:ValidateNotifyCodeVerification", "Effect": "Allow", "Resource": "*",
					"Condition": map[string]any{"StringEquals": map[string]any{"aws:RequestedRegion": "us-east-2"}}},
			}),
		},
	}))
	tpl.ResourceCountIs(jsii.String("AWS::Scheduler::Schedule"), jsii.Number(2))
}

func TestOwnerReminderEmailIsOptionalAndPublishIsScoped(t *testing.T) {
	synth(t, "dev").ResourceCountIs(jsii.String("AWS::SNS::Topic"), jsii.Number(0))
	tpl := synthProps(t, StackProps{Stage: "dev", OwnerReminderEmail: "owner@example.test"})
	topics := *tpl.FindResources(jsii.String("AWS::SNS::Topic"), nil)
	if len(topics) != 1 {
		t.Fatalf("topics = %v", topics)
	}
	for id := range topics {
		topicRef := map[string]any{"Ref": id}
		tpl.HasResourceProperties(jsii.String("AWS::SNS::Topic"), m(map[string]any{
			"TopicName": "ReadyBorrow-dev-owner-reminders",
		}))
		tpl.HasResourceProperties(jsii.String("AWS::SNS::Subscription"), m(map[string]any{
			"TopicArn": topicRef, "Protocol": "email", "Endpoint": "owner@example.test",
		}))
		tpl.HasResourceProperties(jsii.String("AWS::IAM::Policy"), m(map[string]any{
			"PolicyDocument": map[string]any{"Statement": assertions.Match_ArrayWith(&[]any{
				map[string]any{"Action": "sns:Publish", "Effect": "Allow", "Resource": topicRef},
			})},
		}))
		tpl.HasResourceProperties(jsii.String("AWS::Lambda::Function"), m(map[string]any{
			"Environment": map[string]any{"Variables": map[string]any{"OWNER_REMINDER_TOPIC_ARN": topicRef}},
		}))
	}
}
