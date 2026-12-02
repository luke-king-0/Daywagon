// Package config reads process configuration from the environment.
package config

import (
	"log/slog"
	"math"
	"os"
	"strconv"
	"strings"

	"github.com/luke-king-0/Daywagon/api/internal/pricing"
)

// Default hub is Amelia, OH, a placeholder until the real hub is chosen.
const (
	defaultHubLat = 39.028
	defaultHubLng = -84.218
)

// Config is read once at startup and passed down explicitly.
type Config struct {
	Stage string
	// TablePrefix is readyborrow-<stage>; Table(name) gives each table's full name. Empty disables the stores.
	TablePrefix string
	Version     string
	// MapKeyName is the Amazon Location API key resource name; empty disables /api/map-config.
	MapKeyName string
	// Region is the Lambda's AWS_REGION, used for the map style URL.
	Region string
	// Hub is where deliveries start: the Places search bias, the map centre and the quote distance origin.
	Hub pricing.Point
	// Stripe parameters use /readyborrow/<stage>/stripe/{secret,webhook,publishable}. Real payments require the
	// secret API key and webhook signing secret. The customer form also needs the publishable key.
	StripeSecretParam      string
	StripeWebhookParam     string
	StripePublishableParam string
	StripePublishableKey   string
	// OriginVerifyParam is the SSM parameter name for the CloudFront origin header. Empty disables the guard.
	OriginVerifyParam string
	// PublicBaseURL is the site origin, without a trailing slash, for Checkout success and cancel URLs.
	PublicBaseURL string
	// AdminOrigin is the site origin (scheme and host, no trailing slash) that passkeys are bound to; its host is the
	// WebAuthn RP ID. Empty makes every /api/admin route answer 503 admin_unavailable.
	AdminOrigin string
	// OwnerReminderTopicARN is the stage-specific SNS topic for the nightly owner digest. Empty disables email.
	OwnerReminderTopicARN string
	// ConfirmationEmailFrom is a verified production SES mailbox. Dev always records privately instead.
	ConfirmationEmailFrom string
	// SelfPickupEnabled turns on scheduled kit pickup at the handoff spot (SELF_PICKUP_ENABLED=true). Off by
	// default, so holds and bookings with selfPickup answer 400 self_pickup_unavailable.
	SelfPickupEnabled bool
	// FakePaymentsEnabled turns on the dev-only fake payment provider when Stripe SSM parameters are unset.
	// Load forces it false unless Stage is "dev" or "local", so prod can never enable it.
	FakePaymentsEnabled bool
	// FakeOTPEnabled selects the private fake in local/dev with no live Notify resources configured.
	FakeOTPEnabled bool
	// NotifyConfigurationARN selects an AWS-managed originator, not a customer-owned phone number.
	NotifyConfigurationARN string
	NotifyCodePolicyARN    string
}

// StripeConfigured reports whether the deployment expects Stripe payments.
func (c Config) StripeConfigured() bool {
	return c.StripeSecretParam != "" || c.StripeWebhookParam != "" || c.StripePublishableParam != ""
}

// Table returns the full DynamoDB table name for a short name such as "inventory": <TablePrefix>-<name>.
func (c Config) Table(name string) string { return c.TablePrefix + "-" + name }

// Deployment returns the deployment metadata fields (Stage and Version) from the environment.
func Deployment() Config {
	return Config{
		Stage:   getenv("STAGE", "local"),
		Version: getenv("VERSION", "dev"),
	}
}

// Load reads the environment, applying defaults for local development.
func Load() Config {
	d := Deployment()
	return Config{
		Stage:       d.Stage,
		TablePrefix: getenv("TABLE_PREFIX", ""),
		Version:     d.Version,

		MapKeyName: getenv("MAP_KEY_NAME", ""),
		Region:     getenv("AWS_REGION", ""),
		Hub: pricing.Point{
			Lat: getenvCoord("HUB_LAT", defaultHubLat, 90),
			Lng: getenvCoord("HUB_LNG", defaultHubLng, 180),
		},

		StripeSecretParam:      getenv("STRIPE_SECRET_PARAM", ""),
		StripeWebhookParam:     getenv("STRIPE_WEBHOOK_PARAM", ""),
		StripePublishableParam: getenv("STRIPE_PUBLISHABLE_PARAM", ""),
		StripePublishableKey:   getenv("STRIPE_PUBLISHABLE_KEY", ""),
		OriginVerifyParam:      getenv("ORIGIN_VERIFY_PARAM", ""),
		PublicBaseURL:          strings.TrimRight(getenv("PUBLIC_BASE_URL", ""), "/"),
		OwnerReminderTopicARN:  getenv("OWNER_REMINDER_TOPIC_ARN", ""),
		ConfirmationEmailFrom:  strings.TrimSpace(getenv("CONFIRMATION_EMAIL_FROM", "")),
		AdminOrigin:            strings.TrimRight(getenv("ADMIN_ORIGIN", ""), "/"),
		SelfPickupEnabled:      getenv("SELF_PICKUP_ENABLED", "") == "true",
		FakePaymentsEnabled:    getenv("FAKE_PAYMENTS_ENABLED", "") == "true" && (d.Stage == "dev" || d.Stage == "local"),
		FakeOTPEnabled:         getenv("FAKE_OTP_ENABLED", "") == "true" && (d.Stage == "dev" || d.Stage == "local"),
		NotifyConfigurationARN: getenv("NOTIFY_CONFIGURATION_ARN", ""),
		NotifyCodePolicyARN:    getenv("NOTIFY_CODE_POLICY_ARN", ""),
	}
}

func getenv(key, def string) string {
	if v, ok := os.LookupEnv(key); ok && v != "" {
		return v
	}
	return def
}

// getenvCoord falls back to def when the value is unparseable or outside [-limit, limit]. The warning names
// the variable only, since a hub value is a location.
func getenvCoord(key string, def, limit float64) float64 {
	raw := getenv(key, "")
	if raw == "" {
		return def
	}
	v, err := strconv.ParseFloat(raw, 64)
	if err != nil || math.IsNaN(v) || math.Abs(v) > limit {
		slog.Warn("invalid hub coordinate, using default", "event", "startup.invalid_hub_coord", "var", key)
		return def
	}
	return v
}
