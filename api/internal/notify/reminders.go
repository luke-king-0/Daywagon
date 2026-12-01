package notify

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"time"

	"github.com/luke-king-0/ReadyBorrow/api/internal/bookings"
	"github.com/luke-king-0/ReadyBorrow/api/internal/calendar"
	"github.com/luke-king-0/ReadyBorrow/api/internal/reqlog"
	"github.com/luke-king-0/ReadyBorrow/api/internal/sms"
)

// ReminderSummary counts the outcomes of one day-before SMS reminder sweep.
type ReminderSummary struct {
	Date       string `json:"date"`
	Considered int    `json:"considered"`
	Sent       int    `json:"sent"`
	Skipped    int    `json:"skipped"`
	Errors     int    `json:"errors"`
}

// ReminderJob sends consent-based day-before SMS reminders for tomorrow's scheduled stops in America/New_York.
type ReminderJob struct {
	Store   bookings.Store
	SMS     *sms.Service
	Cal     calendar.Config
	SiteURL string
	Now     func() time.Time
}

const reminderBudget = 20 * time.Second

var errRemindersIncomplete = errors.New("one or more reminders could not be processed")

// Run scans tomorrow's schedule stops and texts customers who opted in to SMS updates.
func (j *ReminderJob) Run(ctx context.Context) (ReminderSummary, error) {
	log := reqlog.Logger(ctx)
	var sum ReminderSummary
	if j == nil || j.Store == nil {
		log.ErrorContext(ctx, "reminder run skipped", "event", "reminders.skipped", "reason", "no_store")
		return sum, errors.New("reminders: no booking store")
	}
	nowFn := j.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	tomorrow := j.Cal.Today(nowFn()).AddDays(1)
	sum.Date = tomorrow.String()
	if j.SMS == nil {
		log.InfoContext(ctx, "reminder run skipped", "event", "reminders.skipped", "reason", "no_sms")
		return sum, nil
	}
	ctx, cancel := context.WithTimeout(ctx, reminderBudget)
	defer cancel()

	items, err := j.Store.Schedule(ctx, tomorrow, tomorrow)
	if err != nil {
		sum.Errors++
		log.ErrorContext(ctx, "reminder schedule read failed", "event", "reminders.run", "outcome", "failed", "kind", reqlog.TypeName(err))
		return sum, err
	}

	cache := map[string]bookings.Booking{}
	for _, it := range items {
		if ctx.Err() != nil {
			sum.Errors++
			break
		}
		b, ok := cache[it.BookingID]
		if !ok {
			b, err = j.Store.Get(ctx, it.BookingID)
			if err != nil {
				if !errors.Is(err, bookings.ErrNotFound) {
					sum.Errors++
				}
				continue
			}
			cache[it.BookingID] = b
		}
		if !slices.ContainsFunc(bookings.ScheduleItems(b), func(cur bookings.ScheduleItem) bool {
			return cur.PK() == it.PK() && cur.SK() == it.SK() && cur.WindowID == it.WindowID
		}) {
			continue
		}
		if !eligibleForReminder(b, it.Leg) {
			sum.Skipped++
			continue
		}
		sum.Considered++
		winLabel := reminderWindowLabel(j.Cal, b, it)
		manageURL := bookingManageURL(ctx, j.Store, j.SiteURL, b)
		sent, err := j.SMS.SendDayBeforeReminder(ctx, b, it.Leg, tomorrow, winLabel, manageURL)
		if err != nil {
			sum.Errors++
			log.WarnContext(ctx, "reminder sms failed", "event", "reminders.send_failed", "kind", reqlog.TypeName(err))
			continue
		}
		if sent {
			sum.Sent++
		} else {
			sum.Skipped++
		}
	}
	level := slog.LevelInfo
	if sum.Errors > 0 {
		level = slog.LevelError
	}
	log.LogAttrs(ctx, level, "reminder run", slog.String("event", "reminders.run"), slog.String("outcome", "done"),
		slog.String("date", sum.Date), slog.Int("considered", sum.Considered), slog.Int("sent", sum.Sent),
		slog.Int("skipped", sum.Skipped), slog.Int("errors", sum.Errors))
	if sum.Errors > 0 {
		return sum, errRemindersIncomplete
	}
	return sum, nil
}

func eligibleForReminder(b bookings.Booking, leg string) bool {
	if !b.SMSUpdates {
		return false
	}
	if leg == bookings.LegDropoff {
		return b.Status == bookings.StatusConfirmed
	}
	return b.Status == bookings.StatusConfirmed || b.Status == bookings.StatusDelivered
}

func reminderWindowLabel(cal calendar.Config, b bookings.Booking, it bookings.ScheduleItem) string {
	if it.Leg == bookings.LegDropoff {
		return lookupWindowLabel(cal.DropoffWindows(b.SelfPickup), it.WindowID)
	}
	return lookupWindowLabel(cal.DropoffWindows(b.Product == "party" && b.SelfReturn), it.WindowID)
}
