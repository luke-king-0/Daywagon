package httpapi

import (
	"cmp"
	"context"
	"net/http"
	"slices"

	"github.com/luke-king-0/ReadyBorrow/api/internal/bookings"
)

func adminHandoffReminders(store bookings.Store) http.HandlerFunc {
	type reminder struct {
		BookingID    string `json:"bookingId"`
		Date         string `json:"date"`
		CustomerName string `json:"customerName"`
		SelfPickup   bool   `json:"selfPickup"`
	}
	return func(w http.ResponseWriter, r *http.Request) {
		if store == nil {
			storeUnavailable(w, "booking_unavailable")
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), dayTimeout)
		defer cancel()
		open, err := store.HandoffReminders(ctx)
		if err != nil {
			scheduleReadFailed(ctx, w, "admin handoff reminders read failed", err)
			return
		}
		slices.SortFunc(open, func(a, b bookings.Booking) int {
			return cmp.Or(cmp.Compare(a.Trip.DropoffDate, b.Trip.DropoffDate), cmp.Compare(a.ID, b.ID))
		})
		out := make([]reminder, 0, len(open))
		for _, b := range open {
			out = append(out, reminder{b.ID, b.Trip.DropoffDate.String(), b.Contact.Name, b.SelfPickup})
		}
		writeJSON(w, http.StatusOK, map[string]any{"reminders": out})
	}
}
