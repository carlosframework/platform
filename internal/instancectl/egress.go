// Kernel proof (plan 2 Task 1, TestRootEgressKernelProof in
// internal/host/egress_kernel_rootrunner_linux_test.go), run on a real
// root runner 2026-10-25 (runs 20261025T131239-52420b and
// 20261025T131702-62b868, both PASS):
//
//	revoke live: yes
//	open live: yes
//	combines with parent: yes
//	slice show is own entries only: yes
//
// So a slice's IPAddressAllow written with set-property --runtime takes
// effect on the instances already running in it, both ways, with an allow
// on carlos-instances.slice (the resolver allow) in place.
//
// Root-runner run 20261025T164418-7a14fe found the exception: a slice's
// allow reset to EMPTY while no ancestor holds an allow left a running
// unit able to reach the address until it was restarted. So a revoke that
// empties a slice whose parent holds no allow restarts the slice's running
// units (spec §4.3: "If systemd does not apply a revoke live, a revoke
// restarts the host's units"; restartRunning).
//
// Run 20261025T173953-8a3366 (plan 2 Task 14's isolation witness) found
// the wider one: once carlos-instances.slice's allow is rewritten while a
// unit runs (the probe's allowResolvers does it every five minutes on
// every box), later changes to the host slice's allow, grants and revokes
// alike, no longer reach that unit's filter, though the slice reads back
// the new list. A further parent write does not help; a write on the
// unit's own IPAddressAllow does, because systemd then recompiles that
// unit's filter from its own list and every ancestor's. So after every
// change to a host slice's allow root makes that write, `systemctl
// set-property --runtime <unit> IPAddressAllow=`, on each service running
// in the slice (nudgeRunning; proven by the kernel proof's run
// 20261025T131702-62b868 and this run). A revoke whose nudge fails is
// closed by restart; a grant whose nudge fails reports failing and is
// retried. The restart above stays the backstop for a revoke to empty
// with no parent allow, and under host claims every revoke restarts (a
// claim unit's start refuses drop-ins it did not write).
//
// A per-host slice's allow
// adds to carlos-instances.slice's resolver allow rather than replacing
// it. And `systemctl show -p IPAddressAllow --value <slice>` lists only
// the slice's own entries, so the read-back is compared as it is, with
// nothing of the parent's to subtract. systemd's read-back form for one
// IPv4 address is "10.0.5.20/32".

package instancectl

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/carlosframework/platform/internal/demo"
	"github.com/carlosframework/platform/internal/egressaddr"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
)

// EgressPolicy is one host's desired allow as a source reads it. Root
// validates every entry; a source never pre-filters.
type EgressPolicy struct {
	Allow  []string // entries as stored (the registry column split on spaces)
	Closed string   // non-empty: write no allow; becomes the report's State
	Detail string   // why, when Closed is set; becomes the report's Detail (Astra plan R2-4)
	// Account and App are the tenant of the row the source read for the
	// host, "" when it read none (no row, or a source that reads no rows,
	// as under claims). They become the report's, so a report can be told
	// from one about an earlier holder of the host name (final review F3).
	Account, App string
}

// EgressSource reads one host's policy. A non-nil error means "could not read
// it now": the asserter keeps the last policy it read for that host, and with
// none cached it closes the slice.
type EgressSource func(ctx context.Context, host string) (EgressPolicy, error)

const (
	EgressFailing     = "failing"      // desired and held differ after a write
	EgressUnreadable  = "unreadable"   // the source could not be read, or the policy was malformed
	EgressExpired     = "expired"      // the recorded expiry has passed (plan 1's policy_expires_at)
	EgressNotNested   = "not_nested"   // pre-claim box not wholly nested
	EgressUnderClaims = "under_claims" // host claims on: egress deferred (ruling 9), no allow written
)

// EgressReport is one host's read-back (spec §4.4).
type EgressReport struct {
	Allowed []string `json:"allowed,omitempty"` // what the slice holds, as bare addresses, sorted
	Refused []string `json:"refused,omitempty"` // "<entry>: <reason>"
	State   string   `json:"state,omitempty"`   // "" when held == desired and the policy was read
	Detail  string   `json:"detail,omitempty"`
	// Account and App are the policy's (EgressPolicy): the tenant whose
	// row this report was asserted from, "" when none was read. The
	// agent's status probe publishes a report only for the row of that
	// same tenant.
	Account string `json:"account,omitempty"`
	App     string `json:"app,omitempty"`
}

// EgressAsserter owns each per-host slice's IPAddressAllow (#328): it
// takes a host's desired list from Source, validates every entry with
// egressaddr and against the box's own addresses, reads the slice back,
// and writes only when what the slice holds differs from what is wanted.
//
// Every address it writes comes from Source; the host only names the
// slice (SliceName), so nothing from a request reaches systemctl as a
// string. A nil *EgressAsserter does nothing.
type EgressAsserter struct {
	// RestartAllowed gates native starts without blocking policy writes or revokes.
	RestartAllowed func(context.Context) error
	Systemctl      func(context.Context, ...string) (string, error)
	Source         EgressSource
	LocalAddrs     func() ([]netip.Prefix, error)
	CgroupRoot     string                   // /sys/fs/cgroup; Sweep lists the populated host slices under it
	Hosts          func() ([]string, error) // names for slices, read once when Loop starts
	Logf           func(string, ...any)
	// RestartGate runs before each try-restart of a unit running in host's
	// slice (#405 rule 4, decision 5): the control service's restartGate,
	// which registers host's current owner, keeps a binary unit's jit
	// drop-in only when it is that owner's stamp and reloads systemd after
	// removing anything else. The registration is held until release is
	// called, once the try-restart has returned (P1-1 ruling, condition
	// 2). The registration is keyed by slice's instance ID; host is "" for
	// a slice no host is known for, which registers the unknown owner and
	// so conflicts with any start of that instance. On an error nothing
	// is held, the unit is not restarted and the revoke stays due, as for a
	// failed try-restart (a different owner's start in flight on the host,
	// say). Nil gates nothing.
	RestartGate func(ctx context.Context, host, slice, unit string) (release func(), err error)
	// UnderClaims is set when host claims are on: every revoke then
	// restarts the slice's running services and nothing is nudged (reach),
	// the sweep's reset of a slice it cannot name included, where there is
	// no host whose policy could say so.
	UnderClaims bool
	// DueDir keeps what each slice owes its running services across
	// control service lifetimes (EgressDueDir in production; egress_due.go).
	// Empty keeps it in memory only.
	DueDir string

	mu      sync.Mutex
	last    map[string]EgressPolicy // host -> the last policy Source read
	reports map[string]EgressReport // host -> its last read-back
	names   map[string]string       // instance id -> host, for the sweep; "" is two hosts
	busy    map[string]*sync.Mutex  // slice -> held for one whole Assert or reset
	failing map[string]int          // host -> sweeps in a row its Assert failed
	// due holds, per slice, a change of its allow that has not yet been
	// shown to reach the services running in it (reach): recorded before
	// the write, cleared once every running service took it, and retried
	// by the next Assert of the slice, though the slice already reads back
	// what is wanted. It is kept in DueDir too, so a control service that
	// exits before the change reaches them leaves it for the next one;
	// dueLoaded is whether DueDir has been read into it yet.
	due       map[string]egressDue
	dueLoaded bool
	// heldSome is, per slice, whether its last successful read-back held
	// an allow. A start path whose read fails with nothing wanted refuses
	// only on such a slice, or one owing a change (mayHold, AssertStart).
	heldSome map[string]bool
	// readDropin reads a drop-in under systemd's runtime control
	// directory; nil is TrustedDropinReader{}.Read (root's files under
	// RuntimeControlDir). Tests answer for it, or point a reader at a tree
	// of their own.
	readDropin func(sub, name string) ([]byte, error)
	// afterIdleObserved is a test seam: dischargeIdle calls it between
	// reading that nothing runs in a slice and clearing what it owes.
	afterIdleObserved func()
}

// egressDue is what a slice still owes its running services.
type egressDue int

const (
	dueNone   egressDue = iota
	dueGrant            // a change that only added addresses: a nudge
	dueRevoke           // a change that removed one: a nudge, else a restart
)

// egressRestarted is the report's Detail after a revoke closed its address
// by restarting the slice's running units.
const egressRestarted = "revoked (restarted)"

// EgressStatus is GET /egress's answer: every host's last report.
type EgressStatus struct {
	Hosts map[string]EgressReport `json:"hosts"`
}

// hostSlicePrefix starts every per-host slice's name (SliceName).
const hostSlicePrefix = "carlos-instances-"

// egressFailingSweeps is how many sweeps in a row a host's Assert fails
// before every further failing sweep logs the streak.
const egressFailingSweeps = 3

// Assert brings every slice of host's copy to its policy and records the
// one report: the copy's own slice and each of its capped workers' slices
// physically present (HostSlices; process sizes, spec §6.4, §6.5), under
// the copy's one lock. It returns an error only when a slice could not be
// read or written, a write did not hold, or the copy's slices could not
// be listed; one slice's failure never stops the others being asserted,
// and the first error is the one returned. A read that fails with
// nothing wanted writes nothing (no difference is established) and is an
// error, so the caller
// and the loop retry; with an allow wanted, the allow is written and the
// read after it decides. A policy that cannot be read or vouched for is
// not an error: the slice is closed (or kept at the last policy read) and
// the report says why. The sweep and POST /egress use it; start paths use
// AssertStart.
func (e *EgressAsserter) Assert(ctx context.Context, host string) error {
	return e.assert(ctx, host, assertSweep)
}

// AssertStart is Assert for a start path, which refuses the start on its
// error. It differs in one case: a read that fails with nothing wanted
// is not an error unless the slice may hold an allow (startMayHold: what
// this asserter knows, and the slice's runtime drop-in on disk, which
// outlives a control service restart). Main would have started that
// instance, and a host with no policy must start as on main; the report
// says failing and the loop retries. A slice that may hold an allow
// refuses, as Assert does, since the start could otherwise run under an
// allow that is being revoked.
func (e *EgressAsserter) AssertStart(ctx context.Context, host string) error {
	return e.assert(ctx, host, assertStart)
}

// assertMode is who asks for an assert, which decides what a failed
// read-back of the slice means.
type assertMode int

const (
	// assertSweep is Assert (the sweep, POST /egress): every failed read
	// is an error, and with an allow wanted the allow is written blind and
	// the read after it decides.
	assertSweep assertMode = iota
	// assertStart is AssertStart, a start path of the copy's own slice:
	// assertSweep, but a read that fails with nothing wanted is no error
	// unless the slice may hold an allow (startMayHold).
	assertStart
	// assertStrict is a capped worker's start (AssertWorkerStart; process
	// sizes, spec §6.3 step 2): the read-back is mandatory. Any failed
	// read, before or after the write, is an error; nothing is written
	// blind, and startMayHold is never consulted.
	assertStrict
)

// LockCopy takes the lock of host's copy and returns its unlock: the one
// Assert holds, keyed by the copy's slice, which serialises every egress
// operation on any slice of the copy (spec §6.5). A capped worker's start
// holds it from before its slice's first write through systemctl start,
// so the sweep and any other start path of the copy wait behind it. It is
// not reentrant: nothing that holds it calls Assert or AssertStart for the
// same host. A nil asserter has nothing to serialise and returns a no-op.
func (e *EgressAsserter) LockCopy(host string) (unlock func()) {
	if e == nil {
		return func() {}
	}
	return e.lockSlice(CopySliceOf(SliceName(host)))
}

// AssertWorkerStart establishes, before a capped worker starts, that its
// own slice and every other slice of its copy hold one and the same allow
// (process sizes, spec §6.3 step 2, §6.4: the copy's allow, identical).
// The caller holds LockCopy(host) and refuses the start on any error.
//
// It is a whole assert of the copy (assertCopyLocked) in assertStrict,
// with the worker's slice added to the copy's slices, which do not list
// it until something runs in it: the policy is read once, its accepted
// addresses are derived once, and the copy's own slice, each worker slice
// present and this one are brought to that one list, the copy's running
// units nudged or restarted by the rules any change follows (reach). So a
// policy that changed since web's last assert reaches web before the
// worker execs under it, never after (review A P1-1). It returns nil only
// when every one of those slices was read back holding exactly that list
// and every change reached the units running under it; otherwise parity
// is not established and the start is refused.
//
// The host's report is recorded, as by any assert of the copy, and with
// it the host's name for its instance id: a long host whose id is hashed,
// first seen here, must be one the next sweep can name, or the sweep
// would close the worker's slice as an orphan's (review A P1-2).
//
// A nil asserter is an error, where Assert's is nil: with no asserter the
// slice's allow cannot be read back, and a capped start is never made on
// that (ruling C4).
func (e *EgressAsserter) AssertWorkerStart(ctx context.Context, host, worker string) error {
	if e == nil {
		return errors.New("this control service has no egress asserter, so the worker slice's egress allow cannot be read back") // PZ-R10
	}
	if !provision.ValidHostShape(host) {
		return fmt.Errorf("%q is not a host", host)
	}
	if !release.ValidWorkerName(worker) {
		return fmt.Errorf("%q is not a worker name", worker)
	}
	return e.assertCopyLocked(ctx, host, assertStrict, WorkerSliceName(host, worker))
}

func (e *EgressAsserter) assert(ctx context.Context, host string, mode assertMode) error {
	if e == nil {
		return nil
	}
	if !provision.ValidHostShape(host) {
		return fmt.Errorf("%q is not a host", host)
	}
	defer e.LockCopy(host)()
	return e.assertCopyLocked(ctx, host, mode, "")
}

// assertCopyLocked brings every slice of host's copy to one allow and
// records the host's one report. The caller holds the copy's lock. The
// policy is read once and what it allows is derived once (wantedFor), so
// every slice is compared with, and written from, the same list: two
// slices of one copy never differ because the box's addresses read
// differently between them (review A P1-3). starting, when set, is a
// capped worker's slice about to be started in, asserted with the rest
// though nothing runs in it yet.
func (e *EgressAsserter) assertCopyLocked(ctx context.Context, host string, mode assertMode, starting string) error {
	var rep EgressReport
	pol, err := e.policyFor(ctx, host, mode, &rep)
	if err != nil {
		return err
	}
	want, claims := e.wantedFor(host, pol, &rep)
	// The copy's own slice first, then every worker slice present. With
	// no cgroup root nothing can be listed, and it is the copy's slice
	// alone. A listing that fails still asserts the copy's slice (a
	// revoke is never held back by an unreadable tree), and then fails:
	// a worker slice may be there, unseen, under an older allow.
	all := []string{SliceName(host)}
	var listErr, first error
	if e.CgroupRoot != "" {
		if listed, err := HostSlices(e.CgroupRoot, host); err != nil {
			listErr = err
			first = fmt.Errorf("%s: could not list the copy's slices: %w", host, err) // PZ-R11
		} else {
			all = listed
		}
	}
	if starting != "" && !slices.Contains(all, starting) {
		all = append(all, starting)
	}
	// One invariant for every caller, the sweep, a copy's start and a
	// capped start alike (review A rounds 2 and 3, Paul's rulings): a
	// worker slice's allow is always a subset of what web's slice, the
	// copy's own, reads back at that moment. The copy's slice is asserted
	// first, and what it was last read to hold bounds every worker slice
	// (workerBound). It is never judged from a worker slice's own
	// listing: that says what the slice is configured with, not what its
	// running units took, and a change it still owes them can be a grant
	// web never got. With the copy's slice as wanted the bound is the
	// whole of want, so grants flow as ever. Addresses that left the
	// policy are in no bound, so every revoke lands on every slice
	// whatever else fails. The copy's error is returned, so a capped start
	// is refused.
	workerWant := want
	base := rep
	for i, slice := range all {
		sub := base
		var err error
		if i == 0 {
			var seen sliceSeen
			err = e.assertSliceLocked(ctx, host, slice, want, claims, mode, false, &seen, &sub)
			rep = sub
			if len(all) > 1 {
				var why string
				if workerWant, why = e.workerBound(slice, want, seen); why != "" {
					e.logf("egress: %s: %s; its worker slices are held to %s", host, why, prefixesText(workerWant)) // PZ-R14
				}
			}
		} else {
			// A worker slice already there is written its bound even when
			// it cannot be read first (blind): a running sibling's revoke
			// never waits on its own read-back (branch review R1). The
			// slice a capped worker is about to start in keeps the
			// mandatory read-back (spec §6.3 step 2).
			err = e.assertSliceLocked(ctx, host, slice, workerWant, claims, mode, slice != starting, nil, &sub)
			mergeSliceReport(&rep, slice, sub)
		}
		if first == nil {
			first = err
		}
	}
	if listErr != nil {
		e.logf("egress: %s: could not list the copy's slices: %v", host, listErr) // PZ-R12
		// PZ-R13
		failSlice(&rep, "", fmt.Sprintf("could not list the copy's slices: %v; its worker slices, if any, were not asserted", listErr))
	}
	e.record(host, rep)
	return first
}

// sliceSeen is what an assert of one slice last read it to hold, when
// nothing was written to it since that read.
type sliceSeen struct {
	held  heldSet
	known bool
}

// workerBound is what the worker slices of a copy may hold in one assert:
// the part of want that the copy's own slice was just read back holding
// (seen, from its assert), which is all of want once that slice is as
// wanted. It is nothing when web's slice could not be read. It is nothing,
// too, when that listing is not known to be what web's running units run
// under, because the slice still owes them a change: a listing says what
// a slice is configured with, and only a change that reached its units
// says what they run under. why is empty when the bound is the whole of
// want.
func (e *EgressAsserter) workerBound(copySlice string, want []netip.Prefix, seen sliceSeen) (bound []netip.Prefix, why string) {
	switch {
	case !seen.known:
		return nil, "the copy's own slice could not be read back" // PZ-R15
	case e.dueOf(copySlice) != dueNone:
		return nil, "the copy's own slice has running units that need a change" // PZ-R16
	}
	for _, p := range want {
		if seen.held.set[p] {
			bound = append(bound, p)
		}
	}
	if len(bound) != len(want) {
		why = fmt.Sprintf("the copy's own slice holds %s, not %s", seen.held.text(), prefixesText(want)) // PZ-R17
	}
	return bound, why
}

// wantedFor derives, once for one assert of host's copy, what pol allows:
// the accepted prefixes to hold on every slice, with the refusals and any
// closed state in rep, and whether the copy's revokes restart (claims).
// It reads the box's own addresses, which can fail or change, so it is
// never called per slice.
func (e *EgressAsserter) wantedFor(host string, pol EgressPolicy, rep *EgressReport) (want []netip.Prefix, claims bool) {
	// Under host claims every write is a reset, and a claim unit's start
	// refuses drop-ins it did not write, so its revokes restart (reach).
	claims = e.UnderClaims || pol.Closed == EgressUnderClaims
	if pol.Closed != "" {
		if rep.State == "" {
			rep.State, rep.Detail = pol.Closed, pol.Detail
		}
		return nil, claims
	}
	var tooMany string
	want, rep.Refused, tooMany = e.desired(host, pol.Allow)
	if tooMany != "" && rep.State == "" {
		rep.State, rep.Detail = EgressUnreadable, tooMany
	}
	return want, claims
}

// mergeSliceReport folds a worker slice's read-back into its host's one
// report (rep, so far the copy's own slice's and any earlier worker's).
// The report stays truthful for the whole copy:
//
//   - Allowed is every address any slice of the copy was read to hold,
//     so one a worker slice failed to give up is still listed;
//   - State is failing when any slice is, and Detail then names each
//     failing worker slice before what went wrong on it;
//   - a revoke closed by restarting a worker slice's units says so once.
//
// With every slice as wanted this changes nothing: the report is the
// copy's slice's, as it was before worker slices.
func mergeSliceReport(rep *EgressReport, slice string, sub EgressReport) {
	added := false
	for _, a := range sub.Allowed {
		if !slices.Contains(rep.Allowed, a) {
			rep.Allowed, added = append(rep.Allowed, a), true
		}
	}
	if added {
		// In the order one slice's list has (heldSet.addrs): what parses
		// in the stored order, then anything else as systemd printed it.
		slices.SortFunc(rep.Allowed, func(a, b string) int {
			pa, oka := parseHeld(a)
			pb, okb := parseHeld(b)
			switch {
			case oka && okb:
				return comparePrefix(pa, pb)
			case oka != okb:
				if oka {
					return -1
				}
				return 1
			}
			return strings.Compare(a, b)
		})
	}
	switch {
	case sub.State == EgressFailing:
		failSlice(rep, slice, sub.Detail)
	case strings.HasSuffix(sub.Detail, egressRestarted) && rep.State != EgressFailing && !strings.HasSuffix(rep.Detail, egressRestarted):
		if rep.Detail == "" {
			rep.Detail = egressRestarted
		} else {
			rep.Detail += "; " + egressRestarted
		}
	}
}

// failSlice marks rep failing for detail, prefixed with slice when it is
// not the copy's own (""), after any failure already in it.
func failSlice(rep *EgressReport, slice, detail string) {
	if slice != "" {
		detail = fmt.Sprintf("%s: %s", slice, detail) // PZ-R18
	}
	if rep.State == EgressFailing {
		rep.Detail += "; " + detail
		return
	}
	rep.State, rep.Detail = EgressFailing, detail
}

// policyFor reads host's policy for an assert, under the copy's lock: the
// source's answer, remembered; or, when the source cannot be read, the
// last policy remembered for the host, and with none a closed one, with
// rep saying unreadable either way. rep takes the policy's tenant. The
// error is the demo refusal alone, which only a start path gets.
func (e *EgressAsserter) policyFor(ctx context.Context, host string, mode assertMode, rep *EgressReport) (EgressPolicy, error) {
	pol, err := e.readSource(ctx, host)
	// Demo boxes do not use this asserter. On an ordinary root, only a
	// successful existing registry read adds the demo refusal; read errors
	// retain the ordinary fallback below.
	if mode != assertSweep && err == nil && pol.Closed == demo.ErrPolicy.Error() {
		return EgressPolicy{}, demo.ErrPolicy
	}
	if err != nil {
		rep.State, rep.Detail = EgressUnreadable, err.Error()
		cached, ok := e.cached(host)
		if !ok {
			// The source is a local file: a fresh control service that
			// cannot read it closes rather than keeping an allow it cannot
			// vouch for, and reopens on the next good read.
			cached = EgressPolicy{Closed: EgressUnreadable}
		}
		pol = cached
	} else {
		e.remember(host, pol)
	}
	rep.Account, rep.App = pol.Account, pol.App
	return pol, nil
}

// assertSliceLocked brings one physical slice of a copy, its own or a
// capped worker's, to want, and fills rep with what it read and did. The
// caller holds the copy's lock (LockCopy) and derived want and claims
// once for every slice of the copy (wantedFor); nothing here reads the
// policy or the box's addresses, and nothing here records. mode says what
// a failed read-back means (assertMode).
//
// seen, when not nil, is filled with what the slice was last read to
// hold, known only while nothing was written to it after that read: the
// copy's own slice's bounds its worker slices (workerBound).
//
// blind is a worker slice already there, other than the one a capped
// worker is about to start in. When its read fails it is written want
// all the same, whatever the mode and even when want is empty, and the
// change is owed as a revoke (its before is not known): want is its
// bound, a subset of what web's slice read back, so the write opens
// nothing web lacks, and a revoke never waits on the slice's own
// read-back (branch review R1, Astra P1; Paul's ruling: revocations
// always proceed on every slice). The read after the write still
// decides, so a slice that cannot be read back is never reported as
// asserted, and a capped start is refused on it.
func (e *EgressAsserter) assertSliceLocked(ctx context.Context, host, slice string, want []netip.Prefix, claims bool, mode assertMode, blind bool, seen *sliceSeen, rep *EgressReport) error {
	if seen == nil {
		seen = &sliceSeen{}
	}
	held, readErr := e.readBack(ctx, slice)
	*seen = sliceSeen{held: held, known: readErr == nil}
	if readErr == nil {
		// The last successful read-back stands in the report until a
		// later read replaces it, so a failed write never hides what the
		// slice was seen to hold.
		rep.Allowed = held.addrs()
		if held.equal(want) {
			// A change written earlier that has not reached the running
			// services yet is retried here.
			if d := e.dueOf(slice); d != dueNone {
				revoke := d == dueRevoke
				if err := e.reach(ctx, host, slice, revoke, revoke && len(want) == 0, claims, rep); err != nil {
					rep.State, rep.Detail = EgressFailing, err.Error()
					e.logf("egress: %s: %v", slice, err)
					return fmt.Errorf("%s: %v", slice, err)
				}
			}
			return nil
		}
	}
	readBefore := readErr == nil
	fail := func(detail string) error {
		rep.State, rep.Detail = EgressFailing, detail
		e.logf("egress: %s: %s", slice, detail)
		return fmt.Errorf("%s: %s", slice, detail)
	}
	if !readBefore && !blind {
		if mode == assertStrict {
			// A capped worker's start (spec §6.3 step 2): the read-back of
			// the slice it starts in, and of the copy's own, is mandatory,
			// whatever is wanted. Nothing is written blind there, and
			// the exception a copy's start has below (startMayHold) is not
			// consulted.
			return fail(fmt.Sprintf("read back: %v; wrote nothing; a capped worker starts only after its slice's allow is read back", readErr)) // PZ-R19
		}
		if len(want) == 0 {
			// No difference is established and nothing is wanted: a
			// reset written blind would leave a runtime override on a
			// slice that may hold nothing. The caller and the loop retry,
			// and a revoke lands as soon as the slice can be read.
			detail := "read back: " + readErr.Error() + "; nothing written"
			if mode == assertStart {
				why, refuse := e.startMayHold(slice)
				if !refuse {
					_ = fail(detail) // reported and logged; the loop retries
					e.logf("egress: %s: starting anyway: %s", slice, why)
					return nil
				}
				detail += "; refusing the start: " + why
			}
			return fail(detail)
		}
	}
	if !readBefore {
		// An allow is wanted, or the slice is a worker slice whose bound
		// is written blind: write it, and the read after it decides.
		e.logf("egress: %s: read back: %v; writing the allow", slice, readErr)
	}

	// What this change owes the running services is recorded before it is
	// written, in memory and in DueDir: an uncertain outcome (the write
	// answers an error after it applied, or the read after it fails), or a
	// control service that exits before reach is done, must not lose it,
	// or the next Assert would find the slice as wanted and stop there. A
	// change that removes an address, or whose before is unknown, is a
	// revoke. A file that cannot be written is logged and the write goes
	// ahead, owed in memory: refusing it would leave a revoke's address
	// open, where the file only guards against this service exiting before
	// the change reaches the running units.
	owedBefore := e.dueOf(slice)
	owe := dueGrant
	if !readBefore || held.removes(want) || owedBefore == dueRevoke {
		owe = dueRevoke
	}
	if err := e.setDue(slice, owe); err != nil {
		e.logf("egress: %s: recording the change it will owe its running services in %s: %v; writing it all the same, owed in memory only", slice, e.DueDir, err)
	}
	args := []string{"set-property", "--runtime", slice, "IPAddressAllow="}
	if len(want) > 0 {
		list := make([]string, len(want))
		for i, p := range want {
			list[i] = p.String()
		}
		args = append(args, "IPAddressAllow="+strings.Join(list, " "))
	}
	seen.known = false // written from here on: only a read after it counts
	if out, err := e.Systemctl(ctx, args...); err != nil {
		detail := fmt.Sprintf("set-property: %s: %v", strings.TrimSpace(out), err)
		// The write may have changed the slice in part: read it once more.
		after, rerr := e.readBack(ctx, slice)
		if rerr == nil {
			*seen = sliceSeen{held: after, known: true}
			if readBefore && owedBefore == dueNone && len(held.unknown) == 0 && len(after.unknown) == 0 && maps.Equal(held.set, after.set) {
				// The write failed and the slice reads exactly as before
				// it, on a slice that owed nothing: nothing changed, so
				// nothing is owed for it. Exactly is the parsed sets,
				// with no token either read could not parse: a before
				// that is not known is never "the same" (rendered text
				// would call an unknown token "nothing" equal to empty). The next assert writes again
				// and records what that write owes. Without this a web
				// slice that only failed to be written would read, from
				// then on, as one whose units may not match it, and its
				// worker slices would be closed (workerBound).
				e.clearDue(slice)
			}
		}
		if rerr != nil {
			return fail(detail + "; read back: " + rerr.Error() + "; " + heldUncertain(readBefore))
		}
		rep.Allowed = after.addrs()
		return fail(detail + "; the slice now holds " + after.text())
	}
	held, readErr = e.readBack(ctx, slice)
	if readErr != nil {
		return fail("read back after the write: " + readErr.Error() + "; " + heldUncertain(readBefore))
	}
	*seen = sliceSeen{held: held, known: true}
	rep.Allowed = held.addrs()
	if !held.equal(want) {
		return fail(fmt.Sprintf("after the write the slice holds %s, not %s", held.text(), prefixesText(want)))
	}
	e.logf("egress: %s: allow is now %s", slice, prefixesText(want))
	revoke := e.dueOf(slice) == dueRevoke
	if err := e.reach(ctx, host, slice, revoke, revoke && len(want) == 0, claims, rep); err != nil {
		return fail(err.Error())
	}
	return nil
}

// reach makes a change of slice's allow, already written and read back,
// reach the services running in it (run 20261025T173953-8a3366, the top
// of this file). It clears what the slice owes when every running service
// took the change, and otherwise keeps it owed and returns an error:
//
//   - a revoke to empty with no allow on carlos-instances.slice (or one
//     that cannot be read), and under host claims every revoke, restarts
//     the running services (restartRunning);
//   - every other change nudges them (nudgeRunning); a revoke whose nudge
//     fails is closed by restart, a grant whose nudge fails stays owed.
func (e *EgressAsserter) reach(ctx context.Context, host, slice string, revoke, emptied, claims bool, rep *EgressReport) error {
	if revoke && claims {
		return e.restartRunning(ctx, host, slice, rep)
	}
	if emptied {
		parent, err := e.readBack(ctx, InstancesSlice)
		if err != nil {
			e.logf("egress: %s: %s: read back: %v; restarting the slice's units to close its revoke", slice, InstancesSlice, err)
		}
		if err != nil || parent.equal(nil) {
			return e.restartRunning(ctx, host, slice, rep)
		}
	}
	err := e.nudgeRunning(ctx, slice)
	if err == nil {
		e.clearDue(slice)
		return nil
	}
	if revoke {
		e.logf("egress: %s: %v; restarting the slice's units to close its revoke", slice, err)
		return e.restartRunning(ctx, host, slice, rep)
	}
	return fmt.Errorf("granted, but %v", err)
}

// nudgeRunning makes systemd recompile the filter of every service running
// in slice, so it takes the slice's allow as written: a write on each
// unit's own IPAddressAllow (`set-property --runtime <unit> IPAddressAllow=`,
// runs 20261025T131702-62b868 and 20261025T173953-8a3366). The empty
// assignment is the unit's own list as the templates leave it, so it is
// made only on a unit whose own list reads back empty; a unit holding one
// is an error (the write would remove it), as are a populated slice with
// no service, an unreadable cgroup tree and any failed write. What runs is
// read from cgroupfs (sliceRunningServices), so nothing from a request
// reaches systemctl. The write leaves a runtime drop-in
// (/run/systemd/system.control/<unit>.d/50-IPAddressAllow.conf) until
// reboot; the claim checks accept exactly that one (host's
// claimDropinsBesidesNudge), so a box that switches claims on without a
// reboot can still launch the unit.
func (e *EgressAsserter) nudgeRunning(ctx context.Context, slice string) error {
	if e.CgroupRoot == "" {
		return errors.New("with no cgroup root the slice's running units cannot be found to apply it to them")
	}
	populated, units, err := sliceRunningServices(e.CgroupRoot, slice)
	if err != nil {
		return fmt.Errorf("the slice's running units could not be read to apply it to them: %v", err)
	}
	if !populated {
		return nil // nothing runs under an old filter
	}
	if len(units) == 0 {
		return errors.New("the slice runs something that is not a service, so it cannot be applied to it")
	}
	var failed []string
	for _, unit := range units {
		if strings.HasPrefix(unit, "-") {
			failed = append(failed, fmt.Sprintf("%q: not a unit name", unit))
			continue
		}
		own, err := e.Systemctl(ctx, "show", "-p", "IPAddressAllow", "--value", unit)
		if err != nil {
			failed = append(failed, fmt.Sprintf("%s: read its own allow: %s: %v", unit, strings.TrimSpace(own), err))
			continue
		}
		if strings.TrimSpace(own) != "" {
			failed = append(failed, fmt.Sprintf("%s holds an allow of its own (%s)", unit, strings.TrimSpace(own)))
			continue
		}
		if out, err := e.Systemctl(ctx, "set-property", "--runtime", unit, "IPAddressAllow="); err != nil {
			failed = append(failed, fmt.Sprintf("%s: set-property: %s: %v", unit, strings.TrimSpace(out), err))
			continue
		}
		e.logf("egress: %s: applied the slice's allow to %s", slice, unit)
	}
	if len(failed) > 0 {
		return fmt.Errorf("applying it to the slice's running units failed: %s", strings.Join(failed, "; "))
	}
	return nil
}

// closeByRestart finishes a revoke that emptied slice, outside an Assert
// (the sweep's reset of a slice it cannot name): reach, as a revoke to
// empty, under claims when the asserter is (UnderClaims).
func (e *EgressAsserter) closeByRestart(ctx context.Context, slice string, rep *EgressReport) error {
	return e.reach(ctx, "", slice, true, true, e.UnderClaims, rep)
}

// restartRunning closes a revoke by restarting each service running in
// slice with try-restart, and the report's Detail says so: systemd may
// leave a running unit's filter as it was (runs 20261025T164418-7a14fe,
// 20261025T173953-8a3366).
//
// What runs in the slice is read from cgroupfs (sliceRunningServices):
// systemd's ConsistsOf does not list a slice's services (run
// 20261025T165624-7042d3, where it found none and nothing restarted). The
// unit names are the slice's child cgroups as the kernel lists them;
// nothing from a request reaches systemctl. A populated slice in which no
// service can be found, or a restart that leaves the old invocation
// running, is an error and keeps the restart due for the next Assert of
// the slice: a revoke is never reported done while something may still
// run under the old filter.
//
// host is the slice's copy's host ("" when no host is known), for
// RestartGate, which runs before each unit's try-restart.
func (e *EgressAsserter) restartRunning(ctx context.Context, host, slice string, rep *EgressReport) error {
	keepDue := func(err error) error {
		e.keepDueRevoke(slice)
		return err
	}
	if e.CgroupRoot == "" {
		return keepDue(errors.New("revoked, but with no cgroup root the slice's running units cannot be found to restart them"))
	}
	populated, units, err := sliceRunningServices(e.CgroupRoot, slice)
	if err != nil {
		return keepDue(fmt.Errorf("revoked, but the slice's running units could not be read to restart them: %v", err))
	}
	if !populated {
		e.clearDue(slice)
		return nil // nothing runs under the old filter
	}
	if len(units) == 0 {
		return keepDue(errors.New("revoked, but the slice runs something that is not a service, so it cannot be restarted"))
	}
	var failed []string
	for _, unit := range units {
		if strings.HasPrefix(unit, "-") {
			failed = append(failed, fmt.Sprintf("%q: not a unit name", unit))
			continue
		}
		if e.RestartAllowed != nil {
			if err := e.RestartAllowed(ctx); err != nil {
				return keepDue(err)
			}
		}
		// The gate's owner registration is held across the try-restart and
		// released as soon as it returns, on every path (P1-1 ruling).
		release, err := e.restartGate(ctx, host, slice, unit)
		if err != nil {
			failed = append(failed, fmt.Sprintf("%s: not restarted: %v", unit, err))
			continue
		}
		inv, invErr := e.Systemctl(ctx, "show", "-p", "InvocationID", "--value", unit)
		out, err := e.Systemctl(ctx, "try-restart", unit)
		release()
		if err != nil {
			// A restart whose start fails (a claim unit's start without a
			// reservation, say) still ended the old invocation, and that
			// is what closes the address. Only readings prove it: both
			// InvocationIDs read, non-empty and different, or the unit
			// read inactive or failed. A failed read proves nothing.
			after, afterErr := e.Systemctl(ctx, "show", "-p", "InvocationID", "--value", unit)
			now, nowErr := e.Systemctl(ctx, "show", "-p", "ActiveState", "--value", unit)
			before, later := strings.TrimSpace(inv), strings.TrimSpace(after)
			gone := (invErr == nil && afterErr == nil && before != "" && later != before) ||
				(nowErr == nil && (strings.TrimSpace(now) == "inactive" || strings.TrimSpace(now) == "failed"))
			if !gone {
				failed = append(failed, fmt.Sprintf("%s: try-restart: %s: %v", unit, strings.TrimSpace(out), err))
				continue
			}
			e.logf("egress: %s: restarted %s to close its revoke; its start failed: %s: %v", slice, unit, strings.TrimSpace(out), err)
			continue
		}
		e.logf("egress: %s: restarted %s to close its revoke", slice, unit)
	}
	if len(failed) > 0 {
		return keepDue(fmt.Errorf("revoked, but restarting the slice's units failed: %s", strings.Join(failed, "; ")))
	}
	e.clearDue(slice)
	if rep.Detail == "" {
		rep.Detail = egressRestarted
	} else {
		rep.Detail += "; " + egressRestarted
	}
	return nil
}

// restartGate is RestartGate before a try-restart of unit, or nothing when
// none is wired: an asserter with no control service behind it (tests;
// production's is wired by bindEgressFence). Called on every restart, so
// TestBinaryUnitStartsPassTheJITOwnerGate sees it precede each one.
// release is never nil.
func (e *EgressAsserter) restartGate(ctx context.Context, host, slice, unit string) (release func(), err error) {
	if e.RestartGate == nil {
		return func() {}, nil
	}
	release, err = e.RestartGate(ctx, host, slice, unit)
	if release == nil {
		release = func() {}
	}
	return release, err
}

// isRestartDue says whether slice still owes a revoke to its running
// services.
func (e *EgressAsserter) isRestartDue(slice string) bool { return e.dueOf(slice) == dueRevoke }

func (e *EgressAsserter) dueOf(slice string) egressDue {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.ensureDueLoadedLocked()
	return e.due[slice]
}

// setDue records what slice owes, in memory whatever happens and in
// DueDir: its file written for a grant or revoke (every time, so a record
// an earlier write failed to keep is kept now), removed for dueNone. The
// error is the file's.
func (e *EgressAsserter) setDue(slice string, d egressDue) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.ensureDueLoadedLocked()
	if d == dueNone {
		delete(e.due, slice)
	} else {
		if e.due == nil {
			e.due = map[string]egressDue{}
		}
		e.due[slice] = d
	}
	return e.persistDueLocked(slice, d)
}

// mayHold says whether slice may hold an allow as far as this asserter
// knows: it owes its running services a change (due: recorded before any
// write, so a write whose outcome is unknown counts), or its last
// successful read-back held something (heldSome). A fresh asserter knows
// nothing of a slice.
func (e *EgressAsserter) mayHold(slice string) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.ensureDueLoadedLocked()
	return e.due[slice] != dueNone || e.heldSome[slice]
}

// startMayHold decides a start whose read of slice failed with nothing
// wanted: refuse when this asserter knows the slice may hold an allow
// (mayHold), or when the slice's runtime drop-in sets one or cannot be
// read; otherwise go ahead. why says which.
func (e *EgressAsserter) startMayHold(slice string) (why string, refuse bool) {
	if e.mayHold(slice) {
		return "this control service saw the slice hold an allow, or owes it a change", true
	}
	held, err := e.sliceAllowOnDisk(slice)
	switch {
	case err != nil:
		return "its runtime allow drop-in could not be read: " + err.Error(), true
	case held:
		return "its runtime allow drop-in sets an allow", true
	}
	return "nothing is wanted and no allow is known or on disk", false
}

func (e *EgressAsserter) setHeldSome(slice string, some bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if !some {
		delete(e.heldSome, slice)
		return
	}
	if e.heldSome == nil {
		e.heldSome = map[string]bool{}
	}
	e.heldSome[slice] = true
}

// heldUncertain says what the report's Allowed is worth when the slice
// could not be read after a write.
func heldUncertain(readBefore bool) string {
	if readBefore {
		return "what the slice holds is as read before the write and may have changed"
	}
	return "what the slice holds is not known"
}

// Reports is a copy of every host's last report.
func (e *EgressAsserter) Reports() map[string]EgressReport {
	if e == nil {
		return nil
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	out := make(map[string]EgressReport, len(e.reports))
	for h, r := range e.reports {
		r.Allowed = slices.Clone(r.Allowed)
		r.Refused = slices.Clone(r.Refused)
		out[h] = r
	}
	return out
}

// desired validates a policy's entries in order: egressaddr.ParseEntry,
// then egressaddr.AllowedPrefix, then overlapping none of the box's own
// addresses (#1357: an entry may be a prefix, and IPAddressAllow beats
// IPAddressDeny, so a prefix holding one cannot be carved out). It returns
// each entry's own prefix to write, never widened or masked, sorted, and a
// refusal per entry refused. More than egressaddr.MaxAllow address and
// prefix entries accepted closes them all, as does more than
// egressaddr.MaxHeld with names' addresses counted, and tooMany says so. When the box's addresses cannot be read,
// no entry is accepted: an allow that might name the box itself is never
// written.
//
// A name token (#1732, egressaddr.SplitNameToken: "<name>=<addr>,...") is
// the addresses the agent resolved for a name the operator granted. Root
// never resolves anything: it takes the token's addresses as written, and
// holds each to every rule an address entry meets, and to two more: it is
// a single address, never a prefix, and a name opens at most
// egressaddr.MaxPerName of them. A token whose name is not a stored name
// is refused whole.
func (e *EgressAsserter) desired(host string, allow []string) (want []netip.Prefix, refused []string, tooMany string) {
	local, lerr := e.localAddrs()
	if lerr != nil {
		e.logf("egress: %s: this box's addresses: %v; every entry is closed", host, lerr)
	}
	seen := map[netip.Prefix]bool{}
	// one judges one address or prefix s; label prefixes its refusals (a
	// name token's name), and single requires a single address.
	one := func(s, label string, single bool) {
		p, err := egressaddr.ParseEntry(s)
		if err == nil && seen[p] {
			return
		}
		if err == nil {
			seen[p] = true
			err = egressaddr.AllowedPrefix(p)
		}
		if err == nil && single && !p.IsSingleIP() {
			err = fmt.Errorf("%s is a range. a name opens single addresses only", s)
		}
		if err != nil {
			// egressaddr's errors already name the entry.
			refused = append(refused, label+err.Error())
			return
		}
		if lerr != nil {
			refused = append(refused, label+s+": this box's addresses could not be read")
			return
		}
		if lp, ok := overlapsLocal(p, local); ok {
			if p.IsSingleIP() {
				refused = append(refused, fmt.Sprintf("%s%s: this box has an address in %s", label, s, lp))
			} else {
				refused = append(refused, fmt.Sprintf("%s%s: overlaps an address or range of this box (%s)", label, s, lp))
			}
			return
		}
		want = append(want, p)
	}
	// Address and prefix entries first, so their count, and the cap on it,
	// never depends on where name tokens sit in the column or what they
	// hold: a name's address already seen as an entry is that entry.
	entries := 0
	var tokens []string
	for _, s := range allow {
		s = strings.TrimSpace(s)
		if s == "" {
			continue
		}
		if _, _, isName := egressaddr.SplitNameToken(s); isName {
			tokens = append(tokens, s)
			continue
		}
		before := len(want)
		one(s, "", false)
		entries += len(want) - before
	}
	// Then each name once, its tokens' addresses together (a name written
	// twice is one name), at most MaxPerName distinct addresses.
	var names []string
	byName := map[string][]string{}
	for _, s := range tokens {
		name, addrs, _ := egressaddr.SplitNameToken(s)
		if !egressaddr.ValidStoredName(name) {
			refused = append(refused, fmt.Sprintf("%q is not a valid host name", name))
			continue
		}
		if _, ok := byName[name]; !ok {
			names = append(names, name)
		}
		for _, a := range addrs {
			if a = strings.TrimSpace(a); a != "" && !slices.Contains(byName[name], a) {
				byName[name] = append(byName[name], a)
			}
		}
		if byName[name] == nil {
			byName[name] = []string{}
		}
	}
	for _, name := range names {
		addrs := byName[name]
		if len(addrs) > egressaddr.MaxPerName {
			refused = append(refused, fmt.Sprintf("%s: resolved to %d addresses, more than %d; the rest are closed", name, len(addrs), egressaddr.MaxPerName))
			addrs = addrs[:egressaddr.MaxPerName]
		}
		for _, a := range addrs {
			one(a, name+": ", true)
		}
	}
	if entries > egressaddr.MaxAllow {
		return nil, refused, fmt.Sprintf("the policy has more than %d addresses (%d); every one is closed", egressaddr.MaxAllow, entries)
	}
	if len(want) > egressaddr.MaxHeld {
		return nil, refused, fmt.Sprintf("the policy and its names hold more than %d addresses (%d); every one is closed", egressaddr.MaxHeld, len(want))
	}
	slices.SortFunc(want, comparePrefix)
	return want, refused, ""
}

// heldSet is a slice's IPAddressAllow as read back: a set of masked
// prefixes, and any token that did not parse.
type heldSet struct {
	set     map[netip.Prefix]bool
	unknown []string
}

// readBack reads the slice's own IPAddressAllow. systemd prints it in
// its own form (its order, a bare address or /32, IPv6 written its way),
// so each token is parsed: a bare address is its full-length prefix.
func (e *EgressAsserter) readBack(ctx context.Context, slice string) (heldSet, error) {
	out, err := e.Systemctl(ctx, "show", "-p", "IPAddressAllow", "--value", slice)
	if err != nil {
		return heldSet{}, fmt.Errorf("%s: %v", strings.TrimSpace(out), err)
	}
	h := heldSet{set: map[netip.Prefix]bool{}}
	for _, tok := range strings.Fields(out) {
		if p, ok := parseHeld(tok); ok {
			h.set[p] = true
		} else {
			h.unknown = append(h.unknown, tok)
		}
	}
	e.setHeldSome(slice, !h.equal(nil))
	return h, nil
}

func parseHeld(tok string) (netip.Prefix, bool) {
	if strings.Contains(tok, "/") {
		p, err := netip.ParsePrefix(tok)
		if err != nil {
			return netip.Prefix{}, false
		}
		return p.Masked(), true
	}
	a, err := netip.ParseAddr(tok)
	if err != nil || a.Zone() != "" {
		return netip.Prefix{}, false
	}
	return netip.PrefixFrom(a, a.BitLen()), true
}

// removes is true when writing want would take away something the slice
// holds: an entry not in want, or a token that did not parse.
func (h heldSet) removes(want []netip.Prefix) bool {
	if len(h.unknown) > 0 {
		return true
	}
	for p := range h.set {
		if !slices.Contains(want, p) {
			return true
		}
	}
	return false
}

// equal is true when the slice holds exactly want; a token that did not
// parse makes it unequal.
func (h heldSet) equal(want []netip.Prefix) bool {
	if len(h.unknown) > 0 || len(h.set) != len(want) {
		return false
	}
	for _, p := range want {
		if !h.set[p] {
			return false
		}
	}
	return true
}

// addrs is the held list for the report: a full-length prefix as its
// bare address, anything else as systemd printed it, sorted.
func (h heldSet) addrs() []string {
	ps := make([]netip.Prefix, 0, len(h.set))
	for p := range h.set {
		ps = append(ps, p)
	}
	slices.SortFunc(ps, comparePrefix)
	var out []string
	for _, p := range ps {
		if p.IsSingleIP() {
			out = append(out, p.Addr().String())
		} else {
			out = append(out, p.String())
		}
	}
	return append(out, slices.Sorted(slices.Values(h.unknown))...)
}

func (h heldSet) text() string {
	if s := h.addrs(); len(s) > 0 {
		return strings.Join(s, " ")
	}
	return "nothing"
}

func prefixesText(ps []netip.Prefix) string {
	if len(ps) == 0 {
		return "nothing"
	}
	s := make([]string, len(ps))
	for i, p := range ps {
		s[i] = p.String()
	}
	return strings.Join(s, " ")
}

// comparePrefix is the stored order (egressaddr.ComparePrefix), so root
// writes and reports an allow in the order the policy holds it.
func comparePrefix(a, b netip.Prefix) int { return egressaddr.ComparePrefix(a, b) }

func (e *EgressAsserter) readSource(ctx context.Context, host string) (EgressPolicy, error) {
	if e.Source == nil {
		return EgressPolicy{}, errors.New("no egress source")
	}
	return e.Source(ctx, host)
}

func (e *EgressAsserter) localAddrs() ([]netip.Prefix, error) {
	if e.LocalAddrs == nil {
		return nil, errors.New("no way to list them")
	}
	return e.LocalAddrs()
}

// lockSlice serialises Asserts of one host, the source read included, so
// the last write is always from the last read. It is keyed by the slice,
// not the host, so the sweep's reset of a slice it cannot name waits for
// an Assert of that slice's host and sees the name that Assert recorded.
// The slice is always the copy's (CopySliceOf at every call): one
// identity per copy, whichever of its slices is acted on (spec §6.5).
func (e *EgressAsserter) lockSlice(slice string) func() {
	e.mu.Lock()
	if e.busy == nil {
		e.busy = map[string]*sync.Mutex{}
	}
	m := e.busy[slice]
	if m == nil {
		m = &sync.Mutex{}
		e.busy[slice] = m
	}
	e.mu.Unlock()
	m.Lock()
	return m.Unlock
}

func (e *EgressAsserter) cached(host string) (EgressPolicy, bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	p, ok := e.last[host]
	return p, ok
}

func (e *EgressAsserter) remember(host string, p EgressPolicy) {
	p.Allow = slices.Clone(p.Allow)
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.last == nil {
		e.last = map[string]EgressPolicy{}
	}
	e.last[host] = p
}

func (e *EgressAsserter) record(host string, r EgressReport) {
	if len(r.Allowed) == 0 && len(r.Refused) == 0 && r.State == "" && r.Detail == "" {
		// Nothing to say names no tenant either: a host with no policy
		// reports {} as on main.
		r.Account, r.App = "", ""
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.reports == nil {
		e.reports = map[string]EgressReport{}
	}
	if e.names == nil { // seedNames may have made it already
		e.names = map[string]string{}
	}
	e.reports[host] = r
	e.names[provision.InstanceID(host)] = host
}

// Loop names slices from Hosts once (an error is logged, and the sweep
// goes on with the names Assert records), sweeps at once, then sweeps
// every `every` until ctx is done. Production's `every` is 30 s.
func (e *EgressAsserter) Loop(ctx context.Context, every time.Duration) {
	if e == nil {
		return
	}
	e.seedNames()
	e.Sweep(ctx)
	if every <= 0 {
		return
	}
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			e.Sweep(ctx)
		}
	}
}

// seedNames records a host for each instance id Hosts lists. Two hosts
// with one id are a conflict, never the same host: that id stays
// unnamed until an Assert names it.
func (e *EgressAsserter) seedNames() {
	if e.Hosts == nil {
		return
	}
	hosts, err := e.Hosts()
	if err != nil {
		e.logf("egress: naming slices: %v", err)
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.names == nil {
		e.names = map[string]string{}
	}
	seen := map[string]string{}
	for _, h := range hosts {
		if !provision.ValidHostShape(h) {
			continue
		}
		id := provision.InstanceID(h)
		if prev, ok := seen[id]; ok && prev != h {
			seen[id] = ""
			continue
		}
		seen[id] = h
	}
	for id, h := range seen {
		if _, known := e.names[id]; !known {
			e.names[id] = h
		}
	}
}

// egressSweepKey carries one Sweep's id in the context of its Asserts.
type egressSweepKey struct{}

// egressSweeps numbers sweeps, from 1, across every asserter.
var egressSweeps atomic.Uint64

// EgressSweep reports which Sweep ctx belongs to. Every Assert one sweep
// makes carries the same id, so a source can read once per sweep and
// answer every host from that read; an Assert from anywhere else (a
// start path, POST /egress) carries none, and a source reads afresh.
func EgressSweep(ctx context.Context) (id uint64, ok bool) {
	id, ok = ctx.Value(egressSweepKey{}).(uint64)
	return id, ok
}

// Sweep asserts every populated per-host slice once. A slice is named
// by its instance id: a host Assert or Hosts recorded for it, or, for an
// id that is not hashed, the id itself. A slice it cannot name is
// closed. It reads cgroupfs and asks Source, which reads no store.
//
// A capped worker's slice is named by its copy's host (hostOf), and an
// Assert of a host covers every slice of its copy, so a host is asserted
// once a sweep however many of its slices are populated: the sweep never
// resets a worker slice or restarts its workers because it took a named
// copy's sibling for an orphan (process sizes, spec §4 anti-goal 3).
//
// That is all anti-goal 3 rules out. A named host's worker slices follow
// the host's policy exactly as its own slice does (spec §6.4): a policy
// that is closed, or revoked, or cannot be read with none remembered,
// resets every slice of the copy and nudges or restarts what runs in
// each by the usual rules (reach). Sparing the worker there would leave
// it an address its web has just lost.
//
// It reads DueDir first, so a change an earlier control service wrote but
// did not finish is finished by the Assert of its slice (the first sweep
// runs as Loop starts); a slice that owes a change and in which nothing
// runs owes nothing more (dischargeIdle).
func (e *EgressAsserter) Sweep(ctx context.Context) {
	if e == nil {
		return
	}
	if e.CgroupRoot == "" {
		e.logf("egress: sweep: no cgroup root")
		return
	}
	populated, err := populatedHostSlices(e.CgroupRoot)
	if err != nil {
		e.logf("egress: sweep: %v", err)
		return
	}
	e.reloadDue()
	ctx = context.WithValue(ctx, egressSweepKey{}, egressSweeps.Add(1))
	swept := map[string]bool{}
	for _, slice := range populated {
		if ctx.Err() != nil {
			return
		}
		host, ok := e.hostOf(slice)
		if !ok {
			if host, ok = e.closeUnnamed(ctx, slice); !ok {
				continue
			}
		}
		if swept[host] {
			continue // asserted already, with this slice among its copy's
		}
		swept[host] = true
		e.noteSweep(host, e.Assert(ctx, host))
	}
	e.mu.Lock()
	for h := range e.failing {
		if !swept[h] {
			delete(e.failing, h)
		}
	}
	e.mu.Unlock()
	for _, slice := range e.dueSlices() {
		if ctx.Err() != nil {
			return
		}
		if !slices.Contains(populated, slice) {
			e.dischargeIdle(slice)
		}
	}
}

// dischargeIdle drops what slice owes when nothing runs in it: no running
// service holds an old filter, and a unit started later compiles its
// filter from the slice as it is. It holds the lock of the slice's copy
// from reading that nothing runs to clearing what is owed, so a start
// path's Assert, or a capped worker's start in this very slice, finishes
// first or waits; a slice found running again is left for the next
// sweep's Assert. What is owed stays per physical slice.
func (e *EgressAsserter) dischargeIdle(slice string) {
	unlock := e.lockSlice(CopySliceOf(slice))
	defer unlock()
	if e.dueOf(slice) == dueNone {
		return
	}
	populated, _, err := sliceRunningServices(e.CgroupRoot, slice)
	if err != nil {
		e.logf("egress: %s: the change it owes stays owed: %v", slice, err)
		return
	}
	if populated {
		return
	}
	if e.afterIdleObserved != nil {
		e.afterIdleObserved()
	}
	e.clearDue(slice)
}

// ForgetSlice drops what this asserter keeps for one physical slice that
// is going away (a worker slice's teardown, spec §6.6): the change it
// owes, with its file in DueDir, and whether it was last read holding an
// allow. The caller holds the copy's lock (LockCopy) and has proven the
// slice empty, so no running service is owed anything. Only a worker
// slice is forgotten: a copy's slice is never torn down, and what it owes
// stays owed. A nil asserter keeps nothing.
func (e *EgressAsserter) ForgetSlice(slice string) {
	if e == nil {
		return
	}
	if _, _, ok := ParseWorkerSliceName(slice); !ok {
		return
	}
	e.clearDue(slice)
	e.setHeldSome(slice, false)
}

// hostOf names a slice, or reports false. The name must give the slice
// back through SliceName, so an Assert of it acts on this slice.
//
// A capped worker's slice (ParseWorkerSliceName) is named by its copy's
// host: its decoded instance id is resolved exactly as a copy's slice's
// is, and the host must give the slice back through WorkerSliceNameOf, so
// an Assert of that host, which lists the copy's slices by the same name,
// acts on this slice. One whose host cannot be named (a deleted app, a
// stray, a hashed id after a restart) reports false and is closed as an
// unnamed copy's slice is.
func (e *EgressAsserter) hostOf(slice string) (string, bool) {
	if iid, worker, ok := ParseWorkerSliceName(slice); ok {
		host, ok := e.hostOfID(iid)
		if !ok || WorkerSliceNameOf(provision.InstanceID(host), worker) != slice {
			return "", false
		}
		return host, true
	}
	esc, ok := strings.CutPrefix(slice, hostSlicePrefix)
	if !ok {
		return "", false
	}
	if esc, ok = strings.CutSuffix(esc, ".slice"); !ok {
		return "", false
	}
	id, ok := Unescape(esc)
	if !ok {
		return "", false
	}
	host, ok := e.hostOfID(id)
	if !ok || SliceName(host) != slice {
		return "", false
	}
	return host, true
}

// hostOfID is the host recorded for a decoded instance id, or, for an id
// that is not hashed and has no record, the id itself. An id two hosts
// share, or one that is no host, reports false.
func (e *EgressAsserter) hostOfID(id string) (string, bool) {
	e.mu.Lock()
	host, known := e.names[id]
	e.mu.Unlock()
	if !known && !strings.HasPrefix(id, "_") {
		host = id
	}
	if host == "" || !provision.ValidHostShape(host) {
		return "", false
	}
	return host, true
}

// closeUnnamed resets the allow of a slice no host is known for, and
// only when it holds something: an allow is never left open on a guess,
// and a slice holding nothing is never written. It holds the lock of
// the slice's copy and names it again first, so an Assert that just
// named it wins: then it returns that host for the sweep to assert. An
// unnamed worker slice is closed exactly as an unnamed copy's slice.
func (e *EgressAsserter) closeUnnamed(ctx context.Context, slice string) (string, bool) {
	unlock := e.lockSlice(CopySliceOf(slice))
	defer unlock()
	if host, ok := e.hostOf(slice); ok {
		return host, true
	}
	held, err := e.readBack(ctx, slice)
	if err != nil {
		e.logf("egress: %s: no host for this slice; read back: %v; nothing written", slice, err)
		return "", false
	}
	if held.equal(nil) {
		// A restart an earlier sweep's reset still owes is retried here,
		// where the slice already reads empty.
		if e.isRestartDue(slice) {
			if err := e.closeByRestart(ctx, slice, &EgressReport{}); err != nil {
				e.logf("egress: %s: no host for this slice; %v", slice, err)
			}
		}
		return "", false
	}
	// Before the reset, as Assert records it; a file that cannot be
	// written is logged and the reset goes ahead, owed in memory.
	if err := e.setDue(slice, dueRevoke); err != nil {
		e.logf("egress: %s: no host for this slice; recording the revoke it will owe in %s: %v; resetting it all the same", slice, e.DueDir, err)
	}
	if out, err := e.Systemctl(ctx, "set-property", "--runtime", slice, "IPAddressAllow="); err != nil {
		e.logf("egress: %s: no host for this slice; closing its allow: set-property: %s: %v", slice, strings.TrimSpace(out), err)
		return "", false
	}
	held, err = e.readBack(ctx, slice)
	switch {
	case err != nil:
		e.logf("egress: %s: no host for this slice; read back after closing its allow: %v", slice, err)
	case !held.equal(nil):
		e.logf("egress: %s: no host for this slice; after closing its allow the slice holds %s", slice, held.text())
	default:
		e.logf("egress: %s: no host for this slice; its allow is closed", slice)
		if err := e.closeByRestart(ctx, slice, &EgressReport{}); err != nil {
			e.logf("egress: %s: no host for this slice; %v", slice, err)
		}
	}
	return "", false
}

// noteSweep counts a host's failing sweeps in a row and logs the streak
// on every sweep from the third.
func (e *EgressAsserter) noteSweep(host string, err error) {
	e.mu.Lock()
	if e.failing == nil {
		e.failing = map[string]int{}
	}
	if err == nil {
		delete(e.failing, host)
		e.mu.Unlock()
		return
	}
	e.failing[host]++
	n := e.failing[host]
	e.mu.Unlock()
	if n >= egressFailingSweeps {
		e.logf("egress: %s: failing for %d sweeps in a row: %v", host, n, err)
	}
}

func (e *EgressAsserter) logf(format string, args ...any) {
	if e.Logf != nil {
		e.Logf(format, args...)
	}
}
