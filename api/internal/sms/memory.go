package sms

import (
	"context"
	"sort"
	"sync"
	"time"
)

type attemptRow struct {
	count   int
	expires time.Time
}

type devOutboxEntry struct {
	rec     DevRecord
	expires time.Time
}

// Memory is an in-memory Store with the same expiry and conditional semantics as AWS. Used by tests and local dev.
type Memory struct {
	mu            sync.Mutex
	challenges    map[string]Challenge
	sessions      map[string]Session
	cooldowns     map[string]time.Time
	attempts      map[string]attemptRow
	optOuts       map[string]time.Time
	notifications map[string]time.Time
	devOutbox     []devOutboxEntry
}

// NewMemory returns an empty in-memory SMS store.
func NewMemory() *Memory {
	return &Memory{
		challenges:    map[string]Challenge{},
		sessions:      map[string]Session{},
		cooldowns:     map[string]time.Time{},
		attempts:      map[string]attemptRow{},
		optOuts:       map[string]time.Time{},
		notifications: map[string]time.Time{},
	}
}

// PutChallenge stores or overwrites the active challenge for key.
func (m *Memory) PutChallenge(_ context.Context, key string, c Challenge) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.challenges[key] = c
	return nil
}

// GetChallenge returns a live challenge, or ErrNotFound if absent or expired.
func (m *Memory) GetChallenge(_ context.Context, key string, now time.Time) (Challenge, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	c, ok := m.challenges[key]
	if !ok || !c.ExpiresAt.After(now) {
		return Challenge{}, ErrNotFound
	}
	return c, nil
}

// BumpChallengeGuess increments guesses for a live matching challenge and deletes it once it reaches MaxGuesses.
func (m *Memory) BumpChallengeGuess(_ context.Context, key, challengeIDHash string, now time.Time) (int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	c, ok := m.challenges[key]
	if !ok || !c.ExpiresAt.After(now) || c.ChallengeIDHash != challengeIDHash {
		return 0, ErrNotFound
	}
	c.Guesses++
	if c.Guesses >= c.MaxGuesses {
		delete(m.challenges, key)
	} else {
		m.challenges[key] = c
	}
	return c.Guesses, nil
}

// ConsumeChallenge atomically deletes a live, unexhausted challenge matching challengeIDHash.
func (m *Memory) ConsumeChallenge(_ context.Context, key, challengeIDHash string, now time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	c, ok := m.challenges[key]
	if !ok || !c.ExpiresAt.After(now) || c.ChallengeIDHash != challengeIDHash || c.Guesses >= c.MaxGuesses {
		return ErrNotFound
	}
	delete(m.challenges, key)
	return nil
}

// DeleteChallenge removes only the specified challenge.
func (m *Memory) DeleteChallenge(_ context.Context, key, challengeIDHash string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.challenges[key].ChallengeIDHash == challengeIDHash {
		delete(m.challenges, key)
	}
	return nil
}

// PutSession saves a session under sessionHash.
func (m *Memory) PutSession(_ context.Context, sessionHash string, s Session) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.sessions[sessionHash] = s
	return nil
}

// GetSession reads a live session, or ErrNotFound when missing or expired.
func (m *Memory) GetSession(_ context.Context, sessionHash string, now time.Time) (Session, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	s, ok := m.sessions[sessionHash]
	if !ok || !s.ExpiresAt.After(now) {
		return Session{}, ErrNotFound
	}
	return s, nil
}

// DeleteSession removes a session if present.
func (m *Memory) DeleteSession(_ context.Context, sessionHash string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.sessions, sessionHash)
	return nil
}

// CooldownUntil returns the active cooldown expiry for scope, or zero time when none is active.
func (m *Memory) CooldownUntil(_ context.Context, scope string, now time.Time) (time.Time, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	until, ok := m.cooldowns[scope]
	if !ok || !until.After(now) {
		return time.Time{}, nil
	}
	return until, nil
}

// ClaimCooldown reserves an unclaimed or expired cooldown.
func (m *Memory) ClaimCooldown(_ context.Context, scope string, now, until time.Time) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.cooldowns[scope].After(now) {
		return false, nil
	}
	m.cooldowns[scope] = until
	return true, nil
}

// ReleaseCooldown clears the matching cooldown after a failed send.
func (m *Memory) ReleaseCooldown(_ context.Context, scope string, until time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.cooldowns[scope].Equal(until) {
		delete(m.cooldowns, scope)
	}
	return nil
}

// Attempts returns the active attempt count for scope inside its window.
func (m *Memory) Attempts(_ context.Context, scope string, now time.Time) (int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	a, ok := m.attempts[scope]
	if !ok || !a.expires.After(now) {
		return 0, nil
	}
	return a.count, nil
}

// RecordAttempt increments the counter for scope inside its window.
func (m *Memory) RecordAttempt(_ context.Context, scope string, now time.Time, window time.Duration) (int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	a, ok := m.attempts[scope]
	if !ok || !a.expires.After(now) {
		a = attemptRow{count: 0, expires: now.Add(window)}
	}
	a.count++
	m.attempts[scope] = a
	return a.count, nil
}

// ClearAttempts deletes the attempt counter for scope.
func (m *Memory) ClearAttempts(_ context.Context, scope string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.attempts, scope)
	return nil
}

// IsOptedOut reports whether phoneHash has opted out of SMS.
func (m *Memory) IsOptedOut(_ context.Context, phoneHash string) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	_, ok := m.optOuts[phoneHash]
	return ok, nil
}

// SetOptOut records or clears an SMS opt-out for phoneHash.
func (m *Memory) SetOptOut(_ context.Context, phoneHash string, optedOut bool, at time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if optedOut {
		m.optOuts[phoneHash] = at
	} else {
		delete(m.optOuts, phoneHash)
	}
	return nil
}

// HasNotificationSent reports whether a live notification marker exists for key.
func (m *Memory) HasNotificationSent(_ context.Context, key string, now time.Time) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	exp, ok := m.notifications[key]
	return ok && exp.After(now), nil
}

// MarkNotificationSent writes a notification marker once; returns false if already present.
func (m *Memory) MarkNotificationSent(_ context.Context, key string, expires time.Time) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.notifications[key]; ok {
		return false, nil
	}
	m.notifications[key] = expires
	return true, nil
}

// ReleaseNotification clears a notification marker after a definitive delivery rejection.
func (m *Memory) ReleaseNotification(_ context.Context, key string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.notifications, key)
	return nil
}

// RecordDevSMS stores a fake dev SMS with an expiry.
func (m *Memory) RecordDevSMS(_ context.Context, rec DevRecord, expires time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.devOutbox = append(m.devOutbox, devOutboxEntry{rec: rec, expires: expires})
	return nil
}

// ListDevSMS returns live fake dev SMS records, newest first.
func (m *Memory) ListDevSMS(_ context.Context, now time.Time, limit int) ([]DevRecord, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []DevRecord
	for _, e := range m.devOutbox {
		if e.expires.After(now) {
			out = append(out, e.rec)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID > out[j].ID })
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}
