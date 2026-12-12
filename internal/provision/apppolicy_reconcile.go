package provision

// The agent's converge of an app's signed operator policy
// (control/app-policy/<sqid>/<app>.json, #328, #329) into its instance rows'
// egress_allow, size, process_sizes and policy_expires_at columns: spec §3
// and §4.3 (process_sizes: process formation spec §6.2, #1743)
// "before claims". Root reads the columns (plans 2 and 3); this pass is the
// only writer.
//
// Every column is written from a record the release key signed for this
// account and app and that has not expired (apppolicy.Get). Anything else
// fails closed: no allow, and sizes at the build's tier from the next start.
// A read that failed for a reason that says nothing about the policy (a
// network error, a store outage) leaves an existing row as it is while the
// row's own recorded expiry is in the future, so a blip never revokes an
// allow, and an outage longer than the lifetime still closes it.
//
// Instance rows only: sidecar members get no policy (spec §4.3 rev 8), and
// ReconcileSidecars never writes these columns.

import (
	"errors"
	"fmt"
	"log"
	"maps"
	"os"
	"strconv"
	"sync"
	"time"

	"github.com/carlosframework/platform/internal/apppolicy"
	"github.com/carlosframework/platform/internal/egressaddr"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// policyState is what one read of an app's policy established.
type policyState int

const (
	// policyAbsentKnown: a verified policy, or a confirmed absence (p nil).
	policyAbsentKnown policyState = iota
	// policyRefused: the store refused the read (release.ErrRefused, e.g. a
	// fleet door that does not grant the key). Never read as "no policy".
	policyRefused
	// policyUnverifiable: an object that is not a policy the release key
	// signed for this key (apppolicy.ErrUnverifiable), or no key to check.
	policyUnverifiable
	// policyExpired: a validly signed policy past apppolicy.Lifetime.
	policyExpired
	// policyTransient: the read failed for a reason that says nothing about
	// the policy. Retried on the next pass.
	policyTransient
)

// word is the state as PolicyReadStates and the log line name it; "" for
// the states that are not a problem to report.
func (s policyState) word() string {
	switch s {
	case policyRefused:
		return "unreadable"
	case policyUnverifiable:
		return "unverifiable"
	case policyExpired:
		return "expired"
	}
	return ""
}

// policyRead is one app's policy as this pass knows it. err is why, for the
// states that are not policyAbsentKnown.
type policyRead struct {
	p     *apppolicy.Policy
	state policyState
	err   error
}

// classifyPolicyGet turns apppolicy.Get's answer into a policyRead.
func classifyPolicyGet(p *apppolicy.Policy, err error) policyRead {
	switch {
	case err == nil:
		return policyRead{p: p, state: policyAbsentKnown}
	case errors.Is(err, os.ErrNotExist):
		return policyRead{state: policyAbsentKnown}
	case errors.Is(err, release.ErrRefused):
		return policyRead{state: policyRefused, err: err}
	case errors.Is(err, apppolicy.ErrExpired):
		return policyRead{state: policyExpired, err: err}
	case errors.Is(err, apppolicy.ErrUnverifiable):
		return policyRead{state: policyUnverifiable, err: err}
	}
	return policyRead{state: policyTransient, err: err}
}

// appPolicyCols is what one instance row's four policy columns should
// hold. Known false means "this pass cannot say": an existing row keeps its
// columns (subject to its own expiry, policyPass.forRow) and a new row is
// minted with none.
type appPolicyCols struct {
	EgressAllow, Size string
	// ProcessSizes is the policy's process_sizes as the registry column
	// (apppolicy.Policy.ProcessSizesColumn); "" = none. It takes the
	// same failure classes as the other columns.
	ProcessSizes string
	ExpiresAt    int64
	Known        bool
}

// expiresCol is ExpiresAt as the registry stores it: decimal unix seconds,
// or "" for none (ruling PF-1, so a row with no policy reads exactly as
// before the column existed).
func (c appPolicyCols) expiresCol() string {
	if c.ExpiresAt == 0 {
		return ""
	}
	return strconv.FormatInt(c.ExpiresAt, 10)
}

// stamp sets c's four policy columns on a row about to be minted: the
// egress allow, the size, the process sizes (#1743) and the expiry.
func (c appPolicyCols) stamp(nr *registry.Route) {
	nr.EgressAllow, nr.Size, nr.PolicyExpiresAt = c.EgressAllow, c.Size, c.expiresCol()
	nr.ProcessSizes = c.ProcessSizes
}

// policyColsFor is rec's row's columns under r.
func policyColsFor(r policyRead, rec Record) appPolicyCols {
	if rec.Demo != nil {
		cols := appPolicyCols{Known: true, Size: "small"}
		if r.state == policyAbsentKnown && r.p != nil && r.p.Demo != nil && *r.p.Demo == *rec.Demo && r.p.EgressMode == "deny-all" {
			cols.ExpiresAt = r.p.SignedAt.Add(apppolicy.Lifetime).Unix()
		}
		return cols
	}

	switch r.state {
	case policyAbsentKnown:
		if r.p == nil {
			return appPolicyCols{Known: true}
		}
		return appPolicyCols{
			EgressAllow:  r.p.EgressColumn(),
			Size:         r.p.SizeFor(rec.Host, rec.CreatedAt),
			ProcessSizes: r.p.ProcessSizesColumn(),
			ExpiresAt:    r.p.SignedAt.Add(apppolicy.Lifetime).Unix(),
			Known:        true,
		}
	case policyTransient:
		return appPolicyCols{}
	}
	// Refused, unverifiable, expired: fail closed.
	return appPolicyCols{Known: true}
}

// processSizesMove is the log text for a process_sizes change: "" when
// neither side has any, so a pass with no process sizes logs today's line.
func processSizesMove(from, to string) string {
	if from == "" && to == "" {
		return ""
	}
	return fmt.Sprintf(", process sizes %q -> %q", from, to) // PZ-R45
}

// rowPolicyExpiry is the row's recorded policy expiry, 0 for none or for a
// value that does not parse.
func rowPolicyExpiry(rt registry.Route) int64 {
	n, err := strconv.ParseInt(rt.PolicyExpiresAt, 10, 64)
	if err != nil {
		return 0
	}
	return n
}

// policyStates is the last pass's per-app problems (PolicyReadStates).
var policyStates struct {
	mu sync.Mutex
	m  map[string]string
}

// PolicyReadStates is a copy of the last Reconcile pass's per-app policy
// problems, keyed "<sqid>/<app>", valued "policy unreadable", "policy
// unverifiable" or "policy expired". An app read cleanly, present or
// absent, has no entry. Replaced whole at the end of each pass.
func PolicyReadStates() map[string]string {
	policyStates.mu.Lock()
	defer policyStates.mu.Unlock()
	return maps.Clone(policyStates.m)
}

// policyPass is one Reconcile pass's view of its apps' policies: the reads,
// the problems it has logged, and the states it will publish.
type policyPass struct {
	reads  map[[2]string]policyRead
	now    time.Time
	states map[string]string
}

// newPolicyPass logs each app's problem once and records it.
func newPolicyPass(reads map[[2]string]policyRead, now time.Time) *policyPass {
	pp := &policyPass{reads: reads, now: now, states: map[string]string{}}
	for a, r := range reads {
		switch r.state {
		case policyRefused, policyUnverifiable, policyExpired:
			pp.problem(a, r.state.word(), r.err)
		case policyTransient:
			log.Printf("provision: %s/%s: policy read failed: %v", a[0], a[1], r.err)
		}
	}
	return pp
}

func (pp *policyPass) problem(a [2]string, word string, err error) {
	id := a[0] + "/" + a[1]
	if _, done := pp.states[id]; done {
		return
	}
	log.Printf("provision: %s/%s: policy %s: %v", a[0], a[1], word, err)
	pp.states[id] = "policy " + word
}

// cols is the columns rec's row should hold this pass. An app this pass did
// not read is unknown.
func (pp *policyPass) cols(rec Record) appPolicyCols {
	r, ok := pp.reads[[2]string{rec.Account, rec.App}]
	if !ok {
		return appPolicyCols{}
	}
	return policyColsFor(r, rec)
}

// forRow is cols for an existing row: an unknown read keeps the row's
// columns only while the row's own recorded expiry is in the future. A
// row whose expiry has passed, or that carries a column with no expiry, is
// cleared as an expired policy is (Astra plan R1-3): an outage longer than
// the lifetime closes the allow even if root never reads the store.
//
// A known allow keeps the addresses the row's name tokens already hold
// (#1732, egressaddr.MergeNameAddrs): the names loop is the one writer of
// those, so a converge never undoes a resolution or fights it.
func (pp *policyPass) forRow(rec Record, existing registry.Route) appPolicyCols {
	ap := pp.cols(rec)
	if ap.Known {
		ap.EgressAllow = egressaddr.MergeNameAddrs(ap.EgressAllow, existing.EgressAllow)
		return ap
	}
	exp := rowPolicyExpiry(existing)
	stale := exp == 0 && (existing.EgressAllow != "" || existing.Size != "" || existing.ProcessSizes != "")
	if exp != 0 && !pp.now.Before(time.Unix(exp, 0)) {
		stale = true
	}
	if !stale {
		return ap
	}
	why := fmt.Errorf("%w: the row's policy expired at %s and the store could not be read",
		apppolicy.ErrExpired, time.Unix(exp, 0).UTC().Format(time.RFC3339))
	if exp == 0 {
		why = fmt.Errorf("%w: the row carries a policy with no expiry and the store could not be read", apppolicy.ErrExpired)
	}
	pp.problem([2]string{rec.Account, rec.App}, policyExpired.word(), why)
	return appPolicyCols{Known: true}
}

// publish replaces PolicyReadStates with this pass's.
func (pp *policyPass) publish() {
	policyStates.mu.Lock()
	policyStates.m = pp.states
	policyStates.mu.Unlock()
}
