// Package stock reserves tote and dolly counts per calendar day. A hold adds a booking's need to every day it is
// out, all or nothing, and can never push a day past its stock.
package stock

import (
	"context"
	"errors"
	"time"

	"github.com/luke-king-0/ReadyBorrow/api/internal/calendar"
	"github.com/luke-king-0/ReadyBorrow/api/internal/pricing"
)

// Stock types. They match the demand package's attribute names.
const (
	BigTotes   = "bigTotes"
	SmallTotes = "smallTotes"
	Dollies    = "dollies"
)

// Types lists every stock type in a fixed order.
var Types = []string{BigTotes, SmallTotes, Dollies}

// Errors; callers map them to API error codes.
var (
	ErrSoldOut      = errors.New("sold out")
	ErrNotPending   = errors.New("hold is not pending")
	ErrNotConfirmed = errors.New("hold is not confirmed")
	ErrInvalid      = errors.New("invalid hold request")
	ErrNotFound     = errors.New("hold not found")
	// ErrConflict means concurrent transactions kept cancelling this one past the retry limit. Nothing was written.
	ErrConflict = errors.New("too much contention")
)

// Hold statuses.
const (
	StatusPending   = "pending"
	StatusConfirmed = "confirmed"
	StatusReleased  = "released"
)

// MaxFreeDaysPerTx is how many days one FreeDays transaction covers: 3 types per day plus the hold update stays
// under DynamoDB's 100 item limit.
const MaxFreeDaysPerTx = 30

// Need is units per stock type.
type Need map[string]int

// Config holds what we own and what the starter kit contains.
type Config struct {
	// Limits is units owned per type.
	Limits map[string]int
	// Kit is units in one starter kit per type.
	Kit Need
}

// DefaultConfig returns the launch stock. PROPOSED, not founder-confirmed (roadmap D7 and D16): the stock counts
// and the kit contents (20 big + 5 small totes + 1 dolly).
func DefaultConfig() Config {
	return Config{
		Limits: map[string]int{BigTotes: 30, SmallTotes: 10, Dollies: 2},
		Kit:    Need{BigTotes: 20, SmallTotes: 5, Dollies: 1},
	}
}

// NeedFor is the kit plus each add-on pack count times the pack quantity.
func NeedFor(cfg Config, pc pricing.Config, a pricing.AddOns) Need {
	return Need{
		BigTotes:   cfg.Kit[BigTotes] + a.BigTotePacks*pc.BigTotes.Qty,
		SmallTotes: cfg.Kit[SmallTotes] + a.SmallTotePacks*pc.SmallTotes.Qty,
		Dollies:    cfg.Kit[Dollies] + a.DollyPacks*pc.Dollies.Qty,
	}
}

// ValidID reports whether id has the shape every store generates: 32 lowercase hex digits.
func ValidID(id string) bool {
	if len(id) != 32 {
		return false
	}
	for _, c := range id {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// HoldReq is one reservation: Need on every one of Days.
type HoldReq struct {
	Days      []calendar.Date
	Need      Need
	ExpiresAt time.Time
	// Trip describes the booking the hold is for. Callers that only reserve stock may leave it zero.
	Trip Trip
}

// Trip is the drop-off and pickup a hold was made for, recorded so a later booking can check it matches.
//
// Naming: "dropoff" and "pickup" are the original names. Customers see them as Delivery and Collection. The Go fields,
// JSON keys, item attributes and enum values all keep the old names. "Pickup" has four meanings in the code:
//   - Trip.PickupDate and PickupWindow: the collection (return) date, when the owner takes the kit back.
//   - bookings.KindPickup: the owner collecting the kit from the customer (a Collection stop).
//   - bookings.SelfPickup (and Trip.SelfPickup): the customer collects the kit themselves at the handoff spot. Then
//     DropoffDate and DropoffWindow are the handoff appointment instead of a delivery.
//   - bookings.KindHandoffPickup: the schedule stop for that handoff appointment.
type Trip struct {
	DropoffDate   calendar.Date
	DropoffWindow string
	PickupDate    calendar.Date
	PickupWindow  string
	Plan          string
	// SelfPickup means DropoffWindow is a handoff appointment and the customer collects the kit. Holds made
	// before the field existed read as false.
	SelfPickup bool
}

// Info is a stored hold as Get reads it.
type Info struct {
	Status    string
	ExpiresAt time.Time
	Days      []calendar.Date
	Need      Need
	Trip      Trip
	// Freed lists the days whose units were already given back by FreeDays or ReleaseConfirmed.
	Freed []calendar.Date
}

// Store reserves stock. Hold is all or nothing. Release and Confirm are idempotent.
type Store interface {
	// Hold returns ErrSoldOut if any day and type would pass its limit.
	Hold(ctx context.Context, req HoldReq) (id string, err error)
	// Release gives a pending hold's units back. Releasing a hold that is not pending, or unknown, is a no-op.
	Release(ctx context.Context, id string) error
	// Confirm keeps a pending hold for good. Confirming an expired, released or unknown hold returns ErrNotPending.
	Confirm(ctx context.Context, id string) error
	// Get reads a hold. An unknown id returns ErrNotFound.
	Get(ctx context.Context, id string) (Info, error)
	// Extend moves the expiry of an unexpired pending hold. An expired, non-pending or unknown hold
	// returns ErrNotPending.
	Extend(ctx context.Context, id string, until time.Time) error
	// Used reads the day counters from..to inclusive. Days never held are absent.
	Used(ctx context.Context, from, to calendar.Date) (map[calendar.Date]map[string]int, error)
	// FreeDays gives a confirmed hold's per-day units back on the given days, so a kit returned early frees the
	// days it no longer occupies. Days that are not the hold's, or were already freed, are skipped, so a repeat is a
	// no-op. A hold that is not confirmed returns ErrNotConfirmed, and an unknown one ErrNotFound. Large sets are
	// written in several transactions of at most MaxFreeDaysPerTx days, each recording its days on the hold.
	FreeDays(ctx context.Context, id string, days []calendar.Date) error
	// ReleaseConfirmed gives a confirmed hold's remaining units back (every day not yet freed) and marks the hold
	// released. A released hold is a no-op; a pending one returns ErrNotConfirmed and an unknown one ErrNotFound.
	ReleaseConfirmed(ctx context.Context, id string) error
	// Reschedule moves a confirmed hold to a new trip. newDays is every day the new trip occupies. The days of newDays
	// that the hold does not hold now (not held, or already freed) are taken in ONE transaction, all or nothing, and
	// the hold's trip and day list are updated in the same transaction: ErrSoldOut if any of them lacks capacity, and
	// then nothing changed. Days held both before and after are not counted twice. Days the hold holds that are not in
	// newDays stay held until FreeDays gives them back (see Leftover), so a failure between the two steps can only
	// over-hold, never under-hold. More than MaxFreeDaysPerTx new days returns ErrInvalid; a hold that is not
	// confirmed returns ErrNotConfirmed and an unknown one ErrNotFound. A repeat with the same arguments is a no-op.
	Reschedule(ctx context.Context, id string, newDays []calendar.Date, trip Trip) error
	// Sweep releases up to limit pending holds whose expiresAt is at or before now.
	Sweep(ctx context.Context, now time.Time, limit int) (released int, err error)
}

// Availability reports, per day, whether need fits on top of used.
func Availability(used map[calendar.Date]map[string]int, limits map[string]int, need Need, days []calendar.Date) map[calendar.Date]bool {
	out := make(map[calendar.Date]bool, len(days))
	for _, d := range days {
		ok := true
		for _, t := range Types {
			if q := need[t]; q > 0 && used[d][t]+q > limits[t] {
				ok = false
				break
			}
		}
		out[d] = ok
	}
	return out
}

// validate rejects requests that cannot be held, so the stores agree on edge cases.
func validate(limits map[string]int, req HoldReq) error {
	if len(req.Days) == 0 {
		return ErrInvalid
	}
	seen := make(map[calendar.Date]bool, len(req.Days))
	for _, d := range req.Days {
		if !d.Valid() || seen[d] {
			return ErrInvalid
		}
		seen[d] = true
	}
	total := 0
	for t, q := range req.Need {
		if _, ok := limits[t]; !ok || q < 0 {
			return ErrInvalid
		}
		total += q
	}
	if total == 0 {
		return ErrInvalid
	}
	return nil
}

// overLimit reports a need that can never fit, however empty the days are.
func overLimit(limits map[string]int, need Need) bool {
	for t, q := range need {
		if q > limits[t] {
			return true
		}
	}
	return false
}

// Leftover lists the days a hold still holds (not freed) that are not in keep: after Reschedule, the days to give
// back with FreeDays. It is empty once the move is settled, so calling FreeDays with it is idempotent.
func Leftover(info Info, keep []calendar.Date) []calendar.Date {
	want := make(map[calendar.Date]bool, len(keep))
	for _, d := range keep {
		want[d] = true
	}
	freed := make(map[calendar.Date]bool, len(info.Freed))
	for _, d := range info.Freed {
		freed[d] = true
	}
	var out []calendar.Date
	seen := map[calendar.Date]bool{}
	for _, d := range info.Days {
		if !want[d] && !freed[d] && !seen[d] {
			seen[d] = true
			out = append(out, d)
		}
	}
	return out
}

// moveDays is the new day list of a rescheduled hold: the old list plus the new days not in it, and the freed list
// without the days that are held again. extra is the new days that need capacity now.
func moveDays(days, freed, newDays []calendar.Date) (all, stillFreed, extra []calendar.Date) {
	have := make(map[calendar.Date]bool, len(days))
	for _, d := range days {
		have[d] = true
	}
	isFreed := make(map[calendar.Date]bool, len(freed))
	for _, d := range freed {
		isFreed[d] = true
	}
	all = append(all, days...)
	seen := map[calendar.Date]bool{}
	for _, d := range newDays {
		if seen[d] {
			continue
		}
		seen[d] = true
		if !have[d] {
			all = append(all, d)
			extra = append(extra, d)
		} else if isFreed[d] {
			extra = append(extra, d)
		}
	}
	for _, d := range freed {
		if !seen[d] {
			stillFreed = append(stillFreed, d)
		}
	}
	return all, stillFreed, extra
}
