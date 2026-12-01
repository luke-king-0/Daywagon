package bookings

import (
	"errors"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"

	"github.com/luke-king-0/ReadyBorrow/api/internal/schedule"
	"github.com/luke-king-0/ReadyBorrow/api/internal/stock"
)

func TestCreateFencesBlockInsertedAfterHoldRead(t *testing.T) {
	for _, tc := range []struct {
		name                          string
		selfReturn, wholeDay, blocked bool
	}{
		{"collection window", false, false, true},
		{"self-return on blocked day", true, true, true},
		{"self-return despite window block", true, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := &fakeDDB{}
			a := newTestAWS(f)
			b := sample()
			b.SelfReturn = tc.selfReturn
			f.seedHold(b.HoldID, stock.StatusPending, a.now().Add(time.Hour), b.Trip)
			f.beforeTx = func(f *fakeDDB) {
				key := schedule.AvailabilityKey(b.Trip.PickupDate)
				attr := "fullDay"
				if !tc.wholeDay {
					attr = schedule.WindowBlockAttribute(b.Trip.PickupWindow)
				}
				key[attr] = &types.AttributeValueMemberBOOL{Value: true}
				f.items[f.keyOf("schedule", key)] = key
			}
			id, err := a.Create(ctx, b, "")
			if !tc.blocked {
				if err != nil || id == "" {
					t.Fatalf("Create = %q, %v", id, err)
				}
				return
			}
			if id != "" || !errors.Is(err, stock.ErrDateBlocked) {
				t.Fatalf("Create = %q, %v", id, err)
			}
			if _, err := a.HoldOwner(ctx, b.HoldID); !errors.Is(err, ErrNotFound) {
				t.Fatalf("failed create claimed the hold: %v", err)
			}
			for k := range f.items {
				if len(k) >= len("bookings|") && k[:len("bookings|")] == "bookings|" {
					t.Fatalf("failed create persisted %q", k)
				}
			}
		})
	}
}

func TestCreateRequiresNewHoldForUnclaimedLegacyTrip(t *testing.T) {
	f := &fakeDDB{}
	a := newTestAWS(f)
	b := sample()
	f.seedHold(b.HoldID, stock.StatusPending, a.now().Add(time.Hour), b.Trip)
	delete(f.items["holds|"+b.HoldID], "slotKeys")
	if id, err := a.Create(ctx, b, ""); id != "" || !errors.Is(err, ErrHoldNotPending) || len(f.txs) != 0 {
		t.Fatalf("legacy Create = %q, %v; transactions %d", id, err, len(f.txs))
	}
}
