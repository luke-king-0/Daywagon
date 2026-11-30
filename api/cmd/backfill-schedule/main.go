// Command backfill-schedule indexes existing confirmed, needs_attention and card-saved pending_review bookings into
// the schedule index (pk=SCHEDULE#<yyyy-mm>). It scans the table, which the Lambda role cannot do, so it is run from
// the founder's CLI with their own AWS credentials. It also makes a manage token for each confirmed, delivered,
// awaiting_payment and card-saved pending_review booking that has none. It is a dry run unless -apply is given, and
// prints counts only, never tokens.
package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"time"

	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb"

	"github.com/luke-king-0/ReadyBorrow/api/internal/bookings"
)

func main() {
	table := flag.String("table", os.Getenv("TABLE_NAME"), "DynamoDB table name (default $TABLE_NAME)")
	apply := flag.Bool("apply", false, "write the schedule items and manage tokens; without it nothing is written")
	flag.Parse()
	if *table == "" {
		slog.Error("backfill-schedule: -table or TABLE_NAME is required")
		os.Exit(2)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	cfg, err := awsconfig.LoadDefaultConfig(ctx)
	if err != nil {
		slog.Error("backfill-schedule: aws config failed", "err", err)
		os.Exit(1)
	}
	res, err := bookings.Backfill(ctx, dynamodb.NewFromConfig(cfg), *table, *apply)
	mode := "dry run"
	if *apply {
		mode = "applied"
	}
	fmt.Printf("backfill-schedule (%s): bookings scanned=%d, to index=%d, schedule items=%d, unreadable=%d, changed mid-run (skipped)=%d, manage tokens=%d, tokens skipped (changed)=%d, tokens skipped (expired)=%d\n",
		mode, res.Bookings, res.Indexed, res.Items, res.Malformed, res.Changed, res.Tokens, res.TokensChanged, res.TokensExpired)
	if err != nil {
		slog.Error("backfill-schedule: failed", "err", err)
		os.Exit(1)
	}
	if !*apply {
		fmt.Println("nothing written; run again with -apply to write")
	}
}
