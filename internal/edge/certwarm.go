// Cert warm (#299 stage 3): the platform orders and RENEWS certificates for
// the custom domains it serves, instead of waiting for a visitor's handshake
// to trigger the first issuance.
//
// Why this exists at all. Per-host certs are minted lazily by autocert on the
// first TLS handshake for a name. That is fine for a name people visit from
// the box that serves it, and wrong for a custom domain on a steering
// deployment, for two compounding reasons:
//
//   - The FIRST visitor pays a multi-second ACME order, and if the customer's
//     DNS only just landed, they are also the one who discovers it failed.
//   - RENEWAL is worse. autocert renews through per-host `domainRenewal`
//     timers that live in process memory. They die on every fleet roll and
//     re-arm only when a handshake reaches m.cert again. Under latency
//     steering a custom domain's visitors may never land on the issuer, so
//     after a roll NOTHING re-arms the timer and the cert quietly expires at
//     day 90 — on a host that was serving perfectly the whole time.
//
// So the warm calls GetCertificate for every host in its set on EVERY pass,
// unconditionally. That is not wasteful and it is not a retry loop: for a
// healthy cert it is one cache read plus the startRenew that re-arms the
// timer, and the re-arm is the entire point. A skip-if-fresh check would
// defeat it — autocert's m.cert returns any unexpired cached cert, so a cert
// 29 days from expiry is a cache hit and no renewal is ever scheduled.
package edge

import (
	"context"
	"crypto/tls"
	"errors"
	"log"
	"net"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/acme"
	"golang.org/x/crypto/acme/autocert"

	"github.com/carlosframework/platform/internal/certwarm"
	"github.com/carlosframework/platform/internal/release"
)

const (
	// warmInterval is the quiet-path cadence. Renewal is the job with the
	// real deadline (autocert renews at ~30 days remaining), so hourly is
	// far more often than strictly needed — the cost of a pass over a
	// healthy set is a cache read per host, and being early is free.
	warmInterval = time.Hour
	// warmBackoff is the per-host floor after a failed order. Matches the
	// wildcard manager's hourly retry.
	warmBackoff = time.Hour
	// warmRateLimitBackoff is the floor after the CA says rateLimited.
	// Deliberately much harder than warmBackoff: hourly retries INTO a rate
	// limit are what turn a transient limit into a sustained one, and every
	// host in the deployment shares the one ACME account's budget.
	warmRateLimitBackoff = 12 * time.Hour
	// warmOrdersPerPass bounds NEW orders per warmCappedDelay, across every
	// pass in that window and not merely within one: since passes can be
	// woken (#386), a per-pass count alone would let back-to-back wakes spend
	// the shared account as fast as reloads arrive. Renewal re-arms are not
	// orders and are never capped — they are the reason the pass exists.
	// When the cap bites, pass() returns a short delay so a backlog drains
	// in minutes rather than trickling out over days (the wildcard pass()
	// precedent).
	warmOrdersPerPass = 10
	// warmCappedDelay is how soon to come back with capped work remaining,
	// and the window warmOrdersPerPass is counted over.
	warmCappedDelay = time.Minute
	// The DNS-miss schedule for a NEW host (#386). A customer usually
	// finishes their DNS a few minutes after attaching, so the first ten
	// minutes of misses are re-checked every minute and the rest of the first
	// hour every five. The re-checks are DNS-only (probeDNS): they read
	// nothing from the bucket beyond the edge set's own reuse window, and a
	// full pass runs only once a pending host points here. After an hour the
	// host waits for the hourly pass like everything else.
	warmDNSRetryFast = time.Minute
	warmDNSFastFor   = 10 * time.Minute
	warmDNSRetrySlow = 5 * time.Minute
	warmDNSSlowFor   = time.Hour
	// warmGateRecheck is how often the loop looks at the issuer gate between
	// passes (#386). The gate is the housekeeper lease, held in memory, so a
	// look costs nothing; a box that takes the lease over (or takes it BACK
	// during its hourly wait, having dropped wakes while it was not the
	// issuer) runs a pass within a minute instead of at its next hourly one.
	warmGateRecheck = time.Minute
	// warmEdgeSetTTL is how long the DNS gate reuses the deployment's edge
	// set. Reading it lists and fetches every box's snapshot and edges file,
	// and the gate runs once per new host per pass; without the reuse the
	// fast DNS-miss schedule would multiply that by every pending host.
	warmEdgeSetTTL = 5 * time.Minute
	// warmEdgeSetEmptyTTL is how long an EMPTY edge-set read is reused. Short,
	// because empty means the read failed and the gate is failing closed; long
	// enough that one pass over many new hosts reads the bucket once, not once
	// per host, while the bucket is down.
	warmEdgeSetEmptyTTL = 30 * time.Second
	// warmSettleSlack is how long after a held name's window ends the warm
	// comes back for it (certsettle.go): enough that the pass lands after the
	// window, not on its edge.
	warmSettleSlack = 2 * time.Second
)

// certWarm proactively orders and renews per-host certificates.
//
// It is a sibling of wildcardManager, with three deliberate departures from
// it, each of which is a bug if copied across:
//
//   - No holding-context claim. The wildcard manager runs its own ACME
//     client, so it can hand the holding's context to the order. The warm's
//     trigger is autocert's GetCertificate, which takes NO context and builds
//     its own background one with a 5-minute timeout. So the gate is
//     re-checked BETWEEN orders instead, and a ≤5-minute overhang past a lost
//     holding is accepted — inside the double-holder envelope issuerHostPolicy
//     already documents. If the holding ends mid-order, the finishing
//     cachePut re-checks the gate and the cert lands local-only; the new
//     issuer re-orders it. Bounded waste, not a hazard.
//   - No cache-load-before-gate step. The wildcard manager loads cached certs
//     before standing down because it SERVES from its own map. The warm
//     serves nothing — per-host serving is the mirror plus autocert — so a
//     non-issuer scanning caches would be pure waste. It stands down at the
//     gate.
//   - The unconditional GetCertificate described in the package comment.
type certWarm struct {
	// hosts is the warm set: exact hostnames this deployment serves that are
	// not under the apps domain and not covered by a wildcard. See
	// Edge.warmSet.
	hosts func() []string
	// unpointed lists the published names no home box has seen pointing
	// (Edge.warmUnpointed, #724), and cached reports whether this box's
	// cert cache holds a certificate for a host that autocert would serve
	// and renew rather than mint anew. Together they are the renewal
	// re-arm for a name that is not in hosts: see candidates. Either one
	// nil (a warm built by newCertWarm alone) means there are no such
	// names, and the set is hosts and nothing else.
	unpointed func() []string
	cached    func(host string) bool
	// getCert is autocert's per-host path (NOT the wildcard-wrapped one — a
	// wrapped call would be answered by the wildcard and order nothing).
	getCert func(*tls.ClientHelloInfo) (*tls.Certificate, error)
	// pointsHere reports whether host's DNS resolves to this deployment.
	// Ordering for a half-pointed name burns the shared account's
	// failed-validation budget; see dnsGate.
	pointsHere func(host string) bool
	// issuer gates ORDERING, exactly as it gates the wildcard manager's.
	issuer IssuerGate
	// store is the deployment bucket, for the durable outcome records
	// (#299 §3e, internal/certwarm). Nil disables recording entirely and
	// changes nothing else: warming, backoff and logging are unaffected, so
	// an agent-less `carlos edge` and every test that does not care keep
	// working exactly as before.
	store release.Store

	mu sync.Mutex
	// nextAttempt is the per-host backoff floor.
	nextAttempt map[string]time.Time
	// warmed is the set of hosts a cert has been obtained for at least once,
	// so a first order can be told from a renewal re-arm for the order cap
	// and for logging.
	warmed map[string]bool
	// dnsMisses is the DNS-miss schedule: each never-warmed host that has
	// failed the DNS gate, with when it first did and when to look again.
	// Cleared when the host's order goes out and pruned with the set.
	dnsMisses map[string]dnsMiss
	// recentOrders stamps the new orders placed in the last warmCappedDelay,
	// the window warmOrdersPerPass is counted over.
	recentOrders []time.Time
	// settleUntil is the warm's one rule for held names (certsettle.go,
	// #443): a name in it is OWED a pass at max(its deadline, now), and
	// owedWait is the only thing that turns it into the next pass's time.
	// An entry leaves only through discharge, which runs when the name is
	// ordered (success or failure), when it is handed to a schedule that
	// brings it back by itself (the order cap, the DNS-miss schedule), and
	// when it leaves the set. A new hold simply moves the deadline.
	settleUntil map[string]time.Time

	// wake asks the loop for an early pass (nudge). Buffered one deep: a
	// wake already pending covers any that arrive behind it.
	wake chan struct{}
	// now is the clock; a field so the DNS-miss schedule is testable.
	now func() time.Time
	// gateTick is the loop's gate re-check cadence, warmGateRecheck outside
	// tests.
	gateTick time.Duration
	// passDone, when set, runs after every pass the loop runs. Tests only.
	passDone func()

	lastStandDownLog time.Time
	// lastSweep and lastExpirySweep pace the cert sweep (certsweep.go).
	// Deliberately NOT guarded by mu, unlike everything else on this struct:
	// they are touched only from sweep(), which is only ever reached from
	// pass(), which only ever runs on run()'s single goroutine. A mutex here
	// would suggest a concurrency that does not exist.
	lastSweep       time.Time
	lastExpirySweep time.Time
}

func newCertWarm(hosts func() []string, getCert func(*tls.ClientHelloInfo) (*tls.Certificate, error), pointsHere func(string) bool, issuer IssuerGate, store release.Store) *certWarm {
	return &certWarm{
		hosts:       hosts,
		getCert:     getCert,
		pointsHere:  pointsHere,
		issuer:      issuer,
		store:       store,
		nextAttempt: map[string]time.Time{},
		warmed:      map[string]bool{},
		dnsMisses:   map[string]dnsMiss{},
		settleUntil: map[string]time.Time{},
		wake:        make(chan struct{}, 1),
		now:         time.Now,
		gateTick:    warmGateRecheck,
	}
}

// dnsMiss is one host's place on the DNS-miss schedule. A zero next means
// the host has aged out of the schedule and waits for the hourly pass.
type dnsMiss struct {
	first, next time.Time
}

// issuerGate is this warm's read of the deployment's gate, ungated default
// applied (see IssuerGate, certsync.go).
func (c *certWarm) issuerGate() (context.Context, bool) {
	if c.issuer == nil {
		return context.Background(), true
	}
	return c.issuer()
}

func (c *certWarm) run() { c.loop(nil) }

// loop runs a pass, then waits for whichever comes first: the delay that pass
// asked for, a wake that brings a host the warm has never seen (#386), a
// pending host's DNS re-check, or the gate tick.
//
// Without the wake a custom domain attached between passes waited up to an
// hour for its certificate: only the issuer orders, latency steering keeps
// visitors on the other boxes, so no first handshake ever reached the order
// path either. A wake carrying nothing new is dropped and leaves the schedule
// alone, because wakes come from every route reload and every home-map change
// in the fleet, and a pass costs a records LIST and a re-arm of every host. A
// wake is also dropped when the next pass is due within warmCappedDelay
// anyway, which is the backlog case: the capped hosts read as new, and that
// pass is already coming for them.
//
// The gate tick runs a pass when this box has just become the issuer, since
// a wake that arrived while it was not was dropped. A DNS re-check runs a
// pass only when a pending host now points here.
//
// stop ends the loop; nil runs it for the life of the process.
func (c *certWarm) loop(stop <-chan struct{}) {
	passDue := time.Now().Add(c.runPass())
	issuer := c.isIssuer()
	// gateDue is absolute, not a fresh wait per iteration: wakes arrive with
	// every reload in the fleet, and a wait restarted by each of them would
	// put the gate check off for as long as reloads keep coming.
	gateDue := time.Now().Add(c.gateTick)
	timer := time.NewTimer(time.Hour)
	defer timer.Stop()
	for {
		wait := min(time.Until(passDue), time.Until(gateDue))
		// Only the issuer has DNS re-checks to run: probeDNS stands down
		// without touching the schedule otherwise, and a due re-check it
		// cannot advance would spin this loop.
		if d, ok := c.dnsWait(); ok && issuer {
			wait = min(wait, d)
		}
		timer.Reset(max(wait, 0))
		full := false
		select {
		case <-stop:
			return
		case <-c.wake:
			timer.Stop()
			if !c.isIssuer() {
				// Dropped, and remembered: this box is not the issuer
				// right now, so when the lease comes back the gate check
				// sees a transition and runs the pass this wake asked for.
				issuer = false
				break
			}
			full = time.Until(passDue) > warmCappedDelay && c.hasNewHost()
		case <-timer.C:
			if !time.Now().Before(gateDue) {
				now := c.isIssuer()
				if now && !issuer {
					full = true
				}
				issuer = now
				gateDue = time.Now().Add(c.gateTick)
			}
			if !time.Now().Before(passDue) {
				full = true
			}
			if !full && issuer {
				// Read the gate here too, not only at gateDue: a lease lost
				// since the last check would make probeDNS stand down
				// without moving the schedule, and this loop would come
				// straight back to the same overdue re-check until gateDue.
				if c.isIssuer() {
					full = c.probeDNS()
				} else {
					issuer = false
				}
			}
		}
		if full {
			passDue = time.Now().Add(c.runPass())
			issuer = c.isIssuer()
		}
	}
}

func (c *certWarm) runPass() time.Duration {
	d := c.pass()
	if c.passDone != nil {
		c.passDone()
	}
	return d
}

func (c *certWarm) isIssuer() bool {
	_, ok := c.issuerGate()
	return ok
}

// nudge asks for an early pass. It never blocks: it is called from the
// edge's reload path and the home map's refresh. Safe on a nil warm, which is
// what a deployment without one has.
func (c *certWarm) nudge() {
	if c == nil {
		return
	}
	select {
	case c.wake <- struct{}{}:
	default:
	}
}

// hasNewHost reports whether a pass now could place an order nobody has
// scheduled yet: this box is the issuer, and the set holds a host that has
// never been warmed, is not backing off, and is not already on the DNS-miss
// schedule. Everything else in the set has its own next pass already.
func (c *certWarm) hasNewHost() bool {
	if !c.isIssuer() {
		return false
	}
	now := c.now()
	hosts, _ := c.candidates()
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, h := range hosts {
		if c.warmed[h] {
			continue
		}
		if until, ok := c.nextAttempt[h]; ok && now.Before(until) {
			continue
		}
		if _, ok := c.dnsMisses[h]; ok {
			continue
		}
		return true
	}
	return false
}

// candidates is the set one pass works over: every host in the warm set,
// plus each published name that is not pointing but whose certificate this
// box already holds (renewOnly).
//
// The two halves separate first issuance from renewal (#724). A FIRST order
// needs the name's home box to have published it as pointing: before that
// the name is not looked up at all, because a lookup made before the record
// exists is remembered as "no such name" for the zone's negative TTL. A
// name that is not pointing and has no certificate here is therefore simply
// not a candidate: no gate lookup, no DNS-miss entry, no order.
//
// RENEWAL must not need that mark. A home box's verdict can be wrong while
// the name still serves (a partial read of the edge set stamps "elsewhere"),
// and this warm's memory of what it has warmed is lost on a restart. So a
// not-pointing name with a cached certificate takes the renewal re-arm
// path: ungated and uncapped, a cache read that re-arms autocert's renewal
// timer. cached answers only for a certificate autocert would serve; an
// expired or unreadable entry is not one, since asking for it would place a
// new order with no DNS gate in front of it.
func (c *certWarm) candidates() (hosts []string, renewOnly map[string]bool) {
	hosts = c.hosts()
	if c.unpointed == nil || c.cached == nil {
		return hosts, nil
	}
	inSet := make(map[string]bool, len(hosts))
	for _, h := range hosts {
		inSet[h] = true
	}
	for _, h := range c.unpointed() {
		if inSet[h] || !c.cached(h) {
			continue
		}
		inSet[h] = true
		if renewOnly == nil {
			// hosts belongs to the caller of c.hosts; never append in place.
			hosts = slices.Clone(hosts)
			renewOnly = map[string]bool{}
		}
		renewOnly[h] = true
		hosts = append(hosts, h)
	}
	return hosts, renewOnly
}

// dnsMissed puts host on the DNS-miss schedule, or moves it along: its first
// miss is kept, and its next check is set by how long it has been missing.
func (c *certWarm) dnsMissed(host string, now time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	m, ok := c.dnsMisses[host]
	if !ok {
		m.first = now
	}
	m.next = time.Time{}
	switch missing := now.Sub(m.first); {
	case missing < warmDNSFastFor:
		m.next = now.Add(warmDNSRetryFast)
	case missing < warmDNSSlowFor:
		m.next = now.Add(warmDNSRetrySlow)
	}
	c.dnsMisses[host] = m
}

// dnsWait is how long until the soonest scheduled DNS re-check, and false
// when nothing is scheduled.
func (c *certWarm) dnsWait() (time.Duration, bool) {
	now := c.now()
	c.mu.Lock()
	defer c.mu.Unlock()
	var soonest time.Time
	for _, m := range c.dnsMisses {
		if !m.next.IsZero() && (soonest.IsZero() || m.next.Before(soonest)) {
			soonest = m.next
		}
	}
	if soonest.IsZero() {
		return 0, false
	}
	return soonest.Sub(now), true
}

// probeDNS re-checks the DNS of every pending host whose turn has come, and
// reports whether any of them now points here, the only case worth a full
// pass. It reads nothing from the bucket but the edge set, and that only once
// per reuse window. Every host it checks moves along the schedule whatever
// the answer, so a host that points but cannot be ordered yet (the order cap)
// is looked at again on its schedule rather than in a loop.
func (c *certWarm) probeDNS() bool {
	if !c.isIssuer() {
		return false
	}
	now := c.now()
	c.mu.Lock()
	var due []string
	for h, m := range c.dnsMisses {
		if !m.next.IsZero() && !now.Before(m.next) {
			due = append(due, h)
		}
	}
	c.mu.Unlock()
	sort.Strings(due)
	points := false
	for _, h := range due {
		if c.pointsHere(h) {
			points = true
		}
		c.dnsMissed(h, now)
	}
	return points
}

// orderBudget is how many new orders the window still allows, after
// forgetting the stamps that have left it.
func (c *certWarm) orderBudget(now time.Time) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	kept := c.recentOrders[:0]
	for _, t := range c.recentOrders {
		if now.Sub(t) < warmCappedDelay {
			kept = append(kept, t)
		}
	}
	c.recentOrders = kept
	return warmOrdersPerPass - len(kept)
}

// pass warms every host in the set once and returns how long to wait.
func (c *certWarm) pass() time.Duration {
	hosts, renewOnly := c.candidates()
	// Stand down before ANY work: unlike the wildcard manager there is no
	// cache to load first, so a non-issuer has nothing useful to do here.
	// The gate comes BEFORE the empty-set check, not after, because the
	// sweep at the bottom of this pass has work to do in a deployment with
	// no custom domains at all — spent challenge tokens and long-expired
	// certs are not the warm set's business.
	ctx, ok := c.issuerGate()
	if !ok {
		c.logStandDown(len(hosts))
		return warmInterval
	}
	if len(hosts) == 0 {
		c.mu.Lock()
		clear(c.dnsMisses)
		c.mu.Unlock()
		c.sweep(ctx, time.Now())
		return warmInterval
	}
	// The durable outcome records (#299 §3e), read ONCE per pass. Two things
	// come out of this read and neither is available in memory: the attempt
	// count a previous issuer accumulated (so a failover does not restart the
	// clock on a domain that has been broken for days), and the set of hosts
	// that currently HAVE a record, which is what makes both the
	// delete-on-success and the prune below decidable without a Get per host.
	records := c.loadRecords(ctx)
	inSet := make(map[string]bool, len(hosts))
	for _, h := range hosts {
		inSet[h] = true
	}
	orders, capped := 0, false
	budget := c.orderBudget(c.now())
	for _, h := range hosts {
		now := c.now()
		c.mu.Lock()
		until, backing := c.nextAttempt[h]
		// A not-pointing name whose certificate is cached is a renewal
		// re-arm whether or not this process has warmed it (candidates).
		seen := c.warmed[h] || renewOnly[h]
		c.mu.Unlock()
		if backing && now.Before(until) {
			continue
		}
		// The gate is re-checked BETWEEN orders, not once per pass: a pass
		// over a large set can outlive a holding, and every order after the
		// holding ends is an order this box has no authority to place.
		gctx, ok := c.issuerGate()
		if !ok {
			c.logStandDown(len(hosts) - orders)
			return warmInterval
		}
		// A host with no cert yet is a NEW order and is both capped and
		// DNS-gated. A host already warmed is a renewal re-arm: uncapped and
		// ungated, because it is a cache read that costs the CA nothing and
		// re-arms the timer that renewal depends on. Gating the re-arm on DNS
		// would strand exactly the domain whose resolver is briefly sick.
		if !seen {
			if orders >= budget {
				// Handed to the cap: the capped delay brings it back.
				capped = true
				c.discharge(h)
				continue
			}
			if !c.pointsHere(h) {
				// Handed to the DNS-miss schedule.
				c.discharge(h)
				c.dnsMissed(h, now)
				continue
			}
			c.mu.Lock()
			delete(c.dnsMisses, h)
			// Stamped now, after the DNS lookup and just before the order,
			// not with the pass's per-host now: a slow resolver would
			// otherwise date the order early and let it leave the window
			// before its time.
			c.recentOrders = append(c.recentOrders, c.now())
			c.mu.Unlock()
			orders++
		}
		if err := c.warmOne(h); err != nil {
			if left, ok := settleLeft(err); ok {
				// Held, not failed (certsettle.go, #443): the other edges
				// cannot answer for this name yet. No backoff, no record, and
				// the order budget stamped above is handed back.
				if !seen {
					c.mu.Lock()
					c.recentOrders = c.recentOrders[:len(c.recentOrders)-1]
					c.mu.Unlock()
					orders--
				}
				c.settling(h, left)
				continue
			}
			c.discharge(h)
			c.fail(gctx, h, err, records[h])
			continue
		}
		c.discharge(h)
		c.mu.Lock()
		delete(c.nextAttempt, h)
		first := !c.warmed[h]
		c.warmed[h] = true
		c.mu.Unlock()
		if first {
			log.Printf("edge: cert warmed for %s", h)
		}
		// A record exists only while a host is FAILING, so success removes
		// it. That is what makes "no record" the healthy case and keeps the
		// console's fold one object per broken host rather than one per
		// domain (internal/certwarm's package comment).
		if _, had := records[h]; had {
			c.clearRecord(gctx, h, "recovered")
			delete(records, h)
		}
	}
	c.prune(ctx, records, inSet)
	c.mu.Lock()
	for h := range c.dnsMisses {
		if !inSet[h] {
			delete(c.dnsMisses, h)
		}
	}
	c.mu.Unlock()
	owed, isOwed := c.owedWait(inSet)
	// Housekeeping last: it is the least urgent thing this pass does, and
	// running it after the orders means a slow bucket delays litter removal
	// rather than certificate issuance (certsweep.go).
	c.sweep(ctx, time.Now())
	// Back soon when the window's budget is spent, whether or not this pass
	// met a host it had to skip: a host attached a moment later must not be
	// left for the hourly pass because its wake arrived while the budget was
	// empty.
	delay := warmInterval
	if capped || (orders > 0 && orders >= budget) {
		delay = warmCappedDelay
	}
	// Back just after the soonest owed name's hold ends, so a new host gets
	// its certificate within about a minute of being minted.
	if isOwed {
		delay = min(delay, owed+warmSettleSlack)
	}
	return delay
}

// settling puts a held name back for when its hold ends. nextAttempt is the
// floor pass() and hasNewHost already honour, so the name is neither retried
// early nor counted as new by a wake in the meantime; settleUntil is what
// brings every later pass back for it on time (owedWait).
func (c *certWarm) settling(host string, left time.Duration) {
	until := c.now().Add(left)
	c.mu.Lock()
	c.nextAttempt[host] = until
	c.settleUntil[host] = until
	c.mu.Unlock()
	log.Printf("edge: cert warm for %s waits %s for the other edges to learn the name", host, left.Round(time.Second))
}

// warmOne asks autocert for host's certificate, which mints it when absent
// and re-arms its renewal timer when present.
func (c *certWarm) warmOne(host string) error {
	_, err := c.getCert(warmHello(host))
	return err
}

// fail arms the per-host backoff, harder when the CA is rate-limiting, and
// records the outcome durably.
//
// prior is this host's record as the pass read it (the zero Record when
// there is none). The attempt count and the "failing since" stamp are
// carried FORWARD from it rather than recomputed from memory — that is the
// whole reason the record is in the bucket rather than on the heap.
func (c *certWarm) fail(ctx context.Context, host string, err error, prior certwarm.Record) {
	backoff := warmBackoff
	class := certwarm.ClassOther
	var ae *acme.Error
	if errors.As(err, &ae) && ae.ProblemType == "urn:ietf:params:acme:error:rateLimited" {
		backoff = warmRateLimitBackoff
		class = certwarm.ClassRateLimited
		log.Printf("edge: cert warm for %s rate-limited by the CA — backing off %s (the whole deployment shares one ACME account)", host, backoff)
	} else {
		log.Printf("edge: cert warm for %s: %v — retrying in %s", host, err, backoff)
	}
	now := time.Now()
	next := now.Add(backoff)
	c.mu.Lock()
	c.nextAttempt[host] = next
	c.mu.Unlock()

	first := prior.FirstFailedAt
	if first == 0 {
		first = now.Unix()
	}
	c.writeRecord(ctx, certwarm.Record{
		Host:          host,
		Attempts:      prior.Attempts + 1,
		FirstFailedAt: first,
		LastFailedAt:  now.Unix(),
		NextAttemptAt: next.Unix(),
		Class:         class,
		Error:         err.Error(),
	}, now)
}

func (c *certWarm) logStandDown(hosts int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if time.Since(c.lastStandDownLog) < time.Hour {
		return
	}
	c.lastStandDownLog = time.Now()
	log.Printf("edge: cert warm standing down for %d host(s) — another box holds the issuer lease", hosts)
}

// warmHello builds the synthetic ClientHelloInfo the warm hands autocert.
//
// The CipherSuites entry is LOAD-BEARING and must not be dropped as
// decoration. autocert picks the key type from the hello via supportsECDSA
// (ported here as helloSupportsECDSA): with a hello carrying no signature
// schemes, no curves and no cipher suites, all three checks fall through to
// false, autocert chooses certKey{isRSA: true}, and the warm mints an RSA
// cert under "<host>+rsa" — while every real browser asks for "<host>" and
// gets nothing. The order would be spent, the name still uncovered, and the
// first visitor would trigger a SECOND issuance.
//
// One ECDSA suite is enough: helloSupportsECDSA's first two checks skip on
// nil, and its cipher-suite loop returns true on this suite.
func warmHello(host string) *tls.ClientHelloInfo {
	return &tls.ClientHelloInfo{
		ServerName:   host,
		CipherSuites: []uint16{tls.TLS_ECDHE_ECDSA_WITH_AES_128_GCM_SHA256},
	}
}

// warmSet is the set of hostnames the cert warm orders and renews for:
// EXACT names this deployment serves that are not under the apps domain and
// not covered by a wildcard.
//
// The predicate is deliberately simpler than "aliases" or "custom domains".
// A custom domain is a foreign domain by definition — the attach door refuses
// apps-domain hosts outright — so "not under the apps domain" covers attached
// aliases and first-route claims alike, with no need to reason about which
// registry table a name arrived through. That matters: first-route claims
// (`carlos deploy -kind static -host <site>`) mint a real ROUTE, not an
// alias, so an alias-only rule would silently never warm the shipped headline
// flow.
//
// Where the names come from, and where they deliberately do not (#724): the
// PUBLISHED edges files, through the home map. OwnServedHosts is this box's
// own file and ServedHosts is every other box's, and both leave out a custom
// name its home box has not yet stamped "pointing". This box's route table
// (e.current()) is no longer the source for its own names. It gains an
// alias the moment the alias is attached, before the customer's DNS record
// need exist, and every name in this set is looked up through the box's
// caching resolver (dnsGate): a lookup made that early plants "no such name"
// in the cache for the zone's negative TTL, and the certificate then waits
// that long after the record appears instead of about a minute. Reading the
// publication instead means the issuer's FIRST lookup of a new custom name
// comes after its home box has seen the record.
//
// A published name that is NOT yet pointing is not in this set; it is in
// warmUnpointed, which exists only so that a name whose certificate this
// box already holds keeps being renewed (certWarm.candidates).
//
// The one thing still read from the route table is a regional name
// (regional.go, #447): no box publishes those in its edges file, so the
// table is the only place the regional apex exists. They are written by the
// platform from a regional claim, not attached by a tenant ahead of DNS.
//
// What it excludes, and why each one:
//
//   - "*." rows — covered by a wildcard PEM, and autocert refuses the
//     wildcard label anyway.
//   - anything under the apps domain — canary hosts and platform hosts. This
//     is the exclusion that keeps a first run from being a burst: canaries are
//     three labels under the apps domain, no wildcard parent covers them, and
//     a naive "everything we serve" set would order a cert AND a CT-log entry
//     for every one of them.
//   - anything one label under a CONFIGURED wildcard parent, tested BY SHAPE
//     against currentParents() rather than by asking certFor. certFor returns
//     nil for a parent whose cert has not been obtained yet, so a shape-blind
//     test would warm every app of a new account per-host during exactly the
//     window before their wildcard lands.
func (e *Edge) warmSet(appsDomain string, parents func() []string) []string {
	consider, out := warmFilter(appsDomain, parents)
	for h, up := range e.current() {
		if up.regional != regionalNone {
			consider(h)
		}
	}
	homes := e.homes.Load()
	for _, h := range homes.OwnServedHosts() {
		consider(h)
	}
	for _, h := range homes.ServedHosts() {
		consider(h)
	}
	return out()
}

// warmUnpointed is warmSet's complement over the same publication: the
// custom names some box publishes that no box homing them has seen pointing
// (homeMap.UnpointedHosts), through the same three exclusions. The warm
// places no first order for these and never looks them up; it only keeps
// renewing one whose certificate it already holds (certWarm.candidates).
func (e *Edge) warmUnpointed(appsDomain string, parents func() []string) []string {
	consider, out := warmFilter(appsDomain, parents)
	for _, h := range e.homes.Load().UnpointedHosts() {
		consider(h)
	}
	return out()
}

// warmFilter is the exclusions warmSet documents, as a collector: consider
// offers a name, out returns the kept ones, sorted and without duplicates.
func warmFilter(appsDomain string, parents func() []string) (consider func(string), out func() []string) {
	appsDomain = strings.ToLower(strings.TrimSpace(appsDomain))
	covered := wildcardCoverer(parents)
	seen := map[string]bool{}
	var kept []string
	consider = func(h string) {
		h = strings.ToLower(strings.TrimSpace(h))
		if h == "" || seen[h] || strings.HasPrefix(h, "*.") {
			return
		}
		if appsDomain != "" && (h == appsDomain || strings.HasSuffix(h, "."+appsDomain)) {
			return
		}
		if covered(h) {
			return
		}
		seen[h] = true
		kept = append(kept, h)
	}
	return consider, func() []string {
		sort.Strings(kept)
		return kept
	}
}

// newIssuerWarm builds this edge's cert warm and wires its two wakes. It is
// the whole of the production wiring, so a test that calls it exercises the
// same set, gate and wakes the edge runs with: the set is warmSet, the DNS
// gate is dnsGate over resolve and edgeIPs, and the warm is nudged by a
// local route reload and by a change in the published name set
// (homeMap.setServedWake). cached is the renewal re-arm's read of the cert
// cache (certCached in production); nil means no name has a certificate,
// so a published name that is not pointing is never touched. The caller
// starts the loop.
func (e *Edge) newIssuerWarm(appsDomain string, parents func() []string, getCert func(*tls.ClientHelloInfo) (*tls.Certificate, error), resolve func(string) ([]string, error), edgeIPs func() []string, cached func(string) bool, store release.Store) *certWarm {
	warm := newCertWarm(
		func() []string { return e.warmSet(appsDomain, parents) },
		getCert,
		dnsGate(resolve, edgeIPs),
		e.issuerGate,
		store,
	)
	warm.unpointed = func() []string { return e.warmUnpointed(appsDomain, parents) }
	warm.cached = cached
	// Woken when its set may have grown (#386), so a custom domain is
	// ordered seconds after it is published rather than at the next hourly
	// pass: a change in the names this box or another publishes (#724), or a
	// local route reload (a regional name). A wake with nothing new in the
	// set is dropped.
	e.OnReload(warm.nudge)
	e.homes.Load().setServedWake(warm.nudge)
	return warm
}

// certCacheReadTimeout budgets one cert cache read by certCached.
const certCacheReadTimeout = 10 * time.Second

// certCached is the production `cached` seam of newIssuerWarm: whether cache
// holds, under the key autocert stores a host's ECDSA certificate at (the
// bare host name, which is what warmHello asks for), a certificate autocert
// would serve as it is: key and leaf match, the leaf names the host, and now
// is inside its validity. That is the case where GetCertificate reads the
// cache and arms the renewal timer. Anything else (no entry, an unreadable
// one, an expired one) reads as not cached, because autocert would answer
// it with a new order. Read-only: it never asks autocert for anything.
func certCached(cache autocert.Cache, now func() time.Time) func(host string) bool {
	return func(host string) bool {
		ctx, cancel := context.WithTimeout(context.Background(), certCacheReadTimeout)
		defer cancel()
		raw, err := cache.Get(ctx, host)
		if err != nil {
			return false
		}
		cert, err := parseCertEntry(raw)
		if err != nil {
			return false
		}
		at := now()
		return !at.Before(cert.Leaf.NotBefore) && !at.After(cert.Leaf.NotAfter) && cert.Leaf.VerifyHostname(host) == nil
	}
}

// wildcardCoverer reports whether a host is exactly one label under a
// wildcard parent this box has configured or derived — by SHAPE, never by
// whether the parent's cert exists yet (see warmSet). A nil parents func
// covers nothing, which is the correct answer for a deployment with no
// wildcard manager at all.
func wildcardCoverer(parents func() []string) func(string) bool {
	return func(host string) bool {
		if parents == nil {
			return false
		}
		for _, p := range parents() {
			rest, ok := strings.CutSuffix(host, "."+p)
			if ok && rest != "" && !strings.Contains(rest, ".") {
				return true
			}
		}
		return false
	}
}

// dnsGate builds the "does this name point at us?" test the warm applies
// before placing a NEW order.
//
// Let's Encrypt caps failed validations at 5 per account per hostname per
// hour, and the ACME account is shared by every name this issuer mints. So a
// half-configured customer domain that we order for anyway does not just fail
// its own order — it spends budget every other tenant needs. The gate is what
// keeps one customer's unfinished DNS from being everyone's problem.
//
// ALL resolved answers must be in the edge set, not merely one. A name in
// mid-migration resolves to both the old host and ours; an any-match test
// passes it, the order goes out, and validation fails from the CA's vantage
// anyway — burning exactly the budget this gate exists to protect. Requiring
// all of them means the gate only opens once the customer has actually
// finished.
//
// An empty edge set fails CLOSED (no host points anywhere), matching the
// domains pass's stand-down: a set we could not read is not evidence about
// anybody's DNS, and the cost of waiting a pass is one hour of delay against
// the cost of burning a shared rate limit.
//
// The edge set is reused for warmEdgeSetTTL, and an empty read (the
// fail-closed case above) only for warmEdgeSetEmptyTTL, so a bucket outage
// costs one read per half minute rather than one per host.
func dnsGate(resolve func(string) ([]string, error), edgeIPs func() []string) func(string) bool {
	return dnsGateAt(resolve, edgeIPs, time.Now)
}

func dnsGateAt(resolve func(string) ([]string, error), edgeIPs func() []string, now func() time.Time) func(string) bool {
	var (
		mu     sync.Mutex
		cached map[string]bool
		readAt time.Time
	)
	edgeSet := func() map[string]bool {
		mu.Lock()
		defer mu.Unlock()
		ttl := warmEdgeSetTTL
		if len(cached) == 0 {
			ttl = warmEdgeSetEmptyTTL
		}
		if cached != nil && now().Sub(readAt) < ttl {
			return cached
		}
		cached = map[string]bool{}
		for _, ip := range edgeIPs() {
			cached[ip] = true
		}
		readAt = now()
		return cached
	}
	return func(host string) bool {
		set := edgeSet()
		if len(set) == 0 {
			return false
		}
		ips, err := resolve(host)
		if err != nil || len(ips) == 0 {
			return false
		}
		for _, ip := range ips {
			if !set[ip] {
				return false
			}
		}
		return true
	}
}

// warmResolver is the DNS gate's lookup: the system resolver, bounded so a
// hung one costs this host its turn in the pass and not the pass itself.
func warmResolver(host string) ([]string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return net.DefaultResolver.LookupHost(ctx, host)
}

// ---- the durable outcome records (#299 §3e) ---------------------------------
//
// Every one of these degrades to a no-op rather than to a failure. A bucket
// blip must never stop the warm from warming: the records are how the
// console explains a failure, not how the fix happens, and a pass that
// cannot write one has still ordered the certificate.

// warmStoreTimeout budgets the record I/O for one pass. Generous relative to
// the work (a listing plus a handful of small objects) and tiny relative to
// the hourly cadence, so a slow bucket delays a pass rather than wedging it.
const warmStoreTimeout = 30 * time.Second

// loadRecords reads every outcome record in the deployment.
//
// The cost is one object per BROKEN host, not one per domain — see the
// package comment on internal/certwarm — so this stays a listing plus a
// small handful of Gets in any deployment that is mostly working, and grows
// only in one that is mostly not.
//
// A read failure returns what it has. Partial knowledge is the right answer
// here in both directions: a host whose record failed to load is treated as
// having none, so its attempt count restarts at one (an undercount, which
// only ever delays the console reaching "failed") and its record is left
// alone by the prune (never a delete on the strength of a read we could not
// complete).
func (c *certWarm) loadRecords(ctx context.Context) map[string]certwarm.Record {
	out := map[string]certwarm.Record{}
	if c.store == nil {
		return out
	}
	ctx, cancel := context.WithTimeout(ctx, warmStoreTimeout)
	defer cancel()
	keys, err := c.store.List(ctx, certwarm.Prefix)
	if err != nil {
		log.Printf("edge: cert warm: could not list %s: %v — attempt counts fall back to this process's own", certwarm.Prefix, err)
		return out
	}
	for _, key := range keys {
		host := certwarm.HostFromKey(key)
		if host == "" {
			continue
		}
		body, _, err := c.store.Get(ctx, key)
		if err != nil {
			log.Printf("edge: cert warm: could not read %s: %v", key, err)
			continue
		}
		rec, err := certwarm.Parse(body)
		if err != nil {
			// A record this build cannot read is left in place, not deleted:
			// it may be a NEWER issuer's, and a rolling fleet has both.
			log.Printf("edge: cert warm: could not parse %s: %v", key, err)
			continue
		}
		out[host] = rec
	}
	return out
}

// writeRecord publishes one host's outcome, CAS so a transient double-holder
// cannot half-overwrite the other's record.
func (c *certWarm) writeRecord(ctx context.Context, rec certwarm.Record, now time.Time) {
	if c.store == nil {
		return
	}
	body, err := rec.Encode(now)
	if err != nil {
		log.Printf("edge: cert warm: could not encode the record for %s: %v", rec.Host, err)
		return
	}
	ctx, cancel := context.WithTimeout(ctx, warmStoreTimeout)
	defer cancel()
	if err := putCAS(ctx, c.store, certwarm.Key(rec.Host), body); err != nil {
		log.Printf("edge: cert warm: could not record the failure for %s: %v", rec.Host, err)
	}
}

// clearRecord removes one host's record. why names the occasion in the log —
// "recovered" or "detached" — because those are opposite news and a single
// deletion line would hide which one happened.
func (c *certWarm) clearRecord(ctx context.Context, host, why string) {
	if c.store == nil {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, warmStoreTimeout)
	defer cancel()
	if err := c.store.Delete(ctx, certwarm.Key(host)); err != nil {
		log.Printf("edge: cert warm: could not clear the %s record for %s: %v", why, host, err)
		return
	}
	log.Printf("edge: cert warm: cleared the outcome record for %s (%s)", host, why)
}

// prune drops records for hosts that are no longer in the warm set — a
// detached custom domain, or one whose route went away.
//
// This deliberately DOES delete on the strength of an inference ("not in the
// set"), which §3f forbids for certificates. The distinction is ownership,
// not caution: a certificate is the member's property and a wrong deletion
// takes their site down, whereas a warm record is the platform's own note
// about its own attempts and a wrong deletion costs an attempt count that
// the next failure rebuilds. The prune is also fenced by pass()'s early
// return on an empty set, so the one case that would delete EVERYTHING —
// a warm set that briefly folds to nothing — never reaches here.
func (c *certWarm) prune(ctx context.Context, records map[string]certwarm.Record, inSet map[string]bool) {
	if c.store == nil || len(records) == 0 {
		return
	}
	for host := range records {
		if inSet[host] {
			continue
		}
		c.clearRecord(ctx, host, "detached")
	}
}

// owedWait is the one place the warm's next pass is derived from held names:
// how long until the soonest owed name may be ordered, counting a deadline
// that has already passed as now, and false when nothing is owed. A due
// name was not reached by the pass that just ran (it ended while another
// order was in flight), so the next pass must come at once. That cannot
// spin: the next pass reaches it, and every way out of that pass (ordered,
// failed, held again, capped, DNS miss) discharges it or moves its deadline.
// Names that left the set are discharged here.
func (c *certWarm) owedWait(inSet map[string]bool) (time.Duration, bool) {
	now := c.now()
	c.mu.Lock()
	defer c.mu.Unlock()
	var soonest time.Duration
	found := false
	for h, until := range c.settleUntil {
		if !inSet[h] {
			delete(c.settleUntil, h)
			continue
		}
		left := max(until.Sub(now), 0)
		if !found || left < soonest {
			soonest, found = left, true
		}
	}
	return soonest, found
}

// discharge ends what the warm owes a held name (see settleUntil).
func (c *certWarm) discharge(host string) {
	c.mu.Lock()
	delete(c.settleUntil, host)
	c.mu.Unlock()
}
