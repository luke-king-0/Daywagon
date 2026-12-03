package httpapi

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/luke-king-0/Daywagon/api/internal/bookings"
	"github.com/luke-king-0/Daywagon/api/internal/config"
	"github.com/luke-king-0/Daywagon/api/internal/pricing"
	"github.com/luke-king-0/Daywagon/api/internal/sms"
	"github.com/luke-king-0/Daywagon/api/internal/stock"
)

func checkoutReceipt(t *testing.T, b bookings.Booking) (*bookings.Memory, string, func() map[string]any) {
	t.Helper()
	store := bookings.NewMemory()
	b.HoldID = strings.Repeat("a", 32)
	b.Contact.Phone = "5135550100"
	b.CheckoutReturnKey = strings.Repeat("e", 64)
	b.CheckoutExpiresAt = time.Now().Add(time.Hour).Format(time.RFC3339)
	b.Quote = pricing.Result{TotalCents: 9900, DepositCents: 2500}
	if b.Trip.DropoffDate == "" {
		b.Trip = stock.Trip{DropoffDate: "2026-12-05", DropoffWindow: "wke-0800", PickupDate: "2026-12-06", PickupWindow: "wke-1400"}
	}
	id, err := store.Create(context.Background(), b, "")
	if err != nil {
		t.Fatal(err)
	}
	state := sms.NewMemory()
	now := time.Now()
	grant, browser := strings.Repeat("g", 43), strings.Repeat("b", 43)
	if err := state.PutSession(context.Background(), sms.Hash(grant), sms.Session{
		TokenHash: sms.Hash("checkout-hold:" + b.HoldID), BrowserHash: sms.Hash("browser:" + browser),
		PhoneHash: bookings.HashPhone(b.Contact.Phone), ExpiresAt: now.Add(time.Hour),
	}); err != nil {
		t.Fatal(err)
	}
	svc := sms.NewService(state, store, sms.NewFake(), func() time.Time { return now })
	h := NewRouter(RouterDeps{Config: config.Config{}, Bookings: store, SMS: svc})
	return store, id, func() map[string]any {
		t.Helper()
		w := httptest.NewRecorder()
		r := httptest.NewRequest(http.MethodGet, "/api/bookings/"+id, nil)
		r.Header.Set("Cookie", checkoutReturnCookie+"="+b.CheckoutReturnKey+"; "+checkoutGrantCookie+"="+grant+"; "+checkoutBrowserCookie+"="+browser)
		h.ServeHTTP(w, r)
		wantStatus(t, w, http.StatusOK, "")
		return decode(t, w)
	}
}

func TestReturnOnlyReceiptAndManageHandoff(t *testing.T) {
	handoff := &bookings.Handoff{Label: "Beechmont", Address: "Return address", Instructions: "Meet at your car"}
	b := bookings.Booking{Status: bookings.StatusConfirmed, SelfReturn: true, Dropoff: bookings.Address{Label: "Delivery address"}, Handoff: handoff}
	_, _, read := checkoutReceipt(t, b)
	if got := read(); got["dropAddress"] != b.Dropoff.Label || got["collectionAddress"] != handoff.Address || got["handoffLabel"] != handoff.Label || got["handoffInstructions"] != handoff.Instructions || got["collectionSlot"] != nil {
		t.Fatalf("return-only receipt: %+v", got)
	}
	manage := buildManageView(config.Config{}, b, time.Now())
	if manage.DropoffLabel != b.Dropoff.Label || manage.Handoff == nil || manage.Handoff.Address != handoff.Address || manage.Handoff.Instructions != handoff.Instructions {
		t.Fatalf("return-only manage: %+v", manage)
	}
}

func TestReceiptReviewDetailsWaitForCardSaved(t *testing.T) {
	store, id, read := checkoutReceipt(t, bookings.Booking{
		Status: bookings.StatusPendingReview, Mode: bookings.ModeSetup, SelfPickup: true,
		Dropoff: bookings.Address{Label: "Private dropoff"},
		Pickup:  &bookings.Address{Label: "Private collection"},
		Handoff: &bookings.Handoff{Label: "Pickup spot", Address: "Private address", Instructions: "Private instructions"},
	})
	if got := read(); got["status"] != bookings.StatusPendingReview {
		t.Fatalf("status = %v", got)
	} else {
		for _, field := range []string{"cardSaved", "reference", "dropAddress", "collectionAddress", "deliverySlot", "collectionSlot", "handoffLabel", "handoffAddress", "handoffInstructions", "cancelDeadline"} {
			if _, ok := got[field]; ok {
				t.Errorf("unsaved checkout returned %s", field)
			}
		}
	}
	if err := store.MarkCardSaved(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	if got := read(); got["cardSaved"] != true || got["reference"] == nil || got["deliverySlot"] == nil ||
		got["collectionSlot"] == nil || got["handoffInstructions"] != "Private instructions" ||
		got["dropAddress"] != "Private address" || got["collectionAddress"] != "Private collection" {
		t.Errorf("saved review receipt = %v", got)
	}
}

func TestReceiptPaidAndRemainingAmounts(t *testing.T) {
	for _, tc := range []struct {
		name       string
		b          bookings.Booking
		wantPaid   any
		wantDue    float64
		wantStatus any
	}{
		{"no deposit captured", bookings.Booking{Status: bookings.StatusConfirmed}, float64(0), 7400, "due"},
		{"deposit captured", bookings.Booking{Status: bookings.StatusDelivered, DepositPaymentIntentID: "pi_deposit"}, float64(2500), 7400, "due"},
		{"balance captured", bookings.Booking{Status: bookings.StatusCollected, DepositPaymentIntentID: "pi_deposit", BalanceStatus: bookings.BalancePaid}, float64(9900), 0, "paid"},
		{"short delivery", bookings.Booking{Status: bookings.StatusDelivered, Product: pricing.Party, DepositPaymentIntentID: "pi_deposit", Items: bookings.Counts{"chairs": 12}, CountsOut: &bookings.Counts{"chairs": 9}}, float64(2500), 0, "held"},
		{"balance waived", bookings.Booking{Status: bookings.StatusDelivered, DepositPaymentIntentID: "pi_deposit", BalanceStatus: bookings.BalanceNone}, float64(2500), 0, "none"},
		{"cancelled failed balance", bookings.Booking{Status: bookings.StatusCancelled, DepositPaymentIntentID: "pi_deposit", BalancePaymentIntentID: "pi_balance", BalanceStatus: bookings.BalanceFailed}, float64(2500), 0, nil},
		{"cancelled paid balance", bookings.Booking{Status: bookings.StatusCancelled, DepositPaymentIntentID: "pi_deposit", BalancePaymentIntentID: "pi_balance", BalanceStatus: bookings.BalancePaid}, float64(9900), 0, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store, id, read := checkoutReceipt(t, tc.b)
			got := read()
			if got["paidCents"] != tc.wantPaid || got["balanceCents"] != tc.wantDue || got["balanceStatus"] != tc.wantStatus {
				t.Errorf("receipt amounts = %v", got)
			}
			stored, err := store.Get(context.Background(), id)
			if err != nil {
				t.Fatal(err)
			}
			manage := buildManageView(config.Config{}, stored, time.Now())
			if float64(manage.PaidCents) != tc.wantPaid || manage.TotalCents != stored.Quote.TotalCents {
				t.Errorf("manage paid %d and total %d disagree with recorded payment", manage.PaidCents, manage.TotalCents)
			}
			if tc.b.Status == bookings.StatusConfirmed && manage.BalanceStatus != "awaiting_handoff" {
				t.Errorf("manage status = %s", manage.BalanceStatus)
			}
			if (tc.wantStatus == "held" || tc.wantStatus == "none" || tc.wantStatus == "paid" || tc.b.Status == bookings.StatusCancelled) && manage.RemainingCents != 0 {
				t.Errorf("manage remaining %d, want 0", manage.RemainingCents)
			}
			if tc.b.HandoffConfirmed() && got["cancelDeadline"] != nil {
				t.Errorf("fulfilled receipt has cancellation deadline: %v", got)
			}
		})
	}
}

func TestCancelledReceiptDistinguishesUnconfirmedAndPartialRefunds(t *testing.T) {
	cents := int64(1200)
	b := bookings.Booking{
		Status: bookings.StatusCancelled, DepositPaymentIntentID: "pi_deposit",
		DepositRefundFailed: true, BalanceRefundStatus: bookings.BalanceRefundPending,
	}
	_, _, read := checkoutReceipt(t, b)
	if got := read(); got["refunded"] != nil || got["balanceRefundStatus"] != "pending" || got["balanceRefundCents"] != nil ||
		got["refund"].(map[string]any)["failed"] != true {
		t.Fatalf("unconfirmed receipt: %v", got)
	}
	b.DepositRefundFailed, b.DepositRefundID = false, "re_partial"
	b.BalanceRefundStatus = bookings.BalanceRefundDone
	b.History = []bookings.HistoryEntry{nowEntry("refunded_late", bookings.HistoryDetails{Refunded: &cents})}
	_, _, read = checkoutReceipt(t, b)
	if got := read(); got["refunded"] != nil || got["refund"].(map[string]any)["pending"] != true {
		t.Fatalf("unknown refund ID was reported as confirmed: %v", got)
	}
	b.History[0].Details.RefundConfirmed = true
	_, _, read = checkoutReceipt(t, b)
	if got := read(); got["refunded"] != true || got["balanceRefundCents"] != float64(7400) || got["refund"].(map[string]any)["cents"] != float64(cents) {
		t.Fatalf("partial refund receipt: %v", got)
	}
}

func TestFixedMovingReturnReceiptAndManage(t *testing.T) {
	b := bookings.Booking{
		Status: bookings.StatusConfirmed, SelfReturn: true,
		Trip: stock.Trip{DropoffDate: "2026-12-05", DropoffWindow: "wke-0800", PickupDate: "2026-12-12", PickupWindow: "return-1000", SelfReturn: true},
	}
	_, _, read := checkoutReceipt(t, b)
	if got := read(); got["pickupWindowLabel"] != "10–10:30 am" || got["collectionSlot"] == nil {
		t.Fatalf("receipt = %+v", got)
	}
	for _, status := range []string{bookings.StatusConfirmed, bookings.StatusPendingReview, bookings.StatusAwaitingPayment} {
		b.Status = status
		got := buildManageView(config.Config{}, b, time.Now())
		if got.PickupWindowLabel != "10–10:30 am" || (got.CollectionSlot != nil) != (status == bookings.StatusConfirmed) {
			t.Fatalf("manage %s = %+v", status, got)
		}
	}
}
