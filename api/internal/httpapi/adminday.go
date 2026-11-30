package httpapi

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"sort"
	"strconv"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/luke-king-0/ReadyBorrow/api/internal/bookings"
	"github.com/luke-king-0/ReadyBorrow/api/internal/calendar"
	"github.com/luke-king-0/ReadyBorrow/api/internal/config"
	"github.com/luke-king-0/ReadyBorrow/api/internal/pricing"
	"github.com/luke-king-0/ReadyBorrow/api/internal/stock"
)

const (
	defaultUpcomingDays = 14
	maxUpcomingDays     = 60
	// dayTimeout bounds a day view: one Query plus a GetItem per booking, and days are small.
	dayTimeout = 10 * time.Second
)

// kindOrder breaks a tie between stops that share a window start.
var kindOrder = map[string]int{
	bookings.KindDropoff: 0, bookings.KindHandoffPickup: 1, bookings.KindPickup: 2, bookings.KindSelfReturn: 3,
}

type addressJSON struct {
	Label string  `json:"label"`
	Lat   float64 `json:"lat"`
	Lng   float64 `json:"lng"`
}

func addressOf(a bookings.Address) *addressJSON {
	return &addressJSON{Label: a.Label, Lat: a.Lat, Lng: a.Lng}
}

type packsJSON struct {
	BigTotes   int `json:"bigTotes"`
	SmallTotes int `json:"smallTotes"`
	Dollies    int `json:"dollies"`
}

func packsOf(b bookings.Booking) packsJSON {
	n := stock.NeedFor(stock.DefaultConfig(), pricing.DefaultConfig(), b.AddOns)
	return packsJSON{BigTotes: n[stock.BigTotes], SmallTotes: n[stock.SmallTotes], Dollies: n[stock.Dollies]}
}

type stopJSON struct {
	BookingID     string       `json:"bookingId"`
	Kind          string       `json:"kind"`
	WindowID      string       `json:"windowId"`
	WindowLabel   string       `json:"windowLabel"`
	Status        string       `json:"status"`
	CustomerName  string       `json:"customerName"`
	CustomerPhone string       `json:"customerPhone"`
	Address       *addressJSON `json:"address,omitempty"`
	Packs         packsJSON    `json:"packs"`
	HandoffLabel  string       `json:"handoffLabel,omitempty"`
}

// windowsFor is the window list a stop of this kind draws from: handoff appointments for a self-pickup, else the
// delivery windows.
func windowsFor(cal calendar.Config, kind string) []calendar.Window {
	return cal.DropoffWindows(kind == bookings.KindHandoffPickup)
}

func windowStart(ws []calendar.Window, id string) int {
	for _, w := range ws {
		if w.ID == id {
			return w.StartMinute
		}
	}
	return 24 * 60 // an unknown window goes last
}

// parseDay reads a yyyy-mm-dd query value, answering 400 invalid_date itself.
func parseDay(w http.ResponseWriter, raw string) (calendar.Date, bool) {
	d, err := calendar.ParseDate(raw)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_date"})
		return "", false
	}
	return d, true
}

// scheduleReadFailed answers a store failure with the kind logged only.
func scheduleReadFailed(w http.ResponseWriter, msg string, err error) {
	logErrorKind(msg, err)
	storeUnavailable(w, "booking_unavailable")
}

// adminDay lists one day's stops, by window start then kind. It reads the booking behind each schedule item with
// GetItem (BatchGetItem is not granted). The schedule item says where a stop is; the booking is the source of truth
// for status and contact. Behind the session, so it carries personal data.
func adminDay(cfg config.Config, store bookings.Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if store == nil {
			storeUnavailable(w, "booking_unavailable")
			return
		}
		date, ok := parseDay(w, r.URL.Query().Get("date"))
		if !ok {
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), dayTimeout)
		defer cancel()
		stops, err := dayStops(ctx, calendarFor(cfg), store, date)
		if err != nil {
			scheduleReadFailed(w, "admin day read failed", err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"date": date, "stops": stops})
	}
}

// dayStops lists one day's stops, by window start then kind.
func dayStops(ctx context.Context, cal calendar.Config, store bookings.Store, date calendar.Date) ([]stopJSON, error) {
	items, err := store.Schedule(ctx, date, date)
	if err != nil {
		return nil, err
	}
	type keyed struct {
		start int
		stop  stopJSON
	}
	cache := map[string]bookings.Booking{}
	var rows []keyed
	for _, it := range items {
		b, seen := cache[it.BookingID]
		if !seen {
			b, err = store.Get(ctx, it.BookingID)
			if errors.Is(err, bookings.ErrNotFound) {
				slog.WarnContext(ctx, "schedule item without booking", "kind", "schedule_orphan")
				continue
			}
			if err != nil {
				return nil, err
			}
			cache[it.BookingID] = b
		}
		ws := windowsFor(cal, it.Kind)
		st := stopJSON{
			BookingID: it.BookingID, Kind: it.Kind, WindowID: it.WindowID, WindowLabel: windowLabel(ws, it.WindowID),
			Status: b.Status, CustomerName: b.Contact.Name, CustomerPhone: b.Contact.Phone, Packs: packsOf(b),
		}
		switch it.Kind {
		case bookings.KindDropoff:
			if !b.SelfPickup {
				st.Address = addressOf(b.Dropoff)
			}
		case bookings.KindPickup:
			if b.Pickup != nil {
				st.Address = addressOf(*b.Pickup)
			}
		case bookings.KindHandoffPickup:
			if b.Handoff != nil {
				st.HandoffLabel = b.Handoff.Label
			}
		}
		rows = append(rows, keyed{start: windowStart(ws, it.WindowID), stop: st})
	}
	sort.Slice(rows, func(i, j int) bool {
		a, b := rows[i], rows[j]
		if a.start != b.start {
			return a.start < b.start
		}
		if ka, kb := kindOrder[a.stop.Kind], kindOrder[b.stop.Kind]; ka != kb {
			return ka < kb
		}
		return a.stop.BookingID < b.stop.BookingID
	})
	stops := make([]stopJSON, len(rows))
	for i, row := range rows {
		stops[i] = row.stop
	}
	return stops, nil
}

type countsJSON struct {
	Dropoff       int `json:"dropoff"`
	HandoffPickup int `json:"handoffPickup"`
	Pickup        int `json:"pickup"`
	SelfReturn    int `json:"selfReturn"`
	Total         int `json:"total"`
	// NeedsAttention is the stops whose booking is in needs_attention, a subset of Total.
	NeedsAttention int `json:"needsAttention"`
}

type dayCountsJSON struct {
	Date string `json:"date"`
	countsJSON
}

// adminUpcoming counts stops by kind for each of the next N days from a date, from the schedule item attributes
// alone (no booking reads).
func adminUpcoming(cfg config.Config, store bookings.Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if store == nil {
			storeUnavailable(w, "booking_unavailable")
			return
		}
		q := r.URL.Query()
		from := calendarFor(cfg).Today(time.Now())
		if raw := q.Get("from"); raw != "" {
			var ok bool
			if from, ok = parseDay(w, raw); !ok {
				return
			}
		}
		days := defaultUpcomingDays
		if raw := q.Get("days"); raw != "" {
			n, err := strconv.Atoi(raw)
			if err != nil || n < 1 || n > maxUpcomingDays {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_range"})
				return
			}
			days = n
		}
		to := from.AddDays(days - 1)
		ctx, cancel := context.WithTimeout(r.Context(), dayTimeout)
		defer cancel()
		items, err := store.Schedule(ctx, from, to)
		if err != nil {
			scheduleReadFailed(w, "admin upcoming schedule read failed", err)
			return
		}
		out := make([]dayCountsJSON, days)
		index := make(map[calendar.Date]int, days)
		for i := range out {
			d := from.AddDays(i)
			out[i].Date = d.String()
			index[d] = i
		}
		for _, it := range items {
			i, ok := index[it.Date]
			if !ok {
				continue
			}
			c := &out[i].countsJSON
			switch it.Kind {
			case bookings.KindDropoff:
				c.Dropoff++
			case bookings.KindHandoffPickup:
				c.HandoffPickup++
			case bookings.KindPickup:
				c.Pickup++
			case bookings.KindSelfReturn:
				c.SelfReturn++
			default:
				continue
			}
			c.Total++
			if it.Status == bookings.StatusNeedsAttention {
				c.NeedsAttention++
			}
		}
		writeJSON(w, http.StatusOK, map[string]any{"from": from, "to": to, "days": out})
	}
}

type quoteJSON struct {
	Lines          []pricing.Line `json:"lines"`
	SubtotalCents  int64          `json:"subtotalCents"`
	TaxCents       int64          `json:"taxCents"`
	TotalCents     int64          `json:"totalCents"`
	DepositCents   int64          `json:"depositCents"`
	DueLaterCents  int64          `json:"dueLaterCents"`
	NeedsReview    bool           `json:"needsReview"`
	PricingVersion string         `json:"pricingVersion"`
}

type contactAdminJSON struct {
	Name  string `json:"name"`
	Phone string `json:"phone"`
	Email string `json:"email"`
}

type handoffJSON struct {
	Label        string `json:"label"`
	Address      string `json:"address"`
	Instructions string `json:"instructions"`
}

type bookingDetailJSON struct {
	ID                 string           `json:"id"`
	Status             string           `json:"status"`
	Mode               string           `json:"mode"`
	Plan               string           `json:"plan"`
	DropoffDate        string           `json:"dropoffDate"`
	DropoffWindow      string           `json:"dropoffWindow"`
	DropoffWindowLabel string           `json:"dropoffWindowLabel"`
	PickupDate         string           `json:"pickupDate"`
	PickupWindow       string           `json:"pickupWindow"`
	PickupWindowLabel  string           `json:"pickupWindowLabel"`
	Contact            contactAdminJSON `json:"contact"`
	Notes              string           `json:"notes"`
	Dropoff            *addressJSON     `json:"dropoff,omitempty"`
	Pickup             *addressJSON     `json:"pickup,omitempty"`
	SelfPickup         bool             `json:"selfPickup"`
	SelfReturn         bool             `json:"selfReturn"`
	Handoff            *handoffJSON     `json:"handoff,omitempty"`
	Packs              packsJSON        `json:"packs"`
	Quote              quoteJSON        `json:"quote"`
	DepositCents       int64            `json:"depositCents"`
	DueLaterCents      int64            `json:"dueLaterCents"`
	CardSaved          bool             `json:"cardSaved"`
	// HasSession is whether a Checkout session exists. The session id itself is never returned.
	HasSession bool   `json:"hasSession"`
	CreatedAt  string `json:"createdAt"`
	// CountsOut, CountsReturned and MissingItems are set once the kit is collected.
	CountsOut      *packsJSON    `json:"countsOut,omitempty"`
	CountsReturned *packsJSON    `json:"countsReturned,omitempty"`
	MissingItems   bool          `json:"missingItems"`
	History        []historyJSON `json:"history"`
	// Payment state. Stripe ids are never returned: only whether a deposit was paid and refunded, and the pay link
	// of a booking that is awaiting payment.
	DepositPaid   bool   `json:"depositPaid"`
	DepositPaidAt string `json:"depositPaidAt,omitempty"`
	PayLink       string `json:"payLink,omitempty"`
	Refunded      bool   `json:"refunded"`
	RefundedAt    string `json:"refundedAt,omitempty"`
	RefundFailed  bool   `json:"refundFailed"`
}

type historyJSON struct {
	Action  string                  `json:"action"`
	At      string                  `json:"at"`
	Details bookings.HistoryDetails `json:"details"`
}

func packsFrom(c *bookings.Counts) *packsJSON {
	if c == nil {
		return nil
	}
	return &packsJSON{BigTotes: c.BigTotes, SmallTotes: c.SmallTotes, Dollies: c.Dollies}
}

// adminBooking returns one booking in full, for the owner.
func adminBooking(cfg config.Config, store bookings.Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id := chi.URLParam(r, "id")
		if !bookings.ValidID(id) {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_booking"})
			return
		}
		if store == nil {
			storeUnavailable(w, "booking_unavailable")
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), dayTimeout)
		defer cancel()
		b, err := store.Get(ctx, id)
		if errors.Is(err, bookings.ErrNotFound) {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "not_found"})
			return
		}
		if err != nil {
			scheduleReadFailed(w, "admin booking read failed", err)
			return
		}
		cal := calendarFor(cfg)
		q := b.Quote
		out := bookingDetailJSON{
			ID: id, Status: b.Status, Mode: b.Mode, Plan: b.Trip.Plan,
			DropoffDate: b.Trip.DropoffDate.String(), DropoffWindow: b.Trip.DropoffWindow,
			DropoffWindowLabel: windowLabel(cal.DropoffWindows(b.SelfPickup), b.Trip.DropoffWindow),
			PickupDate:         b.Trip.PickupDate.String(), PickupWindow: b.Trip.PickupWindow,
			PickupWindowLabel: windowLabel(cal.Windows, b.Trip.PickupWindow),
			Contact:           contactAdminJSON{Name: b.Contact.Name, Phone: b.Contact.Phone, Email: b.Contact.Email},
			Notes:             b.Contact.Notes, SelfPickup: b.SelfPickup, SelfReturn: b.SelfReturn, Packs: packsOf(b),
			Quote: quoteJSON{
				Lines: q.Lines, SubtotalCents: q.SubtotalCents, TaxCents: q.TaxCents, TotalCents: q.TotalCents,
				DepositCents: q.DepositCents, DueLaterCents: q.DueLaterCents, NeedsReview: q.NeedsReview, PricingVersion: q.PricingVersion,
			},
			DepositCents: q.DepositCents, DueLaterCents: q.DueLaterCents, CardSaved: b.CardSaved,
			HasSession: b.SessionID != "", CreatedAt: b.CreatedAt,
		}
		out.CountsOut, out.CountsReturned, out.MissingItems = packsFrom(b.CountsOut), packsFrom(b.CountsReturned), b.MissingItems
		out.DepositPaid, out.DepositPaidAt = b.DepositPaymentIntentID != "", b.DepositPaidAt
		out.Refunded, out.RefundedAt, out.RefundFailed = b.RefundID != "", b.RefundedAt, b.RefundFailed
		if b.Status == bookings.StatusAwaitingPayment {
			out.PayLink = b.CheckoutURL
		}
		out.History = make([]historyJSON, len(b.History))
		for i, h := range b.History {
			out.History[i] = historyJSON{Action: h.Action, At: h.At, Details: h.Details}
		}
		if out.Quote.Lines == nil {
			out.Quote.Lines = []pricing.Line{}
		}
		if !b.SelfPickup {
			out.Dropoff = addressOf(b.Dropoff)
		}
		if b.Pickup != nil {
			out.Pickup = addressOf(*b.Pickup)
		}
		if b.Handoff != nil {
			out.Handoff = &handoffJSON{Label: b.Handoff.Label, Address: b.Handoff.Address, Instructions: b.Handoff.Instructions}
		}
		writeJSON(w, http.StatusOK, out)
	}
}
