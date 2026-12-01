package stock

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"

	"github.com/luke-king-0/ReadyBorrow/api/internal/calendar"
)

var (
	errLegacyCovered = errors.New("legacy hold already acquired window capacity")
	errLegacyExpired = errors.New("legacy hold can no longer reserve window capacity")
)

// ErrOwnerChanged means the hold no longer belongs to the expected booking.
var ErrOwnerChanged = errors.New("hold owner changed")

// ExpiryKey formats a time for comparisons against the pending-by-expiry string sort key.
func ExpiryKey(t time.Time) string { return expiry(t) }

type change struct {
	status             string
	owner              string
	until              time.Time
	lastHeld, lastStop calendar.Date
	days               []calendar.Date
	trip               Trip
	from               *Trip
	checkoutTrip       *Trip
	observed, cutoff   time.Time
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
			if ch.status == "confirm" && ch.checkoutTrip != nil && retiredTrip(*ch.checkoutTrip) {
				return mutation{}, ErrLegacyUnavailable
			}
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
	next.Slots = cloneSlots(old.Slots)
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
	var deadlineError error
	var target func(Info) bool
	if old.Status == StatusPending {
		cond += " AND expiresAt = :expiry"
		vals[":expiry"] = str(expiry(old.ExpiresAt))
	}
	switch ch.status {
	case "confirm", "extend":
		if ch.status == "confirm" && old.LegacyRejected {
			return mutation{}, ErrLegacyUnavailable
		}
		upgrade := ch.status == "confirm" && ch.owner != "" && old.LegacyCheckout()
		if ch.status == "confirm" && old.Status == StatusConfirmed && !upgrade {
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
		if old.Status == StatusPending && now.Before(old.ExpiresAt) {
			deadline = old.ExpiresAt
			cond += " AND expiresAt > :now"
			vals[":now"] = str(expiry(now))
		} else if old.Status != StatusConfirmed || !upgrade {
			if upgrade {
				return mutation{}, errLegacyExpired
			}
			return mutation{}, ErrNotPending
		}
		if ch.status == "extend" {
			if ch.until.Equal(old.ExpiresAt) {
				return mutation{}, nil
			}
			fields["expiresAt"] = str(expiry(ch.until))
			target = func(h Info) bool { return h.Status == StatusPending && h.ExpiresAt.Equal(ch.until) }
		} else {
			next.Status = StatusConfirmed
			remove = []string{"pendingQueue"}
			if upgrade {
				deadlineError = errLegacyExpired
				// Legacy holds lacked the self-return flag. Use the already-owned booking's choice.
				if ch.checkoutTrip != nil {
					next.Trip.SelfReturn = ch.checkoutTrip.SelfReturn
				}
				next.Slots = legacyCheckoutSlots(next.Trip)
				next.LegacySlotClaim = true
				fields["trip"] = encodeTrip(next.Trip)
				fields["legacySlotClaim"] = str("yes")
			}
			target = func(h Info) bool { return h.Status == StatusConfirmed && (!upgrade || h.LegacySlotClaim) }
		}
	case "release", "releaseConfirmed", "sweep", "rejectLegacy":
		if ch.status == "rejectLegacy" {
			if old.LegacyRejected {
				return mutation{}, nil
			}
			if !old.LegacyCheckout() {
				return mutation{}, errLegacyCovered
			}
			fields["legacyRejected"] = str("yes")
		}
		if old.Status == StatusReleased && ch.status != "rejectLegacy" {
			return mutation{}, nil
		}
		if ch.status == "releaseConfirmed" && old.Status != StatusConfirmed {
			return mutation{}, ErrNotConfirmed
		}
		if ch.status != "releaseConfirmed" && ch.status != "rejectLegacy" && old.Status != StatusPending {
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
		next.Slots = nil
		next.LegacySlotClaim = false
		remove = []string{"pendingQueue"}
		fields["deleteAfter"] = numInt(int(now.AddDate(0, 0, 30).Unix()))
		target = func(h Info) bool {
			return h.Status == StatusReleased && (ch.status != "rejectLegacy" || h.LegacyRejected)
		}
	case "shorten", "move":
		if old.Status != StatusConfirmed {
			return mutation{}, ErrNotConfirmed
		}
		if ch.status == "move" {
			if ch.from != nil {
				expected := *ch.from
				// Pre-window holds did not store the booking's self-return choice.
				if len(old.Slots) == 0 && !old.Trip.SelfReturn {
					expected.SelfReturn = false
				}
				if old.Trip != expected {
					return mutation{}, ErrConflict
				}
				cond += " AND #trip = :original"
				vals[":original"] = encodeTrip(old.Trip)
			}
			next.StartsAt, next.EndsAt, err = dateRange(ch.days)
			if err != nil {
				return mutation{}, err
			}
			next.Trip = ch.trip
			next.Slots = TripSlots(ch.trip)
			next.LegacySlotClaim = false
			fields["trip"] = encodeTrip(ch.trip)
		} else {
			if !ch.lastHeld.Valid() || !ch.lastStop.Valid() || ch.lastStop > ch.lastHeld {
				return mutation{}, ErrInvalid
			}
			next.EndsAt = max(old.StartsAt, min(old.EndsAt, midnight(ch.lastHeld.AddDays(1))))
			next.Slots = filterSlotsThrough(old.Slots, ch.lastStop)
		}
		// A composed move must include the revision condition even for a window-only or identical trip.
		if ch.from == nil && old.Trip == next.Trip && old.StartsAt == next.StartsAt && old.EndsAt == next.EndsAt && maps.Equal(old.Slots, next.Slots) {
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
		var check Trip
		if ch.status == "move" {
			check = next.Trip
		}
		sItems, err := a.slotWrites(ctx, old.Slots, next.Slots, check, old.BookingID, old.LegacySlotClaim, next.LegacySlotClaim)
		if err != nil {
			return mutation{}, err
		}
		items = append(items, sItems...)
		if old.LegacySlotClaim && !next.LegacySlotClaim {
			remove = append(remove, "legacySlotClaim")
		}
		fields["reservationKeys"] = keyMap(keys)
		if old.HasSlotKeys || len(next.Slots) != 0 || next.LegacySlotClaim {
			fields["slotKeys"] = slotKeyMap(next.Slots)
		}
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
	return mutation{items: items, deadline: deadline, deadlineError: deadlineError, committed: reconcile}, nil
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
func (a *AWS) ConfirmForBooking(ctx context.Context, id, bookingID string, checkoutTrip ...Trip) error {
	if bookingID == "" {
		return ErrInvalid
	}
	ch := change{status: "confirm", owner: bookingID}
	if len(checkoutTrip) != 0 {
		ch.checkoutTrip = &checkoutTrip[0]
	}
	err := a.change(ctx, id, ch)
	if !errors.Is(err, ErrWindowFull) && !errors.Is(err, errLegacyExpired) {
		return err
	}
	// Fence rejection on the same hold revision as confirmation, before any refund.
	// If another delivery reserved capacity first, replay its successful confirmation.
	err = a.change(ctx, id, change{status: "rejectLegacy", owner: bookingID})
	if errors.Is(err, errLegacyCovered) {
		return a.change(ctx, id, ch)
	}
	if err != nil {
		return err
	}
	return ErrLegacyUnavailable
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
func (a *AWS) ShortenTo(ctx context.Context, id string, lastHeld, lastStop calendar.Date) error {
	h, err := a.Get(ctx, id)
	if err != nil {
		return err
	}
	return a.change(ctx, id, change{status: "shorten", owner: h.BookingID, lastHeld: lastHeld, lastStop: lastStop})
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

const (
	maxSweep = 25
	// maxSweepScan bounds rows read per call so persistently failing rows cannot make a sweep unbounded.
	maxSweepScan = 4 * maxSweep
)

// Sweep releases up to limit (max 25) pending holds that expired by cutoff. Rows that fail do not use the
// limit, so they cannot hide later expired holds; the scan itself is capped.
func (a *AWS) Sweep(ctx context.Context, cutoff time.Time, limit int) (int, error) {
	if limit <= 0 || limit > maxSweep {
		limit = maxSweep
	}
	released, attempted, scanned := 0, 0, 0
	var failures []error
	var start item
	for attempted < limit && scanned < maxSweepScan {
		out, err := a.c.Query(ctx, &dynamodb.QueryInput{TableName: &a.holds, IndexName: ptr("pending-by-expiry"), Limit: ptr(int32(limit - attempted)), ExclusiveStartKey: start, KeyConditionExpression: ptr("pendingQueue = :queue AND expiresAt <= :cutoff"), ExpressionAttributeValues: item{":queue": str(StatusPending), ":cutoff": str(expiry(cutoff))}})
		if err != nil {
			return released, errors.Join(append(failures, err)...)
		}
		for _, row := range out.Items {
			scanned++
			hid := field(row, "holdId")
			observed, err := time.Parse(time.RFC3339Nano, field(row, "expiresAt"))
			if err != nil {
				failures = append(failures, fmt.Errorf("stock: sweep hold %s: %w", hid, err))
				continue
			}
			op := id()
			changed, err := a.run(ctx, func() (mutation, error) {
				return a.buildChange(ctx, hid, op, change{status: "sweep", observed: observed, cutoff: cutoff})
			})
			if err != nil {
				failures = append(failures, fmt.Errorf("stock: sweep hold %s: %w", hid, err))
				if ctx.Err() != nil {
					return released, errors.Join(failures...)
				}
				continue
			}
			attempted++
			if changed {
				released++
			}
		}
		if len(out.LastEvaluatedKey) == 0 {
			break
		}
		start = out.LastEvaluatedKey
	}
	return released, errors.Join(failures...)
}
