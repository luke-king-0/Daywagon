package httpapi

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/luke-king-0/Daywagon/api/internal/blocks"
	"github.com/luke-king-0/Daywagon/api/internal/bookings"
	"github.com/luke-king-0/Daywagon/api/internal/calendar"
	"github.com/luke-king-0/Daywagon/api/internal/config"
	"github.com/luke-king-0/Daywagon/api/internal/pricing"
	"github.com/luke-king-0/Daywagon/api/internal/stock"
)

// Expiry rule for the *Lifetime constants here and in bookings.go and adminmoney.go: a Lifetime is how long something
// lives, not a DynamoDB TTL attribute. For holds and Checkout sessions the logical expiry is the RFC3339
// "expiresAt" attribute, and the epoch-seconds "deleteAfter" is only a lazy cleanup deadline (set 30 days out when a
// hold is released). For admin items (enrol, session, ceremony, attempt) "deleteAfter" is both the expiry the reads
// check and the cleanup.
const (
	holdLifetime  = 30 * time.Minute
	sweepTimeout  = time.Second
	sweepBatch    = 25
	maxAvailRange = 62 // days, inclusive
)

// sweepExpired releases expired pending holds before a request reads or writes stock. A failure is logged by kind
// and never fails the request: stale holds only make availability look tighter until the next sweep.
func sweepExpired(ctx context.Context, s stock.Store, now time.Time) {
	ctx, cancel := context.WithTimeout(ctx, sweepTimeout)
	defer cancel()
	n, err := s.Sweep(ctx, now, sweepBatch)
	if err != nil {
		logOperationError(ctx, "stock.hold", "sweep_expired", "hold sweep failed", err)
	}
	if n > 0 {
		RequestLogger(ctx).InfoContext(ctx, "expired holds released", "event", "stock.hold", "operation", "sweep_expired", "outcome", "released", "count", n)
	}
}

// defaultCalendar is the calendar the handlers start from. Tests replace it to supply a confirmed handoff.
var defaultCalendar = calendar.DefaultConfig

// calendarFor applies the pickup feature flag to the configured handoff.
func calendarFor(cfg config.Config) calendar.Config {
	cal := defaultCalendar()
	cal.Handoff.Enabled = cfg.SelfPickupEnabled && !cal.Handoff.HasPlaceholders()
	return cal
}

// WarnSelfPickupPlaceholders logs once when SELF_PICKUP_ENABLED is true but the handoff config still has
// placeholders, so self-pickup stays off. It logs no config values.
func WarnSelfPickupPlaceholders(cfg config.Config) {
	if cfg.SelfPickupEnabled && !calendarFor(cfg).Handoff.Enabled {
		slog.Warn("SELF_PICKUP_ENABLED is true but the handoff config still has placeholders, self-pickup stays off",
			"event", "startup.self_pickup_disabled",
			"kind", "self_pickup_placeholders")
	}
}

func writeSelfPickupUnavailable(w http.ResponseWriter) {
	writeJSON(w, http.StatusBadRequest, map[string]string{"error": "self_pickup_unavailable"})
}

type windowJSON struct {
	EndMinute int    `json:"endMinute"`
	ID        string `json:"id"`
	Label     string `json:"label"`
	Available bool   `json:"available"`
	// Reason explains why Available is false: "full" (crew cap reached) or "blocked" (owner blocked the day/window).
	Reason string `json:"reason,omitempty"`
}

// availabilityDay describes one calendar day. All flags are computed server-side against the same stock, window-slot
// and blocked-date data, so the client can build contiguous drop-off to pickup ranges without another call:
//
//   - Fits: the need fits on this day alone.
//   - PickupFits: the day is not whole-day blocked and the need fits on this day and each cleaning-buffer day after it, so a pickup here is feasible.
//   - Available: a necessary condition for a booking to start (drop off) here. The day has at least one open window
//     (neither blocked nor full), Fits(D) holds, and some day P from D+MinDays up to the longest plan later is an
//     allowed pickup: it has a pickup window, is inside the horizon, is not whole-day blocked, and PickupFits(P).
//   - Blocked: true when the whole day is blocked (or every window on the day is blocked).
//   - Full: true when the day is not blocked and kits fit, or windows exist, but every window on the day is full.
type availabilityDay struct {
	PickupShortages stock.Need   `json:"pickupShortages,omitempty"`
	Shortages       stock.Need   `json:"shortages,omitempty"`
	Date            string       `json:"date"`
	Windows         []windowJSON `json:"windows"`
	// DeliveryWindows is only set with selfPickup=true (and only when the day has some): the normal delivery
	// schedule, which the collection day uses, while Windows then holds the handoff appointment windows. Fits and
	// PickupFits are the same either way, so with this one response the client needs no second plain call.
	ReturnWindows   []windowJSON `json:"returnWindows"`
	DeliveryWindows []windowJSON `json:"deliveryWindows,omitempty"`
	Available       bool         `json:"available"`
	Fits            bool         `json:"fits"`
	PickupFits      bool         `json:"pickupFits"`
	// Blocked is true when the owner blocked the day (or every window on it): no drop-off, handoff or pickup, so
	// Available is false. Fits stays about stock, since a kit may sit through a blocked day.
	Blocked bool `json:"blocked"`
	// Full is true when the day is not blocked and has windows, but no window is open (at least one reached crew capacity).
	Full bool `json:"full,omitempty"`
}

// blockedIndex reads the whole-day and single-window blocks from..to with one Query per month. A nil store has none.
func blockedIndex(ctx context.Context, blk blocks.Store, from, to calendar.Date) (blocks.Index, error) {
	if blk == nil {
		return blocks.NewIndex(nil), nil
	}
	bs, err := blk.List(ctx, from, to)
	if err != nil {
		return blocks.Index{}, err
	}
	return blocks.NewIndex(bs), nil
}

// tripBlocked reports whether either stop of a trip falls on a whole-day block or a single-window block. Moving
// untimed moving return only checks whole-day blocks. Fixed returns also check overlapping staffed-window blocks.
func tripBlocked(ix blocks.Index, drop calendar.Date, dropWin string, pick calendar.Date, pickWin string, selfReturn bool, plan string) bool {
	if ix.WindowBlocked(drop, dropWin) {
		return true
	}
	if !stock.ReturnNeedsWindow(plan, selfReturn) && !calendar.IsReturnWindow(pickWin) {
		return ix.DayBlocked(pick)
	}
	return pickupBlocked(ix, pick, pickWin)
}

func pickupBlocked(ix blocks.Index, date calendar.Date, window string) bool {
	for _, id := range calendar.ReturnBlockWindows(date, window) {
		if ix.WindowBlocked(date, id) {
			return true
		}
	}
	return false
}

// availability reports per-day stock for a pack set. A nil store answers 503.
//
// With selfPickup=true each day's windows are the handoff appointment windows instead of delivery windows; the stock
// and cleaning-buffer rules are the same, and each day also carries deliveryWindows (the normal windows, used for the
// collection day). Without selfPickup the response has no deliveryWindows. It answers 400 self_pickup_unavailable while self-pickup is off.
func availability(cfg config.Config, store stock.Store, blk blocks.Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) { serveAvailability(w, r, cfg, store, blk, nil) }
}

func manageAvailability(cfg config.Config, store stock.Store, blk blocks.Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		b, ok := manageBooking(w, r)
		if ok {
			serveAvailability(w, r, cfg, store, blk, &b)
		}
	}
}

func serveAvailability(w http.ResponseWriter, r *http.Request, cfg config.Config, store stock.Store, blk blocks.Store, booking *bookings.Booking) {
	cal := calendarFor(cfg)
	q := r.URL.Query()
	selfPickup := false
	if raw := q.Get("selfPickup"); raw != "" {
		v, err := strconv.ParseBool(raw)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_self_pickup"})
			return
		}
		selfPickup = v
	}
	if selfPickup && !cal.Handoff.Enabled {
		writeSelfPickupUnavailable(w)
		return
	}
	from, errFrom := calendar.ParseDate(q.Get("from"))
	to, errTo := calendar.ParseDate(q.Get("to"))
	if errFrom != nil || errTo != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_date"})
		return
	}
	if from > to || from.DaysUntil(to)+1 > maxAvailRange {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_range"})
		return
	}
	pcfg := pricing.DefaultConfig()
	product := q.Get("product")
	if product == "" && booking != nil && booking.Product == pricing.Party {
		product = pricing.Party
	}
	var selection pricing.Input
	if product == pricing.Party {
		var items map[string]int
		if q.Get("product") == pricing.Party {
			var ok bool
			items, ok = partyItemsFromQuery(q, pcfg.Party)
			if !ok {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_party_items"})
				return
			}
		} else {
			items = booking.Items
		}
		if q.Get("bigTotes") != "" || q.Get("smallTotes") != "" || q.Get("dollies") != "" {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_party_items"})
			return
		}
		selection = pricing.Input{
			Product:    pricing.Party,
			Items:      items,
			Plan:       pricing.PartyPlan,
			SelfPickup: true,
			SelfReturn: true,
		}
		if err := pricing.ValidateSelection(pcfg, selection); err != nil {
			writeQuoteError(r.Context(), w, err)
			return
		}
	} else {
		if product != "" && product != "moving-kit" {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_party_items"})
			return
		}
		addOns, ok := packsFromQuery(q.Get("bigTotes"), q.Get("smallTotes"), q.Get("dollies"))
		if !ok || pricing.Validate(pcfg, defaultPlan, addOns) != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_add_ons"})
			return
		}
		selection = pricing.Input{Plan: defaultPlan, AddOns: addOns}
	}
	if store == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "availability_unavailable"})
		return
	}

	now := time.Now()
	today := cal.Today(now)
	// Days outside the bookable window are dropped, not rejected, so a client can ask for a fixed span.
	from = max(from, today.AddDays(cal.LeadDays))
	to = min(to, today.AddDays(cal.HorizonDays))
	if from > to {
		writeJSON(w, http.StatusOK, map[string]any{"days": []availabilityDay{}})
		return
	}

	sweepExpired(r.Context(), store, now)

	scfg := stock.DefaultConfig()
	need := stock.SelectionNeed(scfg, pcfg, selection)
	// A drop-off is available when some pickup day up to the longest plan later can take the kit, so stock and
	// blocks are read that far past to, plus the buffer after the last pickup day.
	maxSpan := 0
	for _, n := range cal.PlanMaxDays {
		maxSpan = max(maxSpan, n)
	}
	maxSpan = max(maxSpan, cal.MinDays)
	last := to.AddDays(maxSpan + cal.BufferDays)
	ctx, cancel := context.WithTimeout(r.Context(), lookupTimeout)
	defer cancel()
	var own stock.Info
	var bookingID string
	var err error
	if booking != nil {
		own, err = store.Get(ctx, booking.HoldID)
		if err != nil || own.BookingID != booking.ID || own.Status != stock.StatusConfirmed {
			storeUnavailable(w, "availability_unavailable")
			return
		}
		bookingID = booking.ID
	}
	var used map[calendar.Date]map[string]int
	var owned stock.Need
	if booking == nil {
		used, owned, err = store.Capacity(ctx, need, from, last)
	} else {
		used, owned, err = store.CapacityForHold(ctx, need, from, last, own)
	}
	if err != nil {
		logErrorKind(ctx, "availability read failed", err)
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "availability_unavailable"})
		return
	}
	blocked, err := blockedIndex(ctx, blk, from, to.AddDays(maxSpan))
	if err != nil {
		logErrorKind(ctx, "availability blocks read failed", err)
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "availability_unavailable"})
		return
	}
	slotUsage, err := store.WindowUsageForBooking(ctx, from, to.AddDays(maxSpan), bookingID)
	if err != nil {
		logErrorKind(ctx, "availability slots read failed", err)
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "availability_unavailable"})
		return
	}
	for slot, n := range own.Slots {
		slotUsage[slot] -= n
	}
	capPerWindow := store.StopsPerWindow()
	buildWindows := func(d calendar.Date, list []calendar.Window) []windowJSON {
		out := make([]windowJSON, 0, len(list))
		for _, win := range list {
			window := windowJSON{ID: win.ID, Label: win.Label, EndMinute: win.EndMinute}
			switch {
			case pickupBlocked(blocked, d, win.ID):
				window.Reason = "blocked"
			case stock.WindowFull(slotUsage, stock.Slot{Date: d, WindowID: win.ID}, capPerWindow):
				window.Reason = "full"
			default:
				window.Available = true
			}
			out = append(out, window)
		}
		return out
	}
	hasOpen := func(ws []windowJSON) bool {
		for _, w := range ws {
			if w.Available {
				return true
			}
		}
		return false
	}
	allBlocked := func(ws []windowJSON) bool {
		if len(ws) == 0 {
			return false
		}
		for _, w := range ws {
			if w.Available || w.Reason != "blocked" {
				return false
			}
		}
		return true
	}
	fits := stock.Availability(used, owned, need, calendar.HeldDays(from, last, 0))
	// pickupFits is the day plus its buffer days; days past last are never asked for.
	pickupFits := func(d calendar.Date) bool {
		for i := 0; i <= cal.BufferDays; i++ {
			if !fits[d.AddDays(i)] {
				return false
			}
		}
		return true
	}

	// pickupOK is an allowed pickup day: it has a pickup window, is inside the horizon, is not whole-day blocked,
	// and the kit fits on it and its buffer days.
	horizonEnd := today.AddDays(cal.HorizonDays)
	pickupWindows := cal.WindowsOn
	if product == productParty && selfPickup {
		pickupWindows = func(p calendar.Date) []calendar.Window { return cal.DropoffWindowsOn(p, true) }
	}
	pickupOK := func(p calendar.Date) bool {
		return p <= horizonEnd && !blocked.DayBlocked(p) && len(pickupWindows(p)) > 0 && pickupFits(p)
	}
	canStart := func(d calendar.Date) bool {
		for p := d.AddDays(cal.MinDays); p <= d.AddDays(maxSpan); p = p.AddDays(1) {
			if pickupOK(p) {
				return true
			}
		}
		return false
	}

	days := make([]availabilityDay, 0, from.DaysUntil(to)+1)
	for d := from; d <= to; d = d.AddDays(1) {
		ws := buildWindows(d, cal.DropoffWindowsOn(d, selfPickup))
		var dws []windowJSON
		if selfPickup {
			dws = buildWindows(d, cal.WindowsOn(d))
		}
		dayBlocked := blocked.DayBlocked(d) || allBlocked(ws)
		open := hasOpen(ws)
		dayFull := !dayBlocked && len(ws) > 0 && !open
		shortages := stock.Need{}
		pickupShortages := stock.Need{}
		for sku, quantity := range need {
			left := max(0, owned[sku]-used[d][sku])
			if left < quantity {
				shortages[sku] = left
			}
			for i := 1; i <= cal.BufferDays; i++ {
				left = min(left, max(0, owned[sku]-used[d.AddDays(i)][sku]))
			}
			if left < quantity {
				pickupShortages[sku] = left
			}
		}
		days = append(days, availabilityDay{
			Shortages: shortages, PickupShortages: pickupShortages,
			Date:            d.String(),
			Windows:         ws,
			DeliveryWindows: dws,
			ReturnWindows:   buildWindows(d, []calendar.Window{calendar.ReturnWindow(d)}),
			Available:       open && !dayBlocked && fits[d] && canStart(d),
			Fits:            fits[d],
			PickupFits:      !blocked.DayBlocked(d) && pickupFits(d),
			Blocked:         dayBlocked,
			Full:            dayFull,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"days": days})
}

// packsFromQuery parses add-on pack counts; an empty value is zero and a non-integer is rejected.
func packsFromQuery(big, small, dolly string) (pricing.AddOns, bool) {
	parse := func(s string) (int, bool) {
		if s == "" {
			return 0, true
		}
		n, err := strconv.Atoi(s)
		return n, err == nil
	}
	b, ok1 := parse(big)
	s, ok2 := parse(small)
	d, ok3 := parse(dolly)
	return pricing.AddOns{BigTotePacks: b, SmallTotePacks: s, DollyPacks: d}, ok1 && ok2 && ok3
}

// partyItemsFromQuery parses party SKU counts from query parameters; missing SKUs are omitted and non-integers are rejected.
func partyItemsFromQuery(q url.Values, cfg pricing.PartyConfig) (map[string]int, bool) {
	items := make(map[string]int, len(cfg.Items))
	for sku := range cfg.Items {
		raw := q.Get(sku)
		if raw == "" {
			continue
		}
		n, err := strconv.Atoi(raw)
		if err != nil || n < 0 {
			return nil, false
		}
		if n > 0 {
			items[sku] = n
		}
	}
	return items, true
}

type holdRequest struct {
	Product       string         `json:"product"`
	Items         map[string]int `json:"items"`
	PartyDate     string         `json:"partyDate"`
	DropoffDate   string         `json:"dropoffDate"`
	DropoffWindow string         `json:"dropoffWindow"`
	PickupDate    string         `json:"pickupDate"`
	PickupWindow  string         `json:"pickupWindow"`
	Plan          string         `json:"plan"`
	SelfReturn    bool           `json:"selfReturn"`
	// SelfPickup means the customer collects the kit at the handoff spot; DropoffWindow is then a handoff window.
	SelfPickup bool       `json:"selfPickup"`
	AddOns     addOnsJSON `json:"addOns"`
}

// holds reserves stock for a booking's dates as a pending hold. A nil store answers 503.
func holds(cfg config.Config, store stock.Store, blk blocks.Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var req holdRequest
		if !decodeJSON(w, r, maxBody, &req) {
			return
		}
		if req.Product == pricing.Party && req.Plan == "" {
			req.Plan = pricing.PartyPlan
		}
		if req.Plan == "" {
			req.Plan = defaultPlan
		}

		cal := calendarFor(cfg)
		if req.SelfPickup && !cal.Handoff.Enabled {
			writeSelfPickupUnavailable(w)
			return
		}
		now := time.Now()
		drop, pick := calendar.Date(req.DropoffDate), calendar.Date(req.PickupDate)
		var partyDate calendar.Date
		if req.Product == pricing.Party {
			partyDate = calendar.Date(req.PartyDate)
			if err := calendar.ValidatePartyTrip(cal, now, req.SelfPickup, partyDate, drop, req.DropoffWindow, pick, req.PickupWindow, req.Plan, req.SelfReturn); err != nil {
				writeHoldError(r.Context(), w, err)
				return
			}
		} else {
			if req.PartyDate != "" {
				writeHoldError(r.Context(), w, calendar.ErrInvalidDate)
				return
			}
			if err := calendar.ValidateTrip(cal, now, req.SelfPickup, drop, req.DropoffWindow, pick, req.PickupWindow, req.Plan, req.SelfReturn); err != nil {
				writeHoldError(r.Context(), w, err)
				return
			}
		}
		pcfg := pricing.DefaultConfig()
		addOns := pricing.AddOns{
			BigTotePacks:   req.AddOns.BigTotes,
			SmallTotePacks: req.AddOns.SmallTotes,
			DollyPacks:     req.AddOns.Dollies,
		}
		selection := pricing.Input{Product: req.Product, Items: req.Items, Plan: req.Plan, AddOns: addOns, SelfPickup: req.SelfPickup, SelfReturn: req.SelfReturn}
		if err := pricing.ValidateSelection(pcfg, selection); err != nil {
			writeQuoteError(r.Context(), w, err)
			return
		}
		if store == nil {
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "hold_unavailable"})
			return
		}

		// A blocked drop-off or pickup day/window is refused before any stock write, the sweep included.
		bctx, bcancel := context.WithTimeout(r.Context(), lookupTimeout)
		blocked, err := blockedIndex(bctx, blk, drop, pick)
		bcancel()
		if err != nil {
			logErrorKind(r.Context(), "hold blocks read failed", err)
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "hold_unavailable"})
			return
		}
		if tripBlocked(blocked, drop, req.DropoffWindow, pick, req.PickupWindow, req.SelfReturn, req.Plan) {
			writeJSON(w, http.StatusConflict, map[string]string{"error": "date_blocked"})
			return
		}

		sweepExpired(r.Context(), store, now)

		expires := now.Add(holdLifetime).UTC()
		ctx, cancel := context.WithTimeout(r.Context(), lookupTimeout)
		defer cancel()
		id, err := store.Hold(ctx, stock.HoldReq{
			Days:      calendar.HeldDays(drop, pick, cal.BufferDays),
			Need:      stock.SelectionNeed(stock.DefaultConfig(), pcfg, selection),
			ExpiresAt: expires,
			Trip: stock.Trip{
				PartyDate:   partyDate,
				DropoffDate: drop, DropoffWindow: req.DropoffWindow,
				PickupDate: pick, PickupWindow: req.PickupWindow,
				Plan: req.Plan, SelfPickup: req.SelfPickup, SelfReturn: req.SelfReturn,
			},
		})
		if errors.Is(err, stock.ErrSoldOut) {
			logOperation(ctx, "stock.hold", "acquire", "sold_out")
			writeJSON(w, http.StatusConflict, map[string]string{"error": "sold_out"})
			return
		}
		if errors.Is(err, stock.ErrDateBlocked) {
			writeJSON(w, http.StatusConflict, map[string]string{"error": "date_blocked"})
			return
		}
		if errors.Is(err, stock.ErrWindowFull) {
			logOperation(ctx, "stock.hold", "acquire", "window_full")
			writeJSON(w, http.StatusConflict, map[string]string{"error": "window_full"})
			return
		}
		if errors.Is(err, stock.ErrConflict) {
			logOperationError(ctx, "stock.hold", "acquire", "hold failed", err)
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "hold_busy"})
			return
		}
		if err != nil {
			logOperationError(ctx, "stock.hold", "acquire", "hold failed", err)
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "hold_unavailable"})
			return
		}
		logOperation(ctx, "stock.hold", "acquire", "held")
		writeJSON(w, http.StatusCreated, map[string]string{"holdId": id, "expiresAt": expires.Format(time.RFC3339)})
	}
}

func writeHoldError(ctx context.Context, w http.ResponseWriter, err error) {
	codes := []struct {
		err  error
		code string
	}{
		{calendar.ErrInvalidDate, "invalid_date"},
		{calendar.ErrInvalidWindow, "invalid_window"},
		{calendar.ErrTooSoon, "too_soon"},
		{calendar.ErrTooFar, "too_far"},
		{calendar.ErrBadRange, "invalid_range"},
		{calendar.ErrInvalidPlan, "invalid_plan"},
		{pricing.ErrInvalidPlan, "invalid_plan"},
		{pricing.ErrInvalidAddOns, "invalid_add_ons"},
	}
	for _, c := range codes {
		if errors.Is(err, c.err) {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": c.code})
			return
		}
	}
	logErrorKind(ctx, "hold validation failed", err)
	writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "hold_failed"})
}

// releaseHold gives a pending hold's stock back. It is idempotent: a released, confirmed or unknown id answers 204
// too, and the id is never logged. A nil store answers 503.
func releaseHold(store stock.Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id := chi.URLParam(r, "id")
		if !stock.ValidID(id) {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_hold"})
			return
		}
		if store == nil {
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "hold_unavailable"})
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), lookupTimeout)
		defer cancel()
		if err := store.Release(ctx, id); err != nil {
			if errors.Is(err, stock.ErrOwnerChanged) {
				logOperation(ctx, "stock.hold", "release", "owner_changed")
				w.WriteHeader(http.StatusNoContent)
				return
			}
			logOperationError(ctx, "stock.hold", "release", "hold release failed", err)
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "hold_unavailable"})
			return
		}
		logOperation(ctx, "stock.hold", "release", "accepted")
		w.WriteHeader(http.StatusNoContent)
	}
}
