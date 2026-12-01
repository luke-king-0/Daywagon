package admin

import (
	"context"
	"sort"
	"sync"
	"time"
)

type memAttempt struct {
	count   int
	expires time.Time
}

// Memory is an in-memory Store with the same conditional semantics as AWS. Used by tests.
type Memory struct {
	mu       sync.Mutex
	creds    map[string]Credential
	tokens   map[string]time.Time
	recovery map[string]struct{}
	sessions map[string]Session
	ceremony map[string]Ceremony
	attempts map[string]memAttempt
}

// NewMemory returns an empty store.
func NewMemory() *Memory {
	return &Memory{
		creds: map[string]Credential{}, tokens: map[string]time.Time{}, recovery: map[string]struct{}{},
		sessions: map[string]Session{}, ceremony: map[string]Ceremony{}, attempts: map[string]memAttempt{},
	}
}

// AddCredential implements Store.
func (m *Memory) AddCredential(_ context.Context, c Credential) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.creds[c.ID]; ok {
		return ErrExists
	}
	m.creds[c.ID] = c
	return nil
}

// EnrolCredential implements Store.
func (m *Memory) EnrolCredential(_ context.Context, tokenHash string, now time.Time, c Credential) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if exp, ok := m.tokens[tokenHash]; !ok || !exp.After(now) {
		return ErrNotFound
	}
	if _, ok := m.creds[c.ID]; ok {
		return ErrExists
	}
	delete(m.tokens, tokenHash)
	m.creds[c.ID] = c
	return nil
}

// Credentials implements Store.
func (m *Memory) Credentials(_ context.Context) ([]Credential, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]Credential, 0, len(m.creds))
	for _, c := range m.creds {
		out = append(out, c)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

// CredentialByID implements Store.
func (m *Memory) CredentialByID(_ context.Context, id string) (Credential, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	c, ok := m.creds[id]
	if !ok {
		return Credential{}, ErrNotFound
	}
	return c, nil
}

// TouchCredential implements Store.
func (m *Memory) TouchCredential(_ context.Context, id string, signCount uint32, backupState bool, at time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	c, ok := m.creds[id]
	if !ok {
		return ErrNotFound
	}
	c.SignCount, c.BackupState, c.LastUsedAt = signCount, backupState, at
	m.creds[id] = c
	return nil
}

// DeleteCredential implements Store.
func (m *Memory) DeleteCredential(_ context.Context, id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.creds[id]; !ok {
		return ErrNotFound
	}
	if len(m.creds) <= 1 {
		return ErrLastCredential
	}
	delete(m.creds, id)
	return nil
}

// PutEnrolToken implements Store.
func (m *Memory) PutEnrolToken(_ context.Context, hash string, expires time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.tokens[hash] = expires
	return nil
}

// CheckEnrolToken implements Store.
func (m *Memory) CheckEnrolToken(_ context.Context, hash string, now time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if exp, ok := m.tokens[hash]; !ok || !exp.After(now) {
		return ErrNotFound
	}
	return nil
}

// ConsumeEnrolToken implements Store.
func (m *Memory) ConsumeEnrolToken(_ context.Context, hash string, now time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	exp, ok := m.tokens[hash]
	if !ok || !exp.After(now) {
		return ErrNotFound
	}
	delete(m.tokens, hash)
	return nil
}

// ReplaceRecoveryCodes implements Store.
func (m *Memory) ReplaceRecoveryCodes(_ context.Context, hashes []string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.recovery = map[string]struct{}{}
	for _, h := range hashes {
		m.recovery[h] = struct{}{}
	}
	return nil
}

// ConsumeRecoveryCode implements Store.
func (m *Memory) ConsumeRecoveryCode(_ context.Context, hash string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.recovery[hash]; !ok {
		return ErrNotFound
	}
	delete(m.recovery, hash)
	return nil
}

// CountRecoveryCodes implements Store.
func (m *Memory) CountRecoveryCodes(_ context.Context) (int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.recovery), nil
}

// PutSession implements Store.
func (m *Memory) PutSession(_ context.Context, hash string, s Session) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.sessions[hash] = s
	return nil
}

// GetSession implements Store.
func (m *Memory) GetSession(_ context.Context, hash string, now time.Time) (Session, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	s, ok := m.sessions[hash]
	if !ok || !s.Expires.After(now) {
		return Session{}, ErrNotFound
	}
	return s, nil
}

// DeleteSession implements Store.
func (m *Memory) DeleteSession(_ context.Context, hash string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.sessions, hash)
	return nil
}

// DeleteSessionsExcept implements Store.
func (m *Memory) DeleteSessionsExcept(_ context.Context, keepHash string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for h := range m.sessions {
		if h != keepHash {
			delete(m.sessions, h)
		}
	}
	return nil
}

// PutCeremony implements Store.
func (m *Memory) PutCeremony(_ context.Context, hash string, c Ceremony) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.ceremony[hash] = c
	return nil
}

// TakeCeremony implements Store.
func (m *Memory) TakeCeremony(_ context.Context, hash string, now time.Time) (Ceremony, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	c, ok := m.ceremony[hash]
	if !ok {
		return Ceremony{}, ErrNotFound
	}
	delete(m.ceremony, hash)
	if !c.Expires.After(now) {
		return Ceremony{}, ErrNotFound
	}
	return c, nil
}

// Attempts implements Store.
func (m *Memory) Attempts(_ context.Context, scope string, now time.Time) (int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	a, ok := m.attempts[scope]
	if !ok || !a.expires.After(now) {
		return 0, nil
	}
	return a.count, nil
}

// RecordFailure implements Store.
func (m *Memory) RecordFailure(_ context.Context, scope string, now time.Time, window time.Duration) (int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	a, ok := m.attempts[scope]
	if !ok || !a.expires.After(now) {
		a = memAttempt{expires: now.Add(window)}
	}
	a.count++
	m.attempts[scope] = a
	return a.count, nil
}

// ClearAttempts implements Store.
func (m *Memory) ClearAttempts(_ context.Context, scope string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.attempts, scope)
	return nil
}
