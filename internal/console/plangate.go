package console

// Plan gates on console controls. A control the account's plan does not
// include is shown switched off, with a short line saying why and, where
// billing is on, a link to the account's billing page, so the person is
// not offered a form only to be refused after sending it. The doors still
// refuse on their own (plancaps.go): the gate only changes what the page
// offers. Nothing here names a deployment's plans or prices; the answer
// comes from the account's effective limits and whether billing is on.

import (
	"context"
	"errors"
	"strings"
)

// planGate is what a gated control shows beside itself.
type planGate struct {
	Hint string // why the control is off
	// UpgradeURL is the account's billing page, "" when billing is off on
	// this deployment (plans assigned by an operator, nothing to buy) or
	// when this account's plan is one an operator assigned or sponsored
	// (Billing sells it no plan; Operator says whom to ask instead).
	UpgradeURL  string
	UpgradeText string
	Operator    string
	// PlatformSuffixes are the platform names this account may still
	// attach under (Settings only, withPlatformAddresses): the attach form
	// stays on, restricted to such names by Pattern.
	PlatformSuffixes      []string
	PlatformLine, Pattern string
}

// planChange is how an owner changes plan: the billing page's path, or
// operator true when the plan was assigned by an operator or sponsored
// (Billing then sells it nothing; billingcheckout.go refuses the same
// rows), or neither when billing is off. A plan that cannot be read reads
// as billing's: the billing page says what it can.
func (s *Server) planChange(acct *Account) (url string, operator bool) {
	if s.billing == nil || acct == nil {
		return "", false
	}
	if row, err := s.store.AccountPlan(acct.ID); err == nil && row != nil &&
		(row.Source == PlanSourceOperator || row.Source == PlanSourceSponsored) {
		return "", true
	}
	return billingPagePath(acct.Sqid), false
}

// customDomainGate is the gate for adding a custom domain: nil when the
// account's plan includes custom domains or plans are off. A plan that
// cannot be read (an assignment the catalog no longer prices) is gated
// too: the doors would refuse, so no page may invite a new attach or a
// detach ahead of one. Detach itself is never gated.
func (s *Server) customDomainGate(acct *Account) *planGate {
	err := s.checkCustomDomains(acct)
	if err == nil {
		return nil
	}
	var capErr *planCapError
	if !errors.As(err, &capErr) {
		return &planGate{Hint: capMessage("browser.gate.unread")}
	}
	g := &planGate{Hint: capMessage("browser.gate.custom_domain")}
	switch {
	case capErr.upgrade != "":
		g.UpgradeURL, g.UpgradeText = capErr.upgrade, capMessage("browser.gate.upgrade")
	case capErr.operator:
		g.Operator = capMessage("browser.gate.operator")
	}
	return g
}

// platformProbe is the label the gate asks the policy about: one no sqid
// can be (a hyphen is outside the sqid alphabet) and no account can hold
// by accident, so the answer is about the place, not the name.
const platformProbe = "probe-name"

// withPlatformAddresses is g for the Settings attach form: the names this
// account may still attach on this deployment, by the doors' own rules
// (domainHostPolicy, and createRefusal for names under a label), keep the
// form on for them, restricted by a pattern. They are a name directly
// under the apps domain where the policy opens those to this account (an
// unreserved deployment, or a delegated alias account on a reserved one),
// and a name under the account's sqid or the name it holds. The door still
// decides each name. A namespace read that fails leaves the form off.
func (s *Server) withPlatformAddresses(ctx context.Context, g *planGate, acct *Account) *planGate {
	domain := s.appsDomain()
	if g == nil || acct == nil || domain == "" {
		return g
	}
	v, err := s.loadNamespaces(ctx)
	if err != nil {
		return g
	}
	// HTML patterns run in the "v" flag mode, where a "-" in a class must
	// be escaped.
	label := `[a-z0-9]([a-z0-9\-]*[a-z0-9])?`
	quote := func(s string) string { return strings.ReplaceAll(s, ".", `\.`) }
	var suffixes, alts []string
	if s.domainHostPolicy(v, platformProbe+"."+domain, acct.Sqid) == hostOpen {
		suffixes, alts = append(suffixes, domain), append(alts, label+`\.`+quote(domain))
	}
	labels := []string{acct.Sqid}
	if held := v.byAccount[acct.Sqid]; held != "" {
		labels = append(labels, held)
	}
	for _, l := range labels {
		suffix := l + "." + domain
		probe := platformProbe + "." + suffix
		if s.domainHostPolicy(v, probe, acct.Sqid) == hostOpen && !s.createRefusal(v, probe, acct.Sqid, createNewHost) {
			suffixes = append(suffixes, suffix)
			alts = append(alts, label+`(\.`+label+`)*\.`+quote(suffix))
		}
	}
	if len(suffixes) == 0 {
		return g
	}
	out := *g
	out.PlatformSuffixes = suffixes
	out.PlatformLine = capMessage("browser.gate.platform_only")
	out.Pattern = "(" + strings.Join(alts, "|") + ")"
	return &out
}
