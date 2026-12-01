package stock

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"

	"github.com/luke-king-0/ReadyBorrow/api/internal/calendar"
)

// ErrOwnerChanged means the hold no longer belongs to the expected booking.
var ErrOwnerChanged = errors.New("hold owner changed")

// ExpiryKey formats a time for comparisons against the pending-by-expiry string sort key.
func ExpiryKey(t time.Time) string { return expiry(t) }

type change struct {
	status           string
	owner            string
	until            time.Time
	lastHeld         calendar.Date
	days             []calendar.Date
	trip             Trip
	from             *Trip
	observed, cutoff time.Time
}

func (a *AWS) buildChange(ctx context.Context, hid, op string, ch change) (mutation, error) {
	old, err := a.Get(ctx, hid)
	if errors.Is(err, ErrNotFound) {
		switch ch.status {
		case "release", "sweep":
			if ch.owner == "" {
				return mutation{}, nil
			}
		case "confirm", "extend":
			return mutation{}, ErrNotPending
		}
	}
	if err != nil {
		return mutation{}, err
	}
	if ch.status != "sweep" && old.BookingID != ch.owner {
		return mutation{}, ErrOwnerChanged
	}
	now := a.now()
	next := old
	fields := item{"revision": numInt(old.Revision + 1), "operationId": str(op)}
	cond := "#revision = :revision AND #status = :status"
	vals := item{":revision": numInt(old.Revision), ":status": str(old.Status)}
	if old.BookingID == "" {
		cond += " AND attribute_not_exists(bookingId)"
	} else {
		cond += " AND bookingId = :owner"
		vals[":owner"] = str(old.BookingID)
	}
	var remove []string
	var deadline time.Time
	var target func(Info) bool
	if old.Status == StatusPending {
		cond += " AND expiresAt = :expiry"
		vals[":expiry"] = str(expiry(old.ExpiresAt))
	}
	switch ch.status {
	case "confirm", "extend":
		if ch.status == "confirm" && old.Status == StatusConfirmed {
			if ch.owner == "" {
				return mutation{}, nil
			}
			check := types.TransactWriteItem{ConditionCheck: &types.ConditionCheck{
				TableName: &a.holds, Key: holdKey(hid), ConditionExpression: &cond,
				ExpressionAttributeNames: map[string]string{"#status": "status", "#revision": "revision"}, ExpressionAttributeValues: vals,
			}}
			return mutation{items: writes{check}, committed: func(ctx context.Context) (bool, error) {
				h, err := a.Get(ctx, hid)
				return h.Status == StatusConfirmed && h.BookingID == ch.owner, err
			}}, nil
		}
		if old.Status != StatusPending || !now.Before(old.ExpiresAt) {
			return mutation{}, ErrNotPending
		}
		deadline = old.ExpiresAt
		cond += " AND expiresAt > :now"
		vals[":now"] = str(expiry(now))
		if ch.status == "extend" {
			if ch.until.Equal(old.ExpiresAt) {
				return mutation{}, nil
			}
			fields["expiresAt"] = str(expiry(ch.until))
			target = func(h Info) bool { return h.Status == StatusPending && h.ExpiresAt.Equal(ch.until) }
		} else {
			next.Status = StatusConfirmed
			remove = []string{"pendingQueue"}
			target = func(h Info) bool { return h.Status == StatusConfirmed }
		}
	case "release", "releaseConfirmed", "sweep":
		if old.Status == StatusReleased {
			return mutation{}, nil
		}
		if ch.status == "releaseConfirmed" && old.Status != StatusConfirmed {
			return mutation{}, ErrNotConfirmed
		}
		if ch.status != "releaseConfirmed" && old.Status != StatusPending {
			return mutation{}, nil
		}
		if ch.status == "sweep" {
			if !old.ExpiresAt.Equal(ch.observed) || old.ExpiresAt.After(ch.cutoff) {
				return mutation{}, nil
			}
			cond += " AND expiresAt <= :cutoff"
			vals[":cutoff"] = str(expiry(ch.cutoff))
		}
		next.Status = StatusReleased
		remove = []string{"pendingQueue"}
		fields["deleteAfter"] = numInt(int(now.AddDate(0, 0, 30).Unix()))
		target = func(h Info) bool { return h.Status == StatusReleased }
	case "shorten", "move":
		if old.Status != StatusConfirmed {
			return mutation{}, ErrNotConfirmed
		}
		if ch.status == "move" {
			if ch.from != nil {
				if old.Trip != *ch.from {
					return mutation{}, ErrConflict
				}
				cond += " AND #trip = :original"
				vals[":original"] = encodeTrip(*ch.from)
			}
			next.StartsAt, next.EndsAt, err = dateRange(ch.days)
			if err != nil {
				return mutation{}, err
			}
			next.Trip = ch.trip
			fields["trip"] = encodeTrip(ch.trip)
		} else {
			if !ch.lastHeld.Valid() {
				return mutation{}, ErrInvalid
			}
			next.EndsAt = max(old.StartsAt, min(old.EndsAt, midnight(ch.lastHeld.AddDays(1))))
		}
		// A composed move must include the revision condition even for a window-only or identical trip.
		if ch.from == nil && old.Trip == next.Trip && old.StartsAt == next.StartsAt && old.EndsAt == next.EndsAt {
			return mutation{}, nil
		}
		fields["startsAt"] = str(next.StartsAt)
		fields["endsAt"] = str(next.EndsAt)
		target = func(h Info) bool {
			return h.Status == StatusConfirmed && h.Trip == next.Trip && h.StartsAt == next.StartsAt && h.EndsAt == next.EndsAt
		}
	default:
		return mutation{}, ErrInvalid
	}
	var items writes
	if ch.status != "extend" {
		var keys map[string]string
		items, keys, err = a.allocations(ctx, hid, old, next)
		if err != nil {
			return mutation{}, err
		}
		fields["reservationKeys"] = keyMap(keys)
		fields["status"] = str(next.Status)
	}
	items = append(items, update(a.holds, holdKey(hid), fields, remove, cond, vals))
	reconcile := func(ctx context.Context) (bool, error) {
		h, err := a.Get(ctx, hid)
		if err != nil {
			return false, err
		}
		if h.BookingID != old.BookingID {
			return false, ErrOwnerChanged
		}
		return h.OperationID == op || target(h), nil
	}
	return mutation{items, deadline, reconcile}, nil
}
func (a *AWS) change(ctx context.Context, hid string, ch change) error {
	op := id()
	_, err := a.run(ctx, func() (mutation, error) { return a.buildChange(ctx, hid, op, ch) })
	return err
}

// Extend moves a live pending hold's expiry to until.
func (a *AWS) Extend(ctx context.Context, id string, until time.Time) error {
	// Checkout extends the hold before or during a same-owner retry. Fence the observed owner at commit.
	h, err := a.Get(ctx, id)
	if errors.Is(err, ErrNotFound) {
		return ErrNotPending
	}
	if err != nil {
		return err
	}
	return a.change(ctx, id, change{status: "extend", owner: h.BookingID, until: until})
}

// Confirm confirms a live pending hold that no booking has claimed; ErrOwnerChanged if claimed (booking flows use ConfirmForBooking).
func (a *AWS) Confirm(ctx context.Context, id string) error {
	return a.change(ctx, id, change{status: "confirm"})
}

// Release frees an unclaimed pending hold, a no-op once settled; ErrOwnerChanged if a booking claimed it (use ReleaseForBooking).
func (a *AWS) Release(ctx context.Context, id string) error {
	return a.change(ctx, id, change{status: "release"})
}

// ReleaseConfirmed frees an unclaimed confirmed hold; ErrNotConfirmed otherwise, ErrOwnerChanged if a booking claimed it (use ReleaseConfirmedForBooking).
func (a *AWS) ReleaseConfirmed(ctx context.Context, id string) error {
	return a.change(ctx, id, change{status: "releaseConfirmed"})
}

// ConfirmForBooking confirms a live pending hold, or accepts an already-confirmed hold with the same owner.
func (a *AWS) ConfirmForBooking(ctx context.Context, id, bookingID string) error {
	if bookingID == "" {
		return ErrInvalid
	}
	return a.change(ctx, id, change{status: "confirm", owner: bookingID})
}

// ReleaseForBooking releases a pending hold conditional on the current booking claim.
func (a *AWS) ReleaseForBooking(ctx context.Context, id, bookingID string) error {
	if bookingID == "" {
		return ErrInvalid
	}
	return a.change(ctx, id, change{status: "release", owner: bookingID})
}

// ReleaseConfirmedForBooking releases a confirmed hold conditional on the current booking claim.
func (a *AWS) ReleaseConfirmedForBooking(ctx context.Context, id, bookingID string) error {
	if bookingID == "" {
		return ErrInvalid
	}
	return a.change(ctx, id, change{status: "releaseConfirmed", owner: bookingID})
}

// ShortenTo keeps the prefix through lastHeld, inclusive of any cleaning days.
func (a *AWS) ShortenTo(ctx context.Context, id string, lastHeld calendar.Date) error {
	h, err := a.Get(ctx, id)
	if err != nil {
		return err
	}
	return a.change(ctx, id, change{status: "shorten", owner: h.BookingID, lastHeld: lastHeld})
}

// BuildReschedule builds conditional stock actions without committing. Append the booking revision/status/trip
// and stop writes, then submit once. On CAS cancellation rebuild with the same operationID and a new token.
// After an ambiguous response strongly Get the hold and booking and reconcile operationID before rebuilding.
func (a *AWS) BuildReschedule(ctx context.Context, holdID, bookingID, operationID string, from, to Trip, days []calendar.Date) ([]types.TransactWriteItem, error) {
	if bookingID == "" || operationID == "" {
		return nil, ErrInvalid
	}
	m, err := a.buildChange(ctx, holdID, operationID, change{status: "move", owner: bookingID, from: &from, trip: to, days: days})
	return m.items, err
}

// Reschedule is the stand-alone stock move used by the pre-C3 caller.
func (a *AWS) Reschedule(ctx context.Context, id string, days []calendar.Date, trip Trip) error {
	return a.change(ctx, id, change{status: "move", trip: trip, days: days})
}

// FreeDays adapts suffix-only callers during the booking migration.
func (a *AWS) FreeDays(ctx context.Context, id string, days []calendar.Date) error {
	if len(days) == 0 {
		return nil
	}
	start, _, err := dateRange(days)
	if err != nil {
		return err
	}
	h, err := a.Get(ctx, id)
	if err != nil {
		return err
	}
	if !slices.Contains(days, calendar.Date(h.EndsAt[:10]).AddDays(-1)) {
		return ErrInvalid
	}
	return a.ShortenTo(ctx, id, calendar.Date(start[:10]).AddDays(-1))
}

// Sweep releases up to limit (max 25) pending holds that expired by cutoff.
func (a *AWS) Sweep(ctx context.Context, cutoff time.Time, limit int) (int, error) {
	if limit <= 0 || limit > 25 {
		limit = 25
	}
	out, err := a.c.Query(ctx, &dynamodb.QueryInput{TableName: &a.holds, IndexName: ptr("pending-by-expiry"), Limit: ptr(int32(limit)), KeyConditionExpression: ptr("pendingQueue = :queue AND expiresAt <= :cutoff"), ExpressionAttributeValues: item{":queue": str(StatusPending), ":cutoff": str(expiry(cutoff))}})
	if err != nil {
		return 0, err
	}
	released := 0
	for _, row := range out.Items {
		observed, err := time.Parse(time.RFC3339Nano, field(row, "expiresAt"))
		if err != nil {
			return released, err
		}
		op := id()
		changed, err := a.run(ctx, func() (mutation, error) {
			return a.buildChange(ctx, field(row, "holdId"), op, change{status: "sweep", observed: observed, cutoff: cutoff})
		})
		if err != nil {
			return released, err
		}
		if changed {
			released++
		}
	}
	return released, nil
}
