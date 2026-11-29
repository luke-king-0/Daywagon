package mapkey

import (
	"context"
	"errors"
	"testing"

	"github.com/aws/aws-sdk-go-v2/service/location"
)

type fakeClient struct {
	out     *location.DescribeKeyOutput
	err     error
	gotName string
}

func (f *fakeClient) DescribeKey(_ context.Context, in *location.DescribeKeyInput, _ ...func(*location.Options)) (*location.DescribeKeyOutput, error) {
	f.gotName = *in.KeyName
	return f.out, f.err
}

func TestValue(t *testing.T) {
	v := "v1.public.abc"
	f := &fakeClient{out: &location.DescribeKeyOutput{Key: &v}}
	got, err := (&AWS{c: f}).Value(context.Background(), "k")
	if err != nil || got != v || f.gotName != "k" {
		t.Fatalf("got %q, %v, name %q", got, err, f.gotName)
	}
}

func TestValueErrors(t *testing.T) {
	if _, err := (&AWS{c: &fakeClient{err: errors.New("boom")}}).Value(context.Background(), "k"); err == nil {
		t.Fatal("want error")
	}
	empty := ""
	if _, err := (&AWS{c: &fakeClient{out: &location.DescribeKeyOutput{Key: &empty}}}).Value(context.Background(), "k"); err == nil {
		t.Fatal("want error for blank key")
	}
	if _, err := (&AWS{c: &fakeClient{out: &location.DescribeKeyOutput{}}}).Value(context.Background(), "k"); err == nil {
		t.Fatal("want error for empty key")
	}
}
