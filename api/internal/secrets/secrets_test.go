package secrets

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ssm"
	"github.com/aws/aws-sdk-go-v2/service/ssm/types"
)

type fakeSSM struct {
	values map[string]string
	err    error
	calls  []*ssm.GetParameterInput
}

func (f *fakeSSM) GetParameter(_ context.Context, in *ssm.GetParameterInput, _ ...func(*ssm.Options)) (*ssm.GetParameterOutput, error) {
	f.calls = append(f.calls, in)
	if f.err != nil {
		return nil, f.err
	}
	v, ok := f.values[aws.ToString(in.Name)]
	if !ok {
		return nil, &types.ParameterNotFound{}
	}
	return &ssm.GetParameterOutput{Parameter: &types.Parameter{Value: aws.String(v)}}, nil
}

func TestGetDecrypts(t *testing.T) {
	f := &fakeSSM{values: map[string]string{"/rb/secret": "s3cret"}}
	got, err := NewSSM(f).Get(context.Background(), "/rb/secret")
	if err != nil || got != "s3cret" {
		t.Fatalf("Get = %q, %v", got, err)
	}
	if len(f.calls) != 1 || aws.ToString(f.calls[0].Name) != "/rb/secret" || !aws.ToBool(f.calls[0].WithDecryption) {
		t.Fatalf("request = %+v", f.calls)
	}
}

func TestGetErrors(t *testing.T) {
	var _ Loader = (*SSM)(nil)
	for name, f := range map[string]*fakeSSM{
		"not found": {values: map[string]string{}},
		"api error": {err: errors.New("throttled")},
		"empty":     {values: map[string]string{"/p": ""}},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := NewSSM(f).Get(context.Background(), "/p")
			if err == nil {
				t.Fatal("want error")
			}
			if !strings.Contains(err.Error(), "/p") {
				t.Errorf("error should name the parameter: %v", err)
			}
		})
	}
}
