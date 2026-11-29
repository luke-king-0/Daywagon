package main

import (
	"context"
	"errors"
	"testing"

	"github.com/luke-king-0/ReadyBorrow/api/internal/config"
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
