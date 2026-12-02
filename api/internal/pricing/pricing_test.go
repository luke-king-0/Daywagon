package pricing

import (
	"errors"
	"reflect"
	"strings"
	"testing"
)

// base is a round trip with the given per-trip road miles.
func base(drop float64, pickup *float64) Input {
	return Input{DropoffMiles: drop, PickupMiles: pickup, Plan: "1w"}
}

func mi(v float64) *float64 { return &v }

func lineByCode(r Result, code string) (Line, bool) {
	for _, l := range r.Lines {
		if l.Code == code {
			return l, true
		}
	}
	return Line{}, false
}

func TestQuoteBaseNoDistance(t *testing.T) {
	r, err := Quote(DefaultConfig(), base(0, mi(0)))
	if err != nil {
		t.Fatal(err)
	}
	// 13900 + 6.75% = 938.25 -> 938
	if r.SubtotalCents != 13900 || r.TaxCents != 938 || r.TotalCents != 14838 || r.DepositCents != 2500 || r.DueLaterCents != 12338 {
		t.Fatalf("totals: %+v", r)
	}
	if len(r.Lines) != 1 || r.Lines[0].Code != "base" || r.NeedsReview || r.PricingVersion == "" {
		t.Fatalf("result: %+v", r)
	}
	if len(r.Trips) != 2 || r.Trips[0].Kind != "dropoff" || r.Trips[1].Kind != "pickup" {
		t.Fatalf("trips: %+v", r.Trips)
	}
}

func TestBillableMiles(t *testing.T) {
	cfg := DefaultConfig()
	tests := []struct {
		name      string
		raw       float64
		billed    int
		billable  int
		fee       int64
		roadMiles float64
	}{
		{"zero", 0, 0, 0, 0, 0},
		{"inside free", 9.2, 10, 0, 0, 9.2},
		{"exactly 12.0", 12.0, 12, 0, 0, 12},
		{"12.01 bills 1", 12.01, 13, 1, 200, 12},
		{"14.0", 14.0, 14, 2, 400, 14},
		{"20.2 rounds up", 20.2, 21, 9, 1800, 20.2},
		{"far", 40.5, 41, 29, 5800, 40.5},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := newTrip(cfg, "pickup", tt.raw)
			if got.BilledMiles != tt.billed || got.BillableMiles != tt.billable || got.FeeCents != tt.fee || got.RoadMiles != tt.roadMiles {
				t.Fatalf("got %+v", got)
			}
		})
	}
}

func TestQuoteDistanceLines(t *testing.T) {
	tests := []struct {
		name     string
		miles    float64
		billable int
		fee      int64
	}{
		{"12.0 mi", 12, 0, 0},
		{"12.01 mi", 12.01, 1, 200},
		{"14 mi", 14, 2, 400},
		{"9 mi", 9, 0, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r, err := Quote(DefaultConfig(), base(0, mi(tt.miles)))
			if err != nil {
				t.Fatal(err)
			}
			tr := r.Trips[1]
			if tr.BillableMiles != tt.billable || tr.FeeCents != tt.fee {
				t.Fatalf("trip %+v", tr)
			}
			l, ok := lineByCode(r, "pickup_distance")
			if ok != (tt.fee > 0) || (ok && l.AmountCents != tt.fee) {
				t.Fatalf("distance line %+v ok=%v", l, ok)
			}
		})
	}
}

func TestPickupWhyAndSubtotal(t *testing.T) {
	r, err := Quote(DefaultConfig(), base(0, mi(20.4)))
	if err != nil {
		t.Fatal(err)
	}
	l, _ := lineByCode(r, "pickup_distance")
	if l.Label != "Collection distance" || l.Why != "Collection: 21 road mi, 9 mi beyond included mileage" || r.SubtotalCents != 13900+1800 {
		t.Fatalf("line %+v subtotal %d", l, r.SubtotalCents)
	}
	if _, ok := lineByCode(r, "dropoff_distance"); ok {
		t.Fatal("dropoff at the hub must have no distance line")
	}
}

func TestNeedsReview(t *testing.T) {
	cfg := DefaultConfig()
	for _, tt := range []struct {
		miles float64
		want  bool
	}{{24, false}, {29.99, false}, {30.0, false}, {30.01, true}, {500, true}} {
		r, err := Quote(cfg, base(0, mi(tt.miles)))
		if err != nil || r.NeedsReview != tt.want {
			t.Errorf("pickup %v: err %v review %v, want %v", tt.miles, err, r.NeedsReview, tt.want)
		}
	}
	// Review on the drop-off trip alone also counts, and still prices.
	r, err := Quote(cfg, base(30.01, mi(0)))
	if err != nil || !r.NeedsReview || r.Trips[0].BilledMiles != 31 || r.Trips[0].FeeCents != 3800 {
		t.Fatalf("dropoff review: %+v %v", r, err)
	}
}

func TestTripNeedsReview(t *testing.T) {
	cfg := DefaultConfig()
	for _, tt := range []struct {
		name         string
		drop, pickup float64
		wantDrop     bool
		wantPickup   bool
	}{
		{"both over", 31, 40, true, true},
		{"only pickup over", 5, 30.01, false, true},
		{"neither", 5, 30, false, false},
	} {
		r, err := Quote(cfg, base(tt.drop, mi(tt.pickup)))
		if err != nil || len(r.Trips) != 2 {
			t.Fatalf("%s: %v %+v", tt.name, err, r)
		}
		if r.Trips[0].NeedsReview != tt.wantDrop || r.Trips[1].NeedsReview != tt.wantPickup ||
			r.NeedsReview != (tt.wantDrop || tt.wantPickup) {
			t.Errorf("%s: trips %v/%v top %v", tt.name, r.Trips[0].NeedsReview, r.Trips[1].NeedsReview, r.NeedsReview)
		}
	}
}

func TestSelfReturn(t *testing.T) {
	in := base(0, nil)
	in.SelfReturn = true
	r, err := Quote(DefaultConfig(), in)
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Trips) != 1 || r.Trips[0].Kind != "dropoff" {
		t.Fatalf("trips: %+v", r.Trips)
	}
	l, ok := lineByCode(r, "self_return")
	if !ok || l.AmountCents != -2000 || r.SubtotalCents != 11900 {
		t.Fatalf("line %+v subtotal %d", l, r.SubtotalCents)
	}
}

func TestPlanAndAddOns(t *testing.T) {
	in := base(0, mi(0))
	in.Plan = "2w"
	in.AddOns = AddOns{BigTotePacks: 2, SmallTotePacks: 1, DollyPacks: 3}
	r, err := Quote(DefaultConfig(), in)
	if err != nil {
		t.Fatal(err)
	}
	want := []Line{
		{Code: "base", AmountCents: 13900},
		{Code: "plan_2w", AmountCents: 4000},
		{Code: "big_totes", AmountCents: 4000},
		{Code: "small_totes", AmountCents: 1500},
		{Code: "dollies", AmountCents: 3000},
	}
	if len(r.Lines) != len(want) {
		t.Fatalf("lines: %+v", r.Lines)
	}
	labels := []string{"Starter kit (20 big + 5 small totes, dolly)", "2-week rental", "+10 big totes", "+5 small totes", "+3 dollies"}
	whys := []string{"Includes delivery within the free miles", "One extra week", "2 packs of 5", "1 pack of 5", "Extra dollies"}
	for i := range labels {
		if r.Lines[i].Label != labels[i] || r.Lines[i].Why != whys[i] {
			t.Fatalf("line %d text: %q / %q", i, r.Lines[i].Label, r.Lines[i].Why)
		}
	}
	for i, w := range want {
		if r.Lines[i].Code != w.Code || r.Lines[i].AmountCents != w.AmountCents || r.Lines[i].Label == "" || r.Lines[i].Why == "" {
			t.Fatalf("line %d: %+v, want %+v", i, r.Lines[i], w)
		}
	}
	if r.SubtotalCents != 26400 {
		t.Fatalf("subtotal %d", r.SubtotalCents)
	}
}

func TestSingleDolly(t *testing.T) {
	in := base(0, mi(0))
	in.AddOns.DollyPacks = 1
	r, _ := Quote(DefaultConfig(), in)
	l, _ := lineByCode(r, "dollies")
	if l.Label != "+1 dolly" || l.Why != "Extra dolly" {
		t.Fatalf("%+v", l)
	}
}

func TestValidation(t *testing.T) {
	tests := []struct {
		name string
		mut  func(*Input)
		want error
	}{
		{"unknown plan", func(i *Input) { i.Plan = "3w" }, ErrInvalidPlan},
		{"empty plan", func(i *Input) { i.Plan = "" }, ErrInvalidPlan},
		{"negative packs", func(i *Input) { i.AddOns.BigTotePacks = -1 }, ErrInvalidAddOns},
		{"too many big", func(i *Input) { i.AddOns.BigTotePacks = 11 }, ErrInvalidAddOns},
		{"too many small", func(i *Input) { i.AddOns.SmallTotePacks = 11 }, ErrInvalidAddOns},
		{"too many dollies", func(i *Input) { i.AddOns.DollyPacks = 11 }, ErrInvalidAddOns},
		{"missing pickup", func(i *Input) { i.PickupMiles = nil }, ErrPickupRequired},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			in := base(1, mi(1))
			tt.mut(&in)
			if _, err := Quote(DefaultConfig(), in); !errors.Is(err, tt.want) {
				t.Fatalf("err = %v, want %v", err, tt.want)
			}
		})
	}
}

func TestSelfReturnIgnoresPickup(t *testing.T) {
	in := base(0, mi(99))
	in.SelfReturn = true
	if r, err := Quote(DefaultConfig(), in); err != nil || len(r.Trips) != 1 || r.NeedsReview {
		t.Fatalf("err %v trips %+v", err, r.Trips)
	}
}

func TestTaxHalfUp(t *testing.T) {
	tests := []struct {
		name     string
		subtotal int64
		want     int64
	}{
		{"exact .5 rounds up", 200, 14}, // 13.5
		{"just under .5", 199, 13},      // 13.4325
		{"just over .5", 201, 14},       // 13.5675
		{"zero", 0, 0},
		{"default base", 13900, 938}, // 938.25
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := taxHalfUp(tt.subtotal, 675); got != tt.want {
				t.Fatalf("tax(%d) = %d, want %d", tt.subtotal, got, tt.want)
			}
		})
	}
	cfg := DefaultConfig()
	cfg.BaseCents = 200
	cfg.DepositCents = 0
	r, err := Quote(cfg, base(0, mi(0)))
	if err != nil || r.TaxCents != 14 || r.TotalCents != 214 || r.DueLaterCents != 214 {
		t.Fatalf("via Quote: %+v %v", r, err)
	}
}

func TestTotalBelowDeposit(t *testing.T) {
	cfg := DefaultConfig()
	cfg.BaseCents = 1000
	if _, err := Quote(cfg, base(0, mi(0))); !errors.Is(err, ErrTotalBelowDeposit) {
		t.Fatalf("err = %v", err)
	}
}

func TestDeterministic(t *testing.T) {
	in := base(14.5, mi(21.2))
	in.AddOns = AddOns{1, 2, 3}
	a, err1 := Quote(DefaultConfig(), in)
	b, err2 := Quote(DefaultConfig(), in)
	if err1 != nil || err2 != nil || !reflect.DeepEqual(a, b) {
		t.Fatalf("results differ:\n%+v\n%+v", a, b)
	}
}

func TestFourDeliveryCombinations(t *testing.T) {
	tests := []struct {
		name                string
		pickupSelf, retSelf bool
		subtotal            int64
		codes               []string
		trips               []string
	}{
		{"both doorstep", false, false, 13900, []string{"base"}, []string{"dropoff", "pickup"}},
		{"self-pickup, doorstep collection", true, false, 12900, []string{"base", "self_pickup"}, []string{"pickup"}},
		{"doorstep delivery, self-return", false, true, 11900, []string{"base", "self_return"}, []string{"dropoff"}},
		{"both self-service", true, true, 10900, []string{"base", "self_pickup", "self_return"}, []string{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			in := Input{SelfPickup: tt.pickupSelf, SelfReturn: tt.retSelf, Plan: "1w"}
			if !tt.retSelf {
				in.PickupMiles = mi(0)
			}
			r, err := Quote(DefaultConfig(), in)
			if err != nil {
				t.Fatal(err)
			}
			if r.SubtotalCents != tt.subtotal {
				t.Fatalf("subtotal = %d, want %d", r.SubtotalCents, tt.subtotal)
			}
			var codes, trips []string
			for _, l := range r.Lines {
				codes = append(codes, l.Code)
			}
			trips = []string{}
			for _, tr := range r.Trips {
				trips = append(trips, tr.Kind)
			}
			if !reflect.DeepEqual(codes, tt.codes) || !reflect.DeepEqual(trips, tt.trips) {
				t.Fatalf("codes %v trips %v", codes, trips)
			}
		})
	}
	if c := DefaultConfig(); c.BaseCents-c.SelfPickupDiscountCents-c.SelfReturnDiscountCents != 10900 || c.SelfPickupDiscountCents != 1000 {
		t.Fatalf("credits: %+v", c)
	}
}

func TestSelfPickupSkipsDropoffMilesAndReview(t *testing.T) {
	in := Input{DropoffMiles: 99, PickupMiles: mi(20.4), SelfPickup: true, Plan: "1w"}
	r, err := Quote(DefaultConfig(), in)
	if err != nil {
		t.Fatal(err)
	}
	// Only the pickup leg's 9 billable miles are charged: 13900 - 1000 + 1800.
	if r.NeedsReview || len(r.Trips) != 1 || r.Trips[0].Kind != "pickup" || r.SubtotalCents != 13900-1000+1800 {
		t.Fatalf("result: %+v", r)
	}
}

func TestStopLabelsUseDeliveryAndCollection(t *testing.T) {
	r, err := Quote(DefaultConfig(), base(15, mi(20.4)))
	if err != nil {
		t.Fatal(err)
	}
	if l, ok := lineByCode(r, "dropoff_distance"); !ok || l.Label != "Delivery distance" {
		t.Fatalf("dropoff line: %+v", l)
	}
	r, err = Quote(DefaultConfig(), Input{SelfPickup: true, SelfReturn: true, Plan: "1w"})
	if err != nil {
		t.Fatal(err)
	}
	sp, _ := lineByCode(r, "self_pickup")
	sr, _ := lineByCode(r, "self_return")
	if sp.Label != "You pick it up at our spot" || sr.Label != "You return it to our spot" {
		t.Fatalf("self lines: %+v %+v", sp, sr)
	}
	// 18b B4: nobody delivers a self-pickup kit, so the kit line never mentions delivery.
	if base, _ := lineByCode(r, "base"); strings.Contains(base.Why, "delivery") || base.Why == "" {
		t.Fatalf("self-pickup base line says %q", base.Why)
	}
}

func TestFourDayPlan(t *testing.T) {
	in := Input{DropoffMiles: 0, PickupMiles: mi(0), Plan: "4d"}
	r, err := Quote(DefaultConfig(), in)
	if err != nil {
		t.Fatal(err)
	}
	// $109 base = $139 - $30; 6.75% tax on 10900 = 735.75 -> 736; total = 11636.
	if r.SubtotalCents != 10900 || r.TaxCents != 736 || r.TotalCents != 11636 || r.DepositCents != 2500 || r.DueLaterCents != 9136 {
		t.Fatalf("4d totals: %+v", r)
	}
	l, ok := lineByCode(r, "plan_4d")
	if !ok || l.Label != "4-day rental" || l.AmountCents != -3000 || l.Why == "" {
		t.Fatalf("plan_4d line: %+v ok=%v", l, ok)
	}
	// Self-pickup + self-return on 4d: 10900 - 1000 - 2000 = 7900, still above $25 deposit.
	r2, err := Quote(DefaultConfig(), Input{SelfPickup: true, SelfReturn: true, Plan: "4d"})
	if err != nil || r2.SubtotalCents != 7900 {
		t.Fatalf("4d self-service: %+v %v", r2, err)
	}
}
