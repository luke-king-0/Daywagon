// Command api serves the Daywagon HTTP API, as a Lambda or a local server.
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"
	_ "time/tzdata"

	"github.com/aws/aws-lambda-go/lambda"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/geoplaces"
	"github.com/aws/aws-sdk-go-v2/service/georoutes"
	"github.com/aws/aws-sdk-go-v2/service/location"
	"github.com/aws/aws-sdk-go-v2/service/sesv2"
	"github.com/aws/aws-sdk-go-v2/service/sns"
	"github.com/aws/aws-sdk-go-v2/service/ssm"
	"github.com/aws/smithy-go"
	"github.com/awslabs/aws-lambda-go-api-proxy/httpadapter"

	"github.com/luke-king-0/Daywagon/api/internal/admin"
	"github.com/luke-king-0/Daywagon/api/internal/balance"
	"github.com/luke-king-0/Daywagon/api/internal/blocks"
	"github.com/luke-king-0/Daywagon/api/internal/bookings"
	"github.com/luke-king-0/Daywagon/api/internal/calendar"
	"github.com/luke-king-0/Daywagon/api/internal/config"
	"github.com/luke-king-0/Daywagon/api/internal/demand"
	"github.com/luke-king-0/Daywagon/api/internal/funnel"
	"github.com/luke-king-0/Daywagon/api/internal/httpapi"
	"github.com/luke-king-0/Daywagon/api/internal/mapkey"
	"github.com/luke-king-0/Daywagon/api/internal/notify"
	"github.com/luke-king-0/Daywagon/api/internal/payments"
	"github.com/luke-king-0/Daywagon/api/internal/places"
	"github.com/luke-king-0/Daywagon/api/internal/routes"
	"github.com/luke-king-0/Daywagon/api/internal/secrets"
	"github.com/luke-king-0/Daywagon/api/internal/sms"
	"github.com/luke-king-0/Daywagon/api/internal/stock"
	"github.com/luke-king-0/Daywagon/api/internal/waitlist"
)

// Each stepper or plan change re-quotes, so unchanged addresses reuse their paid route lookups.
const (
	routeCacheTTL = 15 * time.Minute
	routeCacheMax = 500
)

func main() {
	cfg := initLoggingAndConfig(os.Stderr)
	isLambda := os.Getenv("AWS_LAMBDA_RUNTIME_API") != ""
	cfg.OriginVerifyParam = originParam(cfg, isLambda)
	cfg = lambdaStage(cfg, isLambda)
	handler, job, confirmation := newAPI(cfg, !isLambda)
	if isLambda {
		lambda.Start(lambdaHandler(httpadapter.NewV2(handler).ProxyWithContext, job, confirmation))
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if confirmation != nil {
		go runLocalConfirmations(ctx, confirmation)
	}
	if err := serve(handler); err != nil {
		slog.Error("server failed", "event", "startup.server_failed", "kind", errorKind(err))
		os.Exit(1)
	}
}

// newAPI builds the HTTP handler and scheduled jobs that share its stores. Jobs are nil when AWS configuration fails.
func newAPI(cfg config.Config, standalone bool) (http.Handler, *balance.Job, *notify.ConfirmationJob) {
	httpapi.WarnSelfPickupPlaceholders(cfg)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	awsCfg, err := awsconfig.LoadDefaultConfig(ctx)
	if err != nil {
		slog.Error("aws config failed, places, routes, map, payments, funnel counts and waitlist disabled", "event", "startup.aws_config_failed", "kind", errorKind(err))
		return httpapi.NewRouter(cfg, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil,
			httpapi.WithOriginGuard(originGuard(ctx, cfg.OriginVerifyParam, nil))), nil, nil
	}
	var rec demand.Recorder
	var holdStore stock.Store
	var bookingStore bookings.Store
	var counter funnel.Counter
	var waitlistStore waitlist.Store
	var adminSvc *admin.Service
	var blockStore blocks.Store
	var smsStore sms.Store
	if cfg.TablePrefix != "" {
		ddb := dynamodb.NewFromConfig(awsCfg)
		rec = demand.NewAWS(ddb, cfg.Table("analytics"))
		holdStore = stock.NewAWS(ddb, cfg.Table("inventory"), cfg.Table("reservations"), cfg.Table("holds"), cfg.Table("schedule"))
		bookingStore = bookings.NewAWS(ddb, cfg.Table("bookings"), cfg.Table("holds"), cfg.Table("schedule"), cfg.Table("webhooks"), holdStore)
		counter = funnel.NewAWS(ddb, cfg.Table("analytics"))
		waitlistStore = waitlist.NewAWS(ddb, cfg.Table("analytics"))
		blockStore = blocks.NewAWS(ddb, cfg.Table("schedule"))
		adminStore := admin.NewAWS(ddb, cfg.Table("admin"))
		adminSvc = newAdmin(cfg, adminStore)
		smsStore = sms.NewAWS(ddb, cfg.Table("admin"))
	} else if cfg.Stage != "local" {
		slog.Warn("TABLE_PREFIX unset, demand logging, holds, bookings, funnel counts, waitlist, blocks and admin disabled", "event", "startup.table_unset")
	}
	loader := secrets.NewSSM(ssm.NewFromConfig(awsCfg))
	verifyOrigin := originGuard(ctx, cfg.OriginVerifyParam, loader)
	provider := places.NewAWS(geoplaces.NewFromConfig(awsCfg), cfg.Hub.Lat, cfg.Hub.Lng)
	routeProvider := routes.NewCached(routes.NewAWS(georoutes.NewFromConfig(awsCfg)), routeCacheTTL, routeCacheMax)
	keys := mapkey.NewAWS(location.NewFromConfig(awsCfg))
	pay := newPayments(ctx, cfg, loader)
	if fake, ok := pay.(*payments.DevFake); ok {
		// Lambda containers do not share memory: the fake's balance intents ride in DynamoDB (dev only).
		if st, ok := bookingStore.(payments.IntentStore); ok {
			fake.SetStore(st)
		}
	}
	cfg.StripePublishableKey = stripePublishableKey(ctx, cfg, pay, loader)
	if standalone && cfg.Stage == "local" && cfg.PublicBaseURL == "" {
		cfg.PublicBaseURL = "http://localhost:5173"
	}
	var reservationSMS *sms.Service
	otp, fakeSMS := newOTPProvider(cfg, awsCfg, smsStore)
	if otp != nil && smsStore != nil && bookingStore != nil && cfg.PublicBaseURL != "" {
		reservationSMS = sms.NewService(smsStore, bookingStore, otp, nil)
	}

	job := &balance.Job{Store: bookingStore, Pay: pay, StripeConfigured: cfg.StripeConfigured(),
		Notifier: notify.Noop{}, Cal: calendar.DefaultConfig(), Now: time.Now}
	if bookingStore != nil && cfg.OwnerReminderTopicARN != "" {
		job.Owner = notify.NewSNSOwner(notify.NewDynamoOwnerClaims(dynamodb.NewFromConfig(awsCfg), cfg.Table("admin")),
			sns.NewFromConfig(awsCfg), cfg.OwnerReminderTopicARN, cfg.AdminOrigin)
		if job.Owner == nil {
			slog.Warn("owner reminder has no valid admin origin", "event", "startup.owner_reminder_disabled")
		}
	}
	opts := []httpapi.RouterOption{httpapi.WithAdmin(adminSvc), httpapi.WithBlocks(blockStore),
		httpapi.WithReservationSMS(reservationSMS, fakeSMS), httpapi.WithOriginGuard(verifyOrigin)}
	if standalone {
		opts = append(opts, httpapi.WithBalanceJob(job.Run))
	}
	confirmationStore, _ := bookingStore.(bookings.ConfirmationStore)
	confirmation := newConfirmationJob(cfg, confirmationStore, sesv2.NewFromConfig(awsCfg))
	return httpapi.NewRouter(cfg, provider, routeProvider, keys, rec, holdStore, pay, bookingStore, notify.QueuedConfirmations{}, counter, waitlistStore,
		opts...), job, confirmation
}

func newConfirmationJob(cfg config.Config, store bookings.ConfirmationStore, ses *sesv2.Client) *notify.ConfirmationJob {
	if store == nil {
		return nil
	}
	j := &notify.ConfirmationJob{
		Store: store, SiteURL: cfg.PublicBaseURL, Capture: cfg.Stage == "dev" || cfg.Stage == "local",
	}
	if cfg.Stage == "prod" && cfg.ConfirmationEmailFrom != "" && ses != nil {
		sender, err := notify.NewSESSender(ses, cfg.ConfirmationEmailFrom)
		if err == nil {
			j.Sender = sender
		} else {
			slog.Error("confirmation email sender is invalid", "event", "startup.confirmation_email_disabled")
		}
	}
	return j
}

func runLocalConfirmations(ctx context.Context, job *notify.ConfirmationJob) {
	ticker := time.NewTicker(15 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			_, _ = job.Run(ctx) // the job logs a redacted reason for each failure
		}
	}
}

// newAdmin builds the passkey admin service, or returns nil (every /api/admin route then answers 503) when
// ADMIN_ORIGIN is unset or unusable. The origin is a URL, not a secret, but only the problem kind is logged.
func newAdmin(cfg config.Config, store admin.Store) *admin.Service {
	if cfg.AdminOrigin == "" {
		slog.Warn("ADMIN_ORIGIN unset, admin disabled", "event", "startup.admin_disabled")
		return nil
	}
	svc, err := admin.NewService(store, cfg.AdminOrigin, time.Now)
	if err != nil {
		slog.Error("admin disabled, ADMIN_ORIGIN unusable", "event", "startup.admin_disabled", "kind", errorKind(err))
		return nil
	}
	return svc
}

// originParam is the origin-verify parameter to enforce: only the Lambda sits behind CloudFront, so the local
// server never checks the header.
func originParam(cfg config.Config, isLambda bool) string {
	if !isLambda {
		return ""
	}
	return cfg.OriginVerifyParam
}

// lambdaStage keeps "local" meaning "not on Lambda": a deployed function with STAGE unset or unknown must not
// confirm bookings with fake payments, whatever FAKE_PAYMENTS_ENABLED says.
func lambdaStage(cfg config.Config, isLambda bool) config.Config {
	if !isLambda || cfg.Stage == "dev" || cfg.Stage == "prod" {
		return cfg
	}
	slog.Error("STAGE is not dev or prod, fake payments forced off", "event", "startup.invalid_stage", "stage", cfg.Stage)
	cfg.FakePaymentsEnabled = false
	cfg.FakeOTPEnabled = false
	cfg.NotifyConfigurationARN = ""
	cfg.NotifyCodePolicyARN = ""
	cfg.ConfirmationEmailFrom = ""
	return cfg
}

// originRetryInterval is the least time between attempts to load a missing origin secret.
const (
	originRetryInterval = 30 * time.Second
	originLoadTimeout   = 3 * time.Second // a slow load holds up the requests waiting behind it
)

// originGuard loads the required secret before other cold-start lookups, which share the same deadline. While the
// secret is missing the guard fails closed, and later requests retry the load, at most once per originRetryInterval.
func originGuard(ctx context.Context, param string, loader secrets.Loader) func(http.Handler) http.Handler {
	return originGuardAt(ctx, param, loader, originRetryInterval, time.Now)
}

// originGuardAt is originGuard with the retry interval and clock injected.
func originGuardAt(ctx context.Context, param string, loader secrets.Loader, interval time.Duration, now func() time.Time) func(http.Handler) http.Handler {
	if param == "" {
		return func(next http.Handler) http.Handler { return next }
	}
	var (
		mu       sync.Mutex
		verify   http.Handler
		lastTry  time.Time
		attempts int
	)
	// load returns the verifying handler once the secret is usable, else nil. It holds mu for the whole attempt, so
	// concurrent requests wait for one load instead of each making their own.
	load := func(ctx context.Context, next http.Handler) http.Handler {
		mu.Lock()
		defer mu.Unlock()
		if verify != nil {
			return verify
		}
		if loader == nil || (attempts > 0 && now().Sub(lastTry) < interval) {
			return nil
		}
		attempts++
		lastTry = now()
		// Detach from the request: a visitor who disconnects must not fail the load and block retries for an interval.
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), originLoadTimeout)
		defer cancel()
		value, err := loader.Get(ctx, param)
		if err != nil {
			httpapi.RequestLogger(ctx).ErrorContext(ctx, "origin verification secret unavailable", "event", "origin.secret_unavailable", "param", param, "kind", errorKind(err))
			return nil
		}
		value = strings.TrimSpace(value)
		// An empty value is as good as none. API Gateway joins duplicate headers with commas, so a secret with a
		// comma can never match.
		if value == "" || strings.Contains(value, ",") {
			httpapi.RequestLogger(ctx).ErrorContext(ctx, "origin verification secret unusable", "event", "origin.secret_unavailable", "param", param, "kind", "invalid_secret")
			return nil
		}
		verify = httpapi.VerifyOrigin(next, value)
		return verify
	}
	return func(next http.Handler) http.Handler {
		// An empty secret denies every request, which is the failed-closed state.
		denied := httpapi.VerifyOrigin(next, "")
		if loader != nil {
			load(ctx, next) // the cold-start attempt
		}
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if h := load(r.Context(), next); h != nil {
				h.ServeHTTP(w, r)
				return
			}
			denied.ServeHTTP(w, r)
		})
	}
}

// newPayments reads the Stripe secrets once at cold start. When Stripe parameter names are set, real Stripe
// always takes precedence and a load failure fails closed (nil, answering 503). Only when Stripe parameter names
// are unset, Stage is "dev" or "local", and FakePaymentsEnabled is true does it return payments.NewDevFake().
func newPayments(ctx context.Context, cfg config.Config, loader secrets.Loader) payments.Checkout {
	if !cfg.StripeConfigured() {
		if cfg.FakePaymentsEnabled && (cfg.Stage == "dev" || cfg.Stage == "local") {
			slog.Warn("FAKE_PAYMENTS_ENABLED active, using dev fake payments", "event", "startup.fake_payments")
			return payments.NewDevFake()
		}
		return nil
	}
	if cfg.StripeSecretParam == "" || cfg.StripeWebhookParam == "" {
		return nil
	}
	secretKey, err := loader.Get(ctx, cfg.StripeSecretParam)
	if err != nil {
		slog.Error("stripe secret key unavailable, payments disabled", "event", "startup.payments_disabled", "param", cfg.StripeSecretParam, "kind", errorKind(err))
		return nil
	}
	webhookSecret, err := loader.Get(ctx, cfg.StripeWebhookParam)
	if err != nil {
		slog.Error("stripe webhook secret unavailable, payments disabled", "event", "startup.payments_disabled", "param", cfg.StripeWebhookParam, "kind", errorKind(err))
		return nil
	}
	return payments.NewStripe(secretKey, webhookSecret)
}

func stripePublishableKey(ctx context.Context, cfg config.Config, pay payments.Checkout, loader secrets.Loader) string {
	key := strings.TrimSpace(cfg.StripePublishableKey)
	if _, stripeActive := pay.(*payments.Stripe); stripeActive && key == "" && cfg.StripePublishableParam != "" {
		var err error
		key, err = loader.Get(ctx, cfg.StripePublishableParam)
		if err != nil {
			slog.Warn("stripe publishable key unavailable", "event", "startup.balance_form_disabled", "kind", errorKind(err))
			return ""
		}
		key = strings.TrimSpace(key)
	}
	if strings.HasPrefix(key, "pk_") {
		return key
	}
	return ""
}

// errorKind names why a call failed without echoing its message: the AWS error code, else the Go type.
func errorKind(err error) string {
	var ae smithy.APIError
	if errors.As(err, &ae) {
		return ae.ErrorCode()
	}
	return fmt.Sprintf("%T", err)
}

func serve(handler http.Handler) error {
	addr := ":8080"
	if p := os.Getenv("PORT"); p != "" {
		addr = ":" + p
	}
	srv := &http.Server{
		Addr:              addr,
		Handler:           handler,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      15 * time.Second,
		IdleTimeout:       60 * time.Second,
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	errc := make(chan error, 1)
	go func() { errc <- srv.ListenAndServe() }()
	slog.Info("listening", "event", "startup.listening")

	select {
	case err := <-errc:
		return err
	case <-ctx.Done():
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}
