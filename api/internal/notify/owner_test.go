package notify

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/sns"

	smithyhttp "github.com/aws/smithy-go/transport/http"

	"github.com/luke-king-0/ReadyBorrow/api/internal/calendar"
)

type summarySNS struct {
	mu      sync.Mutex
	inputs  []*sns.PublishInput
	retryer aws.Retryer
	err     error
}

func (s *summarySNS) Publish(_ context.Context, in *sns.PublishInput, opt ...func(*sns.Options)) (*sns.PublishOutput, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.inputs = append(s.inputs, in)
	var opts sns.Options
	for _, apply := range opt {
		apply(&opts)
	}
	s.retryer = opts.Retryer
	return nil, s.err
}

type memorySummaryClaims struct {
	mu       sync.Mutex
	dates    map[calendar.Date]string
	releases int
}

func newMemorySummaryClaims() *memorySummaryClaims {
	return &memorySummaryClaims{dates: make(map[calendar.Date]string)}
}

func (s *memorySummaryClaims) claim(_ context.Context, date calendar.Date) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.dates[date] != "" {
		return "", nil
	}
	s.dates[date] = "test-claim"
	return s.dates[date], nil
}

func (s *memorySummaryClaims) release(_ context.Context, date calendar.Date, token string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.dates[date] != token {
		return errors.New("wrong token")
	}
	delete(s.dates, date)
	s.releases++
	return nil
}

func TestOwnerSummaryPublishesOnlyOncePerDateWithCountsAndAdminLink(t *testing.T) {
	ctx := context.Background()
	client := &summarySNS{}
	store := newMemorySummaryClaims()
	sender := NewSNSOwner(store, client, "arn:aws:sns:us-east-2:123456789012:reminders", "https://dev.example")
	if err := sender.Send(ctx, "2026-12-01", 0, 0); err != nil {
		t.Fatal(err)
	}
	if len(client.inputs) != 0 {
		t.Fatal("quiet night published a summary")
	}
	var wg sync.WaitGroup
	for range 10 {
		wg.Go(func() {
			if err := sender.Send(ctx, "2026-12-01", 2, 1); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if len(client.inputs) != 1 {
		t.Fatalf("published %d times", len(client.inputs))
	}
	got := client.inputs[0]
	want := "Handoffs to confirm: 2\nBalances still outstanding after handoff: 1\n\nOpen owner admin: https://dev.example/#/admin"
	if aws.ToString(got.Message) != want ||
		aws.ToString(got.Subject) != "ReadyBorrow owner reminder · 2026-12-01" ||
		aws.ToString(got.TopicArn) != "arn:aws:sns:us-east-2:123456789012:reminders" ||
		client.retryer.MaxAttempts() != 1 {
		t.Fatalf("publish = %+v, message = %q", got, aws.ToString(got.Message))
	}
}

func TestOwnerSummaryDoesNotRepublishAfterUnknownOutcome(t *testing.T) {
	ctx := context.Background()
	client := &summarySNS{err: context.DeadlineExceeded}
	sender := NewSNSOwner(newMemorySummaryClaims(), client, "test-topic", "https://dev.example")
	if err := sender.Send(ctx, "2026-12-01", 1, 0); !errors.Is(err, ErrOwnerPublishUnknown) {
		t.Fatalf("first send error = %v", err)
	}
	if err := sender.Send(ctx, "2026-12-01", 1, 0); err != nil || len(client.inputs) != 1 {
		t.Fatalf("replay error = %v, publishes = %d", err, len(client.inputs))
	}
	client.err = nil
	if err := sender.Send(ctx, "2026-12-02", 1, 0); err != nil || len(client.inputs) != 2 {
		t.Fatalf("next evening error = %v, publishes = %d", err, len(client.inputs))
	}
}

func TestOwnerSummaryRequiresConfiguredHTTPSOriginAndTopic(t *testing.T) {
	for _, origin := range []string{"", "http://dev.example", "https://user@dev.example", "https://dev.example/?manage=secret"} {
		if NewSNSOwner(nil, nil, "topic", origin) != nil {
			t.Errorf("configured an origin that should be rejected")
		}
	}
	if NewSNSOwner(nil, nil, "", "https://dev.example") != nil {
		t.Fatal("configured a sender without a topic")
	}
}

func TestOwnerSummaryReleasesOnlyOnDefiniteSNSRejection(t *testing.T) {
	ctx := context.Background()
	claims := newMemorySummaryClaims()
	client := &summarySNS{err: &smithyhttp.ResponseError{Response: &smithyhttp.Response{
		Response: &http.Response{StatusCode: http.StatusTooManyRequests},
	}}}
	sender := NewSNSOwner(claims, client, "topic", "https://dev.example")
	if err := sender.Send(ctx, "2026-12-01", 0, 1); !errors.Is(err, ErrOwnerPublishRejected) || claims.releases != 1 {
		t.Fatalf("rejected send = %v, releases = %d", err, claims.releases)
	}
	client.err = nil
	if err := sender.Send(ctx, "2026-12-01", 0, 1); err != nil || len(client.inputs) != 2 {
		t.Fatalf("retry: %v, publishes = %d", err, len(client.inputs))
	}
	if err := sender.Send(ctx, "2026-12-01", 0, 1); err != nil || len(client.inputs) != 2 {
		t.Fatalf("replay: %v, publishes = %d", err, len(client.inputs))
	}
}
