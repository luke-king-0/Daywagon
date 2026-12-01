package bookings

import (
	"bytes"
	"encoding/json"
	"fmt"

	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"
)

// toAV stores v as a native DynamoDB Map, List, String, Number or Bool by way of its JSON form, so the json tags and
// omitempty rules stay the single description of a nested value and the console shows real attributes, not JSON text.
func toAV(v any) (types.AttributeValue, error) {
	raw, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var generic any
	if err := dec.Decode(&generic); err != nil {
		return nil, err
	}
	return genericToAV(generic), nil
}

func genericToAV(v any) types.AttributeValue {
	switch x := v.(type) {
	case map[string]any:
		m := make(map[string]types.AttributeValue, len(x))
		for k, e := range x {
			m[k] = genericToAV(e)
		}
		return &types.AttributeValueMemberM{Value: m}
	case []any:
		l := make([]types.AttributeValue, len(x))
		for i, e := range x {
			l[i] = genericToAV(e)
		}
		return &types.AttributeValueMemberL{Value: l}
	case string:
		return str(x)
	case json.Number:
		return &types.AttributeValueMemberN{Value: x.String()}
	case bool:
		return &types.AttributeValueMemberBOOL{Value: x}
	}
	return &types.AttributeValueMemberNULL{Value: true}
}

// fromAV reads a native Map or List written by toAV into dst.
func fromAV(av types.AttributeValue, dst any) error {
	raw, err := json.Marshal(avToGeneric(av))
	if err != nil {
		return err
	}
	return json.Unmarshal(raw, dst)
}

func avToGeneric(av types.AttributeValue) any {
	switch x := av.(type) {
	case *types.AttributeValueMemberM:
		m := make(map[string]any, len(x.Value))
		for k, e := range x.Value {
			m[k] = avToGeneric(e)
		}
		return m
	case *types.AttributeValueMemberL:
		l := make([]any, len(x.Value))
		for i, e := range x.Value {
			l[i] = avToGeneric(e)
		}
		return l
	case *types.AttributeValueMemberS:
		return x.Value
	case *types.AttributeValueMemberN:
		return json.Number(x.Value)
	case *types.AttributeValueMemberBOOL:
		return x.Value
	}
	return nil
}

// need is fromAV for an attribute that must be present.
func need(it map[string]types.AttributeValue, k string, dst any) error {
	av, ok := it[k]
	if !ok {
		return fmt.Errorf("%s: missing", k)
	}
	return fromAV(av, dst)
}
