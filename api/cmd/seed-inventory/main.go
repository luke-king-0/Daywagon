// Command seed-inventory creates the launch inventory rows for one stage.
package main

import (
	"context"
	"log/slog"
	"os"
	"time"

	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb"

	"github.com/luke-king-0/ReadyBorrow/api/internal/config"
	"github.com/luke-king-0/ReadyBorrow/api/internal/stock"
)

func main() {
	cfg := config.Load()
	if cfg.TablePrefix == "" {
		slog.Error("seed-inventory requires TABLE_PREFIX", "event", "cli.seed_failed")
		os.Exit(2)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	ac, err := awsconfig.LoadDefaultConfig(ctx)
	if err == nil {
		err = stock.SeedInventory(ctx, dynamodb.NewFromConfig(ac), cfg.Table("inventory"), stock.DefaultConfig())
	}
	if err != nil {
		slog.Error("inventory seed failed", "event", "cli.seed_failed", "err", err)
		os.Exit(1)
	}
	slog.Info("inventory seed complete", "event", "cli.seed_complete", "table", cfg.Table("inventory"))
}
