package payments

import (
	"context"
	"sync"
)

// Fake is an in-memory Checkout for other packages' tests. Set the exported fields before use. A zero Fake
// creates sessions with id "cs_fake_<BookingID>" and parses every payload to ParseEvent.
type Fake struct {
	// CreateErr, when set, is returned by CreateSession.
	CreateErr error
	// ParseEvent and ParseErr are the result of Parse. A nil ParseErr with a zero ParseEvent is a zero Event.
	ParseEvent Event
	ParseErr   error

	mu       sync.Mutex
	inputs   []SessionInput
	payloads [][]byte
	sigs     []string
}

var _ Checkout = (*Fake)(nil)

// CreateSession records the input and returns a fake session.
func (f *Fake) CreateSession(_ context.Context, in SessionInput) (Session, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.inputs = append(f.inputs, in)
	if f.CreateErr != nil {
		return Session{}, f.CreateErr
	}
	id := "cs_fake_" + in.BookingID
	return Session{ID: id, URL: "https://checkout.example.test/" + id}, nil
}

// Parse records the call and returns the configured result.
func (f *Fake) Parse(payload []byte, sigHeader string) (Event, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.payloads = append(f.payloads, payload)
	f.sigs = append(f.sigs, sigHeader)
	return f.ParseEvent, f.ParseErr
}

// Inputs returns the SessionInputs received, in order.
func (f *Fake) Inputs() []SessionInput {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]SessionInput(nil), f.inputs...)
}

// ParseCalls returns how many times Parse was called.
func (f *Fake) ParseCalls() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.payloads)
}
