package stock

import (
	"fmt"
	"strconv"

	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"

	"github.com/luke-king-0/ReadyBorrow/api/internal/calendar"
)

func encodeTrip(t Trip) types.AttributeValue {
	m := map[string]types.AttributeValue{
		"dropoffDate":   str(string(t.DropoffDate)),
		"dropoffWindow": str(t.DropoffWindow),
		"pickupDate":    str(string(t.PickupDate)),
		"pickupWindow":  str(t.PickupWindow),
		"plan":          str(t.Plan),
	}
	// Written only when true or non-empty, so a hold without these fields is stored exactly as before.
	if t.PartyDate != "" {
		m["partyDate"] = str(string(t.PartyDate))
	}
	if t.SelfPickup {
		m["selfPickup"] = &types.AttributeValueMemberBOOL{Value: true}
	}
	if t.SelfReturn {
		m["selfReturn"] = &types.AttributeValueMemberBOOL{Value: true}
	}
	return &types.AttributeValueMemberM{Value: m}
}

// decodeTrip returns the zero Trip for a missing or malformed attribute.
func decodeTrip(av types.AttributeValue) Trip {
	m, ok := av.(*types.AttributeValueMemberM)
	if !ok {
		return Trip{}
	}
	get := func(k string) string { return stringAttr(m.Value, k) }
	selfPickup, _ := m.Value["selfPickup"].(*types.AttributeValueMemberBOOL)
	selfReturn, _ := m.Value["selfReturn"].(*types.AttributeValueMemberBOOL)
	return Trip{
		PartyDate:     calendar.Date(get("partyDate")),
		SelfPickup:    selfPickup != nil && selfPickup.Value,
		SelfReturn:    selfReturn != nil && selfReturn.Value,
		DropoffDate:   calendar.Date(get("dropoffDate")),
		DropoffWindow: get("dropoffWindow"),
		PickupDate:    calendar.Date(get("pickupDate")),
		PickupWindow:  get("pickupWindow"),
		Plan:          get("plan"),
	}
}

// stringAttr returns "" for a missing or non-string attribute.
func stringAttr(it map[string]types.AttributeValue, k string) string {
	v, _ := it[k].(*types.AttributeValueMemberS)
	if v == nil {
		return ""
	}
	return v.Value
}

func intAttr(it map[string]types.AttributeValue, k string) (int, error) {
	v, ok := it[k].(*types.AttributeValueMemberN)
	if !ok {
		return 0, fmt.Errorf("stock: attribute %q missing or not a number", k)
	}
	return strconv.Atoi(v.Value)
}

func str(s string) types.AttributeValue { return &types.AttributeValueMemberS{Value: s} }
func numInt(n int) types.AttributeValue { return &types.AttributeValueMemberN{Value: strconv.Itoa(n)} }
func ptr[T any](v T) *T                 { return &v }
