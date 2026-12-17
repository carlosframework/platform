package console

// Check now (a domain's page, and its rows on an app's Settings > Domains):
// look at the waiting addresses' DNS right away, instead of waiting for the
// boxes' next pass, and show what each answer says.
//
// The look is the boxes' own fresh-first one (internal/domains section 4,
// #724): a domains.FreshResolver asks the name's zone directly, and the
// cached resolver is never asked about a name that may not exist yet. It is
// read-only: it writes no stamp, wakes no box and orders no certificate, so
// it can never make an order happen sooner than the boxes' loop allows.
//
// Deliberately small. A press looks at the waiting addresses of the page
// it came from (the domain's, or one app's under it on Settings), up to
// domainCheckMaxHosts. A page shows only its own last press: each row with
// its own time, judged again against the current edge addresses and worded
// from the address's current state. A success line needs that press to
// have seen every address the page lists as checkable, all pointing here,
// with nothing left out.
//
// A plain POST that redirects back to the page it came from. Limited per
// domain and across the console: the press is reserved before any shared
// read, released without charge when nothing waits, and charged when the
// lookups start.

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/carlosframework/platform/internal/certwarm"
	"github.com/carlosframework/platform/internal/domains"
)

const (
	// domainCheckEvery is how often one domain may be checked.
	domainCheckEvery = 30 * time.Second
	// domainCheckCeiling bounds every check on this console per minute.
	domainCheckCeiling = 60
	// domainCheckKeep is how long a press's answers stay on the page.
	domainCheckKeep = 15 * time.Minute
	// domainCheckMaxHosts bounds the addresses one press looks at.
	domainCheckMaxHosts = 8
	// domainCheckBudget bounds one press: no lookup starts after it (each
	// is bounded by the resolver's own 4 s timeout).
	domainCheckBudget = 12 * time.Second
)

// domainCheckCopy is the button's words. DRAFT, pending Paul's copy review
// (branch console-plan-gates). Keys ending ".one" are the singular of the
// key without it (checkCount).
var domainCheckCopy = map[string]string{
	"title":                 "Check DNS",
	"lede":                  "Checks run every few minutes. Check now to see where this domain's records stand.",
	"button":                "Check now",
	"checked_at":            "Checked at %s.",
	"limited":               "This domain was checked a moment ago. You can check again in %d seconds.",
	"limited.one":           "This domain was checked a moment ago. You can check again in 1 second.",
	"progress":              "A check of this domain is in progress. You can check again in %d seconds.",
	"progress.one":          "A check of this domain is in progress. You can check again in 1 second.",
	"busy":                  "Many checks are running right now. Try again in %d seconds.",
	"busy.one":              "Many checks are running right now. Try again in 1 second.",
	"again_in":              "You can check again in %d seconds.",
	"again_in.one":          "You can check again in 1 second.",
	"unavailable":           "DNS can't be checked right now. Try again in a few minutes.",
	"pass.live":             "The address records found point here, and the certificates are ready.",
	"pass.cert_next":        "The address records found point here. The certificate is next, usually within a few minutes.",
	"row.live":              "Live",
	"row.live.detail":       "Points here, and its certificate is ready.",
	"row.ok":                "Points here",
	"row.ok.detail":         "The certificate is next. The platform orders it once its own check sees this record.",
	"row.cert_waiting":      "Points here",
	"row.backoff.detail":    "The certificate authority is limiting new certificates for this deployment. This one waits for its automatic retry. You don't need to change anything.",
	"row.delegation":        "Points here",
	"row.delegation.detail": "The certificate also needs its _acme-challenge record. The platform confirms it on its own check.",
	"row.delegation.record": "The certificate also needs a CNAME record: %s pointing to %s. The platform confirms it on its own check.",
	"row.mixed":             "Partly points here",
	"row.mixed.detail":      "Found %s. Only %s should be listed: visitors sent to the other addresses will not reach this app.",
	"row.elsewhere":         "Points elsewhere",
	"row.elsewhere.detail":  "Found %s. Expected %s.",
	"row.missing":           "No record yet",
	"row.missing.detail":    "No address record found. Expected %s. New records can take a few minutes to show.",
	"row.unknown":           "Not checked",
	"row.unknown.detail":    "This domain's DNS did not answer just now. Try again in a minute.",
	"row.excluded":          "Not checked here",
	"excluded.instances":    "This check leaves out instance names because they are checked one by one as instances start.",
	"excluded.pending":      "This needs its TXT record first. Check now looks at it once ownership is proved.",
	"excluded.regional":     "Points per region, so this check leaves it out.",
	"partial":               "This check looked at %d of %d waiting addresses. The rest were not checked this time. The platform's own checks cover them.",
	"unchecked":             "%d addresses were added or changed since this check. Check now again to include them.",
	"unchecked.one":         "1 address was added or changed since this check. Check now again to include it.",
	"expected.or":           "%s, or a CNAME to %s",
}

// checkCount is key's words for n: key+".one" when n is 1, else key with n.
func checkCount(key string, n int, more ...any) string {
	if n == 1 {
		if one, ok := domainCheckCopy[key+".one"]; ok {
			return fmt.Sprintf(one, more...)
		}
	}
	return fmt.Sprintf(domainCheckCopy[key], append([]any{n}, more...)...)
}

// domainCheckNow is the button's state: the limits, the presses in flight,
// each page's last press, and the fresh lookup and clock (test seams; nil
// is a domains.FreshResolver and time.Now).
type domainCheckNow struct {
	fresh func(host string) ([]string, error)
	now   func() time.Time

	mu       sync.Mutex
	resolver *domains.FreshResolver
	last     map[string]time.Time // domain key: when its last press was charged
	recent   []time.Time          // charges in the last minute, oldest first
	inflight map[string]bool      // domain key: a press reserved, not yet done; true once charged
	presses  map[string]checkPress
}

// checkPress is one press's answers for one page.
type checkPress struct {
	started time.Time
	waiting int                  // addresses waiting when it was pressed
	seen    map[string]checkSeen // by host, the ones looked at
	skipped map[string]string    // host to claim revision: waiting, not looked at (the cap or the budget)
}

// checkSeen is one address's answer: the addresses found, or the kind of
// miss, for the claim revision it was taken for.
type checkSeen struct {
	at   time.Time
	rev  string
	ips  []string
	miss string // "" (addresses), "none" (no record), "failed"
}

func newDomainCheckNow() *domainCheckNow {
	return &domainCheckNow{last: map[string]time.Time{}, inflight: map[string]bool{}, presses: map[string]checkPress{}}
}

func (d *domainCheckNow) clock() time.Time {
	if d.now != nil {
		return d.now()
	}
	return time.Now()
}

// lookup is the fresh resolve for one host. The resolver's failure backoff
// is the check window, so a name that failed is asked again on the next
// press rather than half an hour later.
func (d *domainCheckNow) lookup(host string) ([]string, error) {
	if d.fresh != nil {
		return d.fresh(host)
	}
	d.mu.Lock()
	if d.resolver == nil {
		d.resolver = &domains.FreshResolver{
			LookupNS:   net.DefaultResolver.LookupNS,
			LookupHost: net.DefaultResolver.LookupHost,
			Backoff:    domainCheckEvery,
		}
	}
	r := d.resolver
	d.mu.Unlock()
	return r.Resolve(host)
}

// wait is how long until a press of key could go, and why: "limited" (the
// domain's window), "progress" (a press of the domain not finished yet) or
// "busy" (the console's ceiling, when it is the longer). The ceiling
// counts the charges of the last minute and the reservations not charged
// yet, each once. Under d.mu.
func (d *domainCheckNow) wait(key string, now time.Time) (time.Duration, string) {
	for len(d.recent) > 0 && now.Sub(d.recent[0]) >= time.Minute {
		d.recent = d.recent[1:]
	}
	uncharged := 0
	for _, charged := range d.inflight {
		if !charged {
			uncharged++
		}
	}
	var domain, console time.Duration
	why := "limited"
	if t, ok := d.last[key]; ok {
		domain = t.Add(domainCheckEvery).Sub(now)
	}
	if charged, held := d.inflight[key]; held {
		// Not charged yet: it charges within moments or ends with nothing
		// to look at, so a whole window is the most it can be.
		why = "progress"
		if domain = max(domain, time.Second); !charged {
			domain = domainCheckEvery
		}
	}
	if over := len(d.recent) + uncharged - domainCheckCeiling; over >= 0 {
		console = time.Second
		if over < len(d.recent) {
			console = max(d.recent[over].Add(time.Minute).Sub(now), time.Second)
		}
	}
	w := max(domain, console)
	if w <= 0 {
		return 0, ""
	}
	if w%time.Second != 0 {
		w = w.Truncate(time.Second) + time.Second
	}
	if console > domain {
		why = "busy"
	}
	return w, why
}

// peek is wait under the lock.
func (d *domainCheckNow) peek(key string, now time.Time) (time.Duration, string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.wait(key, now)
}

// reserve holds key for one press, before any shared read, or says how
// long until it could.
func (d *domainCheckNow) reserve(key string, now time.Time) (time.Duration, string, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if w, why := d.wait(key, now); w > 0 {
		return w, why, false
	}
	d.inflight[key] = false
	return 0, "", true
}

// charge starts key's window and takes a slot of the ceiling, at the
// moment the lookups start.
func (d *domainCheckNow) charge(key string, now time.Time) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if len(d.last) >= maxRateKeys {
		for k, t := range d.last {
			if now.Sub(t) >= domainCheckEvery {
				delete(d.last, k)
			}
		}
	}
	d.last[key] = now
	d.recent = append(d.recent, now)
	if _, held := d.inflight[key]; held {
		d.inflight[key] = true
	}
}

// release ends key's reservation, charged or not.
func (d *domainCheckNow) release(key string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	delete(d.inflight, key)
}

// save keeps p as its page's last press, unless one that started later is
// already there. At the bound, expired presses go first.
func (d *domainCheckNow) save(key string, p checkPress) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if cur, ok := d.presses[key]; ok && cur.started.After(p.started) {
		return
	}
	if _, ok := d.presses[key]; !ok && len(d.presses) >= maxRateKeys {
		for k, v := range d.presses {
			if p.started.Sub(v.started) > domainCheckKeep {
				delete(d.presses, k)
			}
		}
		if len(d.presses) >= maxRateKeys {
			clear(d.presses)
		}
	}
	d.presses[key] = p
}

// press is key's last press while it is recent.
func (d *domainCheckNow) press(key string, now time.Time) (checkPress, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	p, ok := d.presses[key]
	if !ok || now.Sub(p.started) > domainCheckKeep {
		return checkPress{}, false
	}
	return p, true
}

// checkRev is the claim revision an answer belongs to: a claim detached and
// attached again, moved to another app, or turned wildcard is a new one.
func checkRev(c domains.Claim) string {
	return fmt.Sprintf("%s|%s|%s|%t", c.App, c.CreatedAt, c.RecordIncarnation, c.Wildcard)
}

// checkAddr is one address as the check sees it: its claim and its current
// state, with that state's sentence.
type checkAddr struct {
	Host, State, Detail string
	claim               domains.Claim
	backoff             bool // the issuer is rate-limited for it (issuerBackoff), whatever the DNS state
}

// issuerBackoff reports an active certificate rate limit for a host: a
// fresh warm record of that class. Read apart from the DNS state, which
// shows it only once a box has a reading for the host.
func issuerBackoff(warm *certwarm.Record, now time.Time) bool {
	return warm != nil && warm.Fresh(now) && warm.Class == certwarm.ClassRateLimited
}

// checkExcluded is why the check leaves an address out, "" when it looks
// at it. The one rule for both pages: an instance catch-all's names are
// derived per instance, an unproved claim needs its TXT record first, and
// a regional claim points per region.
func checkExcluded(c domains.Claim) string {
	switch {
	case c.Instances:
		return domainCheckCopy["excluded.instances"]
	case c.Pending:
		return domainCheckCopy["excluded.pending"]
	case c.Regional():
		return domainCheckCopy["excluded.regional"]
	}
	return ""
}

// domainStateWaiting is an attach state whose DNS or certificate is not
// settled yet.
func domainStateWaiting(state string) bool {
	switch state {
	case StateChecking, StatePendingDNS, StateMisdirected, StateIssuingCert, StateUnknown, StateFailed:
		return true
	}
	return false
}

func checkWaiting(a checkAddr) bool {
	return checkExcluded(a.claim) == "" && domainStateWaiting(a.State)
}

// domainCheckResult is what a page shows for its last press.
type domainCheckResult struct {
	Unavailable string // set instead of rows when the edge addresses are not known
	Rows        []domainCheckRow
	// Pass is the success line, "" unless the press saw every checkable
	// address the page lists and all of them point here.
	Pass          string
	Bad, Excluded int
	Notes         []string // not all looked at, added or changed since
}

// domainCheckRow is one address's answer, with its own time.
type domainCheckRow struct {
	Host, Label, Chip, Detail string
	AtLine, AtISO             string
	OK                        bool
	mixed                     bool // edge addresses and others
}

// domainCheckView is the domain page's Check DNS section.
type domainCheckView struct {
	Copy    map[string]string
	Action  string // the button's door; "" when nothing is waiting
	AgainIn string // when the button can be pressed again, "" now
	Result  *domainCheckResult
}

// checkDomainKey is a domain's limit key; checkPageKey a page's press key
// (app "" is the domain's own page).
func checkDomainKey(acct *Account, domain string) string { return acct.Sqid + "/" + domain }

func checkPageKey(acct *Account, domain, app string) string {
	return acct.Sqid + "/" + domain + "/" + app
}

// checkResult is the page's last press over addrs, the page's addresses as
// they are now; nil when there is none.
func (s *Server) checkResult(acct *Account, domain, app string, addrs []checkAddr, t DNSTargets, now time.Time) *domainCheckResult {
	p, ok := s.cli.checkNow.press(checkPageKey(acct, domain, app), now)
	if !ok {
		return nil
	}
	res := &domainCheckResult{}
	if len(t.EdgeIPs) == 0 {
		res.Unavailable = domainCheckCopy["unavailable"]
		return res
	}
	edge := make(map[string]bool, len(t.EdgeIPs))
	for _, ip := range t.EdgeIPs {
		edge[ip] = true
	}
	unchecked, live := 0, 0
	for _, a := range addrs {
		if why := checkExcluded(a.claim); why != "" {
			res.Rows = append(res.Rows, domainCheckRow{Host: a.Host, Label: domainCheckCopy["row.excluded"], Chip: "chip-health-unknown", Detail: why})
			res.Excluded++
			continue
		}
		rev := checkRev(a.claim)
		seen, ok := p.seen[a.Host]
		if !ok || seen.rev != rev {
			// Waiting and not looked at by this press: the partial line
			// covers one the press skipped; anything else is new since.
			if skipped, was := p.skipped[a.Host]; checkWaiting(a) && (!was || skipped != rev) {
				unchecked++
			}
			continue
		}
		row := s.checkRowFor(a, seen, edge, t)
		if !row.OK {
			res.Bad++
		} else if a.State == StateLive {
			live++
		}
		res.Rows = append(res.Rows, row)
	}
	checked := len(res.Rows) - res.Excluded
	if len(p.skipped) > 0 {
		res.Notes = append(res.Notes, fmt.Sprintf(domainCheckCopy["partial"], len(p.seen), p.waiting))
	}
	if unchecked > 0 {
		res.Notes = append(res.Notes, checkCount("unchecked", unchecked))
	}
	if checked == 0 || res.Bad > 0 || res.Excluded > 0 || len(res.Notes) > 0 {
		return res
	}
	res.Pass = domainCheckCopy["pass.cert_next"]
	if live == checked {
		res.Pass = domainCheckCopy["pass.live"]
	}
	return res
}

// checkRowFor is one address's row: its DNS from the answer, judged now,
// and, where the DNS is right, its certificate from its current state. A
// wildcard-enabled name owes its delegation record whatever else it has,
// a certificate that keeps failing or is rate-limited says why (the
// state's own sentence), and neither is ever shown as fine.
func (s *Server) checkRowFor(a checkAddr, seen checkSeen, edge map[string]bool, t DNSTargets) domainCheckRow {
	row := domainCheckRow{Host: a.Host, AtLine: fmt.Sprintf(domainCheckCopy["checked_at"], seen.at.UTC().Format("15:04 UTC")),
		AtISO: seen.at.UTC().Format(time.RFC3339)}
	set := func(ok bool, label, chip, detail string) {
		row.OK, row.Label, row.Chip, row.Detail = ok, domainCheckCopy[label], chip, detail
	}
	switch checkVerdictSeen(seen, edge) {
	case "pointing":
		var other []string
		for _, ip := range seen.ips {
			if !edge[ip] {
				other = append(other, ip)
			}
		}
		switch {
		case len(other) > 0:
			row.mixed = true
			set(false, "row.mixed", "chip-health-attention",
				fmt.Sprintf(domainCheckCopy["row.mixed.detail"], strings.Join(seen.ips, ", "), domainCheckExpected(a.Host, t)))
		case a.claim.Wildcard:
			detail := domainCheckCopy["row.delegation.detail"]
			if rec := delegationRecords(a.Host, true, s.delegationZone); len(rec) > 0 {
				detail = fmt.Sprintf(domainCheckCopy["row.delegation.record"], rec[0].Name, rec[0].Value)
			}
			set(false, "row.delegation", "chip-health-unknown", detail)
		case a.State == StateLive:
			set(true, "row.live", "chip-health-ok", domainCheckCopy["row.live.detail"])
		case a.State == StateFailed:
			set(false, "row.cert_waiting", "chip-health-attention", a.Detail)
		case a.backoff:
			set(false, "row.cert_waiting", "chip-health-attention", domainCheckCopy["row.backoff.detail"])
		default:
			set(true, "row.ok", "chip-health-ok", domainCheckCopy["row.ok.detail"])
		}
	case "elsewhere":
		set(false, "row.elsewhere", "chip-health-attention",
			fmt.Sprintf(domainCheckCopy["row.elsewhere.detail"], strings.Join(seen.ips, ", "), domainCheckExpected(a.Host, t)))
	case "":
		set(false, "row.missing", "chip-health-attention",
			fmt.Sprintf(domainCheckCopy["row.missing.detail"], domainCheckExpected(a.Host, t)))
	default:
		set(false, "row.unknown", "chip-health-unknown", domainCheckCopy["row.unknown.detail"])
	}
	return row
}

// freshNoData is the text of the fresh resolver's "the name exists with no
// address record" (domains' errNoData). Matched as text because the typed
// error is unexported and internal/domains is in the root read census;
// TestCheckNowMatchesStampHealth runs the resolver itself, so a change to
// the text fails there. Follow-up: an exported predicate in a
// census-reviewed change.
const freshNoData = "fresh dns: name exists with no address record"

// checkMiss is a lookup's error as the kind of miss it is: "none" for an
// authoritative "no such name" or "no address record" (section 4 stamps
// both ""), "failed" for anything else.
func checkMiss(err error) string {
	if err == nil {
		return ""
	}
	var dnsErr *net.DNSError
	if errors.As(err, &dnsErr) && dnsErr.IsNotFound || strings.HasPrefix(err.Error(), freshNoData) {
		return "none"
	}
	return "failed"
}

// checkVerdict judges one lookup by section 4's rules for a name not yet
// pointing: addresses including an edge are "pointing", other addresses
// "elsewhere", an authoritative "no such name" or "no address record" ""
// (no record yet), and a failure "unresolved". Restated here rather than
// exported because internal/domains is in the root read census;
// TestCheckNowMatchesStampHealth holds the two together.
func checkVerdict(ips []string, err error, edge map[string]bool) string {
	return checkVerdictSeen(checkSeen{ips: ips, miss: checkMiss(err)}, edge)
}

func checkVerdictSeen(s checkSeen, edge map[string]bool) string {
	switch s.miss {
	case "none":
		return ""
	case "failed":
		return "unresolved"
	}
	for _, ip := range s.ips {
		if edge[ip] {
			return "pointing"
		}
	}
	return "elsewhere"
}

// domainCheckExpected is what host should point at, as the records table
// lists it (domainRecords).
func domainCheckExpected(host string, t DNSTargets) string {
	ips := strings.Join(t.EdgeIPs, ", ")
	if target := cnameTarget(host, t); target != "" {
		return fmt.Sprintf(domainCheckCopy["expected.or"], ips, target)
	}
	return ips
}

// checkOffered reports whether the button may show for addrs: an address
// waits, the deployment knows its edge addresses, and the console is not a
// host-claim one (where the door is not registered).
func (s *Server) checkOffered(addrs []checkAddr, t DNSTargets) bool {
	return !s.cfg.HostClaim && len(t.EdgeIPs) > 0 && slices.ContainsFunc(addrs, checkWaiting)
}

// checkAgainIn is the line beside the button while a press would wait.
func (s *Server) checkAgainIn(acct *Account, domain string, now time.Time) string {
	w, _ := s.cli.checkNow.peek(checkDomainKey(acct, domain), now)
	if w <= 0 {
		return ""
	}
	return checkCount("again_in", int(w/time.Second))
}

// domainCheckFor is the domain page's section.
func (s *Server) domainCheckFor(r *http.Request, acct *Account, c domainCard) *domainCheckView {
	addrs := make([]checkAddr, 0, len(c.Addresses))
	for _, a := range c.Addresses {
		if !a.AppInTrash {
			addrs = append(addrs, checkAddr{Host: a.Host, State: a.State, Detail: a.Detail, claim: a.claim, backoff: a.backoff})
		}
	}
	t := s.dnsTargets(r.Context())
	now := s.cli.checkNow.clock()
	v := &domainCheckView{Copy: domainCheckCopy, Result: s.checkResult(acct, c.Domain, "", addrs, t, now)}
	if s.checkOffered(addrs, t) {
		v.Action = domainsBase(acct) + "/domains/check/" + c.Domain
		v.AgainIn = s.checkAgainIn(acct, c.Domain, now)
	}
	if v.Action == "" && v.Result == nil {
		return nil
	}
	return v
}

// checkClaims is the account's claims under domain on its live apps, custom
// hostnames only (the card's filter).
func (s *Server) checkClaims(ctx context.Context, acct *Account, domain string) ([]domains.Claim, error) {
	if s.cfg.Releases == nil || domain == "" {
		return nil, nil
	}
	claims, err := s.claims.List(ctx, s.cfg.Releases)
	if err != nil {
		return nil, err
	}
	apps, err := s.store.AppsInContext(ctx, acct.ID)
	if err != nil {
		return nil, err
	}
	var out []domains.Claim
	for _, c := range claims {
		host := strings.ToLower(c.Host)
		if c.Account != acct.Sqid || !slices.Contains(apps, c.App) || domainCardKey(host) != domain ||
			!s.customDomain(strings.TrimPrefix(host, "*."), acct.Sqid) {
			continue
		}
		c.Host = host
		out = append(out, c)
	}
	return out, nil
}

// handleAccountDomainCheck is POST /a/{sqid}/domains/check/{domain}: any
// member, as the page is. Session, CSRF, the account's claims under the
// domain (404 when none), the press reserved, one read of the boxes'
// readings, released without charge when nothing on the page waits, then
// charged and the waiting addresses looked at; always back to the page.
func (s *Server) handleAccountDomainCheck(w http.ResponseWriter, r *http.Request) {
	_, raw, acct, _, ok := s.account(w, r)
	if !ok {
		return
	}
	if !csrfFormOK(r, raw) {
		s.renderMessage(w, r, http.StatusForbidden, "Refused", "Cross-site request blocked.")
		return
	}
	ctx := r.Context()
	domain := domainRegistrable(r.PathValue("domain"))
	claims, err := s.checkClaims(ctx, acct, domain)
	if err != nil {
		s.renderMessage(w, r, http.StatusServiceUnavailable, "Error", domainsPageCopy.Unread)
		return
	}
	if len(claims) == 0 {
		s.renderMessage(w, r, http.StatusNotFound, "Not found", domainsPageCopy.NotFound)
		return
	}
	back, app := domainCheckBack(acct, domain, claims, r.PostFormValue("back"))
	targets := s.dnsTargets(ctx)
	if len(targets.EdgeIPs) == 0 {
		s.setFlash(w, "ok", domainCheckCopy["unavailable"])
		http.Redirect(w, r, back, http.StatusSeeOther)
		return
	}
	d := s.cli.checkNow
	key := checkDomainKey(acct, domain)
	if wait, why, ok := d.reserve(key, d.clock()); !ok {
		s.setFlash(w, "ok", checkCount(why, int(wait/time.Second)))
		http.Redirect(w, r, back, http.StatusSeeOther)
		return
	}
	defer d.release(key)
	now := d.clock()
	readings := aliasReadings(ctx, s.cfg.Releases, now)
	warm := warmRecords(ctx, s.cfg.Releases)
	var waiting []checkAddr
	for _, c := range claims {
		if app != "" && c.App != app {
			continue
		}
		reading, seen := readings[c.Host]
		st, _, detail := claimState(c, reading, seen, warm[c.Host], now)
		if a := (checkAddr{Host: c.Host, State: st, Detail: detail, claim: c}); checkWaiting(a) {
			waiting = append(waiting, a)
		}
	}
	if len(waiting) == 0 {
		http.Redirect(w, r, back, http.StatusSeeOther)
		return
	}
	sort.Slice(waiting, func(i, j int) bool { return waiting[i].Host < waiting[j].Host })
	started := d.clock()
	d.charge(key, started)
	p := checkPress{started: started, waiting: len(waiting), seen: map[string]checkSeen{}, skipped: map[string]string{}}
	for i, a := range waiting {
		if i >= domainCheckMaxHosts || ctx.Err() != nil || d.clock().Sub(started) >= domainCheckBudget {
			p.skipped[a.Host] = checkRev(a.claim)
			continue
		}
		ips, err := d.lookup(a.Host)
		p.seen[a.Host] = checkSeen{at: d.clock(), rev: checkRev(a.claim), ips: ips, miss: checkMiss(err)}
	}
	d.save(checkPageKey(acct, domain, app), p)
	http.Redirect(w, r, back, http.StatusSeeOther)
}

// domainCheckBack is where a press returns, and the app whose Settings
// page it came from ("" for the domain's page): that page when the form
// asked for it and the app holds one of the domain's addresses, otherwise
// the domain's own page. The asked path is compared whole against the
// pages it may name, never followed, so the field cannot send anyone off
// the console or to another account's page.
func domainCheckBack(acct *Account, domain string, claims []domains.Claim, asked string) (string, string) {
	for _, c := range claims {
		if c.App != "" && asked == appSettingsURL(acct.Sqid, c.App, "domains") {
			return asked + "#domains-check", c.App
		}
	}
	return domainPageURL(acct, domain) + "#check", ""
}

// settingsCheckView is Check now on an app's Settings > Domains rows: a
// button on the first waiting row of each domain, posting with this page
// as the way back, and this page's last press per domain, shown as the
// domain page shows its own.
type settingsCheckView struct {
	Copy    map[string]string
	Back    string            // this page, sent as the form's return path
	Actions map[string]string // row host to the button's door
	AgainIn map[string]string // row host to the line beside its button
	Results []settingsCheckResult
}

// mixed reports whether this page's press found host partly pointing here.
func (v *settingsCheckView) mixed(host string) bool {
	return v != nil && slices.ContainsFunc(v.Results, func(r settingsCheckResult) bool {
		return slices.ContainsFunc(r.Result.Rows, func(row domainCheckRow) bool { return row.mixed && row.Host == host })
	})
}

// settingsCheckResult is one domain's last press from this page.
type settingsCheckResult struct {
	Domain string
	Result *domainCheckResult
}

// settingsDomainCheck is the Settings page's Check now over this app's own
// custom addresses, with checkResult and checkExcluded as the domain page
// has them. Nil when it has nothing to show.
func (s *Server) settingsDomainCheck(ctx context.Context, acct *Account, app string, rows []DomainView) *settingsCheckView {
	byDomain := map[string][]checkAddr{}
	var order []string
	for _, d := range rows {
		if d.claim == nil || !s.customDomain(strings.TrimPrefix(strings.ToLower(d.Domain), "*."), acct.Sqid) {
			continue
		}
		domain := domainCardKey(d.Domain)
		if _, ok := byDomain[domain]; !ok {
			order = append(order, domain)
		}
		byDomain[domain] = append(byDomain[domain], checkAddr{Host: strings.ToLower(d.Domain), State: d.State, Detail: d.Detail, claim: *d.claim, backoff: d.backoff})
	}
	if len(order) == 0 {
		return nil
	}
	t := s.dnsTargets(ctx)
	now := s.cli.checkNow.clock()
	v := &settingsCheckView{Copy: domainCheckCopy, Back: appSettingsURL(acct.Sqid, app, "domains"),
		Actions: map[string]string{}, AgainIn: map[string]string{}}
	for _, domain := range order {
		addrs := byDomain[domain]
		if s.checkOffered(addrs, t) {
			i := slices.IndexFunc(addrs, checkWaiting)
			v.Actions[addrs[i].Host] = domainsBase(acct) + "/domains/check/" + domain
			if line := s.checkAgainIn(acct, domain, now); line != "" {
				v.AgainIn[addrs[i].Host] = line
			}
		}
		if res := s.checkResult(acct, domain, app, addrs, t, now); res != nil {
			v.Results = append(v.Results, settingsCheckResult{domain, res})
		}
	}
	if len(v.Actions) == 0 && len(v.Results) == 0 {
		return nil
	}
	return v
}
