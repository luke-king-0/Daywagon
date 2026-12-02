// Package stock reserves inventory over half-open local date-time ranges.
package stock

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"

	"github.com/luke-king-0/Daywagon/api/internal/calendar"
	"github.com/luke-king-0/Daywagon/api/internal/pricing"
)

// Stock types. They match the demand package's attribute names.
const (
	BigTotes   = "bigTotes"
	SmallTotes = "smallTotes"
	Dollies    = "dollies"
	Chairs     = pricing.Chairs
	Tables6    = pricing.Tables6
	Coolers    = pricing.Coolers
)

// Types lists every stock type in a fixed order.
var Types = append([]string{BigTotes, SmallTotes, Dollies}, pricing.PartySKUs()...)

// Errors; callers map them to API error codes.
var (
	ErrSoldOut     = errors.New("sold out")
	ErrWindowFull  = errors.New("window is full")
	ErrDateBlocked = errors.New("service date or window is blocked")
	// ErrLegacyUnavailable means a pre-cutover checkout lost capacity and its hold cannot confirm.
	ErrLegacyUnavailable = errors.New("legacy checkout has no window capacity")
	ErrNotPending        = errors.New("hold is not pending")
	ErrNotConfirmed      = errors.New("hold is not confirmed")
	ErrInvalid           = errors.New("invalid hold request")
	ErrNotFound          = errors.New("hold not found")
	// ErrConflict means concurrent transactions kept cancelling this one past the retry limit. Nothing was written.
	ErrConflict = errors.New("too much contention")
)

// Hold statuses.
const (
	StatusPending   = "pending"
	StatusConfirmed = "confirmed"
	StatusReleased  = "released"
)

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
	limits := map[string]int{BigTotes: 30, SmallTotes: 10, Dollies: 2}
	for sku, item := range pricing.DefaultConfig().Party.Items {
		limits[sku] = item.Max
	}
	return Config{
		Limits: limits,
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
//   - Trip.PickupDate and PickupWindow: the owner's collection appointment, or a return-by date and unused window placeholder for self-return.
//   - bookings.KindPickup: the owner collecting the kit from the customer (a Collection stop).
//   - bookings.SelfPickup (and Trip.SelfPickup): the customer collects the kit themselves at the handoff spot. Then
//     DropoffDate and DropoffWindow are the handoff appointment instead of a delivery.
//   - bookings.KindHandoffPickup: the schedule stop for that handoff appointment.
type Trip struct {
	PartyDate     calendar.Date
	DropoffDate   calendar.Date
	DropoffWindow string
	PickupDate    calendar.Date
	PickupWindow  string
	Plan          string
	// SelfPickup means DropoffWindow is a handoff appointment and the customer collects the kit. Holds made
	// before the field existed read as false.
	SelfPickup bool
	// SelfReturn means the customer returns the kit themselves, so PickupWindow needs no owner trip and claims
	// no crew slot. Holds made before the field existed read as false.
	SelfReturn bool
}

// Info is a stored hold as Get reads it.
type Info struct {
	Status                 string
	ExpiresAt              time.Time
	Days                   []calendar.Date
	Need                   Need
	Trip                   Trip
	Revision               int
	BookingID, OperationID string
	StartsAt, EndsAt       string
	ReservationKeys        map[string]string
	Slots                  map[Slot]int
	HasSlotKeys            bool
	LegacySlotClaim        bool
	LegacyRejected         bool
}

// Store reserves all lines of a hold atomically.
type Store interface {
	Hold(context.Context, HoldReq) (string, error)
	Get(context.Context, string) (Info, error)
	Extend(context.Context, string, time.Time) error
	Confirm(context.Context, string) error
	Release(context.Context, string) error
	ReleaseConfirmed(context.Context, string) error
	ConfirmForBooking(ctx context.Context, id, bookingID string, checkoutTrip ...Trip) error
	ReleaseForBooking(ctx context.Context, id, bookingID string) error
	ReleaseConfirmedForBooking(ctx context.Context, id, bookingID string) error
	ShortenTo(ctx context.Context, id string, lastHeld, lastStop calendar.Date) error
	BuildReschedule(ctx context.Context, holdID, bookingID, operationID string, from, to Trip, days []calendar.Date) ([]types.TransactWriteItem, error)
	Sweep(context.Context, time.Time, int) (int, error)
	Used(context.Context, calendar.Date, calendar.Date) (map[calendar.Date]map[string]int, error)
	Capacity(ctx context.Context, need Need, from, to calendar.Date) (map[calendar.Date]map[string]int, Need, error)
	StopsPerWindow() int
	CapacityForHold(ctx context.Context, need Need, from, to calendar.Date, hold Info) (map[calendar.Date]map[string]int, Need, error)
	WindowUsageForBooking(ctx context.Context, from, to calendar.Date, bookingID string) (map[Slot]int, error)
	WindowUsage(ctx context.Context, from, to calendar.Date) (map[Slot]int, error)
}

// Availability reports, per day, whether need fits on top of used.
func Availability(used map[calendar.Date]map[string]int, limits map[string]int, need Need, days []calendar.Date) map[calendar.Date]bool {
	out := make(map[calendar.Date]bool, len(days))
	for _, d := range days {
		ok := true
		for t := range need {
			if q := need[t]; q > 0 && q > limits[t]-used[d][t] {
				ok = false
				break
			}
		}
		out[d] = ok
	}
	return out
}

const maxLines = 30

// dateRange converts contiguous whole days into a half-open range. Input order is immaterial.
func dateRange(days []calendar.Date) (string, string, error) {
	if len(days) == 0 {
		return "", "", ErrInvalid
	}
	sorted := slices.Clone(days)
	slices.Sort(sorted)
	for i, d := range sorted {
		if !d.Valid() || (i > 0 && sorted[i-1].AddDays(1) != d) {
			return "", "", ErrInvalid
		}
	}
	end := sorted[len(sorted)-1].AddDays(1)
	if !end.Valid() {
		return "", "", ErrInvalid
	}
	return midnight(sorted[0]), midnight(end), nil
}

func midnight(d calendar.Date) string { return string(d) + "T00:00" }

func validate(req HoldReq) error {
	lines := 0
	for sku, n := range req.Need {
		if sku == "" || len(sku) > 2048 || n < 0 {
			return ErrInvalid
		}
		if n > 0 {
			lines++
		}
	}
	if lines == 0 || lines > maxLines || req.ExpiresAt.IsZero() {
		return ErrInvalid
	}
	return nil
}

// SelectionNeed returns the inventory Need for either a party order or a moving-tote order.
func SelectionNeed(cfg Config, pc pricing.Config, in pricing.Input) Need {
	if in.Product == pricing.Party {
		need := Need{}
		for k, n := range in.Items {
			if n > 0 {
				need[k] = n
			}
		}
		return need
	}
	return NeedFor(cfg, pc, in.AddOns)
}
