package bookings

import (
	"errors"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"
)

var confirmationTestNow = time.Date(2026, 12, 1, 9, 30, 0, 0, time.UTC)

func TestConfirmationQueuedOnlyOnPaidTransition(t *testing.T) {
	for backend, makeStore := range map[string]func() Store{
		"memory": func() Store {
			m := NewMemory()
			m.SetNow(func() time.Time { return confirmationTestNow })
			return m
		},
		"aws": func() Store { return newTestAWS(&fakeDDB{}) },
	} {
		for _, tc := range []struct {
			name       string
			from, to   string
			deposit    string
			wantQueued bool
		}{
			{"standard paid", StatusPendingPayment, StatusConfirmed, "pi_standard", true},
			{"reviewed saved card paid", StatusPendingReview, StatusConfirmed, "pi_reviewed", true},
			{"reviewed pay-link paid", StatusAwaitingPayment, StatusConfirmed, "pi_paylink", true},
			{"fake paid", StatusPendingPayment, StatusConfirmed, "pi_fake_123", true},
			{"card saved for review", StatusPendingReview, StatusPendingReview, "", false},
			{"approval sends pay link", StatusPendingReview, StatusAwaitingPayment, "", false},
			{"unpaid", StatusPendingPayment, StatusConfirmed, "", false},
			{"historical confirmed row", StatusConfirmed, StatusConfirmed, "pi_historical", false},
		} {
			t.Run(backend+"/"+tc.name, func(t *testing.T) {
				store := makeStore()
				queue := store.(ConfirmationStore)
				b := sample()
				b.Status = tc.from
				seedHoldIfAWS(store, b.HoldID, b.Trip)
				id, err := store.Create(ctx, b, "")
				if err != nil {
					t.Fatal(err)
				}
				if due, err := queue.DueConfirmations(ctx, confirmationTestNow, 10); len(due) > 0 || err != nil {
					t.Fatalf("create queued mail: %v, %v", due, err)
				}
				var payment *PaymentFields
				if tc.deposit != "" {
					payment = &PaymentFields{DepositPaymentIntentID: tc.deposit, DepositPaidAt: confirmationTestNow.Format(time.RFC3339)}
				}
				if err := store.Apply(ctx, id, Transition{From: b.Status, To: tc.to, Payment: payment}); err != nil {
					t.Fatal(err)
				}
				due, err := queue.DueConfirmations(ctx, confirmationTestNow, 10)
				if err != nil || (len(due) == 1) != tc.wantQueued {
					t.Fatalf("queued jobs: %v, %v", due, err)
				}
				if !tc.wantQueued {
					return
				}
				if err := store.Apply(ctx, id, Transition{From: b.Status, To: tc.to, Payment: payment}); !errors.Is(err, ErrWrongStatus) {
					t.Fatalf("repeated status transition: %v", err)
				}
				// Subsequent edits must not change the pending receipt or create another one.
				if err := store.SetPayment(ctx, id, PaymentFields{DepositPaymentIntentID: "pi_later_edit"}); err != nil {
					t.Fatal(err)
				}
				if m, ok := store.(*Memory); ok {
					before := DatesOf(b.Trip)
					after := before
					after.DropoffDate, after.PickupDate = before.DropoffDate.AddDays(7), before.PickupDate.AddDays(7)
					if err := m.Reschedule(ctx, id, Reschedule{From: before, To: after}); err != nil {
						t.Fatal(err)
					}
				}
				snap, claimed, err := queue.ClaimConfirmation(ctx, due[0], confirmationTestNow, confirmationTestNow.Add(2*time.Minute))
				if err != nil || !claimed || snap.ID != id || snap.DepositPaymentIntentID != tc.deposit || snap.DepositPaidAt != payment.DepositPaidAt {
					t.Fatalf("claim = %+v %v %v", snap, claimed, err)
				}
				if snap.Booking().Contact.Phone != "" || snap.Booking().Contact.Notes != "" || snap.Quote.TotalCents != b.Quote.TotalCents || snap.Trip != b.Trip {
					t.Fatalf("wrong/private facts in snapshot: %+v", snap)
				}
				if _, won, err := queue.ClaimConfirmation(ctx, due[0], confirmationTestNow, confirmationTestNow.Add(2*time.Minute)); won || err != nil {
					t.Fatalf("duplicate claim: %v %v", won, err)
				}
			})
		}
	}
}

func TestAWSConfirmationAtomicAndPrivateCapture(t *testing.T) {
	f := &fakeDDB{}
	a := newTestAWS(f)
	b := sample()
	seedHoldIfAWS(a, b.HoldID, b.Trip)
	id, err := a.Create(ctx, b, "")
	if err != nil {
		t.Fatal(err)
	}
	transition := Transition{From: b.Status, To: StatusConfirmed,
		Payment: &PaymentFields{DepositPaymentIntentID: "pi_winner", DepositPaidAt: confirmationTestNow.Format(time.RFC3339)}}
	boom := errors.New("booking transaction unavailable")
	f.txErrs = []error{boom}
	if err := a.Apply(ctx, id, transition); !errors.Is(err, boom) {
		t.Fatalf("confirmation transaction: %v", err)
	}
	rowKey := f.keyOf("schedule", confirmationKey(confirmationQueue, id))
	if b, _ := a.Get(ctx, id); b.Status != StatusPendingPayment || f.items[rowKey] != nil {
		t.Fatal("failure committed half of the transaction")
	}
	if err := a.Apply(ctx, id, transition); err != nil {
		t.Fatal(err)
	}
	var snap ConfirmationSnapshot
	if err := needMap(f.items[rowKey], "confirmationSnapshot", &snap); err != nil || snap.DepositPaymentIntentID != "pi_winner" {
		t.Fatalf("missing committed confirmation snapshot: %v, %+v", err, snap)
	}
	if _, won, err := a.ClaimConfirmation(ctx, ConfirmationDue{BookingID: id}, confirmationTestNow, confirmationTestNow.Add(time.Minute)); !won || err != nil {
		t.Fatal(won, err)
	}
	capture := &ConfirmationCapture{To: "pat@example.com", Subject: "Booking confirmed", Body: "Private receipt"}
	result := ConfirmationResult{State: ConfirmationCaptured, Capture: capture}
	if done, err := a.FinishConfirmation(ctx, id, 1, confirmationTestNow, result); !done || err != nil {
		t.Fatal(done, err)
	}
	if f.items[rowKey] != nil {
		t.Fatal("capture didn't drain the queue")
	}
	bookRow := f.items[f.keyOf("bookings", key(id))]
	var got ConfirmationCapture
	if err := needMap(bookRow, "confirmationCapture", &got); err != nil || got != *capture {
		t.Fatalf("capture not retrievable: %+v, %v", got, err)
	}
	if done, err := a.FinishConfirmation(ctx, id, 1, confirmationTestNow, result); done || err != nil {
		t.Fatal("duplicate finish", done, err)
	}
}

func TestAWSConfirmationExpiredClaimRetainsOriginalSnapshot(t *testing.T) {
	f := &fakeDDB{}
	a := newTestAWS(f)
	b := sample()
	seedHoldIfAWS(a, b.HoldID, b.Trip)
	id, err := a.Create(ctx, b, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Apply(ctx, id, Transition{From: b.Status, To: StatusConfirmed,
		Payment: &PaymentFields{DepositPaymentIntentID: "pi_winner", DepositPaidAt: confirmationTestNow.Format(time.RFC3339)}}); err != nil {
		t.Fatal(err)
	}
	recoverAt := confirmationTestNow.Add(time.Minute)
	if _, won, err := a.ClaimConfirmation(ctx, ConfirmationDue{BookingID: id}, confirmationTestNow, recoverAt); !won || err != nil {
		t.Fatal(won, err)
	}
	early := confirmationKey(confirmationQueue, "00000")
	// DynamoDB filters after paginating. A page containing a future job cannot hide the expired claim.
	f.items[f.keyOf("schedule", early)] = map[string]types.AttributeValue{
		"serviceMonth": early["serviceMonth"], "stopId": early["stopId"], "confirmationDueAt": num(recoverAt.Add(time.Hour).Unix()),
	}
	f.pageSize = 1
	if jobs, err := a.DueConfirmations(ctx, recoverAt, 1); err != nil || len(jobs) != 1 || !jobs[0].Sending || jobs[0].Attempt != 1 || jobs[0].BookingID != id {
		t.Fatalf("recovery due: %+v, %v", jobs, err)
	}
	outcome := ConfirmationResult{State: ConfirmationAttention, Failure: "interrupted_send"}
	if done, err := a.FinishConfirmation(ctx, id, 1, recoverAt, outcome); !done || err != nil {
		t.Fatal(done, err)
	}
	if jobs, err := a.DueConfirmations(ctx, recoverAt, 10); err != nil || len(jobs) != 0 {
		t.Fatalf("attention row still due: %v, %v", jobs, err)
	}
	attention := f.items[f.keyOf("schedule", confirmationKey(confirmationAttention, id))]
	var original ConfirmationSnapshot
	if err := needMap(attention, "confirmationSnapshot", &original); err != nil || original.DepositPaymentIntentID != "pi_winner" {
		t.Fatalf("lost failed snapshot: %+v, %v", original, err)
	}
}
