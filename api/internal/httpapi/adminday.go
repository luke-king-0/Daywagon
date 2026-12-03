package httpapi

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"time"

	"github.com/luke-king-0/Daywagon/api/internal/balance"
	"github.com/luke-king-0/Daywagon/api/internal/bookings"
	"github.com/luke-king-0/Daywagon/api/internal/calendar"
	"github.com/luke-king-0/Daywagon/api/internal/config"
	"github.com/luke-king-0/Daywagon/api/internal/pricing"
	"github.com/luke-king-0/Daywagon/api/internal/stock"
)

const (
	defaultUpcomingDays = 14
	maxUpcomingDays     = 60
	// dayTimeout bounds a day view: one Query plus a GetItem per booking, and days are small.
	dayTimeout = 10 * time.Second
)

// kindOrder breaks a tie between stops that share a window start.
var kindOrder = map[string]int{
	bookings.KindDropoff: 0, bookings.KindHandoffPickup: 1, bookings.KindPickup: 2, bookings.KindHandoffReturn: 3, bookings.KindSelfReturn: 4,
}

type addressJSON struct {
	Label string  `json:"label"`
	Lat   float64 `json:"lat"`
	Lng   float64 `json:"lng"`
}

func addressOf(a bookings.Address) *addressJSON {
	return &addressJSON{Label: a.Label, Lat: a.Lat, Lng: a.Lng}
}

// itemCountsJSON is a count of each rentable item. Under the JSON key "packs" it counts items, kit included; under
// "addOns" (manage.go) it counts add-on packs only. pricing.AddOns holds the same three numbers. A party booking's counts are bookings.Counts keyed by item.
type itemCountsJSON struct {
	BigTotes   int `json:"bigTotes"`
	SmallTotes int `json:"smallTotes"`
	Dollies    int `json:"dollies"`
}

func packsOf(b bookings.Booking) itemCountsJSON {
	n := stock.NeedFor(stock.DefaultConfig(), pricing.DefaultConfig(), b.AddOns)
	return itemCountsJSON{BigTotes: n[stock.BigTotes], SmallTotes: n[stock.SmallTotes], Dollies: n[stock.Dollies]}
}

type stopJSON struct {
	StartMinute   int            `json:"startMinute"`
	EndMinute     int            `json:"endMinute,omitempty"`
	Revision      int            `json:"revision"`
	BookingID     string         `json:"bookingId"`
	Kind          string         `json:"kind"`
	WindowID      string         `json:"windowId"`
	WindowLabel   string         `json:"windowLabel"`
	Status        string         `json:"status"`
	CustomerName  string         `json:"customerName"`
	CustomerPhone string         `json:"customerPhone"`
	Address       *addressJSON   `json:"address,omitempty"`
	Packs         itemCountsJSON `json:"packs"`
	// Product is "party" for a party rental and absent for a tote rental. Items counts a party's chairs, tables6 and
	// coolers; its Packs are zero, as a party has no tote kit. CountsOut carries the actual delivered counts once
	// recorded, so collection quick actions start from what went out rather than what was ordered.
	Product       string           `json:"product,omitempty"`
	Items         map[string]int   `json:"items,omitempty"`
	CountsOut     *bookings.Counts `json:"countsOut,omitempty"`
	ShortDelivery bool             `json:"shortDelivery,omitempty"`
	HandoffLabel  string           `json:"handoffLabel,omitempty"`
	// BalanceStatus is the balance state of a booking that went out or is confirmed (due, charging, paid, failed or
	// action_required), so the owner sees a card that needs chasing. Empty when there is no balance to track.
	BalanceStatus string `json:"balanceStatus,omitempty"`
}

// windowsFor is the window list a stop of this kind draws from: handoff appointments for a self-pickup or timed
// party return, else the delivery windows.
func windowsFor(cal calendar.Config, kind string) []calendar.Window {
	return cal.DropoffWindows(kind == bookings.KindHandoffPickup || kind == bookings.KindHandoffReturn)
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
func scheduleReadFailed(ctx context.Context, w http.ResponseWriter, msg string, err error) {
	logErrorKind(ctx, msg, err)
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
		cal := calendarFor(cfg)
		stops, err := dayStops(ctx, cal, store, date)
		if err != nil {
			scheduleReadFailed(ctx, w, "admin day read failed", err)
			return
		}
		type dayWindowJSON struct {
			ID    string `json:"id"`
			Label string `json:"label"`
		}
		ws := cal.WindowsOn(date)
		windows := make([]dayWindowJSON, 0, len(ws))
		for _, win := range ws {
			windows = append(windows, dayWindowJSON{ID: win.ID, Label: win.Label})
		}
		writeJSON(w, http.StatusOK, map[string]any{"date": date, "stops": stops, "windows": windows})
	}
}

// adminWeek reads exactly seven business dates, sharing the booking reads across stops.
func adminWeek(cfg config.Config, store bookings.Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if store == nil {
			storeUnavailable(w, "booking_unavailable")
			return
		}
		start, ok := parseDay(w, r.URL.Query().Get("from"))
		if !ok {
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), dayTimeout)
		defer cancel()
		items, err := store.Schedule(ctx, start, start.AddDays(6))
		if err != nil {
			scheduleReadFailed(ctx, w, "admin week read failed", err)
			return
		}
		byDate := map[calendar.Date][]bookings.ScheduleItem{}
		for _, item := range items {
			byDate[item.Date] = append(byDate[item.Date], item)
		}
		type weekDay struct {
			Date  calendar.Date `json:"date"`
			Stops []stopJSON    `json:"stops"`
		}
		days := make([]weekDay, 7)
		cache := map[string]bookings.Booking{}
		cal := calendarFor(cfg)
		for i := range days {
			date := start.AddDays(i)
			stops, err := scheduleStops(ctx, cal, store, byDate[date], cache)
			if err != nil {
				scheduleReadFailed(ctx, w, "admin week read failed", err)
				return
			}
			days[i] = weekDay{Date: date, Stops: stops}
		}
		writeJSON(w, http.StatusOK, days)
	}
}

// dayStops lists one day's stops, by window start then kind.
func dayStops(ctx context.Context, cal calendar.Config, store bookings.Store, date calendar.Date) ([]stopJSON, error) {
	items, err := store.Schedule(ctx, date, date)
	if err != nil {
		return nil, err
	}
	return scheduleStops(ctx, cal, store, items, map[string]bookings.Booking{})
}

func scheduleStops(ctx context.Context, cal calendar.Config, store bookings.Store, items []bookings.ScheduleItem, cache map[string]bookings.Booking) ([]stopJSON, error) {
	type keyed struct {
		start int
		stop  stopJSON
	}
	var rows []keyed
	for _, it := range items {
		b, seen := cache[it.BookingID]
		if !seen {
			var err error
			b, err = store.Get(ctx, it.BookingID)
			if errors.Is(err, bookings.ErrNotFound) {
				RequestLogger(ctx).WarnContext(ctx, "schedule item without booking", "event", "schedule.orphan", "kind", "schedule_orphan")
				continue
			}
			if err != nil {
				return nil, err
			}
			cache[it.BookingID] = b
		}
		if !slices.ContainsFunc(bookings.ScheduleItems(b), func(current bookings.ScheduleItem) bool {
			return current.PK() == it.PK() && current.SK() == it.SK() && current.WindowID == it.WindowID
		}) {
			continue
		}
		ws := windowsFor(cal, it.Kind)
		if calendar.IsReturnWindow(it.WindowID) {
			ws = []calendar.Window{calendar.ReturnWindow(it.Date)}
		}
		st := stopJSON{
			BookingID: it.BookingID, Revision: b.Revision, Kind: it.Kind, WindowID: it.WindowID, WindowLabel: windowLabel(ws, it.WindowID),
			StartMinute: 24 * 60, Status: b.Status, CustomerName: b.Contact.Name, CustomerPhone: b.Contact.Phone, Packs: packsView(b),
		}
		if window, ok := calendar.LookupWindow(it.WindowID, ws, calendar.LegacyWindows); ok {
			st.StartMinute, st.EndMinute = window.StartMinute, window.EndMinute
		}
		if isParty(b) {
			st.Product, st.Items = productParty, partyItemsOf(b)
		}
		if b.CountsOut != nil {
			out := b.CountsOut.Clone()
			st.CountsOut = &out
		}
		st.ShortDelivery = b.IsShortDelivery()
		if bookings.BalanceChargeable(b.Status) {
			if bs := bookings.EffectiveBalanceStatus(b); bs != bookings.BalanceNone {
				st.BalanceStatus = bs
			}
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
		case bookings.KindHandoffPickup, bookings.KindHandoffReturn:
			if b.Handoff != nil {
				st.HandoffLabel = b.Handoff.Label
			}
		}
		rows = append(rows, keyed{start: st.StartMinute, stop: st})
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
			scheduleReadFailed(ctx, w, "admin upcoming schedule read failed", err)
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
			case bookings.KindSelfReturn, bookings.KindHandoffReturn:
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
	CancelFreeHours    int              `json:"cancelFreeHours"`
	Revision           int              `json:"revision"`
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
	Packs              itemCountsJSON   `json:"packs"`
	Product            string           `json:"product,omitempty"`
	Items              map[string]int   `json:"items,omitempty"`
	Quote              quoteJSON        `json:"quote"`
	DepositCents       int64            `json:"depositCents"`
	DueLaterCents      int64            `json:"dueLaterCents"`
	CardSaved          bool             `json:"cardSaved"`
	// HasSavedCard is true when a reusable customer and payment method are stored (payment or setup mode),
	// or when setup-mode checkout marked CardSaved.
	HasSavedCard bool `json:"hasSavedCard"`
	// HasSession is whether a Checkout session exists. The session id itself is never returned.
	HasSession bool   `json:"hasSession"`
	CreatedAt  string `json:"createdAt"`
	// CountsOut, CountsReturned, MissingItems and ShortDelivery track what went out and what came back.
	CountsOut      *bookings.Counts        `json:"countsOut,omitempty"`
	CountsReturned *bookings.Counts        `json:"countsReturned,omitempty"`
	MissingItems   bool                    `json:"missingItems"`
	ShortDelivery  bool                    `json:"shortDelivery,omitempty"`
	History        []bookings.HistoryEntry `json:"history"`
	// Payment state. Stripe ids are never returned directly; duplicate-payment history entries include the PaymentIntent
	// id in details.reason. Otherwise only paid/refunded flags and the awaiting-payment pay link are returned.
	DepositPaid   bool   `json:"depositPaid"`
	DepositPaidAt string `json:"depositPaidAt,omitempty"`
	PayLink       string `json:"payLink,omitempty"`
	Refunded      bool   `json:"refunded"`
	RefundedAt    string `json:"refundedAt,omitempty"`
	RefundFailed  bool   `json:"refundFailed"`
	RefundPending bool   `json:"refundPending,omitempty"`
	// ManagePath is the customer's manage link (/?manage=<token>), for the owner to copy or text. Always returned
	// once the booking has one; the public status only shows it for a short while.
	ManagePath string `json:"managePath,omitempty"`
	// Balance is the balance state and the owner's extra charges. Stripe ids are not returned.
	Balance balanceJSON `json:"balance"`
	Extras  []extraJSON `json:"extras"`
}

type balanceJSON struct {
	Cents  int64  `json:"cents"`
	Status string `json:"status"`
	// Attempts is the claimed charge attempts, MaxAttempts the automatic cap. ErrorKind is the kind of the last
	// failure (card_declined, authentication_required and so on), never a Stripe message.
	Attempts     int    `json:"attempts"`
	MaxAttempts  int    `json:"maxAttempts"`
	ErrorKind    string `json:"errorKind,omitempty"`
	PaidAt       string `json:"paidAt,omitempty"`
	Refunded     bool   `json:"refunded"`
	RefundStatus string `json:"refundStatus,omitempty"`
	// CanCharge is true when "Charge balance now" would make an attempt. CanSettle is true when a short party
	// delivery's paused original balance can be marked settled after adjustment or waiver.
	CanCharge bool `json:"canCharge"`
	CanSettle bool `json:"canSettle,omitempty"`
}

type extraJSON struct {
	ID          string `json:"id"`
	Kind        string `json:"kind"`
	AmountCents int64  `json:"amountCents"`
	Status      string `json:"status"`
	ErrorKind   string `json:"errorKind,omitempty"`
	Note        string `json:"note,omitempty"`
	CreatedAt   string `json:"createdAt"`
}

// balanceView is the admin's view of a booking's balance.
func balanceView(b bookings.Booking) balanceJSON {
	status := bookings.EffectiveBalanceStatus(b)
	cents := bookings.BalanceCents(b.Quote)
	if status == bookings.BalanceNone {
		cents = 0
	}
	out := balanceJSON{
		Cents: cents, Status: status, Attempts: b.BalanceAttempts,
		MaxAttempts: balance.MaxAttempts, RefundStatus: b.BalanceRefundStatus, ErrorKind: b.BalanceErrorKind, PaidAt: b.BalancePaidAt, Refunded: b.BalanceRefundID != "",
	}
	switch out.Status {
	case bookings.BalanceDue, bookings.BalanceFailed, bookings.BalanceActionRequired, bookings.BalanceCharging:
		out.CanCharge = !b.BalanceBlocked()
		out.CanSettle = b.IsShortDelivery() && bookings.BalanceChargeable(b.Status)
	}
	return out
}

func extrasView(b bookings.Booking) []extraJSON {
	out := make([]extraJSON, 0, len(b.Extras))
	for _, e := range b.Extras {
		out = append(out, extraJSON{ID: e.ID, Kind: e.Kind, AmountCents: e.AmountCents, Status: e.Status, ErrorKind: e.ErrorKind, Note: e.Note, CreatedAt: e.CreatedAt})
	}
	return out
}

// adminBooking returns one booking in full, for the owner.
func adminBooking(cfg config.Config, store bookings.Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), dayTimeout)
		defer cancel()
		b, ok := bookingForAction(ctx, w, r, store)
		if !ok {
			return
		}
		cal := calendarFor(cfg)
		q := b.Quote
		out := bookingDetailJSON{
			CancelFreeHours: cancelPolicyFor(b).FullRefundHours,
			ID:              b.ID, Status: b.Status, Revision: b.Revision, Mode: b.Mode, Plan: b.Trip.Plan,
			DropoffDate: b.Trip.DropoffDate.String(), DropoffWindow: b.Trip.DropoffWindow,
			DropoffWindowLabel: windowLabel(cal.DropoffWindows(b.SelfPickup), b.Trip.DropoffWindow),
			PickupDate:         b.Trip.PickupDate.String(), PickupWindow: b.Trip.PickupWindow,
			PickupWindowLabel: pickupWindowLabel(cal, b),
			Contact:           contactAdminJSON{Name: b.Contact.Name, Phone: b.Contact.Phone, Email: b.Contact.Email},
			Notes:             b.Contact.Notes, SelfPickup: b.SelfPickup, SelfReturn: b.SelfReturn, Packs: packsView(b),
			Quote: quoteJSON{
				Lines: q.Lines, SubtotalCents: q.SubtotalCents, TaxCents: q.TaxCents, TotalCents: q.TotalCents,
				DepositCents: q.DepositCents, DueLaterCents: q.DueLaterCents, NeedsReview: q.NeedsReview, PricingVersion: q.PricingVersion,
			},
			DepositCents: q.DepositCents, DueLaterCents: q.DueLaterCents, CardSaved: b.CardSaved,
			HasSavedCard: b.CardSaved || (b.StripeCustomerID != "" && b.PaymentMethodID != ""),
			HasSession:   b.SessionID != "", CreatedAt: b.CreatedAt,
		}
		out.CountsOut, out.CountsReturned, out.MissingItems, out.ShortDelivery = b.CountsOut, b.CountsReturned, b.MissingItems, b.IsShortDelivery()
		if isParty(b) {
			out.Product, out.Items = productParty, partyItemsOf(b)
		}
		out.DepositPaid, out.DepositPaidAt = b.DepositPaymentIntentID != "", b.DepositPaidAt
		out.Refunded, out.RefundFailed = confirmedDepositRefund(b) != nil, b.DepositRefundFailed
		if out.Refunded {
			out.RefundedAt = b.DepositRefundedAt
		}
		_, pending := depositRefundRequest(b)
		out.RefundPending = pending && b.DepositRefundID == ""
		if b.Status == bookings.StatusAwaitingPayment {
			out.PayLink = b.CheckoutURL
		}
		out.ManagePath = bookingManagePath(ctx, store, b.ID)
		out.Balance, out.Extras = balanceView(b), extrasView(b)
		out.History = append([]bookings.HistoryEntry{}, b.History...)
		for i, h := range out.History {
			if (h.Action == "refunded" || h.Action == "refunded_late") && !h.Details.RefundConfirmed {
				out.History[i].Action = "refund_pending"
				out.History[i].Details.Refunded = nil
			}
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
