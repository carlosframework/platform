package edge

import (
	"slices"
	"strings"
)

// DNS01Scope is the operator's authorization to act for a hostname before its
// DNS points at the deployment (#1293): the zones named in CARLOS_DNS01_ZONES,
// for claims of the accounts named in CARLOS_DNS01_ACCOUNTS. Two readers hold
// the same rule, which is why it lives in one exported place:
//
//   - the issuer's pre-issuer (precert.go) orders certificates over DNS-01
//     only for names it allows;
//   - a home box's edges-file writer (internal/host) publishes an alias that
//     is not pointing yet, marked dns_pointing false, only for a name it
//     allows that already has a current certificate, so every edge can relay
//     it before the DNS switch.
//
// The zero value allows nothing.
type DNS01Scope struct {
	Zones    []string
	Accounts []string
}

// DNS01ScopeFromEnv reads both settings through getenv. Quiet: an entry that
// does not parse is dropped without a log line, because the edges-file writer
// reads this on every pass; the edge logs bad entries once, at start.
func DNS01ScopeFromEnv(getenv func(string) string) DNS01Scope {
	return DNS01Scope{
		Zones:    parseDNS01Zones(getenv("CARLOS_DNS01_ZONES"), false),
		Accounts: parseDNS01Accounts(getenv("CARLOS_DNS01_ACCOUNTS"), false),
	}
}

// Allows reports whether host, claimed by account, is inside the scope: the
// account is named, and host is a named zone or a name under one.
func (s DNS01Scope) Allows(host, account string) bool {
	if account == "" || !slices.Contains(s.Accounts, account) {
		return false
	}
	host = strings.TrimSuffix(strings.ToLower(host), ".")
	for _, z := range s.Zones {
		if host == z || strings.HasSuffix(host, "."+z) {
			return true
		}
	}
	return false
}
