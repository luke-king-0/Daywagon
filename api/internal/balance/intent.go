package balance

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"time"

	"github.com/luke-king-0/ReadyBorrow/api/internal/bookings"
	"github.com/luke-king-0/ReadyBorrow/api/internal/calendar"
	"github.com/luke-king-0/ReadyBorrow/api/internal/notify"
	"github.com/luke-king-0/ReadyBorrow/api/internal/payments"
	"github.com/luke-king-0/ReadyBorrow/api/internal/reqlog"
)

const moneyPasses = 8

var (
	errIntentMismatch = errors.New("balance: payment intent does not match booking")
	errLegacyAttempt  = errors.New("balance: legacy payment attempt needs manual reconciliation")
	// ErrSubmissionUsed means an extra ID was already used with different details.
	ErrSubmissionUsed = errors.New("balance: submission ID already has different charge details")
)

// Engine reconciles a booking with the provider before acting on its pinned payment intent IDs.
type Engine struct {
	Store    bookings.Store
	Pay      payments.Checkout
	Notifier notify.Notifier
}

type target struct {
	extraID string
}

func (t target) locate(b bookings.Booking) (intentID string, amount int64, idx int) {
	if t.extraID == "" {
		return b.BalancePaymentIntentID, bookings.BalanceCents(b.Quote), -1
	}
	i := extraIndex(b, t.extraID)
	if i < 0 {
		return "", 0, -1
	}
	e := b.Extras[i]
	return e.PaymentIntentID, e.AmountCents, i
}

func (t target) purpose() string {
	if t.extraID != "" {
		return payments.PurposeExtra
	}
	return payments.PurposeBalance
}

func (t target) event() string { return t.purpose() + ".charge" }

func extraIndex(b bookings.Booking, id string) int {
	return slices.IndexFunc(b.Extras, func(e bookings.ExtraCharge) bool { return e.ID == id })
}

func (t target) validate(b bookings.Booking, pi payments.Intent, legacy bool) error {
	pin, amount, _ := t.locate(b)
	if pi.ID == "" || (pin != "" && pi.ID != pin) || pi.AmountCents != amount ||
		pi.Currency != "usd" || (pi.Status == payments.IntentSucceeded && pi.ReceivedCents != amount) {
		return errIntentMismatch
	}
	if !legacy && (pi.BookingID != b.ID || pi.CustomerID != b.StripeCustomerID ||
		pi.Purpose != t.purpose() || pi.SubmissionID != t.extraID) {
		return errIntentMismatch
	}
	return nil
}

func (e Engine) retrieve(ctx context.Context, b bookings.Booking, t target, id string) (payments.Intent, error) {
	pi, err := e.Pay.RetrieveIntent(ctx, id)
	if err != nil {
		return pi, err
	}
	// The old implementation only pinned succeeded intents. They are observation/refund only.
	legacy := b.MoneyVersion == 0 && pi.Purpose == "" && pi.Status == payments.IntentSucceeded
	if !legacy && t.extraID == "" && b.BalancePaidAt != "" && pi.Purpose == "" && pi.Status == payments.IntentSucceeded {
		legacy = true
	}
	return pi, t.validate(b, pi, legacy)
}

func (e Engine) attach(ctx context.Context, b bookings.Booking, t target) error {
	_, amount, i := t.locate(b)
	if amount <= 0 || b.StripeCustomerID == "" || !b.HandoffConfirmed() || (t.extraID == "" && b.BalanceBlocked()) {
		return bookings.ErrBalanceNotDue
	}
	if (t.extraID == "" && b.BalanceAttempts > 0 && b.BalanceIntentGeneration == 0) || (t.extraID != "" && !bookings.ValidSubmissionID(t.extraID)) {
		// Legacy charges created and confirmed in one call. A missing id does not prove no money moved.
		return errLegacyAttempt
	}
	intents, err := e.Pay.ListIntents(ctx, b.StripeCustomerID)
	if err != nil {
		return err
	}
	var matches []payments.Intent
	var chosen payments.Intent
	for _, pi := range intents {
		if pi.BookingID != b.ID || pi.Purpose != t.purpose() || pi.SubmissionID != t.extraID {
			continue
		}
		if t.extraID == "" && pi.Status == payments.IntentCanceled {
			continue
		}
		if err := t.validate(b, pi, false); err != nil {
			return err
		}
		if chosen.ID == "" || intentPriority(pi) > intentPriority(chosen) {
			chosen = pi
		}
		matches = append(matches, pi)
	}
	if chosen.ID == "" {
		key := t.purpose() + "-pi:" + b.ID
		if t.extraID != "" {
			key += ":" + t.extraID
		} else {
			key += ":" + strconv.Itoa(b.BalanceIntentGeneration)
		}
		chosen, err = e.Pay.CreateIntent(ctx, payments.IntentInput{
			BookingID: b.ID, Purpose: t.purpose(), SubmissionID: t.extraID, AmountCents: amount,
			CustomerID: b.StripeCustomerID, PaymentMethodID: b.PaymentMethodID, IdempotencyKey: key,
		})
		if err != nil {
			return err
		}
		if err := t.validate(b, chosen, false); err != nil {
			return err
		}
	}
	next := b.Money()
	if i < 0 {
		next.IntentID = chosen.ID
	} else {
		next.Extras[i].PaymentIntentID = chosen.ID
	}
	err = e.Store.SaveMoney(ctx, b, next)
	if errors.Is(err, bookings.ErrMoneyChanged) {
		current, readErr := e.Store.Get(ctx, b.ID)
		if readErr != nil {
			return readErr
		}
		winner, _, _ := t.locate(current)
		// The winner is never cancelled; an intent this attach made under an older generation key is.
		if winner != "" {
			e.cancelOrphans(ctx, t, winner, append(matches, chosen))
		} else if current.Status == bookings.StatusCancelled {
			e.cancelOrphans(ctx, t, "", append(matches, chosen))
		}
	}
	if err == nil {
		e.cancelOrphans(ctx, t, chosen.ID, matches)
	}
	return err
}

func intentPriority(pi payments.Intent) int {
	switch pi.Status {
	case payments.IntentSucceeded:
		return 5
	case payments.IntentProcessing:
		return 4
	case payments.IntentNeedsAction:
		return 3
	case payments.IntentNeedsMethod, payments.IntentNeedsConfirm:
		return 2
	case payments.IntentCanceled:
		return 1
	}
	return 0
}

// Cleanup only after a winner is durable. An unconfirmed loser has never been exposed to a payer.
func (e Engine) cancelOrphans(ctx context.Context, t target, winner string, matches []payments.Intent) {
	for _, pi := range matches {
		if pi.ID == winner || pi.Status == payments.IntentCanceled {
			continue
		}
		if pi.Status != payments.IntentNeedsConfirm && (pi.Status != payments.IntentNeedsMethod || pi.ErrorKind != "") {
			reqlog.Logger(ctx).ErrorContext(ctx, "untracked payment intent needs attention", "event", t.event(), "outcome", "untracked")
			continue
		}
		if _, err := e.Pay.CancelIntent(ctx, pi.ID); err != nil {
			reqlog.Logger(ctx).ErrorContext(ctx, "untracked payment intent cancellation failed", "event", t.event(), "outcome", "failed", "kind", errorKind(err))
		}
	}
}

func observation(pi payments.Intent, attempts int) (status, kind string, res Result) {
	switch pi.Status {
	case payments.IntentSucceeded:
		return bookings.BalancePaid, "", ResultPaid
	case payments.IntentCanceled:
		return bookings.BalanceNone, "", ResultSkipped
	case payments.IntentNeedsAction:
		return bookings.BalanceActionRequired, "authentication_required", ResultActionRequired
	case payments.IntentNeedsMethod:
		if pi.ErrorKind == "authentication_required" {
			return bookings.BalanceActionRequired, pi.ErrorKind, ResultActionRequired
		}
		kind := pi.ErrorKind
		if kind == "" {
			kind = "no_payment_method"
		}
		return bookings.BalanceFailed, kind, ResultDeclined
	case payments.IntentNeedsConfirm:
		if attempts == 0 {
			return bookings.BalanceDue, "", ResultSkipped
		}
	}
	return bookings.BalanceCharging, "", ResultAmbiguous
}

func (e Engine) saveObservation(ctx context.Context, b bookings.Booking, t target, pi payments.Intent, reconcile bool) (Result, error) {
	next := b.Money()
	status, kind, res := observation(pi, next.Attempts)
	i := extraIndex(b, t.extraID)
	if i >= 0 {
		entry := &next.Extras[i]
		if status == bookings.BalanceDue {
			status = bookings.ExtraCharging
		}
		if status == bookings.BalanceNone {
			status, kind = bookings.ExtraFailed, "canceled"
		}
		if status == entry.Status && kind == entry.ErrorKind {
			return res, nil
		}
		entry.Status, entry.ErrorKind = status, kind
	} else {
		if status == next.Status && kind == next.ErrorKind {
			return res, nil
		}
		next.Status, next.ErrorKind = status, kind
		if status == bookings.BalancePaid && next.PaidAt == "" {
			next.PaidAt = timestamp()
		}
	}
	if err := e.Store.SaveMoney(ctx, b, next); err != nil {
		return res, err
	}
	if reconcile {
		logReconciled(ctx, t, status)
	}
	if res == ResultDeclined || res == ResultActionRequired {
		reqlog.Logger(ctx).ErrorContext(ctx, "saved card payment needs attention", "event", t.event(), "outcome", status, "kind", kind)
		if i < 0 && b.HandoffConfirmed() && e.Notifier != nil {
			e.Notifier.BalanceFailed(ctx, b)
		}
	}
	return res, nil
}

type work struct {
	confirm        bool
	limit          int
	reconcile      bool
	revokeUnhanded bool
	eventPI        string
	autoDate       calendar.Date
}

func (e Engine) run(ctx context.Context, id string, t target, w work) (Result, payments.Intent, error) {
	for range moneyPasses {
		if err := ctx.Err(); err != nil {
			return ResultAmbiguous, payments.Intent{}, err
		}
		b, err := e.Store.Get(ctx, id)
		if err != nil {
			return "", payments.Intent{}, err
		}
		pin, amount, i := t.locate(b)
		eligible := b.HandoffConfirmed() && (t.extraID != "" || !b.BalanceBlocked())
		if amount <= 0 || (w.eventPI != "" && w.eventPI != pin) {
			return ResultSkipped, payments.Intent{}, nil
		}
		if pin == "" {
			if i >= 0 && b.Status == bookings.StatusCancelled && b.Extras[i].Status == bookings.ExtraCharging {
				res, err := e.saveObservation(ctx, b, t, payments.Intent{Status: payments.IntentCanceled}, w.reconcile)
				if errors.Is(err, bookings.ErrMoneyChanged) {
					continue
				}
				return res, payments.Intent{}, err
			}
			if !w.confirm || !eligible {
				return ResultSkipped, payments.Intent{}, nil
			}
			if i < 0 && b.StripeCustomerID == "" {
				if b.BalanceErrorKind == "no_saved_card" {
					return ResultDeclined, payments.Intent{}, nil
				}
				next := b.Money()
				next.Status, next.ErrorKind = bookings.BalanceFailed, "no_saved_card"
				err = e.Store.SaveMoney(ctx, b, next)
				if errors.Is(err, bookings.ErrMoneyChanged) {
					continue
				}
				if err == nil {
					reqlog.Logger(ctx).ErrorContext(ctx, "no saved card for balance", "event", t.event(), "outcome", "failed", "kind", "no_saved_card")
				}
				return ResultDeclined, payments.Intent{}, err
			}
			err = e.attach(ctx, b, t)
			if err == nil || errors.Is(err, bookings.ErrMoneyChanged) {
				continue
			}
			if errors.Is(err, bookings.ErrBalanceNotDue) {
				return ResultSkipped, payments.Intent{}, nil
			}
			e.logError(ctx, t, err)
			return ResultAmbiguous, payments.Intent{}, nil
		}
		pi, err := e.retrieve(ctx, b, t, pin)
		if err != nil {
			e.logError(ctx, t, err)
			return ResultAmbiguous, payments.Intent{}, err
		}
		if b.Status == bookings.StatusCancelled {
			if i < 0 {
				err = e.settleCancelled(ctx, b, pi, w.reconcile)
				if errors.Is(err, bookings.ErrMoneyChanged) {
					continue
				}
				return ResultSkipped, payments.Intent{}, err
			}
		}
		// Retire pre-gate client secrets during the sweep. In-flight or
		// completed payments are still observed normally.
		if w.revokeUnhanded && i < 0 && b.Status == bookings.StatusConfirmed {
			switch pi.Status {
			case payments.IntentNeedsMethod, payments.IntentNeedsConfirm, payments.IntentNeedsAction:
				pi, err = e.stopIntent(ctx, b, t, pin)
				if err != nil {
					return ResultAmbiguous, payments.Intent{}, err
				}
			}
		}
		if i < 0 && pi.Status == payments.IntentCanceled && bookings.BalanceChargeable(b.Status) {
			next := b.Money()
			next.IntentID, next.Status, next.ErrorKind = "", bookings.BalanceDue, ""
			next.IntentGeneration++
			err = e.Store.SaveMoney(ctx, b, next)
			if errors.Is(err, bookings.ErrMoneyChanged) {
				continue
			}
			if err != nil {
				return ResultAmbiguous, payments.Intent{}, err
			}
			logReconciled(ctx, t, next.Status)
			continue
		}
		res, err := e.step(ctx, b, t, w, i, pi, eligible)
		if errors.Is(err, bookings.ErrMoneyChanged) {
			continue
		}
		if !eligible {
			pi.ClientSecret = ""
		}
		return res, pi, err
	}
	return ResultAmbiguous, payments.Intent{}, bookings.ErrMoneyChanged
}

func (e Engine) step(ctx context.Context, b bookings.Booking, t target, w work, i int, pi payments.Intent, eligible bool) (Result, error) {
	if !w.confirm || !eligible || b.PaymentMethodID == "" ||
		(pi.Status != payments.IntentNeedsMethod && pi.Status != payments.IntentNeedsConfirm) ||
		(i >= 0 && b.Extras[i].Status != bookings.ExtraCharging) {
		return e.saveObservation(ctx, b, t, pi, w.reconcile)
	}
	if i < 0 && w.autoDate != "" && b.BalanceLastAttemptDate == w.autoDate {
		_, err := e.saveObservation(ctx, b, t, pi, w.reconcile)
		return ResultSkipped, err
	}
	if i < 0 && w.limit > 0 && b.BalanceAttempts >= w.limit {
		_, err := e.saveObservation(ctx, b, t, pi, w.reconcile)
		return ResultExhausted, err
	}
	next := b.Money()
	attempt := 1
	if i < 0 {
		next.Attempts++
		attempt = next.Attempts
		next.Status = bookings.BalanceCharging
		next.LastAttemptDate = w.autoDate
		if next.LastAttemptDate == "" {
			next.LastAttemptDate = calendar.DefaultConfig().Today(time.Now())
		}
	}
	// The CAS is the last authorization before sending money to Stripe. If cancellation wins
	// after this write, Stripe itself serializes confirm against cancellation on the same id.
	if err := e.Store.SaveMoney(ctx, b, next); err != nil {
		return "", err
	}
	if w.reconcile && b.BalanceStatus != bookings.BalanceCharging && i < 0 {
		status, _, _ := observation(pi, b.BalanceAttempts)
		if status != b.BalanceStatus {
			logReconciled(ctx, t, status)
		}
	}
	_, confirmErr := e.Pay.ConfirmIntent(ctx, payments.ConfirmIntentInput{
		IntentID: pi.ID, PaymentMethodID: b.PaymentMethodID,
		IdempotencyKey: t.purpose() + "-confirm:" + pi.ID + ":" + strconv.Itoa(attempt),
	})
	// Use a fresh booking snapshot and retrieve again, even on errors. The response may be lost or a replay.
	res, after, err := e.run(ctx, b.ID, t, work{})
	if err != nil {
		return ResultAmbiguous, err
	}
	if confirmErr != nil && (after.Status == payments.IntentNeedsConfirm || after.Status == payments.IntentProcessing ||
		(after.Status == payments.IntentNeedsMethod && after.ErrorKind == "")) {
		e.logError(ctx, t, confirmErr)
		return ResultAmbiguous, nil
	}
	return res, nil
}

func logReconciled(ctx context.Context, t target, status string) {
	reqlog.Logger(ctx).ErrorContext(ctx, "payment state reconciled", "event", "balance.reconcile", "purpose", t.purpose(), "status", status)
}

func (e Engine) logError(ctx context.Context, t target, err error) {
	reqlog.Logger(ctx).ErrorContext(ctx, "payment provider operation failed", "event", t.event(), "outcome", "ambiguous", "kind", errorKind(err))
}

// Charge attempts the balance after delivery (or at the owner's request when limit is 0).
func Charge(ctx context.Context, store bookings.Store, pay payments.Checkout, notifier notify.Notifier, b bookings.Booking, limit int) (Result, error) {
	w := work{confirm: true, limit: limit}
	if limit > 0 {
		w.autoDate = calendar.DefaultConfig().Today(time.Now())
	}
	res, _, err := (Engine{Store: store, Pay: pay, Notifier: notifier}).run(ctx, b.ID, target{}, w)
	return res, err
}

// PayableIntent returns the pinned payment intent only if the customer can act on it now.
func (e Engine) PayableIntent(ctx context.Context, id string) (payments.Intent, error) {
	_, pi, err := e.run(ctx, id, target{}, work{})
	if err != nil {
		return payments.Intent{}, err
	}
	if pi.ClientSecret == "" || (pi.Status != payments.IntentNeedsMethod && pi.Status != payments.IntentNeedsAction) {
		return payments.Intent{}, bookings.ErrBalanceNotDue
	}
	return pi, nil
}

// Webhook reads present provider state for a verified event. The payload status never drives a write.
func (e Engine) Webhook(ctx context.Context, event payments.Event) error {
	if event.PaymentIntentID == "" || (event.Purpose != payments.PurposeBalance && event.Purpose != payments.PurposeExtra) ||
		(event.Purpose == payments.PurposeExtra) != (event.SubmissionID != "") {
		return nil
	}
	_, _, err := e.run(ctx, event.BookingID, target{extraID: event.SubmissionID}, work{eventPI: event.PaymentIntentID})
	return err
}

// AddExtra records the stable submission before creating or confirming any provider object.
func (e Engine) AddExtra(ctx context.Context, id string, extra bookings.ExtraCharge) (bookings.ExtraCharge, error) {
	for range moneyPasses {
		b, err := e.Store.Get(ctx, id)
		if err != nil {
			return extra, err
		}
		i := extraIndex(b, extra.ID)
		if i >= 0 {
			row := b.Extras[i]
			if row.Kind != extra.Kind || row.AmountCents != extra.AmountCents || row.Note != extra.Note {
				return row, ErrSubmissionUsed
			}
			if row.Status != bookings.ExtraCharging || !bookings.BalanceChargeable(b.Status) {
				return row, nil
			}
		} else {
			if !b.HandoffConfirmed() {
				return extra, bookings.ErrWrongStatus
			}
			if extra.Kind == bookings.ExtraAdjustment && (!b.IsShortDelivery() || b.BalanceStatus != bookings.BalanceNone || b.BalancePaymentIntentID != "") {
				return extra, bookings.ErrWrongStatus
			}
			next := b.Money()
			next.Extras = append(next.Extras, extra)
			err = e.Store.SaveMoney(ctx, b, next)
			if errors.Is(err, bookings.ErrMoneyChanged) {
				continue
			}
			if err != nil {
				return extra, err
			}
		}
		if _, _, err := e.run(ctx, id, target{extraID: extra.ID}, work{confirm: true}); err != nil {
			return extra, err
		}
		b, err = e.Store.Get(ctx, id)
		if err != nil {
			return extra, err
		}
		return b.Extras[extraIndex(b, extra.ID)], nil
	}
	return extra, bookings.ErrMoneyChanged
}

// SettleShortDelivery marks a short party delivery's original quoted balance settled ("none") after the owner collects
// an adjusted charge or waives the balance. Any pinned PaymentIntent is reconciled and canceled before clearing.
func (e Engine) SettleShortDelivery(ctx context.Context, id string) (string, error) {
	for range moneyPasses {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		b, err := e.Store.Get(ctx, id)
		if err != nil {
			return "", err
		}
		if !b.IsShortDelivery() || !bookings.BalanceChargeable(b.Status) {
			return "", bookings.ErrWrongStatus
		}
		cur := bookings.EffectiveBalanceStatus(b)
		if cur == bookings.BalanceNone || cur == bookings.BalancePaid {
			return cur, nil
		}
		next := b.Money()
		if b.BalancePaymentIntentID != "" {
			if e.Pay == nil {
				return "", ErrProviderUnavailable
			}
			pi, err := e.retrieve(ctx, b, target{}, b.BalancePaymentIntentID)
			if err != nil {
				return "", err
			}
			switch pi.Status {
			case payments.IntentSucceeded:
				if _, err := e.saveObservation(ctx, b, target{}, pi, true); errors.Is(err, bookings.ErrMoneyChanged) {
					continue
				} else if err != nil {
					return "", err
				}
				return bookings.BalancePaid, nil
			case payments.IntentProcessing:
				return "", bookings.ErrWrongStatus
			case payments.IntentCanceled:
				// Already canceled; safe to retire.
			default:
				if _, err := e.Pay.CancelIntent(ctx, pi.ID); err != nil {
					return "", err
				}
			}
			next.IntentID = ""
			next.IntentGeneration++
		}
		next.Status = bookings.BalanceNone
		next.ErrorKind = ""
		err = e.Store.SaveMoney(ctx, b, next)
		if errors.Is(err, bookings.ErrMoneyChanged) {
			continue
		}
		if err != nil {
			return "", err
		}
		return bookings.BalanceNone, nil
	}
	return "", bookings.ErrMoneyChanged
}

func timestamp() string {
	return time.Now().UTC().Format(time.RFC3339Nano)
}
