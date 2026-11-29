package pricing

import (
	"errors"
	"math"
	"reflect"
	"testing"
)

var hub = Point{39.028, -84.218}

// at returns a point miles due north of the hub.
func at(miles float64) *Point {
	return &Point{hub.Lat + miles/(earthRadiusMiles*math.Pi/180), hub.Lng}
}

func base(pickup *Point) Input {
	return Input{Hub: hub, Dropoff: *at(0), Pickup: pickup, Plan: "1w"}
}

func lineByCode(r Result, code string) (Line, bool) {
	for _, l := range r.Lines {
		if l.Code == code {
			return l, true
		}
	}
	return Line{}, false
}

func TestQuoteBaseNoDistance(t *testing.T) {
	r, err := Quote(DefaultConfig(), base(at(0)))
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
		name     string
		raw      float64
		billable int
		fee      int64
		display  float64
	}{
		{"zero", 0, 0, 0, 0},
		{"inside free", 9.2, 0, 0, 9.2},
		{"exactly 10.0", 10.0, 0, 0, 10},
		{"10.01", 10.01, 1, 200, 10},
		{"14.0", 14.0, 4, 800, 14},
		{"13.2 rounds up", 13.2, 4, 800, 13.2},
		{"far", 40.5, 31, 6200, 40.5},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := newTrip(cfg, "pickup", tt.raw)
			if got.BillableMiles != tt.billable || got.FeeCents != tt.fee || got.Miles != tt.display {
				t.Fatalf("got %+v", got)
			}
		})
	}
}

func TestQuoteDistanceThroughPoints(t *testing.T) {
	tests := []struct {
		name     string
		miles    float64
		billable int
		fee      int64
	}{
		{"10.01 mi", 10.01, 1, 200},
		{"14 mi", 14, 4, 800},
		{"9 mi", 9, 0, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if raw := Miles(hub, *at(tt.miles)); math.Abs(raw-tt.miles) > 1e-6 {
				t.Fatalf("helper built %v mi, want %v", raw, tt.miles)
			}
			r, err := Quote(DefaultConfig(), base(at(tt.miles)))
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
	r, err := Quote(DefaultConfig(), base(at(14)))
	if err != nil {
		t.Fatal(err)
	}
	l, _ := lineByCode(r, "pickup_distance")
	if l.Why != "Pickup: 14.0 mi, 4 mi past free delivery" || r.SubtotalCents != 13900+800 {
		t.Fatalf("line %+v subtotal %d", l, r.SubtotalCents)
	}
	if _, ok := lineByCode(r, "dropoff_distance"); ok {
		t.Fatal("dropoff at the hub must have no distance line")
	}
}

func TestNeedsReview(t *testing.T) {
	cfg := DefaultConfig()
	for _, tt := range []struct {
		raw  float64
		want bool
	}{{24.99, false}, {25.0, false}, {25.01, true}} {
		pt := at(tt.raw)
		// at() round-trips through haversine and can land an ulp over; nudge it back so 25.0 is exact.
		for tt.raw == cfg.ReviewMiles && Miles(hub, *pt) > tt.raw {
			pt.Lat -= 1e-12
		}
		r, err := Quote(cfg, base(pt))
		if err != nil || r.NeedsReview != tt.want {
			t.Errorf("raw %v: err %v review %v, want %v", tt.raw, err, r.NeedsReview, tt.want)
		}
	}
	for _, tt := range []struct {
		name  string
		miles float64
		want  bool
	}{{"25.5 mi", 25.5, true}, {"24 mi", 24, false}, {"500 mi still prices", 500, true}} {
		t.Run(tt.name, func(t *testing.T) {
			r, err := Quote(cfg, base(at(tt.miles)))
			if err != nil || r.NeedsReview != tt.want {
				t.Fatalf("err %v review %v", err, r.NeedsReview)
			}
		})
	}
	// Review on the drop-off trip alone also counts.
	in := base(at(0))
	in.Dropoff = *at(30)
	if r, err := Quote(cfg, in); err != nil || !r.NeedsReview {
		t.Fatalf("dropoff review: %v %v", r.NeedsReview, err)
	}
}

func TestSelfReturn(t *testing.T) {
	in := base(nil)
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
	in := base(at(0))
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
	in := base(at(0))
	in.AddOns.DollyPacks = 1
	r, _ := Quote(DefaultConfig(), in)
	l, _ := lineByCode(r, "dollies")
	if l.Label != "+1 dolly" || l.Why != "Extra dolly" {
		t.Fatalf("%+v", l)
	}
}

func TestValidation(t *testing.T) {
	nan, inf := math.NaN(), math.Inf(1)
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
		{"missing pickup", func(i *Input) { i.Pickup = nil }, ErrPickupRequired},
		{"dropoff NaN", func(i *Input) { i.Dropoff.Lat = nan }, ErrInvalidLocation},
		{"dropoff Inf", func(i *Input) { i.Dropoff.Lng = inf }, ErrInvalidLocation},
		{"dropoff lat 91", func(i *Input) { i.Dropoff.Lat = 91 }, ErrInvalidLocation},
		{"dropoff lng -181", func(i *Input) { i.Dropoff.Lng = -181 }, ErrInvalidLocation},
		{"pickup lat out", func(i *Input) { i.Pickup = &Point{-90.5, 0} }, ErrInvalidLocation},
		{"pickup NaN", func(i *Input) { i.Pickup = &Point{0, nan} }, ErrInvalidLocation},
		{"hub NaN", func(i *Input) { i.Hub.Lat = nan }, ErrInvalidLocation},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			in := base(at(1))
			tt.mut(&in)
			if _, err := Quote(DefaultConfig(), in); !errors.Is(err, tt.want) {
				t.Fatalf("err = %v, want %v", err, tt.want)
			}
		})
	}
}

func TestValidBoundaries(t *testing.T) {
	in := base(&Point{-90, 180})
	in.Dropoff = Point{90, -180}
	if _, err := Quote(DefaultConfig(), in); err != nil {
		t.Fatalf("edge coordinates must be valid: %v", err)
	}
}

func TestSelfReturnIgnoresPickup(t *testing.T) {
	in := base(&Point{999, 999})
	in.SelfReturn = true
	if r, err := Quote(DefaultConfig(), in); err != nil || len(r.Trips) != 1 {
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
	r, err := Quote(cfg, base(at(0)))
	if err != nil || r.TaxCents != 14 || r.TotalCents != 214 || r.DueLaterCents != 214 {
		t.Fatalf("via Quote: %+v %v", r, err)
	}
}

func TestTotalBelowDeposit(t *testing.T) {
	cfg := DefaultConfig()
	cfg.BaseCents = 1000
	if _, err := Quote(cfg, base(at(0))); !errors.Is(err, ErrTotalBelowDeposit) {
		t.Fatalf("err = %v", err)
	}
}

func TestDeterministic(t *testing.T) {
	in := base(at(14))
	in.AddOns = AddOns{1, 2, 3}
	a, err1 := Quote(DefaultConfig(), in)
	b, err2 := Quote(DefaultConfig(), in)
	if err1 != nil || err2 != nil || !reflect.DeepEqual(a, b) {
		t.Fatalf("results differ:\n%+v\n%+v", a, b)
	}
}
