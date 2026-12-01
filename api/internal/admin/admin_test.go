package admin

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestHashMatchesShell(t *testing.T) {
	// infra/admin-invite.sh stores printf '%s' "$token" | shasum -a 256; this is that digest of "abc".
	if got := Hash("abc"); got != "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad" {
		t.Fatalf("Hash = %s", got)
	}
}

func TestRecoveryCodes(t *testing.T) {
	codes, hashes, err := newRecoveryCodes()
	if err != nil || len(codes) != 10 || len(hashes) != 10 {
		t.Fatalf("%v %d %d", err, len(codes), len(hashes))
	}
	seen := map[string]bool{}
	for i, c := range codes {
		if len(c) != 19 || c[4] != '-' || c[9] != '-' || c[14] != '-' || seen[c] {
			t.Errorf("code %q", c)
		}
		seen[c] = true
		norm, ok := normalizeRecoveryCode(strings.ToLower(c))
		if !ok || Hash(norm) != hashes[i] {
			t.Errorf("code %q does not round-trip", c)
		}
	}
	for _, bad := range []string{"", "AAAA-AAAA-AAAA", "AAAA-AAAA-AAAA-AAAAA", "AAAA-AAAA-AAAA-AAA0", "AAAA-AAAA-AAAA-AAAI", "AAAA-AAAA-AAAA-AA!A"} {
		if _, ok := normalizeRecoveryCode(bad); ok {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestNewServiceOrigin(t *testing.T) {
	for _, bad := range []string{"", "d123.cloudfront.net", "ftp://x.example", "https://", "https://x.example/admin", "not a url"} {
		if _, err := NewService(NewMemory(), bad, nil); err == nil {
			t.Errorf("origin %q accepted", bad)
		}
	}
	for in, want := range map[string]string{
		"https://d123.cloudfront.net":  "https://d123.cloudfront.net",
		"https://d123.cloudfront.net/": "https://d123.cloudfront.net",
		"http://localhost:5173":        "http://localhost:5173",
	} {
		s, err := NewService(NewMemory(), in, nil)
		if err != nil || s.Origin() != want {
			t.Errorf("%q: %v %v", in, s, err)
		}
	}
}

func TestMemoryStoreConditionalSemantics(t *testing.T) {
	ctx := context.Background()
	m := NewMemory()
	now := time.Now()
	_ = m.PutEnrolToken(ctx, "t", now.Add(time.Minute))
	if err := m.ConsumeEnrolToken(ctx, "t", now); err != nil {
		t.Fatal(err)
	}
	if err := m.ConsumeEnrolToken(ctx, "t", now); !errors.Is(err, ErrNotFound) {
		t.Errorf("reuse = %v", err)
	}
	_ = m.AddCredential(ctx, Credential{ID: "only"})
	if err := m.AddCredential(ctx, Credential{ID: "only"}); !errors.Is(err, ErrExists) {
		t.Errorf("dup = %v", err)
	}
	if err := m.DeleteCredential(ctx, "only"); !errors.Is(err, ErrLastCredential) {
		t.Errorf("last = %v", err)
	}
}

// A session opened with a leaked recovery code must not outlive a rotation done from another session.
func TestRotationEndsOtherSessions(t *testing.T) {
	ctx := context.Background()
	for name, rotate := range map[string]func(s *Service, keep string) error{
		"regenerate": func(s *Service, keep string) error { _, err := s.RegenerateRecoveryCodes(ctx, keep); return err },
		"remove device": func(s *Service, keep string) error {
			ds, err := s.Devices(ctx)
			if err != nil {
				return err
			}
			return s.RemoveDevice(ctx, ds[1].ID, keep)
		},
	} {
		t.Run(name, func(t *testing.T) {
			m := NewMemory()
			s, err := NewService(m, "https://rb.test", nil)
			if err != nil {
				t.Fatal(err)
			}
			now := time.Now()
			_ = m.AddCredential(ctx, Credential{ID: "c1", CreatedAt: now})
			_ = m.AddCredential(ctx, Credential{ID: "c2", CreatedAt: now.Add(time.Second)})
			a, err := s.newSession(ctx, "recovery", "")
			if err != nil {
				t.Fatal(err)
			}
			b, err := s.newSession(ctx, "passkey", "c1")
			if err != nil {
				t.Fatal(err)
			}
			if err := rotate(s, b); err != nil {
				t.Fatal(err)
			}
			if _, err := s.Session(ctx, a); !errors.Is(err, ErrUnauthorized) {
				t.Errorf("recovery session = %v, want ErrUnauthorized", err)
			}
			if _, err := s.Session(ctx, b); err != nil {
				t.Errorf("caller's session = %v", err)
			}
		})
	}
}

// A removal that doesn't happen must not sign anyone out.
func TestRefusedRemoveDeviceKeepsSessions(t *testing.T) {
	ctx := context.Background()
	for name, id := range map[string]string{"last credential": "", "unknown id": "nope"} {
		t.Run(name, func(t *testing.T) {
			m := NewMemory()
			s, err := NewService(m, "https://rb.test", nil)
			if err != nil {
				t.Fatal(err)
			}
			_ = m.AddCredential(ctx, Credential{ID: "c1", CreatedAt: time.Now()})
			other, err := s.newSession(ctx, "recovery", "")
			if err != nil {
				t.Fatal(err)
			}
			keep, err := s.newSession(ctx, "passkey", "c1")
			if err != nil {
				t.Fatal(err)
			}
			want := ErrNotFound
			if id == "" {
				ds, err := s.Devices(ctx)
				if err != nil {
					t.Fatal(err)
				}
				id, want = ds[0].ID, ErrLastCredential
			}
			if err := s.RemoveDevice(ctx, id, keep); !errors.Is(err, want) {
				t.Fatalf("RemoveDevice = %v, want %v", err, want)
			}
			if _, err := s.Session(ctx, other); err != nil {
				t.Errorf("other session = %v", err)
			}
		})
	}
}

// sweepHook wraps a Store so a test can fail or react to DeleteSessionsExcept calls.
type sweepHook struct {
	Store
	calls int
	fail  func(call int) error
	on    func(call int)
}

func (h *sweepHook) DeleteSessionsExcept(ctx context.Context, keep string) error {
	h.calls++
	if h.on != nil {
		h.on(h.calls)
	}
	if h.fail != nil {
		if err := h.fail(h.calls); err != nil {
			return err
		}
	}
	return h.Store.DeleteSessionsExcept(ctx, keep)
}

func newRecoveryTestService(t *testing.T, h *sweepHook) *Service {
	t.Helper()
	h.Store = NewMemory()
	s, err := NewService(h, "https://rb.test", nil)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// A failed first sweep aborts before the codes change, so the old ones still work.
func TestRegenerateSweepFailureKeepsOldCodes(t *testing.T) {
	ctx := context.Background()
	boom := errors.New("sweep failed")
	h := &sweepHook{fail: func(int) error { return boom }}
	s := newRecoveryTestService(t, h)
	old, err := s.replaceRecoveryCodes(ctx)
	if err != nil {
		t.Fatal(err)
	}
	keep, err := s.newSession(ctx, "recovery", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.RegenerateRecoveryCodes(ctx, keep); !errors.Is(err, boom) {
		t.Fatalf("err = %v, want the sweep error", err)
	}
	if _, _, err := s.RecoverySignIn(ctx, old[0], "1.2.3.4"); err != nil {
		t.Errorf("old code after failed rotation: %v", err)
	}
}

// A session opened with an old code between the two sweeps is ended by the second one.
func TestRegenerateSweepsAfterReplace(t *testing.T) {
	ctx := context.Background()
	h := &sweepHook{}
	s := newRecoveryTestService(t, h)
	keep, err := s.newSession(ctx, "recovery", "")
	if err != nil {
		t.Fatal(err)
	}
	var mid string
	h.on = func(call int) {
		if call == 1 {
			mid, _ = s.newSession(ctx, "recovery", "")
		}
	}
	codes, err := s.RegenerateRecoveryCodes(ctx, keep)
	if err != nil || len(codes) != RecoveryCodeCount {
		t.Fatalf("codes = %d, err = %v", len(codes), err)
	}
	if h.calls != 2 {
		t.Errorf("sweeps = %d, want 2", h.calls)
	}
	if _, err := s.Session(ctx, mid); !errors.Is(err, ErrUnauthorized) {
		t.Errorf("mid-rotation session = %v, want ErrUnauthorized", err)
	}
	if _, err := s.Session(ctx, keep); err != nil {
		t.Errorf("caller's session = %v", err)
	}
}

// The new codes are shown once, so a failed second sweep still returns them.
func TestRegenerateSecondSweepFailureReturnsCodes(t *testing.T) {
	ctx := context.Background()
	h := &sweepHook{fail: func(call int) error {
		if call == 2 {
			return errors.New("sweep failed")
		}
		return nil
	}}
	s := newRecoveryTestService(t, h)
	keep, err := s.newSession(ctx, "recovery", "")
	if err != nil {
		t.Fatal(err)
	}
	codes, err := s.RegenerateRecoveryCodes(ctx, keep)
	if err != nil || len(codes) != RecoveryCodeCount {
		t.Fatalf("codes = %d, err = %v", len(codes), err)
	}
}

// A failed sweep leaves the device in place, so a retry still ends the sessions.
func TestRemoveDeviceSweepFailureKeepsDevice(t *testing.T) {
	ctx := context.Background()
	boom := errors.New("sweep failed")
	h := &sweepHook{fail: func(int) error { return boom }}
	s := newRecoveryTestService(t, h)
	now := time.Now()
	_ = h.AddCredential(ctx, Credential{ID: "c1", CreatedAt: now})
	_ = h.AddCredential(ctx, Credential{ID: "c2", CreatedAt: now.Add(time.Second)})
	ds, err := s.Devices(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.RemoveDevice(ctx, ds[1].ID, "keep"); !errors.Is(err, boom) {
		t.Fatalf("RemoveDevice = %v, want the sweep error", err)
	}
	if got, err := s.Devices(ctx); err != nil || len(got) != 2 {
		t.Errorf("devices = %v, err = %v", got, err)
	}
	h.fail = nil
	if err := s.RemoveDevice(ctx, ds[1].ID, "keep"); err != nil {
		t.Errorf("retry = %v", err)
	}
}
