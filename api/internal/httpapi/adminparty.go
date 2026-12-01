package httpapi

import (
	"maps"
	"slices"

	"github.com/luke-king-0/ReadyBorrow/api/internal/bookings"
)

// Party rentals are counted per item at delivery and again at collection. The item keys are the stock SKUs.
const (
	productParty = "party"
	itemChairs   = "chairs"
	itemTables6  = "tables6"
	itemCoolers  = "coolers"
)

// partyItemKeys and toteItemKeys are the counts an admin must give for each kind of booking, in display order.
var (
	partyItemKeys = []string{itemChairs, itemTables6, itemCoolers}
	toteItemKeys  = []string{"bigTotes", "smallTotes", "dollies"}
)

func isParty(b bookings.Booking) bool { return b.Product == productParty }

// countKeys is the item counts the owner gives for b.
func countKeys(b bookings.Booking) []string {
	if isParty(b) {
		return partyItemKeys
	}
	return toteItemKeys
}

// partyItemsOf is a party booking's ordered items, with every party item present. It is nil for any other booking.
func partyItemsOf(b bookings.Booking) map[string]int {
	if !isParty(b) {
		return nil
	}
	out := make(map[string]int, len(partyItemKeys))
	for _, k := range partyItemKeys {
		out[k] = b.Items[k]
	}
	return out
}

// orderedCounts is what the booking should have out: a party's items, or a tote booking's kit plus add-ons.
func orderedCounts(b bookings.Booking) bookings.Counts {
	if isParty(b) {
		return bookings.Counts(partyItemsOf(b))
	}
	p := packsOf(b)
	return bookings.ToteCounts(p.BigTotes, p.SmallTotes, p.Dollies)
}

// packsView is the tote counts a stop or detail shows. A party booking has none: its items are shown separately,
// and the tote kit is never assumed for it.
func packsView(b bookings.Booking) itemCountsJSON {
	if isParty(b) {
		return itemCountsJSON{}
	}
	return packsOf(b)
}

// parseCounts reads the counts the owner entered. Each of keys must be present and valid, and no other key may be.
func parseCounts(raw map[string]*int, keys []string) (bookings.Counts, bool) {
	if len(raw) != len(keys) {
		return nil, false
	}
	out := make(bookings.Counts, len(keys))
	for _, k := range slices.Sorted(maps.Keys(raw)) {
		if !slices.Contains(keys, k) || !validCount(raw[k]) {
			return nil, false
		}
		out[k] = *raw[k]
	}
	return out, true
}
