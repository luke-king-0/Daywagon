// Command api serves the ReadyBorrow HTTP API, as a Lambda or a local server.
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"
	_ "time/tzdata"

	"github.com/aws/aws-lambda-go/lambda"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/geoplaces"
	"github.com/aws/aws-sdk-go-v2/service/georoutes"
	"github.com/aws/aws-sdk-go-v2/service/location"
	"github.com/aws/aws-sdk-go-v2/service/ssm"
	"github.com/aws/smithy-go"
	"github.com/awslabs/aws-lambda-go-api-proxy/httpadapter"

	"github.com/luke-king-0/ReadyBorrow/api/internal/bookings"
	"github.com/luke-king-0/ReadyBorrow/api/internal/config"
	"github.com/luke-king-0/ReadyBorrow/api/internal/demand"
	"github.com/luke-king-0/ReadyBorrow/api/internal/funnel"
	"github.com/luke-king-0/ReadyBorrow/api/internal/httpapi"
	"github.com/luke-king-0/ReadyBorrow/api/internal/mapkey"
	"github.com/luke-king-0/ReadyBorrow/api/internal/notify"
	"github.com/luke-king-0/ReadyBorrow/api/internal/payments"
	"github.com/luke-king-0/ReadyBorrow/api/internal/places"
	"github.com/luke-king-0/ReadyBorrow/api/internal/routes"
	"github.com/luke-king-0/ReadyBorrow/api/internal/secrets"
	"github.com/luke-king-0/ReadyBorrow/api/internal/stock"
	"github.com/luke-king-0/ReadyBorrow/api/internal/waitlist"
)

// Each stepper or plan change re-quotes, so unchanged addresses reuse their paid route lookups.
const (
	routeCacheTTL = 15 * time.Minute
	routeCacheMax = 500
)

func main() {
	cfg := config.Load()
	provider, routeProvider, keys, demandLog, holdStore, pay, bookingStore, counter, waitlistStore := newAWSClients(cfg)
	handler := httpapi.NewRouter(cfg, provider, routeProvider, keys, demandLog, holdStore, pay, bookingStore, notify.Noop{}, counter, waitlistStore)

	if os.Getenv("AWS_LAMBDA_RUNTIME_API") != "" {
		lambda.Start(httpadapter.NewV2(handler).ProxyWithContext)
		return
	}
	if err := serve(handler); err != nil {
		slog.Error("server failed", "err", err)
		os.Exit(1)
	}
}

// newAWSClients returns nils when AWS config fails, so the places, quote, map-config, payments, events and waitlist endpoints answer 503
// and /api/health still works. The demand recorder and hold store are nil without a table, so quotes still work locally.
func newAWSClients(cfg config.Config) (places.Provider, routes.Provider, mapkey.Source, demand.Recorder, stock.Store, payments.Checkout, bookings.Store, funnel.Counter, waitlist.Store) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	awsCfg, err := awsconfig.LoadDefaultConfig(ctx)
	if err != nil {
		slog.Error("aws config failed, places, routes, map, payments, funnel counts and waitlist disabled", "err", err)
		return nil, nil, nil, nil, nil, nil, nil, nil, nil
	}
	var rec demand.Recorder
	var holdStore stock.Store
	var bookingStore bookings.Store
	var counter funnel.Counter
	var waitlistStore waitlist.Store
	if cfg.TableName != "" {
		ddb := dynamodb.NewFromConfig(awsCfg)
		rec = demand.NewAWS(ddb, cfg.TableName)
		holdStore = stock.NewAWS(ddb, cfg.TableName, stock.DefaultConfig().Limits)
		bookingStore = bookings.NewAWS(ddb, cfg.TableName)
		counter = funnel.NewAWS(ddb, cfg.TableName)
		waitlistStore = waitlist.NewAWS(ddb, cfg.TableName)
	} else if cfg.Stage != "local" {
		slog.Warn("TABLE_NAME unset, demand logging, holds, bookings, funnel counts and waitlist disabled")
	}
	return places.NewAWS(geoplaces.NewFromConfig(awsCfg), cfg.Hub.Lat, cfg.Hub.Lng), routes.NewCached(routes.NewAWS(georoutes.NewFromConfig(awsCfg)), routeCacheTTL, routeCacheMax), mapkey.NewAWS(location.NewFromConfig(awsCfg)), rec, holdStore, newPayments(ctx, cfg, secrets.NewSSM(ssm.NewFromConfig(awsCfg))), bookingStore, counter, waitlistStore
}

// newPayments reads the Stripe secrets once at cold start. It returns nil when either parameter name is unset
// or a read fails, so payment endpoints answer 503. Only the failure kind is logged, never a value.
func newPayments(ctx context.Context, cfg config.Config, loader secrets.Loader) payments.Checkout {
	if cfg.StripeSecretParam == "" || cfg.StripeWebhookParam == "" {
		return nil
	}
	secretKey, err := loader.Get(ctx, cfg.StripeSecretParam)
	if err != nil {
		slog.Error("stripe secret key unavailable, payments disabled", "param", cfg.StripeSecretParam, "kind", errorKind(err))
		return nil
	}
	webhookSecret, err := loader.Get(ctx, cfg.StripeWebhookParam)
	if err != nil {
		slog.Error("stripe webhook secret unavailable, payments disabled", "param", cfg.StripeWebhookParam, "kind", errorKind(err))
		return nil
	}
	return payments.NewStripe(secretKey, webhookSecret)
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
	slog.Info("listening", "addr", addr)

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
