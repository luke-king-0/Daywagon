package bookings

import (
	"testing"
	"time"
)

func TestNormalizeAndHashPhone(t *testing.T) {
	for _, tc := range []struct {
		raw  string
		want string
		ok   bool
	}{
		{"5135550100", "5135550100", true},
		{"(513) 555-0100", "5135550100", true},
		{"+1 513.555.0100", "5135550100", true},
		{"15135550100", "5135550100", true},
		{"25135550100", "", false},
		{"513555010", "", false},
		{"", "", false},
	} {
		got, ok := NormalizePhone(tc.raw)
		if ok != tc.ok || got != tc.want {
			t.Errorf("NormalizePhone(%q) = %q, %v; want %q, %v", tc.raw, got, ok, tc.want, tc.ok)
		}
	}
	h1 := HashPhone("(513) 555-0100")
	h2 := HashPhone("+1 513-555-0100")
	if h1 == "" || h1 != h2 || len(h1) != 64 {
		t.Fatalf("HashPhone mismatch: %q vs %q", h1, h2)
	}
	if HashPhone("bad") != "" {
		t.Fatalf("HashPhone(bad) = %q, want empty", HashPhone("bad"))
	}
}

func TestSMSConsentAndListByPhone(t *testing.T) {
	for name, mk := range bothStores() {
		t.Run(name, func(t *testing.T) {
			s := mk()
			t0 := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
			if m, ok := s.(*Memory); ok {
				m.SetNow(func() time.Time { return t0 })
			}
			if a, ok := s.(*AWS); ok {
				a.now = func() time.Time { return t0 }
			}
			id1 := newBooking(t, s, "a0000000000000000000000000000011", func(b *Booking) {
				b.Contact.Phone = "5135550101"
				b.SMSUpdates = true
				b.SMSConsentAt = "2026-12-01T10:00:00Z"
				b.SMSConsentVersion = "sms-v1"
			})
			t1 := t0.Add(time.Minute)
			if m, ok := s.(*Memory); ok {
				m.SetNow(func() time.Time { return t1 })
			}
			if a, ok := s.(*AWS); ok {
				a.now = func() time.Time { return t1 }
			}
			id2 := newBooking(t, s, "a0000000000000000000000000000012", func(b *Booking) {
				b.Contact.Phone = "5135550101"
			})
			_ = newBooking(t, s, "a0000000000000000000000000000013", func(b *Booking) {
				b.Contact.Phone = "5135550199"
			})

			got1, err := s.Get(ctx, id1)
			if err != nil {
				t.Fatal(err)
			}
			if !got1.SMSUpdates || got1.SMSConsentAt != "2026-12-01T10:00:00Z" || got1.SMSConsentVersion != "sms-v1" {
				t.Fatalf("sms consent = %v %q %q", got1.SMSUpdates, got1.SMSConsentAt, got1.SMSConsentVersion)
			}
			got2, err := s.Get(ctx, id2)
			if err != nil {
				t.Fatal(err)
			}
			if got2.SMSUpdates || got2.SMSConsentAt != "" {
				t.Fatalf("unexpected sms consent on id2: %v %q", got2.SMSUpdates, got2.SMSConsentAt)
			}

			list, err := s.ListByPhone(ctx, HashPhone("(513) 555-0101"))
			if err != nil {
				t.Fatal(err)
			}
			if len(list) != 2 || list[0].ID != id2 || list[1].ID != id1 {
				t.Fatalf("ListByPhone = %v, want [%s, %s]", list, id2, id1)
			}
			empty, err := s.ListByPhone(ctx, HashPhone("5135559999"))
			if err != nil || len(empty) != 0 {
				t.Fatalf("unknown phone = %v %v", empty, err)
			}
		})
	}
}
