package bookings

import (
	"encoding/hex"
	"errors"
	"strings"

	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"

	"github.com/luke-king-0/ReadyBorrow/api/internal/pricing"
)

// Balance statuses. The balance is the quote total minus the deposit. A booking gets due or none when it is confirmed.
const (
	BalanceNone           = "none"
	BalanceDue            = "due"
	BalanceCharging       = "charging"
	BalancePaid           = "paid"
	BalanceFailed         = "failed"
	BalanceActionRequired = "action_required"
)

// Extra charge kinds and statuses.
const (
	ExtraExtension  = "extension"
	ExtraLate       = "late"
	ExtraDamage     = "damage"
	ExtraAdjustment = "adjustment"

	ExtraCharging       = "charging"
	ExtraPaid           = "paid"
	ExtraFailed         = "failed"
	ExtraActionRequired = "action_required"
)

// ErrBalanceNotDue means the booking has no balance that can be charged now.
var ErrBalanceNotDue = errors.New("no balance is due")

// ExtraCharge is an extension, late or damage charge the owner made to the saved card. Note is the owner's text and is
// never logged.
type ExtraCharge struct {
	ID              string `json:"id"`
	Kind            string `json:"kind"`
	AmountCents     int64  `json:"amountCents"`
	Status          string `json:"status"`
	PaymentIntentID string `json:"paymentIntentId,omitempty"`
	ErrorKind       string `json:"errorKind,omitempty"`
	Note            string `json:"note,omitempty"`
	CreatedAt       string `json:"createdAt"`
}

// BalanceCents is the amount left after the deposit, never below zero.
func BalanceCents(q pricing.Result) int64 { return max(0, q.TotalCents-q.DepositCents) }

// InitialBalanceStatus is the balance status a booking gets when it is confirmed.
func InitialBalanceStatus(b Booking) string {
	if BalanceCents(b.Quote) > 0 {
		return BalanceDue
	}
	return BalanceNone
}

// EffectiveBalanceStatus is the stored status, or the initial one for a booking confirmed before balances existed.
func EffectiveBalanceStatus(b Booking) string {
	if b.Status == StatusCancelled && b.BalancePaymentIntentID == "" {
		return BalanceNone
	}
	if b.BalanceStatus != "" {
		return b.BalanceStatus
	}
	return InitialBalanceStatus(b)
}

// BalanceChargeable reports the active lifecycle states whose money can be tracked.
// To initiate collection, also require a recorded handoff.
func BalanceChargeable(status string) bool {
	return status == StatusConfirmed || status == StatusDelivered || status == StatusCollected
}

// HandoffConfirmed reports whether the owner recorded delivery or customer pickup.
func (b Booking) HandoffConfirmed() bool {
	return b.Status == StatusDelivered || b.Status == StatusCollected
}

// BalanceBlocked reports whether collection of the original quoted balance is paused or retired for b. A settled
// ("none") balance is terminal, party rentals wait until delivery counts are recorded, and short deliveries pause
// full-quote collection until the owner clears the original balance.
func (b Booking) BalanceBlocked() bool {
	if b.BalanceStatus == BalanceNone || !b.HandoffConfirmed() {
		return true
	}
	if b.Product != pricing.Party {
		return false
	}
	return b.IsShortDelivery() && b.BalanceStatus != BalancePaid
}

// balanceInit adds the initial balance status to a booking update that confirms the booking. The attribute is kept if
// the booking already has one.
func balanceInit(b Booking, u *types.Update) {
	if b.Status != StatusConfirmed || b.BalanceStatus != "" {
		return
	}
	expr := *u.UpdateExpression + ", balanceStatus = :bal0"
	u.UpdateExpression = &expr
	status := InitialBalanceStatus(b)
	u.ExpressionAttributeValues[":bal0"] = str(status)
	if status == BalanceDue {
		expr += ", moneyQueue = :queue, moneyCheckedAt = :checkAt"
		u.UpdateExpression = &expr
		u.ExpressionAttributeValues[":queue"] = str("pending")
		u.ExpressionAttributeValues[":checkAt"] = str(string(b.Trip.DropoffDate))
	}
}

// ValidSubmissionID reports whether a client submission ID is a lowercase UUID v4.
func ValidSubmissionID(id string) bool {
	if len(id) != 36 || id[8] != '-' || id[13] != '-' || id[18] != '-' || id[23] != '-' ||
		id[14] != '4' || (id[19] != '8' && id[19] != '9' && id[19] != 'a' && id[19] != 'b') {
		return false
	}
	for _, part := range []string{id[:8], id[9:13], id[14:18], id[19:23], id[24:]} {
		if _, err := hex.DecodeString(part); err != nil || part != strings.ToLower(part) {
			return false
		}
	}
	return true
}
