// CLI identity, HTTP half: the endpoints `carlos auth login` speaks to, and
// the two pages a human uses — approve a terminal, and see (or kill) every
// terminal that speaks as them.
//
// WHY THE CONSOLE AND NOT A SECOND KEYMAIL CLIENT. The console is already a
// registered Keymail OAuth client and already the deployment's identity
// authority: it knows who you are, which accounts you belong to, and what
// role you hold in each. Minting a SECOND OAuth client for the CLI would mean
// a second consent screen, a second grant to revoke, a second client_id to
// register per self-hosted deployment — and a CLI that trusts keymail.dev
// directly rather than trusting the console the operator actually runs. So
// the CLI authenticates against the deployment's own console, and the console
// authenticates the human with the Keymail sign-in it already has. One OAuth
// client, one place to revoke, and a self-hoster's CLI trusts their own box.
//
// WHY A TYPED CODE AND NOT A LOCALHOST CALLBACK. The terminal that needs a
// credential is very often an SSH session on a box, a container, or a CI
// shell. A browser-redirect flow assumes the browser can reach a listener on
// the machine running the CLI, which in all three cases it cannot. The typed
// code crosses that gap by hand: it is short enough to retype from a phone,
// and the credential is delivered back over the CLI's own polling channel.
package console

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/svcrole"
)

// Rate limits. Deliberately generous for humans and tight for scripts: the
// numbers only have to make brute force and database-stuffing pointless, not
// police normal use.
const (
	cliRateWindow = time.Minute
	// cliStartBurst bounds unauthenticated login starts per client IP. Each
	// start writes a row, so this is the anti-stuffing limit.
	cliStartBurst = 10
	// cliPollBurst is per device code — a polite CLI polls every 2s, so 60 a
	// minute is twice what the honest client needs and nowhere near a spin.
	// It is NOT a defence on its own: the device code is chosen by the
	// caller, so a flood simply presents a fresh key every time. cliPollIPBurst
	// is the limit that actually bounds a flood.
	cliPollBurst = 60
	// cliPollIPBurst bounds polling per client IP, whatever device codes it
	// claims to hold. Roomy enough for a shared NAT with a dozen developers
	// mid-login at once.
	cliPollIPBurst = 240
	// cliGuessBurst bounds WRONG typed codes, counted against the signed-in
	// address and against the client IP. The user code is ~39 bits with a
	// ten-minute life; at 10 guesses a minute it is not findable in that
	// window by any margin that matters.
	cliGuessBurst = 10
	// cliWriteBurst bounds authenticated mutations per address.
	cliWriteBurst = 30
	// cliPollInterval is the wait the console asks the CLI to keep, seconds.
	cliPollInterval = 2

	// cliShipWindow is the minute window every other CLI limiter uses. It
	// was an HOUR until 2026-08-23, on the premise that "a ship is a
	// deliberate release cut, not a poll" — a premise a fixed-window
	// counter turns into the worst refusal on this surface. Spend the hour
	// budget in five minutes and the token is dead for the remaining
	// fifty-five, with nothing in the answer to say so; the caller that
	// actually does this is an agent iterating ship-test-ship, and what it
	// learns is that shipping stopped working. A minute window bounds the
	// same burst (see cliShipBurst) and bounds the WAIT too: the worst a
	// refused caller can be asked for is one minute, which is a sleep, not
	// an outage.
	cliShipWindow = time.Minute
	// cliShipBurst bounds ship uploads per TOKEN (see handleAPIShip) within
	// that minute. Two, deliberately: a build-and-ship takes longer than
	// half a minute to produce anything worth shipping, so two a minute is
	// past what an honest iterating caller can generate — while a stolen
	// token bursting flat out is held to a TIGHTER instantaneous rate than
	// the old ten-in-an-hour allowed (which permitted ten back to back).
	// The hourly ceiling rises 10 -> 120; the release retention sweep, not
	// this counter, is what bounds what those 120 cost in storage.
	cliShipBurst = 2

	// cliInstanceBurst bounds the instance verbs (apiinstances.go) per
	// TOKEN within the ordinary minute window. Keyed by token hash, not by
	// address, because the caller here is usually not a person at all: an
	// app token holds no identity to charge a person's budget against, and
	// a burst of signups — several instances created in one minute — is the
	// legitimate workload this API exists for. Sharing the address-keyed
	// write budget would couple the two in both directions: a stolen user
	// token's noise would starve the app's own signups, and a busy signup
	// hour would refuse its minter's promotes.
	cliInstanceBurst = 60
	// cliRunsBurst is the follow routes' per-token budget per window: a
	// once-a-second poll, its acks and cancels, with room.
	cliRunsBurst = 600

	// cliCreateWindow is app creation's own budget window — a DAY, the
	// longest here, because claiming an app name is the rarest deliberate
	// act on this surface and the one whose spam is permanent: a claimed
	// name is a row an operator has to clean up, not a pointer the next
	// promote overwrites. The number is a ceiling on a stolen token (ten
	// inert names a day, per address), not a policing of humans — the
	// browser's New app form has no limit and is the escape hatch
	// (2026-08-04-cli-app-create-design.md §3).
	cliCreateWindow = 24 * time.Hour
	// cliCreateBurst bounds app-claim ATTEMPTS per address within that day
	// — attempts, not successes, or refused probes would be free. One caveat
	// the limiter's maxRateKeys note doesn't cover: create's keys are real
	// member addresses accumulating for a whole day, not attacker-minted
	// strings, so a deployment with >8192 members claiming apps in one day
	// would trip the wholesale map drop and reset every budget. Orders of
	// magnitude beyond this fleet; recorded, not defended.
	cliCreateBurst = 10

	// cliTemporaryCreateBurst bounds temporary-app claim ATTEMPTS per
	// principal per day (spec ruling 8, Paul 2026-09-26). Its own budget,
	// not cliCreateBurst's: the scratchpad use is an agent in a loop, and
	// ten a day would refuse it by lunchtime. The live cap (20) bounds
	// storage while apps live; this bounds churn, since a trashed
	// temporary app still holds storage for its 3-day window, so the
	// worst case is about 150 trashed-but-unpurged apps per principal.
	cliTemporaryCreateBurst = 50

	// Service-principal budgets (Task 5, issue #220 consequence 1). A hub is
	// not a person, and each number below is its own judgement calibrated
	// for what a legitimate AUTOMATED caller does — not a derivation from
	// the person numbers above, and not one shared story: read each
	// comment on its own rather than assuming the others generalize it.
	//
	// All three are keyed on the principal NAME (principalKey), not the
	// token hash: rotating a credential must not hand it a fresh budget, or
	// a rotation mid-flood would be the limit doing nothing.

	// svcCreateBurst: 100 repos enabling Pages (or otherwise claiming an
	// app) in one day — ten times cliCreateBurst's per-person ceiling,
	// because one hub credential legitimately claims on behalf of many
	// repos where one person claims only for themselves.
	svcCreateBurst = 100 // per day, the cliCreateWindow
	// svcWriteBurst: a mutation roughly every half second sustained for a
	// full minute — four times cliWriteBurst's per-person ceiling, roomy
	// for a CI fleet's shared credential running many promotes, rollbacks
	// and restarts back to back.
	svcWriteBurst = 120 // per minute, the cliRateWindow
	// svcShipBurst: ten ships a minute sustained — five times
	// cliShipBurst's per-token ceiling, for a busy CI fleet cutting many
	// releases at once rather than one human's occasional deploy. It kept
	// its multiple over the person budget when cliShipWindow went from an
	// hour to a minute; the number moved (60 -> 10) only because the window
	// under it did.
	svcShipBurst = 10 // per minute, the cliShipWindow

	// wildFailBurst bounds FAILED wildcard enables per principal per
	// minute — PEEKED before the DNS round trip and CONSUMED only after it
	// fails (rateLimiter.tripped / .allow, C33 review), so a caller whose
	// CNAME is correct never accumulates a failure and never meets it,
	// while a retrying caller stops costing the console a live outbound
	// DNS lookup once it has tripped. The successful path is exempt
	// entirely (spec §4a): with wildcard DNS a Pages hub makes no per-repo
	// hostname call at all, and an enable is genuinely once-per-domain.
	// Roomy enough for a resolver blip, closed enough that an exempt door
	// is not a way to make the console do unbounded outbound DNS.
	wildFailBurst = 20

	// domainsCeilingBurst is NOT a workload budget — attach/detach are
	// exempt from the write/instance budgets by design (spec §4a: a
	// wildcard hub makes near-zero per-repo calls, so there is no
	// legitimate workload to bound). It is a CONVERGENCE-RATE governor
	// instead: every EFFECTIVE attach or detach audits and bumps
	// control/serial, and boxes poll that serial at 2s and run a full pass
	// on every move, so an unlimited exempt door would let one
	// authenticated credential drive fleet-wide convergence at request
	// rate — an alternating attach/detach loop on one host, for instance.
	// 180/min is deliberately clear of svcWriteBurst (120) rather than
	// merely above it: the two used to sit at the same number, which meant
	// no test volume could land strictly between them, so a regression that
	// put the write budget back onto this door (re-adding allowWrite to
	// domainsGate) would refuse at the SAME threshold this ceiling does —
	// nothing would fail. A real gap between the two numbers is what makes
	// TestWildcardEnableIsNotRateLimited able to pick a volume that proves
	// the write-budget exemption specifically, not just "some limiter or
	// other let this through."
	domainsCeilingBurst = 180 // per minute, the cliRateWindow, keyed on the principal
)

// rateLimiter is a fixed-window counter, keyed by whatever the caller thinks
// identifies a client. In-memory and per-process on purpose: the console is
// one process on one box, and reaching for a shared store here would add a
// dependency to buy nothing.
type rateLimiter struct {
	mu        sync.Mutex
	max       int
	window    time.Duration
	lastSweep time.Time
	hits      map[string]*rateWindow
}

type rateWindow struct {
	start time.Time
	n     int
}

// maxRateKeys hard-bounds a limiter's map. Some limiters are keyed on
// caller-chosen values (a device code), so "one entry per distinct key" is a
// memory budget an attacker writes — this is where that stops.
const maxRateKeys = 8192

func newRateLimiter(max int, window time.Duration) *rateLimiter {
	return &rateLimiter{max: max, window: window, hits: map[string]*rateWindow{}}
}

// allow records one hit and reports whether it is within the window's budget.
//
// The sweep runs at most once per window, NEVER per request: an O(n) walk on
// every call — while holding this mutex, in front of a database limited to one
// writer that every console page also queues behind — turns a flood on one
// endpoint into a stall on the whole console. Over the hard bound the map is
// dropped wholesale rather than walked, because under a flood of made-up keys
// there is nothing to distinguish worth keeping, and forgetting counters is a
// far smaller failure than freezing the site.
func (l *rateLimiter) allow(key string, now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if now.Sub(l.lastSweep) >= l.window {
		for k, w := range l.hits {
			if now.Sub(w.start) > l.window {
				delete(l.hits, k)
			}
		}
		l.lastSweep = now
	}
	if len(l.hits) > maxRateKeys {
		l.hits = make(map[string]*rateWindow, 64)
		l.lastSweep = now
	}
	w := l.hits[key]
	if w == nil || now.Sub(w.start) > l.window {
		l.hits[key] = &rateWindow{start: now, n: 1}
		return true
	}
	w.n++
	return w.n <= l.max
}

// tripped is allow's READ-ONLY half: it reports whether key is ALREADY over
// budget, in the current window, without recording a hit. It exists for a
// caller that wants to skip an expensive operation ENTIRELY once the budget
// is spent, rather than pay for the operation and only then be refused
// (Task 5 review, C33) — a live outbound DNS round trip is the case that
// motivated it, but the shape is general.
//
// Same sweep, same reason as allow: an expired window must read as fresh
// here too, or a peek and the allow that follows it a moment later could
// disagree about whether the caller is still bounded. It does NOT create an
// entry for a key it has never seen and does NOT run allow's over-the-hard-
// bound wholesale drop — a peek must never be the thing that evicts every
// OTHER key's count, which a bare read has no business doing.
func (l *rateLimiter) tripped(key string, now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if now.Sub(l.lastSweep) >= l.window {
		for k, w := range l.hits {
			if now.Sub(w.start) > l.window {
				delete(l.hits, k)
			}
		}
		l.lastSweep = now
	}
	w := l.hits[key]
	if w == nil || now.Sub(w.start) > l.window {
		return false
	}
	return w.n >= l.max
}

// resetIn reports how much of key's CURRENT window is left, so a refusal can
// say WHEN instead of "wait a while". It is meaningful only immediately
// after allow returned false for the same key: a key with no window, or one
// whose window has already run out, has nothing to wait for and answers 0.
//
// Read-only like tripped, and — unlike both allow and tripped — it does NOT
// sweep. The caller it exists for has just been through allow, which swept a
// moment ago; a second walk of the map under the same mutex, on the path
// that is by definition being hit hardest, is the stall allow's own comment
// is at pains to avoid.
//
// Rounded UP to a whole second, and never below one: Retry-After's unit is
// seconds, and a truthful "0" or "0.4" is an invitation to retry straight
// back into the same refusal.
func (l *rateLimiter) resetIn(key string, now time.Time) time.Duration {
	l.mu.Lock()
	defer l.mu.Unlock()
	w := l.hits[key]
	if w == nil {
		return 0
	}
	left := w.start.Add(l.window).Sub(now)
	if left <= 0 {
		return 0
	}
	secs := left / time.Second
	if left%time.Second != 0 {
		secs++
	}
	return secs * time.Second
}

// retryAfter stamps the one part of a 429 a caller can act on without
// reading prose. The message beside it says the same thing in words for a
// human; this is for the script, the CI step and the agent, all of which
// otherwise have to choose between retrying immediately (into the same
// refusal) and giving up. Called BEFORE jsonError, which writes the status
// line and so closes the header map.
//
// A zero or negative wait is stamped as one second rather than omitted: the
// caller reaching this has been refused, and "retry whenever" is the answer
// that produced the spin.
func retryAfter(w http.ResponseWriter, d time.Duration) {
	if d < time.Second {
		d = time.Second
	}
	w.Header().Set("Retry-After", fmt.Sprintf("%d", d/time.Second))
}

// cliLimits is the set of limiters the CLI endpoints share, hung off the
// Server so a test gets a fresh set per fixture.
type cliLimits struct {
	managedEnrolIP, managedEnrolGlobal                                                        *rateLimiter
	start, poll, pollIP, guessAddr, guessIP, lookAddr, lookIP, write, ship, instances, create *rateLimiter
	// db is the `carlos db` door's own budget, keyed by token (cliDBBurst,
	// apidb.go): a restore is dozens of reads, a different shape from the
	// instance verbs.
	db *rateLimiter
	// runs is the follow routes' budget (run spec §5.6): the CLI polls once
	// a second, which the 60-a-minute instance window would refuse. The
	// create door spends instances, as spec refusal 3 says.
	runs *rateLimiter
	// svcCreate, svcWrite and svcShip are the SERVICE side of create/write/
	// ship — separate counters, separate keys (principalKey's NAME, not the
	// person's ADDRESS or the ship-person's token hash), so a credential's
	// budget is never the operator's to spend (issue #220 consequence 1).
	// allowCreate/allowWrite/allowShip (svcprincipal.go) pick between the
	// person and the service limiter so no call site has to.
	svcCreate, svcWrite, svcShip *rateLimiter
	// tempCreate is /new-temporary's own budget (cliTemporaryCreateBurst),
	// one limiter for both principal kinds, keyed like create by
	// principalKey, separate from create and svcCreate so neither kind of
	// create spends the other's day.
	tempCreate *rateLimiter
	// wildFail bounds only FAILED wildcard-enable attempts — see
	// wildFailBurst. The domains doors are otherwise exempt from write/
	// instances entirely (spec §4a).
	wildFail *rateLimiter
	// domainsCeiling is the convergence-rate governor attach/detach keep
	// even though they are exempt from write/instances — see
	// domainsCeilingBurst. One limiter, one key shape (principalKey),
	// regardless of person or service: the exemption never depended on
	// which kind of caller it was, so neither does this ceiling.
	domainsCeiling *rateLimiter
	// checkNow is the domain page's Check now button: its per-domain and
	// console-wide limits, and the results waiting for their page
	// (domaincheck.go).
	checkNow *domainCheckNow
}

func newCLILimits() *cliLimits {
	return &cliLimits{
		managedEnrolIP:     newRateLimiter(60, time.Minute),
		managedEnrolGlobal: newRateLimiter(600, time.Minute),
		start:              newRateLimiter(cliStartBurst, cliRateWindow),
		poll:               newRateLimiter(cliPollBurst, cliRateWindow),
		pollIP:             newRateLimiter(cliPollIPBurst, cliRateWindow),
		// Wrong codes are counted against the signed-in ADDRESS and the client
		// IP, never the session token: a session is re-minted by signing in
		// again, so a token-keyed counter is one the attacker resets at will.
		// guessAddr/guessIP are the DECISION budget (the POST that resolves a
		// typed code); lookAddr/lookIP are the GET lookup budget.
		guessAddr: newRateLimiter(cliGuessBurst, cliRateWindow),
		guessIP:   newRateLimiter(cliGuessBurst, cliRateWindow),
		lookAddr:  newRateLimiter(cliGuessBurst, cliRateWindow),
		lookIP:    newRateLimiter(cliGuessBurst, cliRateWindow),
		write:     newRateLimiter(cliWriteBurst, cliRateWindow),
		// Ship gets its own budget, on its own window, keyed by token rather
		// than address (see handleAPIShip) — an upload is a different shape
		// of cost (bandwidth, storage) from the JSON mutations write covers.
		ship: newRateLimiter(cliShipBurst, cliShipWindow),
		// The instance verbs' own budget, keyed by TOKEN (see
		// cliInstanceBurst and apiinstances.go): the app token that does
		// most of this work is not a person, so the address-keyed write
		// budget is the wrong principal for it in both directions.
		instances: newRateLimiter(cliInstanceBurst, cliRateWindow),
		db:        newRateLimiter(cliDBBurst, cliRateWindow),
		runs:      newRateLimiter(cliRunsBurst, cliRateWindow),
		// Create gets its own budget on its own (day-long) window, keyed by
		// address — the stolen-token ceiling handleAPICreateApp explains.
		create: newRateLimiter(cliCreateBurst, cliCreateWindow),
		// Temporary creates get their own budget on create's window (spec
		// ruling 8) — see cliTemporaryCreateBurst.
		tempCreate: newRateLimiter(cliTemporaryCreateBurst, cliCreateWindow),

		svcCreate: newRateLimiter(svcCreateBurst, cliCreateWindow),
		svcWrite:  newRateLimiter(svcWriteBurst, cliRateWindow),
		svcShip:   newRateLimiter(svcShipBurst, cliShipWindow),
		wildFail:  newRateLimiter(wildFailBurst, cliRateWindow),

		domainsCeiling: newRateLimiter(domainsCeilingBurst, cliRateWindow),
		checkNow:       newDomainCheckNow(),
	}
}

// cliRouteKey is the context key cliRoute stashes the resolved principal
// under. Unexported, and of an unexported type, so nothing outside this
// package can forge one onto a request.
type cliRouteKey struct{}

// principalFrom reads the principal cliRoute resolved. ok is false only for a
// request that did not come through cliRoute — which, for anything under
// /api/cli/, TestEveryCLIDoorNamesItsRoles says cannot happen.
func principalFrom(ctx context.Context) (Principal, bool) {
	p, ok := ctx.Value(cliRouteKey{}).(Principal)
	return p, ok
}

// cliRoute registers one CLI API door and is the ONLY way to register one.
// It resolves the bearer once, applies the role gate, and passes the
// principal down on the request context so the handler's own resolver does
// not repeat the lookup.
//
// THE ROLE GATE RUNS BEFORE THE HANDLER, AND THEREFORE BEFORE THE SCOPE
// CHECK — spec §3b. A role refusal reads neither the account segment nor the
// database: it is a constant function of the door and the caller's own role,
// identical whether the named account exists, belongs to someone else, or
// belongs to the caller. There is nothing in it to leak. Checking scope first
// would instead make the pair of answers a membership oracle — 404 for an
// account you do not hold, 403 for one you do. Role-first is also the only
// order that can be enforced structurally, out here, rather than asked of
// every handler.
//
// A PERSON never meets the gate. Their authority is their membership set,
// evaluated per request by the handler, and no role name resolves to it.
//
// allow is never optional and the zero Set permits nothing — not even admin —
// so a door added without naming its roles is unreachable by every service
// principal rather than open to all of them.
func (s *Server) cliRoute(d routeDecl, h http.HandlerFunc) {
	pattern, allow := d.Pattern, d.Allow
	if allow.Permits(svcrole.Team) {
		// A team credential is admitted only by cliScopedRoute, which runs
		// the scope check before the handler (teamdoors.go). A plain
		// registration that admitted it would hand it an app-wide verb.
		panic("console: cliRoute " + pattern + " admits the team role; a team door is registered through cliScopedRoute")
	}
	if s.cliRoles == nil {
		s.cliRoles = map[string]svcrole.Set{}
	}
	s.cliRoles[pattern] = allow
	gate := s.cliGate(allow, h)
	if pattern == "GET /api/cli/apps/{account}/{app}/source" {
		gate = s.sourceAdmission(gate, true)
	}
	s.registerRoute(d, gate)
}

// cliRouteJournaled is cliRoute whose role gate, when it refuses a service
// credential, also calls refused with the request, the principal and the
// status, before the same refusal (d.Refused, a method expression called
// with the server): the interactive session door's journal
// line for a caller the gate stops before the door (rootfs apps Plan 6,
// branch review R1 P2).
func (s *Server) cliRouteJournaled(d routeDecl, h http.HandlerFunc) {
	pattern, allow := d.Pattern, d.Allow
	var refused func(*http.Request, Principal, int)
	if d.Refused != nil {
		refused = func(r *http.Request, p Principal, status int) { d.Refused(s, r, p, status) }
	}
	if allow.Permits(svcrole.Team) {
		panic("console: cliRouteJournaled " + pattern + " admits the team role; a team door is registered through cliScopedRoute")
	}
	if s.cliRoles == nil {
		s.cliRoles = map[string]svcrole.Set{}
	}
	s.cliRoles[pattern] = allow
	s.registerRoute(d, s.cliGateRefused(allow, h, refused))
}

// cliGate is the handler cliRoute and cliScopedRoute register: the bearer
// resolved once, the role gate, and the principal handed down on the
// request context.
func (s *Server) cliGate(allow svcrole.Set, h http.HandlerFunc) http.HandlerFunc {
	return s.cliGateRefused(allow, h, nil)
}

// cliGateRefused is cliGate with refused, when not nil, told of each
// service credential the role gate refuses.
func (s *Server) cliGateRefused(allow svcrole.Set, h http.HandlerFunc, refused func(*http.Request, Principal, int)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if s.cliBodyWrap != nil && r.Body != nil {
			r.Body = s.cliBodyWrap(r)
		}
		now := time.Now()
		p, ok := s.store.CLIPrincipalContext(r.Context(), bearer(r), now)
		if !ok {
			// The same 401, with the same body, cliUser has always given:
			// an expired token, a revoked one and a fabricated one are not
			// distinguishable from outside.
			s.cliNotSignedIn(w)
			return
		}
		// A closed switch: a kind added later fails shut. A link
		// credential is no credential at any door this gate guards, and
		// gets the same 401 as no bearer at all; only the link doors
		// (their own gate) admit it.
		switch p.Kind {
		case PrincipalUser:
			s.noteSeen(r.Context(), p.Address, now)
		case PrincipalService:
		default:
			s.cliNotSignedIn(w)
			return
		}
		if p.Kind == PrincipalService && !allow.Permits(p.Role) {
			if demoOperatorPath(r.URL.Path) || strings.HasPrefix(r.URL.Path, operatorDoorPrefix) {
				http.NotFound(w, r)
				return
			}
			if refused != nil {
				refused(r, p, http.StatusForbidden)
			}
			if allow.Empty() {
				// A closed door has no role that would work, so naming the
				// caller's role and an empty list ("needs one of []") would
				// read as a bug and send whoever hit it looking for the role
				// that opens it. There is none: this is the escalation cut.
				// Constant for every role and every account segment, which
				// keeps it as leak-free as the refusal below.
				jsonError(w, http.StatusForbidden,
					"this door is closed to service credentials — no role reaches it; it needs a person")
				return
			}
			jsonError(w, http.StatusForbidden, fmt.Sprintf(
				"this credential holds role %q; this door needs one of %v", p.Role, allow.Roles()))
			return
		}
		h(w, r.WithContext(context.WithValue(r.Context(), cliRouteKey{}, p)))
	}
}

// clientIP is who the rate limiter counts against.
//
// X-Forwarded-For is only consulted when the PEER is one we put there: the
// edge on this box (loopback — the console listens on 127.0.0.1) or a
// configured edge address. From anyone else the header is just a string the
// client typed, and honouring it would let one caller present a fresh "IP"
// per request and walk straight past every per-IP limit below.
//
// Loopback is not the edge alone, though: any process on this box can
// connect to it. A loopback peer's chain is therefore believed only with the
// edge's signature beside it (forwardedByEdge, edgeproof.go); without one the
// request counts against the peer address like any other.
//
// When the peer is trusted, the LAST element is the one to take: the edge
// appends its own view of the peer with SetXForwarded, so everything before
// it may have been supplied by the client.
func (s *Server) clientIP(r *http.Request) string {
	return s.clientIPWithProof(r, s.forwardedByEdge)
}

// clientIPWithProof shares proxy selection while letting reports require a proof
// even before login has closed its unsigned-forwarding rollout window.
func (s *Server) clientIPWithProof(r *http.Request, verify func(*http.Request, string) bool) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	if !s.trustsProxy(host) {
		return host
	}
	// Every line, joined: that is the chain the edge signed, and a second
	// line is how a client would try to slip its own element in.
	xff := strings.Join(r.Header.Values("X-Forwarded-For"), ", ")
	if xff == "" {
		return host
	}
	if isLoopbackPeer(host) && !verify(r, xff) {
		return host
	}
	parts := strings.Split(xff, ",")
	if ip := strings.TrimSpace(parts[len(parts)-1]); ip != "" {
		return ip
	}
	return host
}

// trustsProxy reports whether a peer is allowed to speak for somebody else.
func (s *Server) trustsProxy(host string) bool {
	ip := net.ParseIP(host)
	if ip == nil {
		return false
	}
	if ip.IsLoopback() {
		return true // the edge, on this box, which is the only deployment shape
	}
	for _, e := range s.cfg.EdgeIPs {
		if other := net.ParseIP(strings.TrimSpace(e)); other != nil && other.Equal(ip) {
			return true
		}
	}
	return false
}

// ---- JSON plumbing ----------------------------------------------------------

func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(body); err != nil {
		log.Printf("console: write json: %v", err)
	}
}

func jsonError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

// jsonErrorCode is jsonError with a stable machine-readable code beside the
// sentence. The run handlers' own refusals use it (runRefusalCodes); a
// shared gate never does, so its body stays the same at every door.
func jsonErrorCode(w http.ResponseWriter, status int, code, msg string) {
	writeJSON(w, status, map[string]string{"error": msg, "code": code})
}

// readJSON decodes a CLI request body, insisting on a JSON content type.
//
// That insistence IS the CSRF defence for the unauthenticated endpoints: a
// cross-site HTML form can only send urlencoded, multipart or plain text, so
// a body this accepts cannot have been sent by a page the user merely
// visited. Anything that can set application/json cross-origin has to pass a
// CORS preflight first, and this console answers none.
func readJSON(w http.ResponseWriter, r *http.Request, out any) bool {
	// A login request — and every other door but the config PUT — is a
	// handful of short strings; anything larger is not one of ours.
	return readJSONLimit(w, r, out, 8<<10)
}

// readJSONLimit is readJSON with the caller's own byte cap — the seam the
// config PUT door uses (apiconfig.go), because a request carrying sealed
// secret envelopes is legitimately larger than "a handful of short strings":
// an envelope is ~4/3 the size of the plaintext it seals, and one long
// base64 credential can pass 8KiB on its own. A body over the cap answers
// its own 413 rather than hiding inside "malformed JSON body" — the caller's
// fix (split the request, shorten the value) is nothing like a JSON fix.
func readJSONLimit(w http.ResponseWriter, r *http.Request, out any, limit int64) bool {
	return decodeJSONBody(w, r, out, limit, false)
}

// readJSONStrictLimit is readJSONLimit that also refuses a field the struct
// does not declare, with a 400 that NAMES it.
//
// It is for the doors where an unrecognised key would otherwise be dropped and
// the request acted on as if it had not been sent — which, at a door whose job
// is to NARROW something, silently widens it. The narrowed restart door
// (apirestartscope.go) is the case it was written for: a client that renames
// `host` to `hosts` would, without this, POST a body with no selector in it
// and be answered by a restart of every route the app owns. A door that exists
// because another door widens must not itself widen on a typo.
//
// The unknown-field check is a prefix match on encoding/json's own message
// because the package gives no typed error for it; the message is stable and
// already names the field, which is the whole thing the caller needs.
func readJSONStrictLimit(w http.ResponseWriter, r *http.Request, out any, limit int64) bool {
	return decodeJSONBody(w, r, out, limit, true)
}

// decodeJSONBody is the shared body of the two above: content type, byte cap,
// decode, and one refusal per failure shape.
func decodeJSONBody(w http.ResponseWriter, r *http.Request, out any, limit int64, strict bool) bool {
	if !jsonContentType(w, r) {
		return false
	}
	r.Body = http.MaxBytesReader(w, r.Body, limit)
	dec := json.NewDecoder(r.Body)
	if strict {
		dec.DisallowUnknownFields()
	}
	if err := dec.Decode(out); err != nil {
		refuseJSONBody(w, err, strict)
		return false
	}
	return true
}

// readJSONStrictOne is readJSONStrictLimit for a door that acts on a
// location (the store doors): the body must also be one JSON value and
// nothing after it, and a field a door reads with its presence kept
// (storeField, storeAck) refuses a second occurrence. A body that could be
// read two ways is refused, not read one of them.
func readJSONStrictOne(w http.ResponseWriter, r *http.Request, out any, limit int64) bool {
	if !jsonContentType(w, r) {
		return false
	}
	r.Body = http.MaxBytesReader(w, r.Body, limit)
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(out); err != nil {
		refuseJSONBody(w, err, true)
		return false
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		if err == nil {
			err = errTrailingJSON
		}
		refuseJSONBody(w, err, true)
		return false
	}
	return true
}

// errDuplicateField is a field given twice in one body, and errTrailingJSON
// a body with more after its JSON value (readJSONStrictOne).
var (
	errDuplicateField = errors.New("console: a field appears more than once in the body")
	errTrailingJSON   = errors.New("console: more follows the body's JSON value")
)

// jsonContentType is decodeJSONBody's content-type check: false means the
// 415 is written.
func jsonContentType(w http.ResponseWriter, r *http.Request) bool {
	ct, _, _ := strings.Cut(r.Header.Get("Content-Type"), ";")
	if strings.TrimSpace(strings.ToLower(ct)) != "application/json" {
		jsonError(w, http.StatusUnsupportedMediaType, "send a JSON body with Content-Type: application/json")
		return false
	}
	return true
}

// refuseJSONBody answers err, a failed read or decode of a JSON body, in
// decodeJSONBody's words: 413 past the byte cap, the named unknown field
// for a strict door, and otherwise a malformed body.
func refuseJSONBody(w http.ResponseWriter, err error, strict bool) {
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		jsonError(w, http.StatusRequestEntityTooLarge, "request body too large")
		return
	}
	if errors.Is(err, errDuplicateField) {
		jsonError(w, http.StatusBadRequest, "a field appears more than once in the body. send each field once")
		return
	}
	if strict && strings.HasPrefix(err.Error(), "json: unknown field ") {
		jsonError(w, http.StatusBadRequest, err.Error()+
			" — this door refuses a body it does not fully understand rather than acting on the part it does")
		return
	}
	jsonError(w, http.StatusBadRequest, "malformed JSON body")
}

// bearer pulls the token out of the Authorization header.
func bearer(r *http.Request) string {
	h := r.Header.Get("Authorization")
	if len(h) < 7 || !strings.EqualFold(h[:7], "bearer ") {
		return ""
	}
	return strings.TrimSpace(h[7:])
}

// cliNotSignedIn is the ONE 401 the CLI surface gives, written once so the
// two authenticators cannot drift. cliUser answers it for a person's door and
// cliRoute for an API door, and the bodies must be byte-identical: a
// differently-phrased 401 over here would make "this bearer is a service
// credential at a person's door" distinguishable from "this bearer does not
// exist", which is the whole property the person-only doors hold.
// Pinned by TestCLIRouteUnauthorizedMatchesCLIUser.
func (s *Server) cliNotSignedIn(w http.ResponseWriter) {
	jsonError(w, http.StatusUnauthorized, "not signed in — run: carlos auth login --console "+s.cfg.Origin)
}

// cliUser authenticates a CLI request AS A PERSON. Every failure is the same
// 401 with the same body: an expired token, a revoked one, a fabricated one
// and a service credential are not distinguishable from outside.
func (s *Server) cliUser(w http.ResponseWriter, r *http.Request) (string, bool) {
	now := time.Now()
	addr, ok := s.store.CLITokenAddressContext(r.Context(), bearer(r), now)
	if !ok {
		s.cliNotSignedIn(w)
		return "", false
	}
	s.noteSeen(r.Context(), addr, now)
	return addr, true
}

// ---- the flow ---------------------------------------------------------------

// cleanLabel bounds and de-fangs what a terminal calls itself.
//
// PRINTABLE ASCII ONLY, which is stricter than it looks like it needs to be.
// This is the one field on the approval page a human is asked to recognise —
// "is that my terminal?" — and it is chosen by whoever is asking for the
// credential. Allowing the full printable Unicode range would allow
// right-to-left overrides and zero-width joiners, which exist precisely to
// make a string render as something other than what it is. A label is
// user@host; nobody needs U+202E in one.
func cleanLabel(in string) string {
	var b strings.Builder
	for _, r := range in {
		if r < 0x20 || r > 0x7e {
			continue
		}
		b.WriteRune(r)
		if b.Len() >= 64 {
			break
		}
	}
	return strings.TrimSpace(b.String())
}

// handleCLIStart opens a login attempt. Unauthenticated by necessity — the
// terminal has no credential yet — which is why it is rate-limited per IP,
// mints nothing but a ten-minute row, and grants nothing until a signed-in
// human approves it.
//
// {"purpose":"link","name":"<home name>"} opens a LINK request instead: a
// home deployment asking for a link credential (linked deployments spec
// §5.1). Its answer echoes "purpose":"link", because a console that predates
// links ignores the field and would start a person's login; the home side
// refuses to go on without the echo. Any other purpose is a 400, and a
// request without one is exactly the person's login it always was.
func (s *Server) handleCLIStart(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Label string `json:"label"`
		// Raw, so presence is told from absence: "purpose": null is a
		// purpose that is not "link" (400), never a person's login.
		Purpose json.RawMessage `json:"purpose"`
		Name    string          `json:"name"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	link := req.Purpose != nil
	var linkName string
	if link {
		var purpose string
		// null unmarshals to "", which is not "link".
		if err := json.Unmarshal(req.Purpose, &purpose); err != nil || purpose != cliPurposeLink {
			jsonError(w, http.StatusBadRequest, copyLinkStartBadPurpose)
			return
		}
		// The name is shown on the approval page as the deployment's own
		// claim, so it gets the label's printable-ASCII cleaning.
		if linkName = cleanLabel(req.Name); linkName == "" {
			jsonError(w, http.StatusBadRequest, copyLinkStartNoName)
			return
		}
		// A link's answer carries the tunnel address the home dials; a
		// console with no hub has none to give, so it takes no links.
		if s.cfg.TunnelHost == "" {
			jsonError(w, http.StatusBadRequest, copyLinkStartNoTunnel)
			return
		}
	}
	ip := s.clientIP(r)
	if !s.cli.start.allow(ip, time.Now()) {
		jsonError(w, http.StatusTooManyRequests, "too many login attempts from here — wait a minute and try again")
		return
	}
	var userCode, deviceCode string
	var err error
	if link {
		userCode, deviceCode, err = s.store.NewLinkAuth(linkName, cleanLabel(req.Label), ip, time.Now())
	} else {
		userCode, deviceCode, err = s.store.NewCLIAuth(cleanLabel(req.Label), ip, time.Now())
	}
	if err != nil {
		log.Printf("console: cli auth start: %v", err)
		jsonError(w, http.StatusInternalServerError, "could not start the login — try again")
		return
	}
	out := map[string]any{
		"user_code":                 userCode,
		"device_code":               deviceCode,
		"verification_uri":          s.cfg.Origin + "/auth/cli",
		"verification_uri_complete": s.cfg.Origin + "/auth/cli?code=" + url.QueryEscape(userCode),
		"interval":                  cliPollInterval,
		"expires_in":                int(CLIAuthTTL.Seconds()),
	}
	if link {
		out["purpose"] = cliPurposeLink
	}
	writeJSON(w, http.StatusOK, out)
}

// handleCLIPoll is the CLI's waiting room. Every answer is 200 with a status
// word — the CLI is a program, and a status it can switch on beats an HTTP
// code it has to interpret.
func (s *Server) handleCLIPoll(w http.ResponseWriter, r *http.Request) {
	var req struct {
		DeviceCode string `json:"device_code"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	// Both keys, and the IP one first. The device code is chosen by the
	// caller, so a per-code limit alone is no limit at all — every made-up
	// code is a fresh budget, and a fresh map entry. The per-code limit still
	// earns its place: it stops one honest-but-broken client spinning, without
	// two developers behind one NAT throttling each other.
	now := time.Now()
	if !s.cli.pollIP.allow(s.clientIP(r), now) || !s.cli.poll.allow(hashToken(req.DeviceCode), now) {
		jsonError(w, http.StatusTooManyRequests, "polling too fast")
		return
	}
	res, err := s.store.pollCLIAuth(req.DeviceCode, time.Now())
	if err != nil {
		log.Printf("console: cli auth poll: %v", err)
		jsonError(w, http.StatusInternalServerError, "could not check the login — try again")
		return
	}
	out := map[string]any{"status": res.Status, "interval": cliPollInterval}
	switch {
	case res.Status != CLIAuthApproved:
	case res.Purpose == cliPurposeLink:
		// The credential and its links row are committed and the request
		// is burnt, so the token goes out now, never behind the registry.
		// The channel is derived from that row: the first sync runs in the
		// background, and linkSyncLoop (and the link doors' own sync)
		// write it from the same row if that one fails or hangs.
		s.firstLinkSync(res.LinkID)
		out["token"] = res.Token
		out["purpose"] = cliPurposeLink
		out["link_id"] = res.LinkID
		out["account"] = res.AccountSqid
		out["tunnel_url"] = "https://" + s.cfg.TunnelHost + "/register"
		out["apps_domain"] = s.cfg.AppsDomain
		out["console"] = s.cfg.Origin
	default:
		out["token"] = res.Token
		out["address"] = res.Address
		out["expires_at"] = time.Now().Add(CLITokenTTL).UTC().Format(time.RFC3339)
		out["console"] = s.cfg.Origin
		go s.notifyCLIIssued(res.Address, res.Token)
	}
	writeJSON(w, http.StatusOK, out)
}

// notifyCLIIssued tells the human that a terminal now holds their identity —
// naming it, where it dialled from, and how to kill it. Someone who signed in
// with Keymail hears in their own Keymail inbox, through their grant; someone
// who signed in by email (no grant) hears through deliver: Keymail first if
// the address turns out to have a mailbox there, else the console's own email.
//
// This is the control that makes a phished approval DETECTABLE. Every other
// defence in this flow is preventive and therefore fallible; a message that
// arrives whether or not the approval was a good idea is what turns "somebody
// has been me for two months" into "I revoked that within the hour". Same
// channels as invites.
//
// Off the request goroutine on purpose: a slow Keymail must never stall the
// poll the CLI is waiting on. Issuance has already happened and the request row
// is burnt, so a CLI that gave up would otherwise leave a token nobody
// collected. Best-effort throughout: a notice that cannot be delivered is
// logged, never a reason to fail a login.
func (s *Server) notifyCLIIssued(address, rawToken string) {
	defer func() {
		if s.cliNotified != nil {
			s.cliNotified <- struct{}{}
		}
	}()
	grant, err := s.store.GrantToken(address)
	if err != nil {
		return
	}
	label, from := "", ""
	if toks, err := s.store.CLITokens(address); err == nil {
		for _, t := range toks {
			if t.ID == hashToken(rawToken) {
				label, from = t.Label, t.RemoteAddr
			}
		}
	}
	if label == "" {
		label = "(unnamed terminal)"
	}
	if from == "" {
		from = "an address the console could not determine"
	}
	subject := "A command line signed in as you on the CARLOS platform"
	body := "A terminal was just approved to act as " + address + " on the CARLOS platform.\n\n" +
		"  terminal: " + label + "\n" +
		"  from:     " + from + "\n" +
		"  when:     " + time.Now().UTC().Format("2006-01-02 15:04 UTC") + "\n\n" +
		"It can do anything you can do from the command line, for the next " +
		fmt.Sprint(int(CLITokenTTL/(24*time.Hour))) + " days.\n\n" +
		"If that was you running `carlos auth login`, nothing to do.\n\n" +
		"If it was NOT you — if you clicked a link somebody sent you — revoke it now:\n\n" +
		s.cfg.Origin + "/settings\n"
	if grant == "" {
		// Signed in by email: no grant to send with. Keymail first if the
		// address turns out to have a mailbox, then the console's own email.
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		if _, err := s.deliver(ctx, address, subject, body, 12*time.Second); err != nil {
			log.Printf("console: could not notify %s of a CLI token issue: %v", address, err)
		}
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if _, err := s.km.SendApp(ctx, grant, address, subject, body); err != nil {
		log.Printf("console: could not notify %s of a CLI token issue: %v", address, err)
	}
}

type methodRow struct {
	Kind, Identity    string
	AddedAt, LastUsed time.Time
}

// cliPage is the approval and tokens pages' data. It embeds page so the
// shared chrome ("top"/"bottom") keeps working unchanged.
type cliPage struct {
	page
	Code    string // the code the human typed, echoed back into the form
	Console string // this deployment's origin — the -console the CLI needs
	Request *CLIAuthRequest
	// Place is where Request dialled from, by GeoIP (cliplace.go), and
	// Started how long ago it began; both only beside a described Request.
	Place   cliPlace
	Started time.Duration
	// Label names the agent or terminal a decision was made about, for the
	// decided page.
	Label   string
	Tokens  []CLIToken
	Methods []methodRow
	Days    int
	// LinkAccounts are the accounts the approver may link a deployment to
	// (linkableAccounts), for a link request's picker. LinkHome and
	// LinkAccount name the link on the approved page.
	LinkAccounts          []Account
	LinkHome, LinkAccount string
	// ServiceAccounts maps a service credential's account id to that
	// account's sqid, so the read-only mirror can say WHERE a row is managed
	// and link there. Built here rather than hung on CLIToken because the
	// sqid is page chrome, not part of the stored row — and a row whose
	// account this console cannot resolve is simply absent from the map,
	// which the template renders as "managed on its own account" rather than
	// as a broken link.
	ServiceAccounts map[int64]string
}

func (p cliPage) MethodsText(id string) string {
	return copyText("methods."+id, "address", p.Address)
}

// CLIText is the approval page's copy by id (signincopy.go).
func (p cliPage) CLIText(id string) string { return copyText(id) }

// Lede names what is asking and the console it is asking to use, by the
// same name the page's header gives it (Brand, filled by chrome).
func (p cliPage) Lede() string {
	label := ""
	if p.Request != nil {
		label = p.Request.Label
	}
	if label == "" {
		label = copyText("cli.unnamed")
	}
	return copyText("cli.lede", "label", label, "console", p.Brand)
}

// LinkCheck is the link request's check question above the code.
func (p cliPage) LinkCheck() string { return copyLinkCheck }

// LinkOption is one account in the link picker.
func (p cliPage) LinkOption(a Account) string {
	return linkCopy(copyLinkPickerOption, "name", a.Name, "sqid", a.Sqid)
}

// Heading is the approval page's title: LD-C01 for a link request.
func (p cliPage) Heading() string {
	if p.Request != nil && p.Request.IsLink() {
		return copyLD01
	}
	return copyText("cli.title")
}

// The link request's lines (linked deployments deck, LD-C02 to LD-C08).
func (p cliPage) LinkLede() string  { return linkCopy(copyLD02, "home", p.linkName()) }
func (p cliPage) LinkNote() string  { return copyLD03 }
func (p cliPage) LinkPick() string  { return copyLD04 }
func (p cliPage) LinkGrant() string { return linkCopy(copyLD05, "home", p.linkName()) }
func (p cliPage) LinkNone() string  { return copyLD06 }
func (p cliPage) LinkNotMe() string { return copyLD08 }

func (p cliPage) linkName() string {
	if p.Request == nil {
		return ""
	}
	return p.Request.LinkName
}

// ApprovedText sends the person back to the agent that asked, or for a
// link, says what the deployment can now do (LD-C09).
func (p cliPage) ApprovedText() string {
	if p.LinkHome != "" {
		return linkCopy(copyLD09, "home", p.LinkHome, "account", p.LinkAccount)
	}
	label := p.Label
	if label == "" {
		label = copyText("cli.unnamed")
	}
	return copyText("cli.approved", "label", label)
}

// StartedText says how long ago the described login began.
func (p cliPage) StartedText() string {
	if p.Started < time.Minute {
		return copyText("cli.started_now")
	}
	return copyText("cli.started", "ago", humanAge(p.Started))
}

func (s *Server) renderCLI(w http.ResponseWriter, status int, name string, p cliPage) {
	s.chrome(&p.page)
	_ = s.writeTemplate(w, status, name, p)
}

// handleCLIApprovePage is where the printed link lands. A signed-out visitor
// gets the front page, asked to sign in, with next set back here (spec 8). A
// code-shaped ?code= rides along in next; the console never carries a
// pending approval through an authentication it has not finished.
//
// SIGNED IN, IT ACTS ON ?code=: it looks the code up and, for a live login,
// describes it and offers Approve. This reverses the old rule that nothing is
// approved by following a link (Paul's ruling R1, agent login by link spec
// §3). An agent can relay a link but cannot make a person type a code, and
// the check that matters, "does your agent show this code?", is one the
// person can still make by eye. GitHub and Google accept the same risk. What
// stands between a phished link and a credential:
//
//   - a session: a signed-out visitor gets the front page and nothing more;
//   - Approve and Deny are POSTs carrying the session's CSRF token, so this
//     GET only ever describes;
//   - Approve needs a fresh step-up (requireFreshAuth); Deny stays ungated;
//   - the page shows the code, the self-reported label with its caveat,
//     where the login dialled from and when, and asks the check question;
//   - issuance tells the person (notifyCLIIssued), "That wasn't me" kills
//     the request, and a request lives only CLIAuthTTL;
//   - a GET lookup budget per signed-in address and per IP, checked BEFORE
//     the lookup and spent only by lookups that find nothing, so past it a
//     valid code gets the same 429 as a wrong one. It is separate from the
//     decision budget the POSTs spend: a top-level navigation carries no
//     CSRF token, so forced GETs must never lock a person out of Approve.
//
// Looking up writes nothing but that budget.
func (s *Server) handleCLIApprovePage(w http.ResponseWriter, r *http.Request) {
	code := NormalizeUserCode(r.URL.Query().Get("code"))
	codeShaped := len(code) == userCodeLen+1
	addr, raw, ok := s.session(r)
	if !ok {
		next := "/auth/cli"
		if codeShaped {
			next += "?code=" + url.QueryEscape(code)
		}
		s.renderHome(w, r, homeForm{Next: next, Banner: copyText("cli.signin_prompt")})
		return
	}
	p := cliPage{page: page{Title: copyText("cli.title"), Address: addr, CSRF: csrfToken(raw)},
		Days: int(CLITokenTTL / (24 * time.Hour))}
	switch {
	case code == "":
		// The bare page: the typed-code box, nothing to look up.
	case !codeShaped:
		// No code has this shape, so there is nothing to look up and nothing
		// to guess: say the link's code is no good.
		p.Error = copyText("cli.link_unknown")
	default:
		now := time.Now()
		ip := s.clientIP(r)
		if !s.cliBudgetOpen(s.cli.lookAddr, s.cli.lookIP, addr, ip, now) {
			s.renderMessage(w, r, http.StatusTooManyRequests, "Too many attempts",
				"Too many bad login codes. Wait a minute, then try again.")
			return
		}
		req, err := s.store.CLIAuthByUserCode(code, now)
		if err != nil {
			s.cliBudgetSpend(s.cli.lookAddr, s.cli.lookIP, addr, ip, now)
			p.Error = copyText("cli.link_unknown")
			break
		}
		s.describeCLI(&p, req, now)
	}
	s.renderCLI(w, http.StatusOK, "cli_approve", p)
}

// describeCLI fills everything the approval page says about a live login,
// for both ways of reaching it (the link's GET and the typed code's POST
// continue), so neither can describe a login less truthfully than the other.
//
// A link request is described with the accounts the approver may link to,
// and the page takes its title.
func (s *Server) describeCLI(p *cliPage, req *CLIAuthRequest, now time.Time) {
	p.Request = req
	p.Place = s.cliPlaceFor(req.RemoteAddr)
	p.Started = now.Sub(req.CreatedAt)
	if req.IsLink() {
		p.Title = copyLD01
		p.LinkAccounts = s.linkableAccounts(p.Address)
	}
}

// linkableAccounts are the accounts address may link a deployment to: those
// where it holds a role that creates apps (linkRoleCreates), the role
// handleAPICreateApp admits. A failed read is no account.
func (s *Server) linkableAccounts(address string) []Account {
	accts, err := s.store.AccountsFor(address)
	if err != nil {
		log.Printf("console: link approval: accounts for %s: %v", address, err)
		return nil
	}
	var out []Account
	for _, a := range accts {
		if linkRoleCreates(a.Role) {
			out = append(out, a)
		}
	}
	return out
}

// linkApprovalAccount resolves the account a link approval names (its sqid)
// among the approver's linkable accounts. Anything else, a forged sqid, an
// account the approver is not in, a role that does not create apps, is not
// found.
func (s *Server) linkApprovalAccount(address, sqid string) (*Account, bool) {
	if sqid == "" {
		return nil, false
	}
	for _, a := range s.linkableAccounts(address) {
		if a.Sqid == sqid {
			return &a, true
		}
	}
	return nil, false
}

// cliBudgetOpen reports whether neither key is over its guess budget. It is
// read-only (rateLimiter.tripped), so asking never spends: callers check it
// BEFORE resolving a code and spend only on a miss with cliBudgetSpend.
// The check-then-spend gap lets a burst of concurrent requests overshoot the
// budget by at most the number in flight, which is acceptable here.
func (s *Server) cliBudgetOpen(addrL, ipL *rateLimiter, addr, ip string, now time.Time) bool {
	return !addrL.tripped(addr, now) && !ipL.tripped(ip, now)
}

// cliBudgetSpend records one miss against both keys.
func (s *Server) cliBudgetSpend(addrL, ipL *rateLimiter, addr, ip string, now time.Time) {
	addrL.allow(addr, now)
	ipL.allow(ip, now)
}

// handleCLIApprove is both steps a human takes, distinguished by action:
//
//	continue  — a typed code is looked up and the terminal asking is DESCRIBED
//	            (label, where it dialled from, when it expires)
//	approve   — the decision, on a code the human has now both typed and seen
//	            described
//	deny      — "that wasn't me", which is final
//
// All three are session-gated and CSRF-checked with the double-submitted
// session token, exactly like every other mutation here: a cross-site POST
// that could approve a terminal would be the whole attack.
func (s *Server) handleCLIApprove(w http.ResponseWriter, r *http.Request) {
	addr, raw, ok := s.session(r)
	if !ok {
		http.Redirect(w, r, "/", http.StatusFound)
		return
	}
	if !csrfFormOK(r, raw) {
		s.renderMessage(w, r, http.StatusForbidden, "Refused", "Cross-site request blocked.")
		return
	}
	code := NormalizeUserCode(r.FormValue("code"))
	action := r.FormValue("action")
	now := time.Now()
	p := cliPage{page: page{Title: copyText("cli.title"), Address: addr, CSRF: csrfToken(raw)},
		Code: code, Days: int(CLITokenTTL / (24 * time.Hour))}

	// Wrong codes are counted wherever a code is resolved, and against both
	// the signed-in address and the client IP. The exposure this bounds is not
	// the obvious one: guessing somebody else's PENDING code and approving it
	// binds THEIR terminal to YOUR address, which is the inverted-payoff half
	// of this flow and the reason the counter has to exist even though ~39
	// bits in ten minutes is not findable.
	//
	// The budget is checked BEFORE any resolution, so a caller past the limit
	// is refused whether or not the code is live and learns nothing.
	ip := s.clientIP(r)
	tooMany := func() {
		s.renderMessage(w, r, http.StatusTooManyRequests, "Too many attempts",
			"Too many bad login codes. Wait a minute, then try again.")
	}

	if !s.cliBudgetOpen(s.cli.guessAddr, s.cli.guessIP, addr, ip, now) {
		tooMany()
		return
	}

	switch action {
	case "approve", "deny":
		// Passkey step-up on APPROVE only (spec §7a, stepup.go). Approving
		// mints a 30-day credential that acts as this identity from a machine
		// that has never been seen — the single largest thing a stolen session
		// cookie could do here, and the reason presence has to be proved rather
		// than inferred. Denying is left ungated on purpose: "that wasn't me"
		// is the panic button, it only ever destroys a pending request, and
		// putting an authenticator prompt in front of it would be friction on
		// exactly the path we want people to take without hesitating.
		if action == "approve" && !s.requireFreshAuth(w, r, addr, raw) {
			return
		}
		// Read the label first so the decided page can name the agent. A
		// failed read changes nothing: the decision below reports the error
		// and spends the budget exactly as before.
		req, lerr := s.store.CLIAuthByUserCode(code, now)
		if lerr == nil {
			p.Label = req.Label
		}
		var err error
		switch {
		case action == "deny":
			err = s.store.DenyCLIAuth(code, now)
		case lerr == nil && req.IsLink():
			// A link is approved FOR an account, which must be one the
			// approver may create apps in. A posted sqid outside that set
			// (forged, or the role lost since the page) is LD-C07, the
			// request untouched. ApproveCLIAuth never approves a link
			// request, so no other branch can either.
			acct, ok := s.linkApprovalAccount(addr, r.FormValue("account"))
			if !ok {
				p.Error = copyLD07
				s.describeCLI(&p, req, now)
				s.renderCLI(w, http.StatusForbidden, "cli_approve", p)
				return
			}
			if err = s.store.ApproveLinkAuth(code, addr, acct.ID, now); err == nil {
				p.LinkHome, p.LinkAccount = req.LinkName, acct.Name
			}
		default:
			// The token carries the gesture this approval's step-up
			// verified, for the one door that asks (demo_sandbox_intent.go).
			err = s.store.ApproveCLIAuthGesture(r.Context(), code, addr, s.store.cliApprovalGesture(r.Context(), raw, addr, now), now)
		}
		if err != nil {
			s.cliBudgetSpend(s.cli.guessAddr, s.cli.guessIP, addr, ip, now)
			p.Error = "That code has expired or was already used. Run carlos auth login again for a fresh one."
			if (lerr == nil && req.IsLink()) || (lerr != nil && s.store.cliAuthPurpose(code) == cliPurposeLink) {
				p.Error = copyLinkApproveExpired
			}
			s.renderCLI(w, http.StatusOK, "cli_approve", p)
			return
		}
		p.Title = "Approved"
		if action == "deny" {
			p.Title = "Denied"
		}
		s.renderCLI(w, http.StatusOK, "cli_decided", p)
	default:
		// "continue": describe the terminal, then let the human decide.
		req, err := s.store.CLIAuthByUserCode(code, now)
		if err != nil {
			s.cliBudgetSpend(s.cli.guessAddr, s.cli.guessIP, addr, ip, now)
			p.Error = "No login is waiting on that code — check what your terminal printed. " +
				"Codes last ten minutes."
			s.renderCLI(w, http.StatusOK, "cli_approve", p)
			return
		}
		s.describeCLI(&p, req, now)
		s.renderCLI(w, http.StatusOK, "cli_approve", p)
	}
}

// serviceAccountSqids resolves the accounts the viewer's SERVICE credentials
// are bound to, for the read-only mirror's "lives on account <sqid> — manage
// there" link.
//
// Service rows only: an app token keeps its own Revoke button on this page
// (it always has had one, and its minter is not necessarily an account
// owner), so it needs no pointer elsewhere. A lookup that fails is left out
// of the map rather than filled with a guess — a link to /a//settings is
// worse than plain words.
func (s *Server) serviceAccountSqids(toks []CLIToken) map[int64]string {
	out := map[int64]string{}
	for _, t := range toks {
		if !t.IsService() || t.AccountID == 0 {
			continue
		}
		if _, done := out[t.AccountID]; done {
			continue
		}
		acct, err := s.store.AccountByID(t.AccountID)
		if err != nil || acct == nil {
			log.Printf("console: settings mirror: account %d: %v", t.AccountID, err)
			continue
		}
		out[t.AccountID] = acct.Sqid
	}
	return out
}

// handleCLITokens lists the signed-in user's own CLI credentials. Per USER,
// not per account: a token is an identity, and it carries whatever accounts
// that identity belongs to — so the person who can kill it is the person it
// speaks as.
//
// SERVICE credentials the viewer minted stay listed here, READ-ONLY. They are
// managed on their account's own pane (svcpage.go), where the owner gate and
// the audit trail live — but absorbing them into that listing must not make
// them vanish from a page people already know, so the row stays and points
// there instead of carrying a button.
func (s *Server) handleCLITokens(w http.ResponseWriter, r *http.Request) {
	addr, raw, ok := s.session(r)
	if !ok {
		http.Redirect(w, r, "/", http.StatusFound)
		return
	}
	toks, err := s.store.CLITokens(addr)
	if err != nil {
		log.Printf("console: cli tokens: %v", err)
		s.renderMessage(w, r, http.StatusInternalServerError, "Error", "Could not read your terminals. Please try again.")
		return
	}
	p := cliPage{page: page{Title: "Your settings", Address: addr, CSRF: csrfToken(raw), MobileParent: &navLink{Label: "Accounts", Href: "/accounts"}},
		Tokens: toks, Console: s.cfg.Origin, Days: int(CLITokenTTL / (24 * time.Hour)),
		ServiceAccounts: s.serviceAccountSqids(toks)}
	methods, err := s.store.SignInMethodsFor(addr)
	if err != nil {
		log.Printf("console: settings sign-in methods: %v", err)
	} else {
		for _, m := range methods {
			var kind string
			switch m.Kind {
			case MethodEmail:
				kind = copyText("methods.kind_email")
			case MethodKeymail:
				kind = copyText("methods.kind_keymail")
			default:
				continue
			}
			p.Methods = append(p.Methods, methodRow{Kind: kind, Identity: m.Subject, AddedAt: m.AddedAt, LastUsed: m.LastUsedAt})
		}
	}
	p.Flash, p.FlashErr = s.takeFlash(w, r)
	s.renderCLI(w, http.StatusOK, "settings", p)
}

// serviceRowOf finds a live SERVICE credential of this address's by listing
// id, for handleCLITokenRevoke's refusal below. It answers three ways —
// found, not-a-service, and COULD NOT TELL — because the third is not the
// second.
//
// ok=false with err!=nil means the read failed, and the caller FAILS CLOSED
// on it. That is the asymmetry of the two mistakes: refusing a person's own
// terminal revoke for as long as a database hiccup lasts is annoying and
// retryable, while letting an unreadable row through routes a service
// credential into RevokeCLIToken's hard DELETE, which is neither.
func (s *Server) serviceRowOf(addr, id string) (tok CLIToken, isService bool, err error) {
	if id == "" {
		return CLIToken{}, false, nil
	}
	toks, err := s.store.CLITokens(addr)
	if err != nil {
		return CLIToken{}, false, err
	}
	for _, t := range toks {
		if t.ID == id {
			return t, t.IsService(), nil
		}
	}
	return CLIToken{}, false, nil
}

func (s *Server) handleCLITokenRevoke(w http.ResponseWriter, r *http.Request) {
	addr, raw, ok := s.session(r)
	if !ok {
		http.Redirect(w, r, "/", http.StatusFound)
		return
	}
	if !csrfFormOK(r, raw) {
		s.renderMessage(w, r, http.StatusForbidden, "Refused", "Cross-site request blocked.")
		return
	}
	// C49: a SERVICE credential is not revocable here, and withholding the
	// button from the template was never the control — this door accepts any
	// listing id whose row carries the viewer's address, and a service
	// credential's `address` column IS its minter.
	//
	// Three things make that the wrong door rather than merely a second one.
	// RevokeCLIToken is a hard DELETE where the account pane writes the
	// revoked_at TOMBSTONE the store's design depends on (CLIPrincipal goes
	// on refusing the exact secret; a later mint of the same name gets a NEW
	// row rather than resurrecting this one's identity). It writes no ACCOUNT
	// audit row, so the feed an owner reads would say nothing — which would
	// hollow out the very assurance the pane's missing revoke-confirmation
	// leans on (see handleServiceRevokePage, C48). And it is scoped to the
	// MINTER, so it outlives ownership: mint a credential, be transferred out
	// of the account, and this door would still let you stop a production
	// service you no longer have any authority over.
	//
	// Refused BEFORE requireFreshAuth: no gesture could make this the right
	// door, so asking for one would waste it.
	//
	// SCOPED TO SERVICE ROWS ONLY. A legacy kind='app' row keeps working here
	// (TestPersonalSettingsStillRevokesALegacyAppToken pins it) — its minter
	// is not necessarily an account owner, so this may be the only door they
	// have. The same hard-DELETE-and-no-audit inconsistency is true of it and
	// predates this branch; widening the refusal would take away a working
	// control to fix nothing here.
	//
	// But only while the minter is still a MEMBER of the token's account
	// (discussion #219, item 3). The app token speaks for that account's app,
	// so revoking it stops that app's service; somebody removed from the
	// account has no authority over it any more, and having minted it once
	// does not keep any.
	svc, isService, err := s.serviceRowOf(addr, r.FormValue("id"))
	switch {
	case err != nil:
		log.Printf("console: cli token revoke: classify %s: %v", addr, err)
		s.setFlash(w, "err", "Could not check what that credential is, so nothing was revoked. Try again.")
		http.Redirect(w, r, "/settings", http.StatusSeeOther)
		return
	case isService:
		where := "its account's settings page"
		if acct, err := s.store.AccountByID(svc.AccountID); err == nil && acct != nil {
			where = "/a/" + acct.Sqid + "/settings"
		}
		s.setFlash(w, "err", "“"+svc.Name+"” is a service credential, not a terminal of yours — it "+
			"belongs to its account, and is revoked from "+where+", where the revocation is "+
			"recorded in that account's activity. Nothing was revoked.")
		http.Redirect(w, r, "/settings", http.StatusSeeOther)
		return
	case svc.IsApp():
		// Fails closed on a read error, the same direction as the classify
		// above, and is refused before the passkey for the same reason.
		role, rerr := s.store.Role(svc.AccountID, addr)
		if rerr != nil {
			log.Printf("console: cli token revoke: membership of %s in %d: %v", addr, svc.AccountID, rerr)
			s.setFlash(w, "err", "Could not check your membership, so nothing was revoked. Try again.")
			http.Redirect(w, r, "/settings", http.StatusSeeOther)
			return
		}
		if role == "" {
			s.setFlash(w, "err", "That credential belongs to an account you are no longer a member of, "+
				"so it is not yours to revoke. Nothing was revoked.")
			http.Redirect(w, r, "/settings", http.StatusSeeOther)
			return
		}
	}
	// Step-up (spec §7a): killing a terminal is a security action, and the
	// person doing it should be the person whose terminals they are. An
	// attacker with a stolen cookie revoking the real owner's credentials is a
	// lockout, and the freshness check is what stops it being free.
	if !s.requireFreshAuth(w, r, addr, raw) {
		return
	}
	// Scoped to the signed-in address inside the store call: an id belonging
	// to somebody else simply is not found.
	//
	// A legacy app token's DELETE is admitted for its app (the claim gate), so
	// it runs under the request context; a refused or failed admission is not
	// "already gone", and the row is still live.
	if err := s.store.RevokeCLITokenContext(r.Context(), addr, r.FormValue("id")); err != nil {
		if s.cfg.HostClaim && !errors.Is(err, errNoSuchCLIToken) {
			log.Printf("console: cli token revoke %s: %v", addr, err)
			s.setFlash(w, "err", "Could not revoke that credential, so it may still be live. Try again.")
		} else {
			s.setFlash(w, "err", "That terminal is already gone.")
		}
	} else {
		s.setFlash(w, "ok", "Revoked — that terminal can no longer act as you.")
	}
	http.Redirect(w, r, "/settings", http.StatusSeeOther)
}

// handleCLIWhoami answers `carlos auth whoami`: who this token speaks as, and
// until when. It is also the liveness check every verb that acts on the
// token's identity makes before acting.
func (s *Server) handleCLIWhoami(w http.ResponseWriter, r *http.Request) {
	addr, ok := s.cliUser(w, r)
	if !ok {
		return
	}
	out := map[string]any{"address": addr, "console": s.cfg.Origin}
	if toks, err := s.store.CLITokens(addr); err == nil {
		hash := hashToken(bearer(r))
		for _, t := range toks {
			if t.ID == hash {
				out["label"] = t.Label
				out["expires_at"] = t.ExpiresAt.Format(time.RFC3339)
			}
		}
	}
	writeJSON(w, http.StatusOK, out)
}

// handleCLIRevoke is `carlos auth logout`: retire this credential rather than
// merely forgetting it locally.
func (s *Server) handleCLIRevoke(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.cliUser(w, r); !ok {
		return
	}
	if err := s.store.RevokeCLITokenValueContext(r.Context(), bearer(r)); err != nil {
		log.Printf("console: cli revoke: %v", err)
		jsonError(w, http.StatusInternalServerError, "could not revoke the token")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"revoked": true})
}

// handleCLINewAccount is the point of the whole feature: `carlos accounts
// create` from a logged-in CLI mints the account THROUGH the console, so the
// human who ran it is its owner from the first instant.
//
// The alternative — the CLI minting straight into the bucket and hoping
// something later notices who owns it — is exactly what produced accounts
// nobody could open in the console. The console already has mintAccount: the
// bucket manifest and the owner membership in one path.
func (s *Server) handleCLINewAccount(w http.ResponseWriter, r *http.Request) {
	addr, ok := s.cliUser(w, r)
	if !ok {
		return
	}
	if !s.cli.write.allow(addr, time.Now()) {
		jsonError(w, http.StatusTooManyRequests, "too many requests — wait a minute and try again")
		return
	}
	var req struct {
		Name string `json:"name"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	name := strings.TrimSpace(req.Name)
	if !domains.ValidAccountName(name) {
		jsonError(w, http.StatusBadRequest,
			"an account name appears in URLs and --account: 1-63 characters of a-z, 0-9 and hyphen, no leading or trailing hyphen")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	if errors.Is(s.checkMayOpen(addr), errSignupsClosed) {
		writeJSON(w, http.StatusForbidden, map[string]any{"error": copyText("closed.cli"), "code": "signups_closed"})
		return
	}
	// Plans 3a: one free account per person (spec §8.1).
	defer s.planPersonLock(addr)()
	if err := s.checkNewFreeAccount(addr); err != nil {
		if isPlanCap(err) {
			writeJSON(w, http.StatusConflict, map[string]any{"error": err.Error(), "code": "cap"})
			return
		}
		log.Printf("console: cli mint account for %s: plan cap: %v", addr, err)
		jsonError(w, http.StatusBadGateway, "could not create the account — try again")
		return
	}
	a, err := s.mintAccount(ctx, name, addr)
	if errors.Is(err, errSignupsClosed) {
		writeJSON(w, http.StatusForbidden, map[string]any{"error": copyText("closed.cli"), "code": "signups_closed"})
		return
	}
	if err != nil {
		// Logged, not returned: every other failure in this console answers a
		// caller with a fixed sentence and keeps the detail on the box. A
		// mint failure is a bucket error, and bucket errors carry key names,
		// endpoints and occasionally credentials-adjacent text.
		log.Printf("console: cli mint account for %s: %v", addr, err)
		jsonError(w, http.StatusBadGateway, "could not create the account — try again")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"id": a.ID, "sqid": a.Sqid, "name": a.Name, "owner": addr,
		"url": s.cfg.Origin + "/a/" + url.PathEscape(a.Sqid) + "/",
	})
}
