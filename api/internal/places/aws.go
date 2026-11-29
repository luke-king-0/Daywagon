package places

import (
	"context"
	"errors"

	"github.com/aws/aws-sdk-go-v2/service/geoplaces"
	"github.com/aws/aws-sdk-go-v2/service/geoplaces/types"
	"github.com/aws/smithy-go"
)

const maxSuggestions = 5

// biasLon and biasLat are [lon, lat] for Amelia, OH, a placeholder hub until the real one is decided.
const (
	biasLon = -84.218
	biasLat = 39.028
)

// client is the slice of the geo-places client we use, so tests can fake it.
type client interface {
	Autocomplete(ctx context.Context, in *geoplaces.AutocompleteInput, optFns ...func(*geoplaces.Options)) (*geoplaces.AutocompleteOutput, error)
	GetPlace(ctx context.Context, in *geoplaces.GetPlaceInput, optFns ...func(*geoplaces.Options)) (*geoplaces.GetPlaceOutput, error)
}

// AWS is a Provider backed by Amazon Location Places V2.
type AWS struct {
	c client
}

// NewAWS wraps a geo-places client.
func NewAWS(c *geoplaces.Client) *AWS { return &AWS{c: c} }

// Suggest runs Autocomplete. It leaves IntendedUse at its single-use default because results are not stored.
func (a *AWS) Suggest(ctx context.Context, query string) ([]Suggestion, error) {
	out, err := a.c.Autocomplete(ctx, &geoplaces.AutocompleteInput{
		QueryText:    &query,
		MaxResults:   int32Ptr(maxSuggestions),
		BiasPosition: []float64{biasLon, biasLat},
		Filter: &types.AutocompleteFilter{
			IncludeCountries: []string{"USA"},
			IncludePlaceTypes: []types.AutocompleteFilterPlaceType{
				types.AutocompleteFilterPlaceTypePointAddress,
				types.AutocompleteFilterPlaceTypeInterpolatedAddress,
				types.AutocompleteFilterPlaceTypeStreet,
			},
		},
	})
	if err != nil {
		return nil, err
	}
	res := make([]Suggestion, 0, len(out.ResultItems))
	for _, it := range out.ResultItems {
		if it.PlaceId == nil {
			continue
		}
		res = append(res, Suggestion{PlaceID: *it.PlaceId, Label: label(it.Address, it.Title)})
		if len(res) == maxSuggestions {
			break
		}
	}
	return res, nil
}

// Resolve runs GetPlace with storage intent, since the result may be kept later.
func (a *AWS) Resolve(ctx context.Context, placeID string) (Place, error) {
	out, err := a.c.GetPlace(ctx, &geoplaces.GetPlaceInput{
		PlaceId:     &placeID,
		IntendedUse: types.GetPlaceIntendedUseStorage,
	})
	if err != nil {
		if isNotFound(err) {
			return Place{}, ErrNotFound
		}
		return Place{}, err
	}
	// Position is [lon, lat].
	if len(out.Position) != 2 {
		return Place{}, errors.New("place has no position")
	}
	id := placeID
	if out.PlaceId != nil {
		id = *out.PlaceId
	}
	return Place{PlaceID: id, Label: label(out.Address, out.Title), Lng: out.Position[0], Lat: out.Position[1]}, nil
}

// isNotFound treats a validation error as not found: the SDK models no not-found error for GetPlace,
// and the handler already bounds the ID. A live check showed an unknown place ID returns ValidationException.
func isNotFound(err error) bool {
	var ve *types.ValidationException
	if errors.As(err, &ve) {
		return true
	}
	var ae smithy.APIError
	return errors.As(err, &ae) && ae.ErrorCode() == "ResourceNotFoundException"
}

func label(addr *types.Address, title *string) string {
	if addr != nil && addr.Label != nil {
		return *addr.Label
	}
	if title != nil {
		return *title
	}
	return ""
}

func int32Ptr(v int32) *int32 { return &v }
