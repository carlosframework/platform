package console

import (
	"net/url"
	"strings"
	"unicode"
)

// The claim page footer shows two optional items: a link to the deployment's
// demo terms and a mailto link for abuse reports. The deployment configures
// both (Config.DemoTermsURL, Config.DemoAbuseAddress); the platform names
// neither. Each item renders only when its value passes the checks below, and
// with neither the page is byte-for-byte what it was before the footer.
type demoClaimFooter struct{ TermsURL, Abuse string }

// On reports whether anything renders. The footer's CSS rides on it.
func (f demoClaimFooter) On() bool { return f.TermsURL != "" || f.Abuse != "" }

// demoClaimFooter validates here, at render time, so a Config built directly
// (tests, embedders) is held to the same rules as one loaded from the environment.
func (s *Server) demoClaimFooter() demoClaimFooter {
	var f demoClaimFooter
	if ValidDemoTermsURL(s.cfg.DemoTermsURL) {
		f.TermsURL = s.cfg.DemoTermsURL
	}
	if ValidDemoAbuseAddress(s.cfg.DemoAbuseAddress) {
		f.Abuse = s.cfg.DemoAbuseAddress
	}
	return f
}

// ValidDemoTermsURL accepts an absolute HTTPS URL without credentials.
func ValidDemoTermsURL(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && u.Scheme == "https" && u.Hostname() != "" && u.User == nil && u.Opaque == "" && !strings.Contains(raw, "\\") && strings.IndexFunc(raw, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) < 0
}

// AbuseURL encodes the address as a recipient, so punctuation in its local
// part cannot turn into mailto headers or a fragment.
func (f demoClaimFooter) AbuseURL() string { return "mailto:" + url.PathEscape(f.Abuse) }

// ValidDemoAbuseAddress accepts a single plain dot-atom address with a DNS
// hostname. Display names, quoted addresses, whitespace and controls fail.
func ValidDemoAbuseAddress(s string) bool {
	if s == "" || len(s) > 254 {
		return false
	}
	local, domain, ok := strings.Cut(s, "@")
	if !ok || local == "" || domain == "" || len(local) > 64 || strings.Contains(domain, "@") {
		return false
	}
	for i := 0; i < len(local); i++ {
		if c := local[i]; !mailAlnum(c) && !strings.ContainsRune(".!#$%&'*+-/=?^_`{|}~", rune(c)) {
			return false
		}
	}
	if local[0] == '.' || local[len(local)-1] == '.' || strings.Contains(local, "..") {
		return false
	}
	for _, label := range strings.Split(domain, ".") {
		if label == "" || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for i := 0; i < len(label); i++ {
			if c := label[i]; !mailAlnum(c) && c != '-' {
				return false
			}
		}
	}
	return true
}

func mailAlnum(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9'
}
