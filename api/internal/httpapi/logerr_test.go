package httpapi

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"strings"
	"testing"

	"github.com/stripe/stripe-go/v87"
)

func TestLogErrorKindStripeError(t *testing.T) {
	var buf bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	t.Cleanup(func() { slog.SetDefault(old) })

	err := fmt.Errorf("create checkout session: %w", &stripe.Error{
		Code: stripe.ErrorCodeParameterInvalidEmpty, Type: stripe.ErrorTypeInvalidRequest,
		HTTPStatusCode: 400, Msg: "Invalid email pat@example.com",
	})
	logErrorKind(context.Background(), "checkout session failed", err)
	log := buf.String()
	for _, want := range []string{"kind=stripe_error", "stripe_code=parameter_invalid_empty", "stripe_type=invalid_request_error", "stripe_status=400"} {
		if !strings.Contains(log, want) {
			t.Errorf("log missing %q:\n%s", want, log)
		}
	}
	for _, bad := range []string{" code=", " type=", " status="} {
		if strings.Contains(log, bad) {
			t.Errorf("log has the generic key %q:\n%s", bad, log)
		}
	}
	if strings.Contains(log, "pat@example.com") {
		t.Errorf("log leaks the message:\n%s", log)
	}
}
