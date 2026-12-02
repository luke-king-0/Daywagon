package places

import (
	"context"
	"errors"
	"regexp"
	"strings"

	"github.com/aws/aws-sdk-go-v2/service/geoplaces"
	"github.com/aws/aws-sdk-go-v2/service/geoplaces/types"
	"github.com/aws/smithy-go"
)

const maxSuggestions = 5

// client is the slice of the geo-places client we use, so tests can fake it.
type client interface {
	Autocomplete(ctx context.Context, in *geoplaces.AutocompleteInput, optFns ...func(*geoplaces.Options)) (*geoplaces.AutocompleteOutput, error)
	GetPlace(ctx context.Context, in *geoplaces.GetPlaceInput, optFns ...func(*geoplaces.Options)) (*geoplaces.GetPlaceOutput, error)
}

// AWS is a Provider backed by Amazon Location Places V2.
type AWS struct {
	c client
	// bias is the hub as [lon, lat]. It ranks suggestions only; nothing is filtered by distance.
	bias []float64
}

// NewAWS wraps a geo-places client and biases suggestions toward the hub.
func NewAWS(c *geoplaces.Client, hubLat, hubLng float64) *AWS {
	return newAWS(c, hubLat, hubLng)
}

func newAWS(c client, hubLat, hubLng float64) *AWS {
	return &AWS{c: c, bias: []float64{hubLng, hubLat}}
}

// Suggest runs Autocomplete. It leaves IntendedUse at its single-use default because results are not stored.
func (a *AWS) Suggest(ctx context.Context, query string) ([]Suggestion, error) {
	out, err := a.c.Autocomplete(ctx, &geoplaces.AutocompleteInput{
		QueryText:    &query,
		MaxResults:   int32Ptr(20), // Fetch candidates before filtering neighboring states.
		BiasPosition: a.bias,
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
		display := shortLabel(label(it.Address, it.Title))
		if it.PlaceId == nil || !localRegion(it.Address, display) {
			continue
		}
		res = append(res, Suggestion{PlaceID: *it.PlaceId, Label: display})
		if len(res) == maxSuggestions {
			break
		}
	}
	return res, nil
}

// Resolve runs GetPlace with IntendedUse unset (SingleUse), since quotes use Core lookups and store nothing.
func (a *AWS) Resolve(ctx context.Context, placeID string) (Place, error) {
	return a.getPlace(ctx, placeID, "")
}

// ResolveForStorage runs GetPlace with IntendedUse=Storage. Bookings save the label and position, which the
// SingleUse default does not allow. The IAM action is the same, geo-places:GetPlace.
func (a *AWS) ResolveForStorage(ctx context.Context, placeID string) (Place, error) {
	return a.getPlace(ctx, placeID, types.GetPlaceIntendedUseStorage)
}

func (a *AWS) getPlace(ctx context.Context, placeID string, use types.GetPlaceIntendedUse) (Place, error) {
	out, err := a.c.GetPlace(ctx, &geoplaces.GetPlaceInput{
		PlaceId:     &placeID,
		IntendedUse: use,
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
	return Place{PlaceID: id, Label: shortLabel(label(out.Address, out.Title)), Lng: out.Position[0], Lat: out.Position[1]}, nil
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

var stateAndZIP = regexp.MustCompile(`, ([A-Z]{2})( [0-9]{5})?$`)

func localRegion(addr *types.Address, display string) bool {
	var region string
	if addr != nil && addr.Region != nil && addr.Region.Code != nil {
		region = strings.TrimPrefix(strings.ToUpper(*addr.Region.Code), "US-")
	}
	if region == "" {
		if parts := stateAndZIP.FindStringSubmatch(display); parts != nil {
			region = parts[1]
		}
	}
	return region == "" || region == "OH" || region == "KY" || region == "IN"
}

var zipExtension = regexp.MustCompile(`(\b[0-9]{5})-[0-9]{4}$`)

func shortLabel(label string) string {
	label = strings.TrimSuffix(strings.TrimSuffix(label, ", United States"), ", USA")
	return zipExtension.ReplaceAllString(label, "$1")
}
