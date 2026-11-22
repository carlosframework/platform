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
	"net/netip"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/carlosframework/platform/internal/demo"
	"github.com/carlosframework/platform/internal/egressaddr"
	"github.com/carlosframework/platform/internal/provision"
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

// Assert brings host's slice to its policy and records the report. It
// returns an error only when the slice could not be read or written, or
// a write did not hold. A read that fails with nothing wanted writes
// nothing (no difference is established) and is an error, so the caller
// and the loop retry; with an allow wanted, the allow is written and the
// read after it decides. A policy that cannot be read or vouched for is
// not an error: the slice is closed (or kept at the last policy read) and
// the report says why. The sweep and POST /egress use it; start paths use
// AssertStart.
func (e *EgressAsserter) Assert(ctx context.Context, host string) error {
	return e.assert(ctx, host, false)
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
	return e.assert(ctx, host, true)
}

func (e *EgressAsserter) assert(ctx context.Context, host string, start bool) error {
	if e == nil {
		return nil
	}
	if !provision.ValidHostShape(host) {
		return fmt.Errorf("%q is not a host", host)
	}
	slice := SliceName(host)
	unlock := e.lockSlice(slice)
	defer unlock()

	var rep EgressReport
	pol, err := e.readSource(ctx, host)
	// Demo boxes do not use this asserter. On an ordinary root, only a
	// successful existing registry read adds the demo refusal; read errors
	// retain the ordinary fallback below.
	if start && err == nil && pol.Closed == demo.ErrPolicy.Error() {
		return demo.ErrPolicy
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

	// Under host claims every write is a reset, and a claim unit's start
	// refuses drop-ins it did not write, so its revokes restart (reach).
	claims := e.UnderClaims || pol.Closed == EgressUnderClaims
	var want []netip.Prefix
	if pol.Closed != "" {
		if rep.State == "" {
			rep.State, rep.Detail = pol.Closed, pol.Detail
		}
	} else {
		var tooMany string
		want, rep.Refused, tooMany = e.desired(host, pol.Allow)
		if tooMany != "" && rep.State == "" {
			rep.State, rep.Detail = EgressUnreadable, tooMany
		}
	}

	held, readErr := e.readBack(ctx, slice)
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
				if err := e.reach(ctx, slice, revoke, revoke && len(want) == 0, claims, &rep); err != nil {
					rep.State, rep.Detail = EgressFailing, err.Error()
					e.record(host, rep)
					e.logf("egress: %s: %v", slice, err)
					return fmt.Errorf("%s: %v", slice, err)
				}
			}
			e.record(host, rep)
			return nil
		}
	}
	readBefore := readErr == nil
	fail := func(detail string) error {
		rep.State, rep.Detail = EgressFailing, detail
		e.record(host, rep)
		e.logf("egress: %s: %s", slice, detail)
		return fmt.Errorf("%s: %s", slice, detail)
	}
	if !readBefore {
		if len(want) == 0 {
			// No difference is established and nothing is wanted: a
			// reset written blind would leave a runtime override on a
			// slice that may hold nothing. The caller and the loop retry,
			// and a revoke lands as soon as the slice can be read.
			detail := "read back: " + readErr.Error() + "; nothing written"
			if start {
				why, refuse := e.startMayHold(slice)
				if !refuse {
					_ = fail(detail) // recorded and logged; the loop retries
					e.logf("egress: %s: starting anyway: %s", slice, why)
					return nil
				}
				detail += "; refusing the start: " + why
			}
			return fail(detail)
		}
		// An allow is wanted: write it, and the read after it decides.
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
	owe := dueGrant
	if !readBefore || held.removes(want) || e.dueOf(slice) == dueRevoke {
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
	if out, err := e.Systemctl(ctx, args...); err != nil {
		detail := fmt.Sprintf("set-property: %s: %v", strings.TrimSpace(out), err)
		// The write may have changed the slice in part: read it once more.
		after, rerr := e.readBack(ctx, slice)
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
	rep.Allowed = held.addrs()
	if !held.equal(want) {
		return fail(fmt.Sprintf("after the write the slice holds %s, not %s", held.text(), prefixesText(want)))
	}
	e.logf("egress: %s: allow is now %s", slice, prefixesText(want))
	revoke := e.dueOf(slice) == dueRevoke
	if err := e.reach(ctx, slice, revoke, revoke && len(want) == 0, claims, &rep); err != nil {
		return fail(err.Error())
	}
	e.record(host, rep)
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
func (e *EgressAsserter) reach(ctx context.Context, slice string, revoke, emptied, claims bool, rep *EgressReport) error {
	if revoke && claims {
		return e.restartRunning(ctx, slice, rep)
	}
	if emptied {
		parent, err := e.readBack(ctx, InstancesSlice)
		if err != nil {
			e.logf("egress: %s: %s: read back: %v; restarting the slice's units to close its revoke", slice, InstancesSlice, err)
		}
		if err != nil || parent.equal(nil) {
			return e.restartRunning(ctx, slice, rep)
		}
	}
	err := e.nudgeRunning(ctx, slice)
	if err == nil {
		e.clearDue(slice)
		return nil
	}
	if revoke {
		e.logf("egress: %s: %v; restarting the slice's units to close its revoke", slice, err)
		return e.restartRunning(ctx, slice, rep)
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
	return e.reach(ctx, slice, true, true, e.UnderClaims, rep)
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
func (e *EgressAsserter) restartRunning(ctx context.Context, slice string, rep *EgressReport) error {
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
		inv, invErr := e.Systemctl(ctx, "show", "-p", "InvocationID", "--value", unit)
		if out, err := e.Systemctl(ctx, "try-restart", unit); err != nil {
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
// refusal per entry refused. More than egressaddr.MaxAllow accepted closes
// them all, and tooMany says so. When the box's addresses cannot be read,
// no entry is accepted: an allow that might name the box itself is never
// written.
func (e *EgressAsserter) desired(host string, allow []string) (want []netip.Prefix, refused []string, tooMany string) {
	local, lerr := e.localAddrs()
	if lerr != nil {
		e.logf("egress: %s: this box's addresses: %v; every entry is closed", host, lerr)
	}
	seen := map[netip.Prefix]bool{}
	for _, s := range allow {
		s = strings.TrimSpace(s)
		if s == "" {
			continue
		}
		p, err := egressaddr.ParseEntry(s)
		if err == nil && seen[p] {
			continue
		}
		if err == nil {
			seen[p] = true
			err = egressaddr.AllowedPrefix(p)
		}
		if err != nil {
			// egressaddr's errors already name the entry.
			refused = append(refused, err.Error())
			continue
		}
		if lerr != nil {
			refused = append(refused, s+": this box's addresses could not be read")
			continue
		}
		if lp, ok := overlapsLocal(p, local); ok {
			if p.IsSingleIP() {
				refused = append(refused, fmt.Sprintf("%s: this box has an address in %s", s, lp))
			} else {
				refused = append(refused, fmt.Sprintf("%s: overlaps an address or range of this box (%s)", s, lp))
			}
			continue
		}
		want = append(want, p)
	}
	if len(want) > egressaddr.MaxAllow {
		return nil, refused, fmt.Sprintf("the policy has more than %d addresses (%d); every one is closed", egressaddr.MaxAllow, len(want))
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
// filter from the slice as it is. It holds the slice's lock, so a start
// path's Assert of it finishes first; a slice found running again is left
// for the next sweep's Assert.
func (e *EgressAsserter) dischargeIdle(slice string) {
	unlock := e.lockSlice(slice)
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
	e.clearDue(slice)
}

// hostOf names a slice, or reports false. The name must give the slice
// back through SliceName, so an Assert of it acts on this slice.
func (e *EgressAsserter) hostOf(slice string) (string, bool) {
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
	e.mu.Lock()
	host, known := e.names[id]
	e.mu.Unlock()
	if !known && !strings.HasPrefix(id, "_") {
		host = id
	}
	if host == "" || !provision.ValidHostShape(host) || SliceName(host) != slice {
		return "", false
	}
	return host, true
}

// closeUnnamed resets the allow of a slice no host is known for, and
// only when it holds something: an allow is never left open on a guess,
// and a slice holding nothing is never written. It holds the slice's
// lock and names it again first, so an Assert that just named it wins:
// then it returns that host for the sweep to assert.
func (e *EgressAsserter) closeUnnamed(ctx context.Context, slice string) (string, bool) {
	unlock := e.lockSlice(slice)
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
