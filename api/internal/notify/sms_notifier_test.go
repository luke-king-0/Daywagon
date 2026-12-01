package notify

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/luke-king-0/ReadyBorrow/api/internal/bookings"
	"github.com/luke-king-0/ReadyBorrow/api/internal/calendar"
	"github.com/luke-king-0/ReadyBorrow/api/internal/pricing"
	"github.com/luke-king-0/ReadyBorrow/api/internal/sms"
	"github.com/luke-king-0/ReadyBorrow/api/internal/stock"
)

func TestSMSNotifierAndReminderJob(t *testing.T) {
	ctx := context.Background()
	// 2026-12-18 10:00 AM Eastern -> tomorrow is 2026-12-19 (Sat).
	now := time.Date(2026, 12, 18, 15, 0, 0, 0, time.UTC)
	nowFn := func() time.Time { return now }

	bs := bookings.NewMemory()
	bs.SetNow(nowFn)
	st := sms.NewMemory()
	fake := sms.NewFake()
	svc := sms.NewService(st, bs, fake, nowFn)
	cal := calendar.DefaultConfig()

	seed := func(holdID, phone string, smsUpdates bool, product string, drop, pick calendar.Date, status string) bookings.Booking {
		b := bookings.Booking{
			Product:    product,
			Status:     bookings.StatusPendingPayment,
			Mode:       bookings.ModePayment,
			HoldID:     holdID,
			Trip:       stock.Trip{DropoffDate: drop, DropoffWindow: "sat-am", PickupDate: pick, PickupWindow: "sat-pm", Plan: "1w"},
			Contact:    bookings.Contact{Name: "Pat Doe", Phone: phone, Email: "pat@example.com"},
			Dropoff:    bookings.Address{PlaceID: "p1", Label: "1 Main St", Lat: 39.03, Lng: -84.22},
			Quote:      pricing.Result{TotalCents: 9900, DepositCents: 2500, DueLaterCents: 7400, PricingVersion: "v1"},
			SMSUpdates: smsUpdates,
		}
		id, err := bs.Create(ctx, b, "")
		if err != nil {
			t.Fatal(err)
		}
		if err := bs.SetStatus(ctx, id, bookings.StatusPendingPayment, status); err != nil {
			t.Fatal(err)
		}
		got, err := bs.Get(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}

	bConsent := seed("a0000000000000000000000000000021", "5135550201", true, "", "2026-12-19", "2026-12-26", bookings.StatusConfirmed)
	bNoConsent := seed("a0000000000000000000000000000022", "5135550202", false, "", "2026-12-19", "2026-12-26", bookings.StatusConfirmed)
	bPickupTomorrow := seed("a0000000000000000000000000000023", "5135550203", true, "party", "2026-12-12", "2026-12-19", bookings.StatusDelivered)

	notifier := &SMSNotifier{SMS: svc, Store: bs, Cal: cal, SiteURL: "https://rent.example.test"}
	notifier.BookingConfirmed(ctx, bConsent)
	notifier.BookingConfirmed(ctx, bNoConsent)
	// Duplicate call must not send a second confirmation.
	notifier.BookingConfirmed(ctx, bConsent)
	if got := len(fake.Sent()); got != 1 {
		t.Fatalf("confirmations sent = %d, want 1", got)
	}
	if !strings.Contains(fake.Sent()[0].Body, "confirmed") || !strings.Contains(fake.Sent()[0].Body, "/?manage=") {
		t.Fatalf("confirmation body = %q", fake.Sent()[0].Body)
	}

	// Reminder job sends day-before dropoff for bConsent and pickup for bPickupTomorrow, skipping bNoConsent.
	fake.Reset()
	job := &ReminderJob{Store: bs, SMS: svc, Cal: cal, SiteURL: "https://rent.example.test", Now: nowFn}
	fake.FailNext(1, errors.New("temporary sms error"))
	sum1, err := job.Run(ctx)
	if !errors.Is(err, errRemindersIncomplete) {
		t.Fatalf("reminder retry signal = %v", err)
	}
	if sum1.Date != "2026-12-19" || sum1.Errors != 1 || sum1.Sent != 1 {
		t.Fatalf("first reminder run = %+v", sum1)
	}
	// Retry sends the one that failed and skips the one already sent.
	sum2, err := job.Run(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if sum2.Errors != 0 || sum2.Sent != 1 {
		t.Fatalf("second reminder run = %+v", sum2)
	}
	// Third run sends nothing (all idempotently marked).
	sum3, err := job.Run(ctx)
	if err != nil || sum3.Sent != 0 || sum3.Errors != 0 {
		t.Fatalf("third reminder run = %+v, %v", sum3, err)
	}
	if len(fake.Sent()) != 2 {
		t.Fatalf("total reminders sent = %d, want 2", len(fake.Sent()))
	}
	_ = bPickupTomorrow
}
