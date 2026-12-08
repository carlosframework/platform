package provision

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"errors"
	"fmt"
	"log"
	"math/rand/v2"
	"strings"
	"sync"
	"time"

	"github.com/carlosframework/platform/internal/apppolicy"
	"github.com/carlosframework/platform/internal/release"
)

// PolicyCache is the agent's memory of the app policies it has read, so a
// reconcile pass reads the store for a policy only when something says it
// may have changed.
//
// Ruling 11 and spec §3a: every request to the deployment bucket costs
// money, and this feature adds no request a box makes per pass when nothing
// changed. The periodic backstop lists control/app-policy/ (one ListETags)
// at most 48 times a day on the default schedule (every 30 to 33 minutes)
// and at most 288 on a fleet box's (every FleetPolicyBackstop), and GETs
// only for policies that changed. Two things can add listings: a moved
// app-policy token (NoteRevision, fleet boxes) and a failed listing. An
// unchanged token adds no request at all. A token-triggered listing is
// eligible PolicyRevisionClamp after the last completed token-triggered
// listing; a periodic listing does not delay it. A failed
// attempt, periodic or token-triggered, is retried on the next full pass
// until one completes, so failures are not bounded by either schedule or
// by the clamp. A pass reads an app's policy only when:
//
//  1. the backstop is due (the first pass, then 30 to 33 minutes after the
//     last completed one, exactly FleetPolicyBackstop after it on a fleet
//     box (#1717), after a failed one, or once the serial's app-policy token
//     has moved (NoteRevision, #1357), at most one such listing per
//     PolicyRevisionClamp)
//     and the pass is a full one (readScope.backstop). A scoped pass (the
//     change index moved only some apps) never lists: it reads only its own
//     apps, under rules 2 to 4, and leaves a due backstop (a pending token
//     included) to the next full pass. It snapshots the watch,
//     lists every policy's ETag once, and GETs only the pass's apps whose
//     listed ETag differs from the cached one. A pass app the listing does
//     not name is known absent with no read. A refused listing (an edge
//     older than the ETag listing) makes every pass app unreadable and still
//     completes the backstop, so an old edge costs one LIST per backstop.
//     A store with no ETag listing at all (test fakes) falls back to one GET
//     per pass app per backstop. Fleet boxes have no change index, so the
//     backstop is their only periodic read, and theirs runs every
//     FleetPolicyBackstop rather than every 30 to 33 minutes (#1717). A
//     fleet box's agent hands each serial's token to NoteRevision; a moved
//     token makes the backstop due early (PolicyRevisionClamp after the last
//     completed token-triggered listing), and a token that has not moved
//     changes nothing;
//  2. the app's generation in the change index moved since its entry was
//     read: one GET;
//  3. the app's last read failed: one GET on the next pass, until it reads;
//  4. the app is new to the cache between backstops. It reuses the last
//     listing's absence only when that listing succeeded and did not name
//     it, the watch was usable when the listing was taken and is usable
//     now, and the app's generation still equals the one in the snapshot
//     taken just before that listing (Astra plan R3-2). Equal generations
//     mean nothing in the app's scope, its policy included, was written
//     after the snapshot, so the listing's absence still holds. Otherwise
//     (a policy or a record written since, a nil or unusable watch, a
//     fleet box) it gets one GET on first encounter.
//
// A box whose change index is disarmed (a nil or unusable watch) reads
// nothing between backstops. Ruling 11 allows no reader its own timer, and
// polling every pass is exactly the per-pass request §3a forbids, so a
// disarmed box sees a policy change at the next backstop, up to about 33
// minutes later (§3a "stated limits"). A fleet box is the exception Paul
// ruled for #1717 (2026-12-06): its backstop runs every FleetPolicyBackstop,
// at most 288 periodic listings a day. It also lists when the serial's
// app-policy token moved (#1357): the console moves the token in the same
// write that bumps the serial, so the full pass that serial move runs lists
// and applies the change, revokes included. A token-triggered listing is
// eligible only PolicyRevisionClamp after the last completed token-triggered
// listing; a token that moves inside that window waits for the first full
// pass past it. A periodic listing does not start the window. A token noted
// while a listing is in flight stays pending after it, since that listing
// may predate the change. The first token after a completed listing (the
// serial was held while the boot pass listed) is pending too: at most one
// extra listing per agent start. A failed attempt is retried on the next full pass, as a failed
// periodic listing already is. An unchanged token adds nothing: a serial
// move with the token unchanged lists only if the backstop is already due.
// Barring failures, the extra cost is one listing per fleet box per policy
// edit anywhere in the deployment, and at most one a minute. When no token
// change triggers an earlier listing (an older console, or a box whose
// agent does not hand it the token), the periodic backstop is the fallback:
// the box sees a change usually within about 6 minutes and at most about 11.
//
// Each entry's generation is the one taken before its read, so a write that
// lands during the read leaves the generation moved and the app due again on
// the next pass, never hidden by the read.
//
// A verified policy's expiry is re-checked against the pass's clock on every
// pass with no read: a cached record past its lifetime is expired.
//
// Every entry was verified with one release key, the cache's pub. A pass
// with a different key (a key set, cleared or replaced) forgets every entry
// before it decides anything, so no policy verified under the old key is
// trusted under the new one; each app is then new to the cache (rule 4).
//
// Safe for concurrent use; a read holds the cache for its whole run, so two
// passes never read the same app twice. NoteRevision does not wait for a
// read: the token state has its own lock. Production builds one per agent
// process and hands it to every pass (ReconcileConfig.Policies).
type PolicyCache struct {
	watch *release.ChangeWatch

	mu      sync.Mutex
	entries map[[2]string]*policyEntry
	// pub is the key every entry was verified with.
	pub ed25519.PublicKey
	// next is when the next backstop is due; zero before the first one
	// completes. failed says the last backstop's listing failed.
	next   time.Time
	failed bool
	// listed is the last backstop's listing ("<sqid>/<app>" -> ETag) when
	// it succeeded, nil otherwise; listSnap is the watch's observation
	// taken immediately before it, nil when the watch was nil or unusable.
	listed   map[string]string
	listSnap map[string]uint64
	// every is the backstop's period; zero is release.ChangeIndexBackstop.
	// A fleet box sets FleetPolicyBackstop (#1717, WithBackstop).
	every time.Duration
	// revMu guards the token state below and nothing else. NoteRevision
	// takes only revMu, never mu: read holds mu across the ETag listing and
	// the policy GETs, and the fast tick must not wait on store I/O (Astra
	// census P2). read takes revMu briefly, under mu; never the other way.
	revMu sync.Mutex
	// rev is the serial's app-policy token last handed to NoteRevision;
	// revSeen says one was (the first call seeds it). revPending says it
	// moved since and no listing that began after the move has completed.
	// revGen counts the moves, so a listing clears revPending only when no
	// token was noted after it began (revTicket). listedOnce says a listing
	// has completed (the seed is then pending). tokenList is when the last
	// listing that answered a pending token completed, zero before the
	// first: the clamp's anchor. A periodic listing does not move it.
	rev        string
	revSeen    bool
	revPending bool
	revGen     uint64
	listedOnce bool
	tokenList  time.Time
}

// revTicket is the token state a listing began under: whether a token was
// pending, and the move count then.
type revTicket struct {
	pending bool
	gen     uint64
}

// PolicyRevisionClamp is the least time between the last completed
// token-triggered listing (one that answered a pending token) and the next
// one a moved app-policy token forces (#1357). A periodic listing does not
// start the window, so a revoke announced just after a floor pass still
// lists on the next full pass (Fable final P2-1). A token that moves inside
// the window stays pending and lists at the first full pass past it. It
// bounds what one account scripting policy edits costs every other fleet
// box: at most one completed token-triggered listing of control/app-policy/
// a minute. A failed attempt does not count as a listing: it is retried on
// the next full pass, as a failed periodic listing is.
const PolicyRevisionClamp = time.Minute

// NoteRevision hands the cache the app-policy token (release.SerialDoc's
// AppPolicyRev) from a serial read (#1357). The first call seeds it. Before
// any listing has completed it forces nothing: the first pass's backstop is
// due anyway. After one (the serial was held while the boot pass listed) the
// token may have moved since that listing, so the seed is pending: at most
// one extra listing per agent start (Fable final P3). A later call with a
// different value, to or from "" included, marks a listing pending, which
// makes the backstop due for the next full pass once PolicyRevisionClamp has
// passed since the last token-triggered listing. An equal value changes
// nothing. It reads nothing from the store, and never waits for a listing
// or a policy read in flight: a token noted during one stays pending after
// it.
func (c *PolicyCache) NoteRevision(rev string) {
	c.revMu.Lock()
	defer c.revMu.Unlock()
	if !c.revSeen {
		c.rev, c.revSeen = rev, true
		if c.listedOnce {
			c.revPending = true
			c.revGen++
		}
		return
	}
	if rev != c.rev {
		c.rev, c.revPending = rev, true
		c.revGen++
	}
}

// FleetPolicyBackstop is a fleet box's backstop period (#1717, Paul
// 2026-12-06). A fleet box has no change index, so it reads a changed policy
// either when the serial's app-policy token moves (NoteRevision, #1357) or at
// this periodic backstop, the fallback when no token change triggered an
// earlier listing. At the change index's 30 minutes a size set just before a
// deploy reached some copies only after they had started at the old size.
//
// It is exact, with no jitter of its own: a fleet box's periodic full pass
// (the instances floor) sleeps 5 to 6 minutes after each pass ends, so when
// the floor did the last listing, every floor pass finds the backstop due and
// the floor's own jitter spreads the boxes. A full pass from the fast loop (a
// serial move) can also list, and then the next floor pass may come just
// before the backstop is due: the change waits for the floor pass after, so,
// when no token change triggers an earlier listing, a fleet box picks up a
// change usually within about 6 minutes and at most about 11. The period also
// bounds the periodic listings: at most 288 of control/app-policy/ a day per
// fleet box, and GETs only for policies that changed. Token-triggered
// listings and retries of failed ones come on top (PolicyCache).
const FleetPolicyBackstop = 5 * time.Minute

// WithBackstop sets an exact backstop period, with no jitter (zero keeps
// the default, jittered), and returns c. Call it before the cache is shared.
func (c *PolicyCache) WithBackstop(d time.Duration) *PolicyCache {
	c.every = d
	return c
}

// Backstop is the backstop's base period: the one WithBackstop set, else
// the change index's.
func (c *PolicyCache) Backstop() time.Duration { return c.period() }

// Exact reports whether the backstop runs at exactly Backstop (a period set
// by WithBackstop); otherwise it is jittered upward by up to a tenth.
func (c *PolicyCache) Exact() bool { return c.every > 0 }

// period is the backstop's period.
func (c *PolicyCache) period() time.Duration {
	if c.every > 0 {
		return c.every
	}
	return release.ChangeIndexBackstop
}

// policyEntry is one app's last read: the object's ETag ("" for absent or
// unread), what it established, and the app's generation taken before it.
type policyEntry struct {
	etag string
	read policyRead
	gen  uint64
}

// NewPolicyCache returns an empty cache gated on watch. A nil watch (the
// index is disarmed, or this is a fleet box) reads only at the backstop and
// for apps new to the cache.
func NewPolicyCache(watch *release.ChangeWatch) *PolicyCache {
	return &PolicyCache{watch: watch, entries: map[[2]string]*policyEntry{}}
}

// appScope is the change-index scope a policy write bumps (release.ChangeScope).
func appScope(a [2]string) string { return "apps/" + a[0] + "/" + a[1] }

// gen is scope's generation now, and whether the watch can vouch for it.
func (c *PolicyCache) gen(scope string) (uint64, bool) {
	if c.watch == nil {
		return 0, false
	}
	return c.watch.Gen(scope)
}

// backstopDue says a full pass at now lists: the backstop is due, the last
// listing failed, or a moved token is pending and PolicyRevisionClamp has
// passed since the last token-triggered listing. The ticket is the token
// state the listing begins under, for completeBackstop. Called under mu.
func (c *PolicyCache) backstopDue(now time.Time) (bool, revTicket) {
	c.revMu.Lock()
	t := revTicket{pending: c.revPending, gen: c.revGen}
	tokenDue := c.revPending && (c.tokenList.IsZero() || now.Sub(c.tokenList) >= PolicyRevisionClamp)
	c.revMu.Unlock()
	return tokenDue || c.failed || c.next.IsZero() || !now.Before(c.next), t
}

// completeBackstop records a listing completed at now that began under t,
// and schedules the next backstop: the default jittered upward only, so a
// day holds at most 48; a set period exactly (FleetPolicyBackstop: at most
// 288). The listing answers a token pending when it began: it clears the
// pending flag unless a token was noted after it began (that one stays
// pending), and, only when a token was pending, it is a token-triggered
// listing and anchors the clamp. A failed listing never gets here, so a
// pending token stays pending (and c.failed retries it). Called under mu.
func (c *PolicyCache) completeBackstop(now time.Time, t revTicket) {
	c.failed = false
	c.revMu.Lock()
	c.listedOnce = true
	if t.pending {
		c.tokenList = now
	}
	if c.revGen == t.gen {
		c.revPending = false
	}
	c.revMu.Unlock()
	if c.every > 0 {
		c.next = now.Add(c.every)
		return
	}
	c.next = now.Add(release.ChangeIndexBackstop + rand.N(release.ChangeIndexBackstop/10))
}

// readScope is what one pass may read.
type readScope struct {
	// backstop: the pass may run a due backstop listing (rule 1). Only a
	// full pass over the agent's own cache sets it; a scoped pass and a
	// pass with no cache (ReconcileConfig.Policies nil) never list.
	backstop bool
	// only, when set, is the apps a scoped pass may read. Any other pass
	// app is answered from its cache entry, with no read, or left out of
	// the result (unknown this pass) when it has none.
	only func(a [2]string) bool
}

func (sc readScope) in(a [2]string) bool { return sc.only == nil || sc.only(a) }

// read is the pass's policies for apps (each {sqid, app}), reading the store
// only as the rules on PolicyCache and sc allow. Every read is
// apppolicy.Get with pub and now, so nothing unverified or expired is ever
// returned as known.
func (c *PolicyCache) read(ctx context.Context, s release.Store, pub ed25519.PublicKey, apps [][2]string, now time.Time, sc readScope) map[[2]string]policyRead {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make(map[[2]string]policyRead, len(apps))
	if !bytes.Equal(c.pub, pub) {
		clear(c.entries)
		c.pub = bytes.Clone(pub)
	}
	// An app that left the pass is forgotten: its entry would otherwise go
	// unrefreshed by the backstop and be trusted, stale, if it came back
	// (a purge and a recreation under the same name). This runs before the
	// empty-pass return, so a pass with no app at all forgets every entry.
	inPass := make(map[[2]string]bool, len(apps))
	for _, a := range apps {
		inPass[a] = true
	}
	for a := range c.entries {
		if !inPass[a] {
			delete(c.entries, a)
		}
	}
	if len(apps) == 0 {
		return out
	}

	due := map[[2]string]uint64{} // app -> generation taken before its read
	listedThisPass := false
	if sc.backstop {
		if ok, t := c.backstopDue(now); ok {
			listedThisPass = c.backstop(ctx, s, apps, now, t, due)
		}
	}
	if !listedThisPass {
		for _, a := range apps {
			if _, ok := due[a]; ok || !sc.in(a) {
				continue
			}
			scope := appScope(a)
			gen, usable := c.gen(scope)
			e := c.entries[a]
			switch {
			case e == nil:
				if _, named := c.listed[a[0]+"/"+a[1]]; c.listed != nil && !named && c.listSnap != nil &&
					usable && gen == c.listSnap[scope] {
					c.entries[a] = &policyEntry{read: policyRead{state: policyAbsentKnown}, gen: gen}
					continue
				}
				due[a] = gen
			case e.read.state == policyTransient:
				due[a] = gen
			case usable && gen != e.gen:
				due[a] = gen
			}
		}
	}
	c.readDue(ctx, s, pub, due, now)

	for _, a := range apps {
		e := c.entries[a]
		if e == nil && !sc.in(a) {
			continue // outside a scoped pass, never read: unknown
		}
		if e == nil {
			out[a] = policyRead{state: policyTransient, err: errors.New("the policy listing failed and the policy has not been read")}
			continue
		}
		if e.read.state == policyAbsentKnown && e.read.p != nil && e.read.p.Expired(now) {
			e.read = policyRead{state: policyExpired,
				err: fmt.Errorf("%w: signed %s", apppolicy.ErrExpired, e.read.p.SignedAt.UTC().Format(time.RFC3339))}
		}
		out[a] = e.read
	}
	return out
}

// backstop is rule 1. It fills due with the apps to read and reports
// whether the listing decided every pass app (false after a failed
// listing, so the pass falls back to rules 2 to 4).
func (c *PolicyCache) backstop(ctx context.Context, s release.Store, apps [][2]string, now time.Time, t revTicket, due map[[2]string]uint64) bool {
	var snap map[string]uint64
	if c.watch != nil {
		if obs, ok := c.watch.Observed(); ok {
			snap = obs
		}
	}
	listed, err := apppolicy.ListETags(ctx, s)
	switch {
	case err == nil:
		c.completeBackstop(now, t)
		c.listed, c.listSnap = listed, snap
		for _, a := range apps {
			scope := appScope(a)
			etag, named := listed[a[0]+"/"+a[1]]
			e := c.entries[a]
			switch {
			case !named:
				c.entries[a] = &policyEntry{read: policyRead{state: policyAbsentKnown}, gen: snap[scope]}
			case e != nil && e.etag == etag && e.read.state != policyTransient:
				// Unchanged since its read. The listing is newer than snap,
				// so the entry vouches for the app up to snap.
				if snap != nil {
					e.gen = snap[scope]
				}
			default:
				gen, _ := c.gen(scope)
				due[a] = gen
			}
		}
		return true
	case errors.Is(err, release.ErrRefused):
		// An edge older than the ETag listing: unreadable, and the
		// backstop is done, so this costs one LIST per backstop.
		c.completeBackstop(now, t)
		c.listed, c.listSnap = nil, nil
		for _, a := range apps {
			gen, _ := c.gen(appScope(a))
			c.entries[a] = &policyEntry{read: policyRead{state: policyRefused, err: err}, gen: gen}
		}
		return true
	case errors.Is(err, errors.ErrUnsupported):
		// No ETag listing at all (test fakes): one GET per pass app.
		c.completeBackstop(now, t)
		c.listed, c.listSnap = nil, nil
		for _, a := range apps {
			gen, _ := c.gen(appScope(a))
			due[a] = gen
		}
		return true
	}
	log.Printf("provision: app policies: listing failed, retried next pass: %v", err)
	c.failed = true
	c.listed, c.listSnap = nil, nil
	return false
}

// readDue reads each due app's policy, eight at a time (forEach), and
// records what each read established under the generation taken before it.
func (c *PolicyCache) readDue(ctx context.Context, s release.Store, pub ed25519.PublicKey, due map[[2]string]uint64, now time.Time) {
	if len(due) == 0 {
		return
	}
	ids := make([]string, 0, len(due))
	for a := range due {
		ids = append(ids, a[0]+"/"+a[1])
	}
	var mu sync.Mutex
	forEach(ids, func(id string) {
		sqid, app, _ := strings.Cut(id, "/")
		p, etag, err := apppolicy.Get(ctx, s, pub, sqid, app, now)
		r := classifyPolicyGet(p, err)
		if r.state == policyTransient || r.state == policyRefused {
			etag = "" // read again at the next backstop whatever is listed
		}
		a := [2]string{sqid, app}
		mu.Lock()
		c.entries[a] = &policyEntry{etag: etag, read: r, gen: due[a]}
		mu.Unlock()
	})
}
