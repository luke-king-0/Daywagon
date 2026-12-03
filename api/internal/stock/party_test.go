package stock

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"

	"github.com/luke-king-0/Daywagon/api/internal/calendar"
	"github.com/luke-king-0/Daywagon/api/internal/pricing"
)

type captureSeed map[string]map[string]types.AttributeValue

func (c captureSeed) PutItem(_ context.Context, in *dynamodb.PutItemInput, _ ...func(*dynamodb.Options)) (*dynamodb.PutItemOutput, error) {
	id := in.Item["itemId"].(*types.AttributeValueMemberS).Value
	c[id] = in.Item
	return &dynamodb.PutItemOutput{}, nil
}

func TestSeedInventoryIncludesPartyProducts(t *testing.T) {
	got := captureSeed{}
	if err := SeedInventory(context.Background(), got, "inventory", DefaultConfig()); err != nil {
		t.Fatalf("SeedInventory: %v", err)
	}
	want := map[string]struct {
		product string
		owned   string
	}{
		BigTotes:               {"moving-kit", "30"},
		Dollies:                {"moving-kit", "2"},
		Chairs:                 {pricing.Party, "48"},
		Tables6:                {pricing.Party, "8"},
		Coolers:                {pricing.Party, "4"},
		pricing.FourInARow:     {pricing.Party, "1"},
		pricing.StackingBlocks: {pricing.Party, "1"},
	}
	if len(got) != len(want) {
		t.Fatalf("seeded %d rows, want %d", len(got), len(want))
	}
	for sku, w := range want {
		row := got[sku]
		if row == nil {
			t.Fatalf("missing %s", sku)
		}
		if p := row["product"].(*types.AttributeValueMemberS).Value; p != w.product {
			t.Errorf("%s product = %q, want %q", sku, p, w.product)
		}
		if o := row["owned"].(*types.AttributeValueMemberN).Value; o != w.owned {
			t.Errorf("%s owned = %q, want %q", sku, o, w.owned)
		}
	}
}

func TestPartyHoldPeakAndTripPartyDate(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 1, 10, 0, 0, 0, calendar.NewYork())
	m := NewMemoryWithClock(DefaultConfig().Limits, func() time.Time { return now })

	days := calendar.HeldDays("2026-12-11", "2026-12-13", 1)
	trip1 := Trip{PartyDate: "2026-12-12", DropoffDate: "2026-12-11", DropoffWindow: "wkd-1700", PickupDate: "2026-12-13", PickupWindow: "wke-1400", Plan: pricing.PartyPlan}
	id1, err := m.Hold(ctx, HoldReq{Days: days, Need: Need{Chairs: 32, Tables6: 5, Coolers: 2}, ExpiresAt: now.Add(time.Hour), Trip: trip1})
	if err != nil {
		t.Fatalf("hold 1: %v", err)
	}
	info, err := m.Get(ctx, id1)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if info.Trip.PartyDate != "2026-12-12" {
		t.Errorf("PartyDate = %q, want 2026-12-12", info.Trip.PartyDate)
	}

	// Second overlapping party asking for 20 chairs exceeds 48 -> ErrSoldOut.
	trip2 := Trip{PartyDate: "2026-12-12", DropoffDate: "2026-12-11", DropoffWindow: "wkd-1900", PickupDate: "2026-12-14", PickupWindow: "wkd-1700", Plan: pricing.PartyPlan}
	if _, err := m.Hold(ctx, HoldReq{Days: calendar.HeldDays("2026-12-11", "2026-12-14", 1), Need: Need{Chairs: 20, Tables6: 2}, ExpiresAt: now.Add(time.Hour), Trip: trip2}); !errors.Is(err, ErrSoldOut) {
		t.Errorf("overlapping excess chairs: got %v, want ErrSoldOut", err)
	}
	// 16 chairs + 3 tables fits cleanly alongside 32 chairs + 5 tables.
	if _, err := m.Hold(ctx, HoldReq{Days: calendar.HeldDays("2026-12-11", "2026-12-14", 1), Need: Need{Chairs: 16, Tables6: 3}, ExpiresAt: now.Add(time.Hour), Trip: trip2}); err != nil {
		t.Errorf("overlapping fitting party: %v", err)
	}
}

func TestPartySelfReturnClaimsReturnWindowSlot(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 1, 10, 0, 0, 0, calendar.NewYork())
	m := NewMemoryWithClock(DefaultConfig().Limits, func() time.Time { return now })

	trip1 := Trip{
		PartyDate: "2026-12-12", DropoffDate: "2026-12-11", DropoffWindow: "wkd-1700",
		PickupDate: "2026-12-13", PickupWindow: "wke-1400", Plan: pricing.PartyPlan,
		SelfPickup: true, SelfReturn: true,
	}
	slots := TripSlots(trip1)
	if slots[Slot{Date: "2026-12-11", WindowID: "wkd-1700"}] != 1 || slots[Slot{Date: "2026-12-13", WindowID: "wke-1400"}] != 1 {
		t.Fatalf("party self-return TripSlots = %v, want both pickup and return windows", slots)
	}
	if _, err := m.Hold(ctx, HoldReq{Days: calendar.HeldDays("2026-12-11", "2026-12-13", 1), Need: Need{Chairs: 16, Tables6: 2}, ExpiresAt: now.Add(time.Hour), Trip: trip1}); err != nil {
		t.Fatalf("hold 1: %v", err)
	}
	// Another booking sharing the same return window must hit ErrWindowFull.
	trip2 := Trip{
		PartyDate: "2026-12-12", DropoffDate: "2026-12-11", DropoffWindow: "wkd-1900",
		PickupDate: "2026-12-13", PickupWindow: "wke-1400", Plan: pricing.PartyPlan,
		SelfPickup: true, SelfReturn: true,
	}
	if _, err := m.Hold(ctx, HoldReq{Days: calendar.HeldDays("2026-12-11", "2026-12-13", 1), Need: Need{Chairs: 16, Tables6: 2}, ExpiresAt: now.Add(time.Hour), Trip: trip2}); !errors.Is(err, ErrWindowFull) {
		t.Errorf("second hold in same party self-return window: got %v, want ErrWindowFull", err)
	}
}
