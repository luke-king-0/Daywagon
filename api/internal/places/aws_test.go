package places

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/aws/aws-sdk-go-v2/service/geoplaces"
	"github.com/aws/aws-sdk-go-v2/service/geoplaces/types"
	"github.com/aws/smithy-go"
)

type fakeClient struct {
	acIn  *geoplaces.AutocompleteInput
	acOut *geoplaces.AutocompleteOutput
	gpIn  *geoplaces.GetPlaceInput
	gpOut *geoplaces.GetPlaceOutput
	err   error
}

func (f *fakeClient) Autocomplete(_ context.Context, in *geoplaces.AutocompleteInput, _ ...func(*geoplaces.Options)) (*geoplaces.AutocompleteOutput, error) {
	f.acIn = in
	return f.acOut, f.err
}

func (f *fakeClient) GetPlace(_ context.Context, in *geoplaces.GetPlaceInput, _ ...func(*geoplaces.Options)) (*geoplaces.GetPlaceOutput, error) {
	f.gpIn = in
	return f.gpOut, f.err
}

func sp(s string) *string { return &s }

func TestSuggestRequestAndMapping(t *testing.T) {
	f := &fakeClient{acOut: &geoplaces.AutocompleteOutput{ResultItems: []types.AutocompleteResultItem{
		{PlaceId: sp("p1"), Address: &types.Address{Label: sp("1 Main St, Amelia, OH")}},
		{PlaceId: sp("p2"), Title: sp("Fallback title")},
		{Title: sp("no id")},
	}}}
	got, err := (&AWS{c: f, bias: []float64{-84.218, 39.028}}).Suggest(context.Background(), "1 main")
	if err != nil {
		t.Fatal(err)
	}
	in := f.acIn
	if *in.QueryText != "1 main" || *in.MaxResults != 5 {
		t.Fatalf("input = %+v", in)
	}
	if !slices.Equal(in.BiasPosition, []float64{-84.218, 39.028}) {
		t.Fatalf("bias = %v", in.BiasPosition)
	}
	if !slices.Equal(in.Filter.IncludeCountries, []string{"USA"}) {
		t.Fatalf("countries = %v", in.Filter.IncludeCountries)
	}
	wantTypes := []types.AutocompleteFilterPlaceType{
		types.AutocompleteFilterPlaceTypePointAddress,
		types.AutocompleteFilterPlaceTypeInterpolatedAddress,
		types.AutocompleteFilterPlaceTypeStreet,
	}
	if !slices.Equal(in.Filter.IncludePlaceTypes, wantTypes) {
		t.Fatalf("place types = %v", in.Filter.IncludePlaceTypes)
	}
	if in.IntendedUse != "" {
		t.Fatalf("intended use = %q, want unset", in.IntendedUse)
	}
	want := []Suggestion{{"p1", "1 Main St, Amelia, OH"}, {"p2", "Fallback title"}}
	if !slices.Equal(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestNewAWSBiasIsLonLat(t *testing.T) {
	if got := newAWS(&fakeClient{}, 39.028, -84.218).bias; !slices.Equal(got, []float64{-84.218, 39.028}) {
		t.Fatalf("bias = %v", got)
	}
}

func TestSuggestCapsResults(t *testing.T) {
	var items []types.AutocompleteResultItem
	for range 8 {
		items = append(items, types.AutocompleteResultItem{PlaceId: sp("p"), Title: sp("t")})
	}
	got, err := (&AWS{c: &fakeClient{acOut: &geoplaces.AutocompleteOutput{ResultItems: items}}}).Suggest(context.Background(), "abc")
	if err != nil || len(got) != 5 {
		t.Fatalf("got %d, err %v", len(got), err)
	}
}

func TestSuggestError(t *testing.T) {
	boom := errors.New("boom")
	if _, err := (&AWS{c: &fakeClient{err: boom}}).Suggest(context.Background(), "abc"); !errors.Is(err, boom) {
		t.Fatalf("err = %v", err)
	}
}

func TestResolveRequestAndMapping(t *testing.T) {
	f := &fakeClient{gpOut: &geoplaces.GetPlaceOutput{
		PlaceId:  sp("p1"),
		Address:  &types.Address{Label: sp("1 Main St")},
		Position: []float64{-84.2, 39.0},
	}}
	got, err := (&AWS{c: f}).Resolve(context.Background(), "p1")
	if err != nil {
		t.Fatal(err)
	}
	if *f.gpIn.PlaceId != "p1" || f.gpIn.IntendedUse != "" {
		t.Fatalf("input = %+v", f.gpIn)
	}
	if want := (Place{PlaceID: "p1", Label: "1 Main St", Lat: 39.0, Lng: -84.2}); got != want {
		t.Fatalf("got %+v, want %+v", got, want)
	}
}

func TestResolveNotFound(t *testing.T) {
	for name, err := range map[string]error{
		"validation": &types.ValidationException{},
		"generic":    &smithy.GenericAPIError{Code: "ResourceNotFoundException"},
	} {
		if _, got := (&AWS{c: &fakeClient{err: err}}).Resolve(context.Background(), "x"); !errors.Is(got, ErrNotFound) {
			t.Errorf("%s: err = %v, want ErrNotFound", name, got)
		}
	}
}

func TestResolveOtherErrorAndMissingPosition(t *testing.T) {
	boom := errors.New("boom")
	if _, err := (&AWS{c: &fakeClient{err: boom}}).Resolve(context.Background(), "x"); !errors.Is(err, boom) || errors.Is(err, ErrNotFound) {
		t.Fatalf("err = %v", err)
	}
	if _, err := (&AWS{c: &fakeClient{gpOut: &geoplaces.GetPlaceOutput{}}}).Resolve(context.Background(), "x"); err == nil {
		t.Fatal("want error for missing position")
	}
}

func TestResolveBadPositionLength(t *testing.T) {
	for _, pos := range [][]float64{{1}, {1, 2, 3}} {
		if _, err := (&AWS{c: &fakeClient{gpOut: &geoplaces.GetPlaceOutput{Position: pos}}}).Resolve(context.Background(), "x"); err == nil {
			t.Errorf("position %v: want error", pos)
		}
	}
}

func TestResolveFallbacks(t *testing.T) {
	f := &fakeClient{gpOut: &geoplaces.GetPlaceOutput{Title: sp("Town Hall"), Position: []float64{-84.2, 39.0}}}
	got, err := (&AWS{c: f}).Resolve(context.Background(), "req-id")
	if err != nil {
		t.Fatal(err)
	}
	if got.PlaceID != "req-id" || got.Label != "Town Hall" {
		t.Fatalf("got %+v", got)
	}
}

func TestResolveForStorageIntendedUse(t *testing.T) {
	f := &fakeClient{gpOut: &geoplaces.GetPlaceOutput{
		PlaceId:  sp("p1"),
		Address:  &types.Address{Label: sp("1 Main St")},
		Position: []float64{-84.2, 39.0},
	}}
	got, err := (&AWS{c: f}).ResolveForStorage(context.Background(), "p1")
	if err != nil {
		t.Fatal(err)
	}
	if *f.gpIn.PlaceId != "p1" || f.gpIn.IntendedUse != types.GetPlaceIntendedUseStorage {
		t.Fatalf("input = %+v", f.gpIn)
	}
	if want := (Place{PlaceID: "p1", Label: "1 Main St", Lat: 39.0, Lng: -84.2}); got != want {
		t.Fatalf("got %+v, want %+v", got, want)
	}
	// Failures map the same way as Resolve.
	f = &fakeClient{err: &types.ValidationException{}}
	if _, err := (&AWS{c: f}).ResolveForStorage(context.Background(), "x"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("err = %v", err)
	}
}

func TestLocalAutocomplete(t *testing.T) {
	region := func(code string) *types.Address {
		return &types.Address{Region: &types.Region{Code: sp(code)}, Label: sp("1 Main, Batavia, OH 45103-1234, United States")}
	}
	f := &fakeClient{acOut: &geoplaces.AutocompleteOutput{ResultItems: []types.AutocompleteResultItem{{PlaceId: sp("far"), Address: region("NY")}, {PlaceId: sp("far-title"), Title: sp("E Main St, Batavia, NY 14020, USA")}, {PlaceId: sp("local"), Address: region("OH")}}}}
	got, err := newAWS(f, 39, -84).Suggest(context.Background(), "Main")
	if err != nil || len(got) != 1 || got[0].PlaceID != "local" || got[0].Label != "1 Main, Batavia, OH 45103" {
		t.Fatalf("suggestions = %v, %v", got, err)
	}
}
