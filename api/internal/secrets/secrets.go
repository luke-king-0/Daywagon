// Package secrets reads secret strings, such as API keys, from AWS Systems Manager Parameter Store.
package secrets

import (
	"context"
	"errors"
	"fmt"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ssm"
)

// Loader returns the decrypted value of a named secret.
type Loader interface {
	Get(ctx context.Context, name string) (string, error)
}

// SSMAPI is the part of the SSM client the loader uses.
type SSMAPI interface {
	GetParameter(ctx context.Context, in *ssm.GetParameterInput, optFns ...func(*ssm.Options)) (*ssm.GetParameterOutput, error)
}

// SSM loads parameters with decryption.
type SSM struct{ api SSMAPI }

// NewSSM wraps an SSM client.
func NewSSM(api SSMAPI) *SSM { return &SSM{api: api} }

// Get reads one parameter. Errors name the parameter but never include the value.
func (s *SSM) Get(ctx context.Context, name string) (string, error) {
	out, err := s.api.GetParameter(ctx, &ssm.GetParameterInput{Name: aws.String(name), WithDecryption: aws.Bool(true)})
	if err != nil {
		return "", fmt.Errorf("get parameter %s: %w", name, err)
	}
	if out == nil || out.Parameter == nil || aws.ToString(out.Parameter.Value) == "" {
		return "", fmt.Errorf("parameter %s: %w", name, errEmpty)
	}
	return aws.ToString(out.Parameter.Value), nil
}

var errEmpty = errors.New("empty value")
