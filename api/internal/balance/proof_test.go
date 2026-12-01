package balance

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/rand"
	"os"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/luke-king-0/ReadyBorrow/api/internal/bookings"
	"github.com/luke-king-0/ReadyBorrow/api/internal/payments"
	"github.com/luke-king-0/ReadyBorrow/api/internal/reqlog"
)

const submission = "01234567-1234-4567-a123-0123456789ab"

func quietContext() context.Context {
	return reqlog.WithLogger(context.Background(), slog.New(slog.NewTextHandler(io.Discard, nil)))
}

func newEngine(e *env) Engine {
	return Engine{Store: e.store, Pay: e.pay}
}

func cancelBooking(ctx context.Context, engine Engine, id string) error {
	b, err := engine.Store.Get(ctx, id)
	if err != nil || b.Status == bookings.StatusCancelled {
		return err
	}
	return engine.Cancel(ctx, id, bookings.Transition{From: b.Status, To: bookings.StatusCancelled})
}

type failCancelApply struct{ bookings.Store }

func (failCancelApply) Apply(context.Context, string, bookings.Transition) error {
	return context.DeadlineExceeded
}

type checkRetiredPins struct {
	bookings.Store
	pay *payments.Fake
	t   *testing.T
}

func (s checkRetiredPins) SaveMoney(ctx context.Context, b bookings.Booking, next bookings.MoneyState) error {
	if b.BalancePaymentIntentID != "" && next.IntentID != b.BalancePaymentIntentID {
		pi, err := s.pay.RetrieveIntent(ctx, b.BalancePaymentIntentID)
		if err != nil || pi.Status != payments.IntentCanceled || next.IntentID != "" {
			s.t.Errorf("retired pin must already be canceled: %s, %v", pi.Status, err)
		}
	}
	return s.Store.SaveMoney(ctx, b, next)
}

func assertMoney(ctx context.Context, t *testing.T, e *env, id string, neverCharge bool) {
	t.Helper()
	b := e.get(t, id)
	intents, err := e.pay.ListIntents(ctx, b.StripeCustomerID)
	if err != nil {
		t.Fatal(err)
	}
	var paid, net int64
	var pinned payments.Intent
	extras := map[string]int64{}
	pins := map[string]string{}
	for _, extra := range b.Extras {
		if _, exists := pins[extra.ID]; exists {
			t.Fatal("duplicate extra rows")
		}
		pins[extra.ID] = extra.PaymentIntentID
	}
	for _, pi := range intents {
		if pi.BookingID != id {
			continue
		}
		if pi.Purpose == payments.PurposeBalance && pi.ID == b.BalancePaymentIntentID {
			pinned = pi
		}
		if pi.Status != payments.IntentSucceeded {
			continue
		}
		if pi.Purpose == payments.PurposeExtra {
			if pins[pi.SubmissionID] != pi.ID {
				t.Fatal("succeeded extra was never selected")
			}
			extras[pi.SubmissionID] += pi.ReceivedCents
			continue
		}
		if pi.ID != b.BalancePaymentIntentID {
			t.Fatal("succeeded balance was never selected")
		}
		paid += pi.ReceivedCents
		net += pi.ReceivedCents
		refunds, err := e.pay.ListRefunds(ctx, pi.ID)
		if err != nil {
			t.Fatal(err)
		}
		for _, refund := range refunds {
			if refund.Status == payments.RefundSucceeded {
				net -= refund.AmountCents
			}
		}
	}
	cents := bookings.BalanceCents(b.Quote)
	if (paid != 0 && paid != cents) || (b.BalanceStatus == bookings.BalancePaid && paid != cents) {
		t.Fatalf("balance charged %d for %d cents, stored status %s", paid, cents, b.BalanceStatus)
	}
	if (neverCharge && paid != 0) || (b.Status == bookings.StatusCancelled && net != 0) {
		t.Fatalf("cancelled balance charged %d and net is %d", paid, net)
	}
	if pinned.ID != "" {
		status, _, _ := observation(pinned, b.BalanceAttempts)
		if b.BalanceStatus != status {
			t.Fatalf("provider %s, stored %s", pinned.Status, b.BalanceStatus)
		}
	}
	for _, extra := range b.Extras {
		if amount := extras[extra.ID]; (amount != 0 && amount != extra.AmountCents) ||
			(extra.Status == bookings.ExtraPaid) != (amount == extra.AmountCents) {
			t.Fatalf("extra %s charged %d, stored %s at %d cents", extra.ID, amount, extra.Status, extra.AmountCents)
		}
	}
}

func TestMoneyProof(t *testing.T) {
	seeds := 200
	if value := os.Getenv("READYBORROW_MONEY_SEEDS"); value != "" {
		n, err := strconv.Atoi(value)
		if err != nil || n < 1 {
			t.Fatal("invalid READYBORROW_MONEY_SEEDS")
		}
		seeds = n
	}
	for seed := range seeds {
		t.Run(strconv.Itoa(seed), func(t *testing.T) {
			ctx := quietContext()
			e := newEnv()
			store := checkRetiredPins{Store: e.store, pay: e.pay, t: t}
			e.job.Store = store
			engine := Engine{Store: store, Pay: e.pay}
			broken := Engine{Store: failCancelApply{store}, Pay: e.pay}
			rng := rand.New(rand.NewSource(int64(seed))) // #nosec G404 -- deterministic test interleavings
			var ids []string
			for i := range 4 {
				id := e.confirmed(t, yesterday, func(b *bookings.Booking) { b.StripeCustomerID = fmt.Sprintf("cus_proof_%d", i) })
				ids = append(ids, id)
				e.pay.QueueIntentOutcomes(payments.FakeDecline)
				if i == 0 {
					if err := cancelBooking(ctx, engine, id); err != nil {
						t.Fatal(err)
					}
					continue
				}
				e.markDelivered(t, id)
				_, err := Charge(ctx, store, e.pay, nil, bookings.Booking{ID: id}, MaxAttempts)
				if err != nil {
					t.Fatal(err)
				}
				if i == 1 {
					if err := cancelBooking(ctx, broken, id); !errors.Is(err, context.DeadlineExceeded) {
						t.Fatalf("failed cancellation: %v", err)
					}
					b := e.get(t, id)
					pi, err := e.pay.RetrieveIntent(ctx, b.BalancePaymentIntentID)
					if err != nil || b.Status != bookings.StatusDelivered || pi.Status != payments.IntentCanceled {
						t.Fatalf("failed cancellation did not leave a canceled pin: %s, %s, %v", b.Status, pi.Status, err)
					}
				}
			}
			outcomes := []string{"", payments.FakeDecline, payments.FakeAuthenticate, payments.FakeLostResponse, payments.FakeTimeout, payments.FakeProcessing}
			for range 40 {
				e.pay.QueueIntentOutcomes(outcomes[rng.Intn(len(outcomes))])
			}
			var actions []func()
			for _, id := range ids {
				original := e.get(t, id)
				extra := bookings.ExtraCharge{ID: submission, Kind: bookings.ExtraLate, AmountCents: 1200, Status: bookings.ExtraCharging}
				delivered := func() {
					entry := bookings.Transition{From: bookings.StatusConfirmed, To: bookings.StatusDelivered, ExpectedRevision: &original.Revision}
					if e.store.Apply(ctx, id, entry) == nil {
						_, _ = Charge(ctx, store, e.pay, nil, original, MaxAttempts)
					}
				}
				customer := func() {
					pi, err := engine.PayableIntent(ctx, id)
					if err == nil {
						_, _ = e.pay.PayFakeIntent(ctx, pi.ID)
					}
				}
				cancel := func() { _ = cancelBooking(ctx, engine, id) }
				failedCancel := func() { _ = cancelBooking(ctx, broken, id) }
				extraSubmit := func() { _, _ = engine.AddExtra(ctx, id, extra) }
				owner := func() { _, _ = Charge(ctx, store, e.pay, nil, original, 0) }
				ev := payments.Event{
					ID: "evt_stale_" + id, Type: payments.EventIntentFailed, BookingID: id,
					Purpose: payments.PurposeBalance, PaymentIntentID: original.BalancePaymentIntentID,
				}
				replay := func(ev payments.Event) func() {
					return func() {
						if seen, err := e.store.HasEvent(ctx, ev.ID); err == nil && !seen && engine.Webhook(ctx, ev) == nil {
							_, _ = e.store.MarkEvent(ctx, ev.ID)
						}
					}
				}
				oldFailure := replay(ev)
				ev.ID, ev.Type = "evt_success_"+id, payments.EventIntentSucceeded
				success := replay(ev)
				actions = append(actions, delivered, delivered, customer, customer, oldFailure, oldFailure,
					success, cancel, failedCancel, owner, extraSubmit, extraSubmit)
			}
			job := func() { _, _ = e.job.Run(ctx) }
			actions = append(actions, job, job, job, func() { e.pay.Advance(25 * time.Hour) })
			rng.Shuffle(len(actions), func(i, j int) { actions[i], actions[j] = actions[j], actions[i] })
			var workers sync.WaitGroup
			for _, action := range actions {
				workers.Go(func() {
					runtime.Gosched()
					action()
				})
			}
			workers.Wait()
			for idx, id := range ids {
				b := e.get(t, id)
				e.pay.FinishFakeProcessing(b.BalancePaymentIntentID, seed%2 == 0)
				ev := payments.Event{ID: "evt_final", Type: payments.EventIntentSucceeded, BookingID: id,
					Purpose: payments.PurposeBalance, PaymentIntentID: b.BalancePaymentIntentID}
				if err := engine.Webhook(ctx, ev); err != nil {
					t.Fatal(err)
				}
				for _, extra := range b.Extras {
					e.pay.FinishFakeProcessing(extra.PaymentIntentID, seed%2 == 0)
					ev.Purpose, ev.SubmissionID, ev.PaymentIntentID = payments.PurposeExtra, extra.ID, extra.PaymentIntentID
					if err := engine.Webhook(ctx, ev); err != nil {
						t.Fatal(err)
					}
				}
				assertMoney(ctx, t, e, id, idx == 0)
			}
		})
	}
}

type pausedConfirm struct {
	payments.Checkout
	entered, resume chan struct{}
	once            sync.Once
}

func TestFailedCancelApplyAllowsOneReplacement(t *testing.T) {
	ctx := quietContext()
	e := newEnv()
	id := e.delivered(t, yesterday, nil)
	e.pay.QueueIntentOutcomes(payments.FakeDecline)
	if result, err := Charge(ctx, e.store, e.pay, nil, bookings.Booking{ID: id}, 0); err != nil || result != ResultDeclined {
		t.Fatalf("first charge: %s, %v", result, err)
	}
	before := e.get(t, id)
	broken := Engine{Store: failCancelApply{e.store}, Pay: e.pay}
	if err := cancelBooking(ctx, broken, id); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
	log := captureLogs(t)
	ctx = reqlog.WithLogger(ctx, slog.Default())
	if result, err := Charge(ctx, e.store, e.pay, nil, before, 0); err != nil || result != ResultPaid {
		t.Fatalf("replacement charge: %s, %v", result, err)
	}
	after := e.get(t, id)
	if after.BalanceIntentGeneration != 1 || after.BalancePaymentIntentID == before.BalancePaymentIntentID ||
		after.BalanceAttempts != 2 || after.Status != bookings.StatusDelivered {
		t.Fatalf("replacement: %s, generation %d, attempts %d, status %s", after.BalancePaymentIntentID,
			after.BalanceIntentGeneration, after.BalanceAttempts, after.Status)
	}
	input := payments.IntentInput{BookingID: id, Purpose: payments.PurposeBalance,
		CustomerID: after.StripeCustomerID, PaymentMethodID: after.PaymentMethodID, AmountCents: bookings.BalanceCents(after.Quote),
		IdempotencyKey: "balance-pi:" + id + ":1"}
	replayed, err := e.pay.CreateIntent(ctx, input)
	if err != nil || replayed.ID != after.BalancePaymentIntentID {
		t.Fatalf("generation key did not replay the replacement: %s, %v", replayed.ID, err)
	}
	if !strings.Contains(log.String(), `"event":"balance.reconcile"`) || !strings.Contains(log.String(), `"level":"ERROR"`) {
		t.Fatalf("replacement was not logged: %s", log.String())
	}
	if _, err := e.pay.PayFakeIntent(ctx, before.BalancePaymentIntentID); err == nil {
		t.Fatal("the canceled pin could still charge")
	}
	assertMoney(ctx, t, e, id, false)
}

func (p *pausedConfirm) ConfirmIntent(ctx context.Context, in payments.ConfirmIntentInput) (payments.Intent, error) {
	p.once.Do(func() {
		close(p.entered)
		<-p.resume
	})
	return p.Checkout.ConfirmIntent(ctx, in)
}

func TestSharedIntentSurvivesPayPageRacingSavedCard(t *testing.T) {
	ctx := quietContext()
	e := newEnv()
	id := e.delivered(t, yesterday, nil)
	e.pay.QueueIntentOutcomes(payments.FakeDecline)
	if _, err := Charge(ctx, e.store, e.pay, nil, bookings.Booking{ID: id}, 0); err != nil {
		t.Fatal(err)
	}
	p := &pausedConfirm{Checkout: e.pay, entered: make(chan struct{}), resume: make(chan struct{})}
	done := make(chan error, 1)
	go func() {
		_, err := Charge(ctx, e.store, p, nil, bookings.Booking{ID: id}, 0)
		done <- err
	}()
	<-p.entered
	err := func() error {
		pi, err := newEngine(e).PayableIntent(ctx, id)
		if err != nil {
			return err
		}
		_, err = e.pay.PayFakeIntent(ctx, pi.ID)
		return err
	}()
	close(p.resume)
	if err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if e.pay.CreatedCharges() != 1 {
		t.Fatal("both paths must share one successful charge")
	}
	assertMoney(ctx, t, e, id, false)
}

func TestCancelWhileOffSessionConfirmIsInFlight(t *testing.T) {
	ctx := quietContext()
	e := newEnv()
	id := e.delivered(t, yesterday, nil)
	p := &pausedConfirm{Checkout: e.pay, entered: make(chan struct{}), resume: make(chan struct{})}
	done := make(chan error, 1)
	go func() {
		_, err := Charge(ctx, e.store, p, nil, bookings.Booking{ID: id}, 0)
		done <- err
	}()
	<-p.entered
	engine := newEngine(e)
	err := cancelBooking(ctx, engine, id)
	close(p.resume)
	if err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	assertMoney(ctx, t, e, id, true)
}

func TestCancelProcessingPersistsRefundAndFindsItAfterLostResponseAndPruning(t *testing.T) {
	ctx := quietContext()
	e := newEnv()
	id := e.delivered(t, yesterday, nil)
	engine := newEngine(e)
	e.pay.QueueIntentOutcomes(payments.FakeProcessing)
	_, err := Charge(ctx, e.store, e.pay, nil, bookings.Booking{ID: id}, 0)
	if err != nil {
		t.Fatal(err)
	}
	b := e.get(t, id)
	if err := cancelBooking(ctx, engine, id); err != nil {
		t.Fatal(err)
	}
	if got := e.get(t, id).BalanceRefundStatus; got != bookings.BalanceRefundOwed {
		t.Fatalf("refund status = %s", got)
	}
	e.pay.FinishFakeProcessing(b.BalancePaymentIntentID, true)
	e.pay.LoseNextRefundResponse()
	ev := payments.Event{BookingID: id, PaymentIntentID: b.BalancePaymentIntentID, Purpose: payments.PurposeBalance}
	if err := engine.Webhook(ctx, ev); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("webhook should retry: %v", err)
	}
	e.pay.Advance(25 * time.Hour)
	if _, err := e.job.Run(ctx); err != nil {
		t.Fatal(err)
	}
	if got := e.get(t, id).BalanceRefundStatus; got != bookings.BalanceRefundDone || len(e.pay.Refunds()) != 1 {
		t.Fatalf("refund state %s, calls %d", got, len(e.pay.Refunds()))
	}
	assertMoney(ctx, t, e, id, false)
}

type loseIntentPin struct {
	bookings.Store
	lose bool
}

func (s *loseIntentPin) SaveMoney(ctx context.Context, before bookings.Booking, next bookings.MoneyState) error {
	if s.lose && next.IntentID != "" && before.BalancePaymentIntentID == "" {
		s.lose = false
		return context.DeadlineExceeded
	}
	return s.Store.SaveMoney(ctx, before, next)
}

type losePaidRead struct {
	payments.Checkout
	lose bool
}

func (p *losePaidRead) RetrieveIntent(ctx context.Context, id string) (payments.Intent, error) {
	pi, err := p.Checkout.RetrieveIntent(ctx, id)
	if pi.Status == payments.IntentSucceeded && p.lose {
		p.lose = false
		return payments.Intent{}, context.DeadlineExceeded
	}
	return pi, err
}

func TestDailyRetryAfterStripePrunesCreateAndConfirmKeys(t *testing.T) {
	ctx := quietContext()
	e := newEnv()
	id := e.delivered(t, yesterday, nil)
	b := e.get(t, id)
	store := &loseIntentPin{Store: e.store, lose: true}
	if res, _ := Charge(ctx, store, e.pay, nil, b, MaxAttempts); res != ResultAmbiguous {
		t.Fatalf("lost pin returned %s", res)
	}
	intents, err := e.pay.ListIntents(ctx, b.StripeCustomerID)
	if err != nil || len(intents) != 1 {
		t.Fatalf("created %d intents, error %v", len(intents), err)
	}
	e.pay.Advance(25 * time.Hour)
	e.pay.QueueIntentOutcomes(payments.FakeLostResponse)
	p := &losePaidRead{Checkout: e.pay, lose: true}
	if _, err := Charge(ctx, store, p, nil, b, MaxAttempts); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("reconciliation unexpectedly got through: %v", err)
	}
	e.pay.Advance(25 * time.Hour)
	if _, err := e.job.Run(ctx); err != nil {
		t.Fatal(err)
	}
	if got := e.get(t, id); got.BalancePaymentIntentID != intents[0].ID || got.BalanceStatus != bookings.BalancePaid ||
		len(e.pay.Confirmations()) != 1 {
		t.Fatalf("provider intent not recovered: status %s, confirmations %d", got.BalanceStatus, len(e.pay.Confirmations()))
	}
	assertMoney(ctx, t, e, id, false)
}

type pausedList struct {
	payments.Checkout
	entered, resume chan struct{}
}

func (p pausedList) ListIntents(ctx context.Context, id string) ([]payments.Intent, error) {
	intents, err := p.Checkout.ListIntents(ctx, id)
	close(p.entered)
	<-p.resume
	return intents, err
}

func TestAnIntentCreatedAfterTheKeyExpiresCannotReplaceThePin(t *testing.T) {
	ctx := quietContext()
	e := newEnv()
	id := e.delivered(t, yesterday, nil)
	b := e.get(t, id)
	p := pausedList{Checkout: e.pay, entered: make(chan struct{}), resume: make(chan struct{})}
	done := make(chan error, 1)
	go func() {
		_, err := Charge(ctx, e.store, p, nil, b, MaxAttempts)
		done <- err
	}()
	<-p.entered
	_, err := Charge(ctx, e.store, e.pay, nil, b, MaxAttempts)
	e.pay.Advance(25 * time.Hour)
	close(p.resume)
	if err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	intents, err := e.pay.ListIntents(ctx, b.StripeCustomerID)
	if err != nil || len(intents) != 2 {
		t.Fatalf("list = %d, %v", len(intents), err)
	}
	for _, pi := range intents {
		if pi.ID != e.get(t, id).BalancePaymentIntentID && pi.Status != payments.IntentCanceled {
			t.Fatalf("unchosen intent is %s", pi.Status)
		}
	}
	assertMoney(ctx, t, e, id, false)
}
