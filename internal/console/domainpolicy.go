package console

import (
	"slices"
	"strings"

	"github.com/carlosframework/platform/internal/domains"
)

func (s *Server) directAppsDomainHost(host string) bool {
	domain := strings.ToLower(strings.TrimSpace(s.cfg.AppsDomain))
	if domain == "" || !strings.HasSuffix(host, "."+domain) {
		return false
	}
	label := strings.TrimSuffix(host, "."+domain)
	return label != "" && !strings.Contains(label, ".")
}

func (s *Server) domainHostDenied(host, account string) bool {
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
