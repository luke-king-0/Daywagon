package attribution

import (
	"strings"
	"testing"
)

func TestSanitize(t *testing.T) {
	long := strings.Repeat("a", 150)
	got := Sanitize(Source{
		UTMSource:   "  flyer_1 ",
		UTMMedium:   "email marketing",    // space: dropped
		UTMCampaign: long,                 // cut to 100
		Referrer:    "https://evil.com/x", // not a host: dropped
	})
	want := Source{UTMSource: "flyer_1", UTMCampaign: strings.Repeat("a", 100)}
	if got != want {
		t.Fatalf("got %+v, want %+v", got, want)
	}
	if !Sanitize(Source{UTMSource: "<script>", UTMMedium: "a;b", UTMCampaign: "é"}).IsZero() {
		t.Error("bad characters kept")
	}
	if got := Sanitize(Source{Referrer: "www.example.org"}); got.Referrer != "www.example.org" {
		t.Errorf("referrer = %q", got.Referrer)
	}
}
