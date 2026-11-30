package httpapi

import (
	"encoding/json"
	"net/http"
	"net/url"
	"regexp"
)

// A directive name or a keyword such as "inline" or "eval". Anything else in a report is replaced, because the
// endpoint is public and its body is untrusted.
var cspWord = regexp.MustCompile(`^[a-z-]{1,40}$`)

// A hostname as the endpoint will log it. Anything else is replaced with "other".
var cspHost = regexp.MustCompile(`^[a-z0-9.-]{1,100}$`)

const maxCSPReportBody = 8 << 10

// cspReport logs a browser's Content-Security-Policy violation report (report-uri, sent by the enforced
// policy on every stage). It logs the violated directive and the blocked resource's scheme and host only: a full
// URL can carry a map key or query values. It always answers 204, so a bad report never shows as an error in the
// browser.
func cspReport() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Report struct {
				Effective string `json:"effective-directive"`
				Violated  string `json:"violated-directive"`
				Blocked   string `json:"blocked-uri"`
			} `json:"csp-report"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxCSPReportBody)).Decode(&body); err == nil {
			directive := body.Report.Effective
			if directive == "" {
				directive = body.Report.Violated
			}
			RequestLogger(r.Context()).WarnContext(r.Context(), "csp violation", "event", "security.csp_violation", "kind", "csp_violation",
				"directive", word(directive), "blocked", blockedOrigin(body.Report.Blocked))
		}
		w.WriteHeader(http.StatusNoContent)
	}
}

// blockedOrigin reduces a blocked-uri to its scheme and host. Keywords such as "inline", "eval" or "blob" pass
// through as they are.
func blockedOrigin(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme == "" {
		return word(raw)
	}
	if u.Host == "" {
		return word(u.Scheme) + ":"
	}
	return word(u.Scheme) + "://" + blockedHost(u.Hostname())
}

func word(s string) string {
	if cspWord.MatchString(s) {
		return s
	}
	return "other"
}

func blockedHost(s string) string {
	if cspHost.MatchString(s) {
		return s
	}
	return "other"
}
