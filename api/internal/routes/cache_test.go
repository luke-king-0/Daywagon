package routes

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/luke-king-0/ReadyBorrow/api/internal/pricing"
)

type countingProvider struct {
	calls atomic.Int32
	err   error
}

func (c *countingProvider) Route(_ context.Context, from, to pricing.Point) (Route, error) {
	c.calls.Add(1)
	if c.err != nil {
		return Route{}, c.err
	}
	return Route{Meters: 1000, Path: []pricing.Point{from, to}}, nil
}

var (
	hub  = pricing.Point{Lat: 39.028, Lng: -84.218}
	dest = pricing.Point{Lat: 39.1, Lng: -84.3}
)

func TestCachedHitAvoidsSecondCall(t *testing.T) {
	p := &countingProvider{}
	c := NewCached(p, time.Minute, 10)
	for range 2 {
		if _, err := c.Route(context.Background(), hub, dest); err != nil {
			t.Fatal(err)
		}
	}
	// Differs below the 5th decimal, so it is the same key.
	if _, err := c.Route(context.Background(), hub, pricing.Point{Lat: 39.100001, Lng: -84.300001}); err != nil {
		t.Fatal(err)
	}
	if p.calls.Load() != 1 {
		t.Fatalf("calls = %d, want 1", p.calls.Load())
	}
	if _, err := c.Route(context.Background(), hub, pricing.Point{Lat: 39.2, Lng: -84.3}); err != nil {
		t.Fatal(err)
	}
	if p.calls.Load() != 2 {
		t.Fatalf("calls = %d, want 2", p.calls.Load())
	}
}

func TestCachedExpiry(t *testing.T) {
	p := &countingProvider{}
	c := NewCached(p, time.Minute, 10)
	now := time.Now()
	c.now = func() time.Time { return now }
	_, _ = c.Route(context.Background(), hub, dest)
	now = now.Add(59 * time.Second)
	_, _ = c.Route(context.Background(), hub, dest)
	if p.calls.Load() != 1 {
		t.Fatalf("calls = %d before expiry", p.calls.Load())
	}
	now = now.Add(2 * time.Second)
	_, _ = c.Route(context.Background(), hub, dest)
	if p.calls.Load() != 2 {
		t.Fatalf("calls = %d after expiry, want 2", p.calls.Load())
	}
}

func TestCachedErrorsNotCached(t *testing.T) {
	boom := errors.New("boom")
	p := &countingProvider{err: boom}
	c := NewCached(p, time.Minute, 10)
	for range 2 {
		if _, err := c.Route(context.Background(), hub, dest); !errors.Is(err, boom) {
			t.Fatalf("err = %v", err)
		}
	}
	if p.calls.Load() != 2 {
		t.Fatalf("calls = %d, want 2", p.calls.Load())
	}
}

func TestCachedEvictsAtMax(t *testing.T) {
	p := &countingProvider{}
	c := NewCached(p, time.Minute, 2)
	for i := range 5 {
		_, _ = c.Route(context.Background(), hub, pricing.Point{Lat: 39 + float64(i)/10, Lng: -84})
	}
	if len(c.m) > 2 {
		t.Fatalf("size = %d, want <= 2", len(c.m))
	}
}

func TestCachedConcurrent(t *testing.T) {
	p := &countingProvider{}
	c := NewCached(p, time.Minute, 4)
	var wg sync.WaitGroup
	for i := range 50 {
		wg.Go(func() {
			to := pricing.Point{Lat: 39 + float64(i%8)/10, Lng: -84}
			if _, err := c.Route(context.Background(), hub, to); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
}
