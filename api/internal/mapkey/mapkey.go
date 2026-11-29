// Package mapkey reads the browser-safe Amazon Location API key at runtime.
// CloudFormation does not return the key value, so the API fetches it with DescribeKey.
package mapkey

import (
	"context"
	"errors"

	"github.com/aws/aws-sdk-go-v2/service/location"
)

// Source returns the value of the named API key. Faked in tests.
type Source interface {
	Value(ctx context.Context, name string) (string, error)
}

// client is the slice of the location client we use.
type client interface {
	DescribeKey(ctx context.Context, in *location.DescribeKeyInput, optFns ...func(*location.Options)) (*location.DescribeKeyOutput, error)
}

// AWS is a Source backed by Amazon Location DescribeKey.
type AWS struct {
	c client
}

// NewAWS wraps a location client.
func NewAWS(c *location.Client) *AWS { return &AWS{c: c} }

// Value returns the key value, or an error if the key has none.
func (a *AWS) Value(ctx context.Context, name string) (string, error) {
	out, err := a.c.DescribeKey(ctx, &location.DescribeKeyInput{KeyName: &name})
	if err != nil {
		return "", err
	}
	if out.Key == nil || *out.Key == "" {
		return "", errors.New("describe key returned no value")
	}
	return *out.Key, nil
}
