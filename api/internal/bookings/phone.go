package bookings

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
)

// NormalizePhone strips non-digits and an optional leading US country code "1", returning a 10-digit US phone number.
func NormalizePhone(raw string) (string, bool) {
	var digits strings.Builder
	for _, r := range raw {
		if r >= '0' && r <= '9' {
			digits.WriteRune(r)
		}
	}
	phone := digits.String()
	if len(phone) == 11 && phone[0] == '1' {
		phone = phone[1:]
	}
	if len(phone) != 10 {
		return "", false
	}
	return phone, true
}

// HashPhone returns the hex SHA-256 lookup key for a phone number, or "" when phone is not a valid 10-digit US number.
// Raw phone numbers are never stored in index keys or rate-limit scopes.
func HashPhone(phone string) string {
	norm, ok := NormalizePhone(phone)
	if !ok {
		return ""
	}
	sum := sha256.Sum256([]byte("phone:" + norm))
	return hex.EncodeToString(sum[:])
}
