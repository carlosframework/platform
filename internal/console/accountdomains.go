package console

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"golang.org/x/net/publicsuffix"

	"github.com/carlosframework/platform/internal/domains"
)

// domainAddress is one address under an account's domain: a custom-domain
// claim of the account's, on one of its apps.
type domainAddress struct {
	Host, App  string
	AppInTrash bool
	State      string // the attach state (live, pending-dns, ...), as the app's Domains tab shows it
	Detail     string // the state's sentence (domainState), which Check now repeats for a failing certificate
	// Wildcard and Regional are the claim's: a wildcard needs its
	// certificate's delegation record, a regional claim points per region.
	Wildcard, Regional bool
	claim              domains.Claim // the claim the address is, for its DNS advice (claimDNSAdvice)
	backoff            bool          // its issuer rate limit, for Check now (issuerBackoff)
}

// domainCard is one registrable domain the account uses (spec §11.3): bought
// here (Registration set), being bought (Purchase set), or registered
// elsewhere and attached to its apps (both nil).
type domainCard struct {
	Domain       string              // registrable domain (publicsuffix.EffectiveTLDPlusOne), A-label
	Registration *DomainRegistration // nil: registered elsewhere
	Purchase     *DomainPurchase     // a non-terminal purchase for this domain, if any
	Addresses    []domainAddress     // sorted: apex, www, then by host
}

// accountDomains is every domain the account uses, sorted by Domain: the
// Domains page's cards and the CLI list. Nothing new is stored for a domain
// registered elsewhere; its card is its addresses, grouped.
func (s *Server) accountDomains(ctx context.Context, acct *Account) ([]domainCard, error) {
	return s.assembleDomainCards(ctx, acct, "")
}

// accountDomain is one card of accountDomains; nil, nil when the account
// has no such card. It reads the attach state only for the apps holding
// that domain's addresses.
func (s *Server) accountDomain(ctx context.Context, acct *Account, domain string) (*domainCard, error) {
	domain = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(domain)), ".")
	if domain == "" {
		return nil, nil
	}
	cards, err := s.assembleDomainCards(ctx, acct, domain)
	if err != nil || len(cards) == 0 {
		return nil, err
	}
	return &cards[0], nil
}

// domainCardKey is the card a host belongs to: the registrable domain of
// the host without a leading "*.". A host that is itself a public suffix
// (no attach accepts one) is its own card rather than lost.
func domainCardKey(host string) string {
	h := strings.TrimPrefix(strings.ToLower(host), "*.")
	if d, err := publicsuffix.EffectiveTLDPlusOne(h); err == nil {
		return d
	}
	return h
}

// assembleDomainCards builds the cards, all of them when only is "", else
// at most the one for only.
func (s *Server) assembleDomainCards(ctx context.Context, acct *Account, only string) ([]domainCard, error) {
	byDomain := map[string]*domainCard{}
	card := func(d string) *domainCard {
		c, ok := byDomain[d]
		if !ok {
			c = &domainCard{Domain: d}
			byDomain[d] = c
		}
		return c
	}
	if err := s.domainCardRecords(ctx, acct, only, card); err != nil {
		return nil, err
	}
	if err := s.domainCardAddresses(ctx, acct, only, card); err != nil {
		return nil, err
	}
	out := make([]domainCard, 0, len(byDomain))
	for _, c := range byDomain {
		sortDomainAddresses(c.Domain, c.Addresses)
		out = append(out, *c)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Domain < out[j].Domain })
	return out, nil
}

// domainCardRecords adds the account's registrations and live purchases.
// AccountDomainPurchases is newest first, so a card keeps the newest.
func (s *Server) domainCardRecords(ctx context.Context, acct *Account, only string, card func(string) *domainCard) error {
	if only != "" {
		r, err := s.store.DomainRegistrationFor(ctx, acct.ID, only)
		if err != nil {
			return fmt.Errorf("domain registration %s: %w", only, err)
		}
		if r != nil {
			card(only).Registration = r
		}
	} else {
		regs, err := s.store.DomainRegistrations(ctx, acct.ID)
		if err != nil {
			return fmt.Errorf("domain registrations: %w", err)
		}
		for i := range regs {
			card(strings.ToLower(regs[i].Domain)).Registration = &regs[i]
		}
	}
	purchases, err := s.store.AccountDomainPurchases(ctx, acct.ID)
	if err != nil {
		return fmt.Errorf("domain purchases: %w", err)
	}
	for i := range purchases {
		d := strings.ToLower(purchases[i].Domain)
		if only != "" && d != only {
			continue
		}
		if c := card(d); c.Purchase == nil {
			c.Purchase = &purchases[i]
		}
	}
	return nil
}

// domainCardAddresses adds the account's custom-domain claims on its apps,
// live or in Trash, from one claims snapshot, and fills each address's
// state from one settingsDomains call per app holding addresses.
func (s *Server) domainCardAddresses(ctx context.Context, acct *Account, only string, card func(string) *domainCard) error {
	if s.cfg.Releases == nil {
		return nil // no bucket, no claims: the Settings page shows none either
	}
	claims, unread, err := s.claims.ListWithUnread(ctx, s.cfg.Releases)
	if err != nil {
		return fmt.Errorf("domain claims: %w", err)
	}
	if err := s.domainCardsUnread(acct, only, unread); err != nil {
		return err
	}
	// AppsIncludingTrashIn is the membership, in one read; AppsInContext
	// only marks which are live, so an app trashed or restored between the
	// two reads is shown under the wrong flag for one render, never dropped.
	all, err := s.store.AppsIncludingTrashIn(acct.ID)
	if err != nil {
		return fmt.Errorf("apps: %w", err)
	}
	liveApps, err := s.store.AppsInContext(ctx, acct.ID)
	if err != nil {
		return fmt.Errorf("apps: %w", err)
	}
	retained := make(map[string]bool, len(all))
	for _, a := range all {
		retained[a] = true
	}
	live := make(map[string]bool, len(liveApps))
	for _, a := range liveApps {
		live[a] = true
	}
	type slot struct {
		card *domainCard
		i    int
	}
	byApp := map[string][]slot{}
	for _, c := range claims {
		host := strings.ToLower(c.Host)
		if c.Account != acct.Sqid || !retained[c.App] || !s.customDomain(strings.TrimPrefix(host, "*."), acct.Sqid) {
			continue
		}
		d := domainCardKey(host)
		if only != "" && d != only {
			continue
		}
		cd := card(d)
		cd.Addresses = append(cd.Addresses, domainAddress{Host: host, App: c.App, AppInTrash: !live[c.App],
			Wildcard: c.Wildcard, Regional: c.Regional(), claim: c})
		byApp[c.App] = append(byApp[c.App], slot{cd, len(cd.Addresses) - 1})
	}
	for app, rows := range byApp {
		// nil routed: the state of a claim-backed row does not depend on
		// the app's registry routes, and the routes cost a full app view.
		states := map[string]DomainView{}
		for _, dv := range s.settingsDomains(ctx, acct, app, nil) {
			states[strings.ToLower(dv.Domain)] = dv
		}
		for _, r := range rows {
			a := &r.card.Addresses[r.i]
			a.State, a.Detail, a.backoff = states[a.Host].State, states[a.Host].Detail, states[a.Host].backoff
		}
	}
	return nil
}

// domainCardsUnread fails the cards when a claim that could be one of
// their addresses could not be read: one an earlier read knew was this
// account's, or one of unknown account, on a custom domain (and under only,
// when set). Unknown is not gone; another account's claim is never ours.
func (s *Server) domainCardsUnread(acct *Account, only string, unread []domains.UnreadClaim) error {
	for _, u := range unread {
		host := strings.ToLower(u.Host)
		if u.Account != "" && u.Account != acct.Sqid {
			continue
		}
		if !s.customDomain(strings.TrimPrefix(host, "*."), acct.Sqid) {
			continue
		}
		if only != "" && domainCardKey(host) != only {
			continue
		}
		return fmt.Errorf("domain claim %s could not be read", host)
	}
	return nil
}

// sortDomainAddresses orders a card's rows: the apex, www, then by host.
func sortDomainAddresses(domain string, rows []domainAddress) {
	rank := func(h string) int {
		switch h {
		case domain:
			return 0
		case "www." + domain:
			return 1
		}
		return 2
	}
	sort.Slice(rows, func(i, j int) bool {
		ri, rj := rank(rows[i].Host), rank(rows[j].Host)
		if ri != rj {
			return ri < rj
		}
		return rows[i].Host < rows[j].Host
	})
}
