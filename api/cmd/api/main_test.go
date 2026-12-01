package main

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"

	"github.com/aws/smithy-go"

	"github.com/luke-king-0/ReadyBorrow/api/internal/config"
	"github.com/luke-king-0/ReadyBorrow/api/internal/payments"
)

type fakeLoader struct {
	values map[string]string
	err    error
	calls  int
}

func (f *fakeLoader) Get(_ context.Context, name string) (string, error) {
	f.calls++
	if f.err != nil {
		return "", f.err
	}
	return f.values[name], nil
}

func TestNewPayments(t *testing.T) {
	both := config.Config{StripeSecretParam: "/s", StripeWebhookParam: "/w"}
	values := map[string]string{"/s": "sk_test_x", "/w": "whsec_x"}
	for name, tc := range map[string]struct {
		cfg       config.Config
		loader    *fakeLoader
		wantNil   bool
		wantCalls int
	}{
		"both set":       {both, &fakeLoader{values: values}, false, 2},
		"neither set":    {config.Config{}, &fakeLoader{values: values}, true, 0},
		"only secret":    {config.Config{StripeSecretParam: "/s"}, &fakeLoader{values: values}, true, 0},
		"only webhook":   {config.Config{StripeWebhookParam: "/w"}, &fakeLoader{values: values}, true, 0},
		"loader failure": {both, &fakeLoader{err: errors.New("denied")}, true, 1},
	} {
		t.Run(name, func(t *testing.T) {
			got := newPayments(context.Background(), tc.cfg, tc.loader)
			if (got == nil) != tc.wantNil {
				t.Fatalf("payments nil = %v, want %v", got == nil, tc.wantNil)
			}
			if tc.loader.calls != tc.wantCalls {
				t.Fatalf("loader calls = %d, want %d", tc.loader.calls, tc.wantCalls)
			}
		})
	}
}

func TestNewPaymentsDevFakeGuards(t *testing.T) {
	values := map[string]string{"/s": "sk_test_x", "/w": "whsec_x"}

	t.Run("dev with FakePaymentsEnabled and no Stripe params uses DevFake", func(t *testing.T) {
		got := newPayments(context.Background(), config.Config{Stage: "dev", FakePaymentsEnabled: true}, &fakeLoader{})
		if _, ok := got.(*payments.DevFake); !ok {
			t.Fatalf("got %T, want *payments.DevFake", got)
		}
	})

	t.Run("local with FakePaymentsEnabled and no Stripe params uses DevFake", func(t *testing.T) {
		got := newPayments(context.Background(), config.Config{Stage: "local", FakePaymentsEnabled: true}, &fakeLoader{})
		if _, ok := got.(*payments.DevFake); !ok {
			t.Fatalf("got %T, want *payments.DevFake", got)
		}
	})

	t.Run("dev with FakePaymentsEnabled false returns nil", func(t *testing.T) {
		if got := newPayments(context.Background(), config.Config{Stage: "dev", FakePaymentsEnabled: false}, &fakeLoader{}); got != nil {
			t.Fatalf("got %T, want nil", got)
		}
	})

	t.Run("partial Stripe params fail closed instead of falling back to DevFake", func(t *testing.T) {
		for _, cfg := range []config.Config{
			{Stage: "dev", FakePaymentsEnabled: true, StripeSecretParam: "/s"},
			{Stage: "dev", FakePaymentsEnabled: true, StripeWebhookParam: "/w"},
		} {
			if got := newPayments(context.Background(), cfg, &fakeLoader{values: values}); got != nil {
				t.Fatalf("%+v: got %T, want nil", cfg, got)
			}
		}
	})

	t.Run("prod ignores FakePaymentsEnabled even if forced true", func(t *testing.T) {
		got := newPayments(context.Background(), config.Config{Stage: "prod", FakePaymentsEnabled: true}, &fakeLoader{})
		if got != nil {
			t.Fatalf("got %T, want nil in prod", got)
		}
	})

	t.Run("Stripe params take precedence over FakePaymentsEnabled", func(t *testing.T) {
		cfg := config.Config{Stage: "dev", FakePaymentsEnabled: true, StripeSecretParam: "/s", StripeWebhookParam: "/w"}
		got := newPayments(context.Background(), cfg, &fakeLoader{values: values})
		if _, ok := got.(*payments.Stripe); !ok {
			t.Fatalf("got %T, want *payments.Stripe", got)
		}
		// Even if SSM fails, never fall back to DevFake when Stripe params are set.
		if got := newPayments(context.Background(), cfg, &fakeLoader{err: errors.New("denied")}); got != nil {
			t.Fatalf("got %T on SSM failure, want nil", got)
		}
	})
}

func TestStripePublishableKey(t *testing.T) {
	const param = "/readyborrow/dev/stripe/publishable"
	for _, tc := range []struct {
		name, override, value, want string
		pay                         payments.Checkout
		loadErr                     error
		calls                       int
	}{
		{name: "SSM", value: " pk_test_example\n", want: "pk_test_example", pay: &payments.Stripe{}, calls: 1},
		{name: "override", override: "pk_test_override", want: "pk_test_override", pay: &payments.Stripe{}},
		{name: "wrong key type", value: "sk_test_example", pay: &payments.Stripe{}, calls: 1},
		{name: "read failure", loadErr: errors.New("unavailable"), pay: &payments.Stripe{}, calls: 1},
		{name: "provider unavailable", value: "pk_test_example"},
		{name: "fake provider", value: "pk_test_example", pay: &payments.Fake{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := config.Config{StripePublishableParam: param, StripePublishableKey: tc.override}
			loader := &fakeLoader{values: map[string]string{param: tc.value}, err: tc.loadErr}
			if got := stripePublishableKey(context.Background(), cfg, tc.pay, loader); got != tc.want || loader.calls != tc.calls {
				t.Fatalf("key match = %v, SSM calls = %d, want %d", got == tc.want, loader.calls, tc.calls)
			}
		})
	}
}

// A failed SSM read logs which parameter and what kind of failure, never a value.
func TestNewPaymentsLogsFailureCause(t *testing.T) {
	var buf bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	t.Cleanup(func() { slog.SetDefault(old) })

	cfg := config.Config{StripeSecretParam: "/readyborrow/dev/stripe/secret", StripeWebhookParam: "/readyborrow/dev/stripe/webhook"} //nolint:gosec // SSM parameter names, not credentials
	denied := &smithy.GenericAPIError{Code: "AccessDeniedException", Message: "sk_live_leak not allowed"}
	if newPayments(context.Background(), cfg, &fakeLoader{err: denied}) != nil {
		t.Fatal("payments should be nil")
	}
	if newPayments(context.Background(), cfg, &fakeLoader{err: errors.New("sk_live_leak")}) != nil {
		t.Fatal("payments should be nil")
	}
	log := buf.String()
	for _, want := range []string{"param=/readyborrow/dev/stripe/secret", "kind=AccessDeniedException", "kind=*errors.errorString"} {
		if !strings.Contains(log, want) {
			t.Errorf("log missing %q:\n%s", want, log)
		}
	}
	if strings.Contains(log, "sk_live_leak") || strings.Contains(log, "whsec") {
		t.Errorf("log leaks a secret value:\n%s", log)
	}
}

func TestNewAdminNeedsUsableOrigin(t *testing.T) {
	if svc := newAdmin(config.Config{}, nil); svc != nil {
		t.Error("admin enabled without ADMIN_ORIGIN")
	}
	if svc := newAdmin(config.Config{AdminOrigin: "not-an-origin"}, nil); svc != nil {
		t.Error("admin enabled with a bad origin")
	}
	if svc := newAdmin(config.Config{AdminOrigin: "https://d123.cloudfront.net"}, nil); svc == nil {
		t.Error("admin disabled with a good origin")
	}
}

func TestLambdaStage(t *testing.T) {
	fake := config.Config{Stage: "local", FakePaymentsEnabled: true}
	var buf bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	t.Cleanup(func() { slog.SetDefault(old) })

	got := lambdaStage(fake, true)
	if got.FakePaymentsEnabled || newPayments(context.Background(), got, &fakeLoader{}) != nil {
		t.Errorf("fake payments survived an unset STAGE on Lambda: %+v", got)
	}
	if !strings.Contains(buf.String(), "startup.invalid_stage") {
		t.Errorf("log = %q", buf.String())
	}
	for _, stage := range []string{"dev", "prod"} {
		cfg := config.Config{Stage: stage, FakePaymentsEnabled: true}
		if lambdaStage(cfg, true) != cfg {
			t.Errorf("%s changed on Lambda", stage)
		}
	}
	for _, stage := range []string{"", "staging"} {
		if got := lambdaStage(config.Config{Stage: stage, FakePaymentsEnabled: true}, true); got.FakePaymentsEnabled {
			t.Errorf("fake payments survived stage %q on Lambda", stage)
		}
	}
	if lambdaStage(fake, false) != fake {
		t.Error("local run changed")
	}
}
