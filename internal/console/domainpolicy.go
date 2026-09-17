package console

import (
	"slices"
	"strings"

	"github.com/carlosframework/platform/internal/domains"
)

// directAppsDomainHost reports whether host is one label under the apps
// domain on a deployment that reserves platform domains. Those names get the
// delegated-alias limits: no wildcard, no catchall, no first route. Without
// ReservePlatformDomains the apps domain is not reserved, so the answer is
// false and the names are ordinary custom domains.
func (s *Server) directAppsDomainHost(host string) bool {
	if !s.cfg.ReservePlatformDomains {
		return false
	}
	domain := strings.ToLower(strings.TrimSpace(s.cfg.AppsDomain))
	if domain == "" || !strings.HasSuffix(host, "."+domain) {
		return false
	}
	label := strings.TrimSuffix(host, "."+domain)
	return label != "" && !strings.Contains(label, ".")
}

// domainHostDenied reports whether an attach of host by account is refused
// as platform-managed. Both /domains doors (the CLI API door and the console
// form's attachDomain) ask this one question, so the two cannot drift. The
// console's own hostnames are refused by exact name on every deployment
// (consoleHosts); deniedDomains refuses whole subtrees.
func (s *Server) domainHostDenied(host, account string) bool {
	if slices.Contains(s.consoleHosts(), host) {
		return true
	}
	allowed := domains.ValidSqid(account) && slices.Contains(s.cfg.AppsDomainAliasAccounts, account) && s.directAppsDomainHost(host)
	if allowed {
		domain := strings.ToLower(strings.TrimSpace(s.cfg.AppsDomain))
		label := strings.TrimSuffix(host, "."+domain)
		if domains.ValidSqid(label) {
			return true
		}
	}
	return domains.HostDenied(host, s.deniedDomains(allowed))
}
