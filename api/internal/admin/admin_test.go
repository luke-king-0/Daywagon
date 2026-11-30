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
