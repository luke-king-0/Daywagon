// Package attribution holds the anonymous marketing source of a quote or booking: UTM values and the referrer host.
// Values come from the URL of the visitor's page, so every one is sanitized before it is stored.
package attribution

import "strings"

const maxLen = 100

// Source is where a visitor came from. Empty fields mean unknown.
type Source struct {
	UTMSource   string `json:"utmSource,omitempty"`
	UTMMedium   string `json:"utmMedium,omitempty"`
	UTMCampaign string `json:"utmCampaign,omitempty"`
	// Referrer is a host name only.
	Referrer string `json:"referrer,omitempty"`
}

// Sanitize cleans each value. A value is trimmed, cut to 100 characters and dropped when it holds anything outside
// [A-Za-z0-9._-]. A referrer must also look like a bare host name, with no scheme, path or port.
func Sanitize(s Source) Source {
	return Source{
		UTMSource:   clean(s.UTMSource),
		UTMMedium:   clean(s.UTMMedium),
		UTMCampaign: clean(s.UTMCampaign),
		Referrer:    clean(s.Referrer),
	}
}

// IsZero is true when no value is set.
func (s Source) IsZero() bool { return s == Source{} }

func clean(v string) string {
	v = strings.TrimSpace(v)
	if len(v) > maxLen {
		v = v[:maxLen]
	}
	for i := 0; i < len(v); i++ {
		c := v[i]
		ok := c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '.' || c == '_' || c == '-'
		if !ok {
			return ""
		}
	}
	return v
}
