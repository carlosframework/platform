package console

import (
	"context"
	"log"
	"slices"
	"strings"

	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/provision"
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

// hostPolicy is the /domains doors' answer about a hostname, decided from
// the name and the deployment's config alone, before any claim is read. It
// can therefore never say anything about who holds a claim.
type hostPolicy int

const (
	// hostOpen is an ordinary hostname: any member may attach it.
	hostOpen hostPolicy = iota
	// hostPlatform is in the deployment's own zones (platformDomains). Only
	// a platform operator may attach it, through the --platform door, and
	// only a platform operator may change or release a claim on it (#209).
	hostPlatform
	// hostReserved is refused to everyone, operators included
	// (reservedDomains, and the console's own hostnames by exact name).
	hostReserved
)

func (p hostPolicy) String() string {
	switch p {
	case hostOpen:
		return "open"
	case hostPlatform:
		return "platform"
	case hostReserved:
		return "reserved"
	}
	return "unknown"
}

// domainHostPolicy classifies an attach of host by account. Every /domains
// door (the CLI API door, the console form's attachDomain, and the paths and
// detach doors) asks this one question, so they cannot drift. The console's
// own hostnames are reserved by exact name on every deployment
// (consoleHosts); reservedDomains and platformDomains cover whole subtrees,
// and reserved wins where the two overlap (a tunnel host under a
// CONSOLE_DENY_DOMAINS entry stays reserved).
//
// v is the request's namespace view (account subdomains §4.5): a host under
// another account's held name is reserved exactly as one under its sqid. A
// door that creates nothing (detach, paths) passes the zero view, which
// knows sqids only, and so keeps the answer it gave before names existed
// whatever the namespace listing does; the plan cap's custom-domain test
// passes it too, as no host under the apps domain is a custom domain.
func (s *Server) domainHostPolicy(v namespaceView, host, account string) hostPolicy {
	if s.demoDomainReserved(host) || slices.Contains(s.consoleHosts(), host) {
		return hostReserved
	}
	// provision.SidecarSuffix names a sidecar process, never a hostname
	// anyone serves. attachDomain refuses it with its own message; this
	// covers the API door's alias branch, which does not reach that check,
	// and keeps a deny entry naming the suffix from turning it into a
	// platform name the operator's door would lift (Astra review, #209).
	if strings.HasSuffix(host, provision.SidecarSuffix) {
		return hostReserved
	}
	// Another live account's <sqid>.<apps-domain> namespace (#215), or a
	// name another account holds (account subdomains §4.5): reserved to
	// everyone, the operator's door included, and whatever
	// ReservePlatformDomains says.
	if s.otherAccountsNamespace(v, host, account) {
		return hostReserved
	}
	allowed := domains.ValidSqid(account) && slices.Contains(s.cfg.AppsDomainAliasAccounts, account) && s.directAppsDomainHost(host)
	if allowed {
		domain := strings.ToLower(strings.TrimSpace(s.cfg.AppsDomain))
		label := strings.TrimSuffix(host, "."+domain)
		if domains.ValidSqid(label) {
			return hostReserved
		}
	}
	if domains.HostDenied(host, s.reservedDomains(allowed)) {
		return hostReserved
	}
	if s.cfg.DemoAPIOrigin != "" && host == strings.TrimPrefix(s.cfg.DemoAPIOrigin, "https://") {
		return hostPlatform
	}
	if domains.HostDenied(host, s.platformDomains(allowed)) {
		return hostPlatform
	}
	return hostOpen
}

// domainHostDenied reports whether a MEMBER's attach of host by account is
// refused as platform-managed. It knows sqids, not held names (the zero
// namespaceView): its one door, the domain purchase, asks about registrable
// domains, never names under the apps domain. Every door that creates under
// the apps domain asks domainHostPolicy with the request's view.
func (s *Server) domainHostDenied(host, account string) bool {
	return s.domainHostPolicy(namespaceView{}, host, account) != hostOpen
}

// platformOperator reports whether addr may use the platform door (#209):
// attach a hostname in the deployment's own zones, and change or release a
// claim on one. It is apiSystemRoller's rule, in its order: an owner of the
// ops account, or an address on SystemOperators (CARLOS_SYSTEM_OPERATORS).
// The owner check comes first and a store error is not the end, so a listed
// operator still gets in on a console whose role lookup failed, and a store
// error is never what admits anyone.
//
// It grants no reach into an account: every door that asks it has already
// established that addr may act on the account and app in question.
func (s *Server) platformOperator(addr string) bool {
	if addr == "" {
		return false
	}
	role, err := s.store.Role(OpsAccountID, addr)
	if err != nil {
		log.Printf("console: platform operator: role: %v", err)
	}
	if err == nil && role == RoleOwner {
		return true
	}
	return s.systemOperator(addr)
}

// principalPlatformOperator is platformOperator for an API caller: only a
// person can be one. A service credential acts for an app, never for the
// deployment.
func (s *Server) principalPlatformOperator(p Principal) bool {
	return p.Kind == PrincipalUser && s.platformOperator(p.Address)
}

// platformOperatorMsg is the refusal for a caller who asks for the platform
// door, or writes to a platform hostname's claim, without being an operator.
const platformOperatorMsg = "that hostname is platform-managed. only a platform operator (an ops account owner, or an address on CARLOS_SYSTEM_OPERATORS) can attach or change it"

// appsNamespace returns the account whose namespace host falls in, from the
// label directly under the apps domain: "bes" for bes.<apps-domain> and for
// anything under it, such as web.bes.<apps-domain>, and, for a name an
// account holds (account subdomains §4.5), that account's sqid for
// harbour.<apps-domain> and web.harbour.<apps-domain>. "" when host is not
// under the apps domain or the label is neither sqid-shaped nor a held name.
// known is false when the label's namespace claim did not read: held, by an
// account nobody can name. For a sqid label this is shape only: whether an
// account with that sqid exists is the caller's question.
func (s *Server) appsNamespace(v namespaceView, host string) (owner string, known bool) {
	label, _ := s.appsLabel(host)
	if label == "" {
		return "", true
	}
	return v.labelOwner(label)
}

// otherAccountsNamespace reports whether host is in ANOTHER account's
// namespace (#215): <sqid>.<apps-domain> or anything under it, where sqid
// names an account (live or deleted) that is not account.
//
// Refused on every deployment, with or without ReservePlatformDomains. That
// setting decides whether the apps domain is the operator's to hand out,
// which is a real choice on a self-hosted box; it was never meant to decide
// whether one tenant may take another's addresses. Without this, an account
// could attach new.<their-sqid>.<apps-domain>, which serves at once through
// the DNS wildcard and their account wildcard certificate, and then stop
// them creating an app of that name (claimApp's apexHolder check).
//
// Only labels some account has held. A sqid-shaped label nobody has held
// stays an ordinary name, as it always was on a deployment that does not reserve the apps
// domain (www and app are both sqid-shaped). What such a name cannot do is
// become a first route, because a first route under the apps domain would
// make the edge order a wildcard for its label (firstRouteOutsideNamespace).
//
// A lookup failure refuses: the cost of a false refusal is a retry, and the
// cost of a false admission is another tenant's address.
//
// A name another account holds (account subdomains §4.5) is that account's
// namespace exactly as its sqid is, and needs no lookup: the view says whose
// it is. A name whose claim did not read is held by an account nobody can
// name, so it is refused to everyone. A removed name stops protecting at
// once, on the next request's view.
func (s *Server) otherAccountsNamespace(v namespaceView, host, account string) bool {
	owner, known := s.appsNamespace(v, host)
	if !known {
		return true
	}
	if owner == "" || owner == account {
		return false
	}
	label, _ := s.appsLabel(host)
	if v.byName[label] != "" {
		return true // another account's held name
	}
	// Otherwise owner is the sqid-shaped label itself.
	if s.store == nil {
		return true // no account table to ask: refuse, as on a lookup failure
	}
	// AccountAnyBySqid, not AccountBySqid: a deleted account's namespace
	// stays reserved too. Its tombstone keeps the sqid from ever being
	// reissued, and a name claimed under it would keep serving through the
	// apps-domain wildcard DNS while looking like that account's address.
	a, _, err := s.store.AccountAnyBySqid(label)
	if err != nil {
		log.Printf("console: domains: account lookup for %s: %v — refusing", host, err)
		return true
	}
	return a != nil
}

// firstRouteOutsideNamespace reports whether a FIRST-ROUTE attach of host by
// account would mint a route in a namespace under the apps domain that is not
// the account's own: two or more labels under it, with a sqid-shaped label
// that is not this account's sqid. Such a route is Provisioned, and the edge
// derives an account wildcard parent, <label>.<apps-domain>, from every
// Provisioned route two labels under the apps domain (edge.parentsFor), so
// each invented label would order a wildcard certificate against the
// deployment's shared ACME budget. otherAccountsNamespace already refuses a
// live account's label; this covers the labels no account holds YET.
//
// Labels that could never be a sqid are left alone here: parentsFor derives
// no parent from them, so a first route under one costs one ordinary
// per-host certificate, as any custom domain does. (Under account
// subdomains' choice B, createRefusal refuses every new host under a label
// that is not the account's before this is asked; this keeps its own rule.)
//
// A held name is a namespace like a sqid (account subdomains §4.5): another
// account's name refuses, and so does one whose claim did not read.
func (s *Server) firstRouteOutsideNamespace(v namespaceView, host, account string) bool {
	if _, depth := s.appsLabel(host); depth < 2 {
		return false
	}
	owner, known := s.appsNamespace(v, host)
	return !known || (owner != "" && owner != account)
}

// domainProofExempt reports whether account's claim on host needs no TXT
// proof, because the platform, not a customer zone, answers for the name:
// the account's own namespace under the apps domain (its sqid, or a name it
// holds, account subdomains §4.5), and the one-label names an operator
// delegated to it (CONSOLE_APPS_DOMAIN_ALIAS_ACCOUNTS). None has a zone the
// member could publish a record in, and all were already settled as this
// account's by the deployment's own config or its operator.
func (s *Server) domainProofExempt(v namespaceView, host, account string) bool {
	if owner, known := s.appsNamespace(v, host); known && owner == account && account != "" {
		return true
	}
	// A platform hostname (#209) is in the deployment's own zones: only a
	// platform operator gets past the door to attach one, and its zone is
	// the operator's, so the operator's say-so is the proof.
	if s.domainHostPolicy(v, host, account) == hostPlatform {
		return true
	}
	return domains.ValidSqid(account) && slices.Contains(s.cfg.AppsDomainAliasAccounts, account) && s.directAppsDomainHost(host)
}

// challengeDeployment is the deployment name ownership tokens are bound to
// (domains.ChallengeToken): the console's own hostname.
func (s *Server) challengeDeployment() string {
	if hosts := s.consoleHosts(); len(hosts) > 0 {
		return hosts[0]
	}
	return ""
}

// domainChallenge is the TXT record that proves account controls host.
func (s *Server) domainChallenge(host, account string) dnsRecord {
	return dnsRecord{
		Type: "TXT", Name: domains.ChallengeName(host),
		Value: domains.ChallengeToken(s.challengeDeployment(), account, host),
		TTL:   domainRecordTTL, Set: "verify", Required: true,
	}
}

// domainProver returns the proof AttachClaimProven asks for: true when the
// name is proof-exempt, otherwise whether ChallengeName(host) carries this
// account's token right now. Any lookup failure is "not proven" — the claim
// is then written pending and the member retries, which is the safe
// direction for a check whose whole job is to refuse the unproven.
//
// With DomainProof off (the default) every attach is proven by definition,
// so claims are written verified and the resolver is never asked: the
// behaviour this door had before #215.
func (s *Server) domainProver(ctx context.Context, v namespaceView, host, account string) func() bool {
	return func() bool {
		if !s.cfg.DomainProof || s.domainProofExempt(v, host, account) {
			return true
		}
		return s.domainChallengeHeld(ctx, host, account)
	}
}

// domainChallengeHeld reports whether ChallengeName(host) carries
// account's token right now, whatever DomainProof says. Any lookup failure
// is "not held".
func (s *Server) domainChallengeHeld(ctx context.Context, host, account string) bool {
	if s.lookupTXT == nil {
		return false
	}
	want := domains.ChallengeToken(s.challengeDeployment(), account, host)
	got, err := s.lookupTXT(ctx, domains.ChallengeName(host))
	if err != nil {
		return false
	}
	for _, v := range got {
		if strings.TrimSpace(v) == want {
			return true
		}
	}
	return false
}
