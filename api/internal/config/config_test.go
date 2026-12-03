package config

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"

	"github.com/luke-king-0/Daywagon/api/internal/pricing"
)

var defaultHub = pricing.Point{Lat: 39.072735, Lng: -84.338062}

func TestLoadDefaults(t *testing.T) {
	t.Setenv("STAGE", "")
	t.Setenv("TABLE_PREFIX", "")
	t.Setenv("VERSION", "")
	t.Setenv("MAP_KEY_NAME", "")
	t.Setenv("AWS_REGION", "")
	t.Setenv("HUB_LAT", "")
	t.Setenv("HUB_LNG", "")
	t.Setenv("STRIPE_SECRET_PARAM", "")
	t.Setenv("STRIPE_WEBHOOK_PARAM", "")
	t.Setenv("STRIPE_PUBLISHABLE_PARAM", "")
	t.Setenv("STRIPE_PUBLISHABLE_KEY", "")
	t.Setenv("ORIGIN_VERIFY_PARAM", "")
	t.Setenv("PUBLIC_BASE_URL", "")
	t.Setenv("SELF_PICKUP_ENABLED", "")
	t.Setenv("FAKE_PAYMENTS_ENABLED", "")

	got := Load()
	want := Config{Stage: "local", Version: "dev", Hub: defaultHub}
	if got != want {
		t.Fatalf("Load() = %+v, want %+v", got, want)
	}
}

func TestLoadFromEnv(t *testing.T) {
	t.Setenv("STAGE", "dev")
	t.Setenv("TABLE_PREFIX", "readyborrow-dev")
	t.Setenv("VERSION", "abc123")
	t.Setenv("MAP_KEY_NAME", "rb-dev-map")
	t.Setenv("AWS_REGION", "us-east-1")
	t.Setenv("HUB_LAT", "39.1")
	t.Setenv("HUB_LNG", "-84.5")
	t.Setenv("STRIPE_SECRET_PARAM", "/readyborrow/dev/stripe/secret")
	t.Setenv("STRIPE_WEBHOOK_PARAM", "/readyborrow/dev/stripe/webhook")
	t.Setenv("STRIPE_PUBLISHABLE_PARAM", "/readyborrow/dev/stripe/publishable")
	t.Setenv("ORIGIN_VERIFY_PARAM", "/rb/dev/origin-verify")
	t.Setenv("PUBLIC_BASE_URL", "https://dev.example.test/")

	got := Load()
	want := Config{ //nolint:gosec // SSM parameter names, not credentials
		Stage: "dev", TablePrefix: "readyborrow-dev", Version: "abc123", MapKeyName: "rb-dev-map", Region: "us-east-1",
		Hub:               pricing.Point{Lat: 39.1, Lng: -84.5},
		StripeSecretParam: "/readyborrow/dev/stripe/secret", StripeWebhookParam: "/readyborrow/dev/stripe/webhook",
		StripePublishableParam: "/readyborrow/dev/stripe/publishable",
		OriginVerifyParam:      "/rb/dev/origin-verify", PublicBaseURL: "https://dev.example.test",
	}
	if got != want {
		t.Fatalf("Load() = %+v, want %+v", got, want)
	}
}

func TestLoadTrimsTrailingSlashesFromPublicBaseURL(t *testing.T) {
	for in, want := range map[string]string{
		"https://dev.example.test/":   "https://dev.example.test",
		"https://dev.example.test///": "https://dev.example.test",
		"https://dev.example.test":    "https://dev.example.test",
		"http://localhost:5173/":      "http://localhost:5173",
		"":                            "",
	} {
		t.Setenv("PUBLIC_BASE_URL", in)
		if got := Load().PublicBaseURL; got != want {
			t.Errorf("PUBLIC_BASE_URL %q = %q, want %q", in, got, want)
		}
	}
}

func TestLoadInvalidHubFallsBackAndWarns(t *testing.T) {
	for name, tc := range map[string]struct{ lat, lng string }{
		"not a number":  {"north", "west"},
		"out of range":  {"91", "-181"},
		"not finite":    {"NaN", "Inf"},
		"trailing junk": {"39.1abc", "-84.2x"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("HUB_LAT", tc.lat)
			t.Setenv("HUB_LNG", tc.lng)
			var buf bytes.Buffer
			prev := slog.Default()
			// No timestamp: its digits could match a value under test (e.g. "91").
			dropTime := func(_ []string, a slog.Attr) slog.Attr {
				if a.Key == slog.TimeKey {
					return slog.Attr{}
				}
				return a
			}
			slog.SetDefault(slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{ReplaceAttr: dropTime})))
			t.Cleanup(func() { slog.SetDefault(prev) })

			if got := Load().Hub; got != defaultHub {
				t.Fatalf("Hub = %+v, want default", got)
			}
			logs := buf.String()
			for _, key := range []string{"startup.invalid_hub_coord", "HUB_LAT", "HUB_LNG"} {
				if !strings.Contains(logs, key) {
					t.Errorf("log missing %s: %s", key, logs)
				}
			}
			for _, v := range []string{tc.lat, tc.lng} {
				if strings.Contains(logs, v) {
					t.Errorf("log leaks value %q: %s", v, logs)
				}
			}
		})
	}
}

func TestLoadHubFallsBackPerField(t *testing.T) {
	t.Setenv("HUB_LAT", "39.5")
	t.Setenv("HUB_LNG", "west")
	if got := Load().Hub; got != (pricing.Point{Lat: 39.5, Lng: -84.338062}) {
		t.Fatalf("Hub = %+v", got)
	}
}

func TestLoadHubAcceptsBounds(t *testing.T) {
	t.Setenv("HUB_LAT", "-90")
	t.Setenv("HUB_LNG", "180")
	if got := Load().Hub; got != (pricing.Point{Lat: -90, Lng: 180}) {
		t.Fatalf("Hub = %+v", got)
	}
}

func TestLoadSelfPickupEnabled(t *testing.T) {
	for in, want := range map[string]bool{"": false, "true": true, "false": false, "1": false, "TRUE": false} {
		t.Setenv("SELF_PICKUP_ENABLED", in)
		if got := Load().SelfPickupEnabled; got != want {
			t.Errorf("SELF_PICKUP_ENABLED=%q: got %v, want %v", in, got, want)
		}
	}
}

func TestLoadAdminOrigin(t *testing.T) {
	t.Setenv("ADMIN_ORIGIN", "")
	if got := Load().AdminOrigin; got != "" {
		t.Errorf("unset = %q", got)
	}
	t.Setenv("ADMIN_ORIGIN", "https://d123.cloudfront.net/")
	if got := Load().AdminOrigin; got != "https://d123.cloudfront.net" {
		t.Errorf("AdminOrigin = %q", got)
	}
}

func TestLoadFakePaymentsEnabled(t *testing.T) {
	for _, tc := range []struct {
		stage, val string
		want       bool
	}{
		{"dev", "true", true},
		{"local", "true", true},
		{"", "true", true},
		{"prod", "true", false},
		{"staging", "true", false},
		{"dev", "false", false},
		{"dev", "", false},
	} {
		t.Setenv("STAGE", tc.stage)
		t.Setenv("FAKE_PAYMENTS_ENABLED", tc.val)
		if got := Load().FakePaymentsEnabled; got != tc.want {
			t.Errorf("STAGE=%q FAKE_PAYMENTS_ENABLED=%q: got %v, want %v", tc.stage, tc.val, got, tc.want)
		}
	}
}

func TestTable(t *testing.T) {
	c := Config{TablePrefix: "readyborrow-dev"}
	if got := c.Table("inventory"); got != "readyborrow-dev-inventory" {
		t.Errorf("Table = %q", got)
	}
}
