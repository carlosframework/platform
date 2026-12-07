package host

// The box-side half of rootfs placement (rootfs apps spec §5.7, Plan 2
// Task 8). A rootfs row runs only on a box where every box-local rule
// holds (RootfsBoxReady: claim control off, nested-ready, the rootfs probe
// passed on this boot, overlap swaps on) and whose ownership holds for the
// row's account (OwnBoxAllowed: a single-tenant deployment, or a fleet box
// whose fleet's owner record names that account). The status snapshot
// publishes the box-local half as rootfs_ready; the console checks the
// ownership half itself.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/instancectl"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/status"
)

// RootfsBoxFacts is what the box knows that decides whether a rootfs row may run here (spec §5.7).
type RootfsBoxFacts struct {
	NestedReady   bool   // the nested gate passes: instancefs.SelfCheck, the three nosymfollow mounts, the control service's /ready
	RootfsReady   bool   // the control service's /ready/rootfs answered 204 this boot
	RootfsBlocked string // the first failing rootfs probe line's Check when RootfsReady is false
	SingleTenant  bool   // CARLOS_DEPLOYMENT_SINGLE_TENANT=1
	Fleet         string // CARLOS_FLEET; "" on a platform box
	Pools         string // CARLOS_POOLS, so the refusal can say a pool is not ownership
	ClaimControl  bool   // host lifecycle claim control is armed: rootfs launches are not built under it
	OverlapSwaps  bool   // swapArming's answer (rollout.go): CARLOS_SWAP=overlap with generations and their containment on
	// FleetOwner reports whether acct owns Fleet (the console-written record at release.FleetOwnerKey). nil on a non-fleet box.
	FleetOwner func(acct string) (bool, error)
}

// ErrRootfsPlacement wraps every refusal of this file.
var ErrRootfsPlacement = errors.New("rootfs placement refused")

// The approved copy this file speaks (docs/superpowers/plans/2026-10-24-rootfs-apps-copy.md).
const (
	// RFS-2-C01
	rootfsNotNestedText = "rootfs instances need nested isolation, and this box does not have it yet"
	// RFS-2-C02; the control service's 503 (internal/instancectl/rootfs.go)
	// carries the same text.
	rootfsProbeNotPassedText = "this box has not passed the rootfs isolation probe on this boot (%s)"
	// RFS-2-C03
	rootfsSharedBoxText = "rootfs instances run only on a customer's own boxes. this box is shared: it is not a fleet box and the deployment is not single-tenant"
	// RFS-2-C04
	rootfsOwnerUnknownText = "this fleet box cannot confirm which account owns its fleet, so it will not start a rootfs instance"
	// RFS-2-C05
	rootfsNotOwnerText = "this instance belongs to an account that does not own this fleet"
	// RFS-2-C06
	rootfsClaimArmedText = "rootfs instances are not started under host lifecycle claim control yet, and this box has it armed"
	// RFS-2-C11
	rootfsNoOverlapText = "rootfs instances need overlap deploys, and this box does not run them: set CARLOS_SWAP=overlap in its host.env"
	// RFS-2-C12
	rootfsPoolBoxText = "rootfs instances run only on a customer's own boxes. a dedicated pool (%s) does not make this box one customer's"
)

// The check words of rootfs_blocked, beside the probe's own line names.
const (
	blockedClaimControl = "claim-control"
	blockedNested       = "nested"
	blockedOverlapSwaps = "overlap-swaps"
	// blockedRootfsProbe stands for a probe that failed with no line to
	// name: no verdict yet, or a control service that did not answer.
	// It is the line the control service itself reports before its first
	// rootfs probe.
	blockedRootfsProbe = "rootfs-probe"
	// The activator's own admission, after the box-local rules (#1761):
	// the overlap scheduler has not armed (yet, or with no refusal code to
	// name; a refused arming publishes rollout.go's code instead, such as
	// failure-book-unreadable), or the startup sweep has not proven every
	// leftover unit gone.
	blockedRolloutUnarmed = "overlap-unarmed"
	blockedStartupSweep   = "startup-sweep"
)

func refusePlacement(text string) error { return fmt.Errorf("%w: %s", ErrRootfsPlacement, text) }

// boxRule is one of RootfsBoxReady's rules, in its order.
type boxRule int

const (
	ruleNone boxRule = iota
	ruleClaimControl
	ruleNested
	ruleRootfsProbe
	ruleOverlapSwaps
)

// firstBoxRule is the first box-local rule f fails, with its check word.
func firstBoxRule(f RootfsBoxFacts) (boxRule, string) {
	switch {
	case f.ClaimControl:
		return ruleClaimControl, blockedClaimControl
	case !f.NestedReady:
		return ruleNested, blockedNested
	case !f.RootfsReady:
		if f.RootfsBlocked == "" {
			return ruleRootfsProbe, blockedRootfsProbe
		}
		return ruleRootfsProbe, f.RootfsBlocked
	case !f.OverlapSwaps:
		return ruleOverlapSwaps, blockedOverlapSwaps
	}
	return ruleNone, ""
}

// RootfsBoxReady is the box-local half (deviation 7): the first failing
// rule, wrapping ErrRootfsPlacement, in this order: claim control armed
// (RFS-2-C06); not nested-ready (RFS-2-C01); rootfs probe not passed
// (RFS-2-C02); overlap swaps not configured (RFS-2-C11). It reads no row,
// so the status snapshot publishes it as rootfs_ready.
func RootfsBoxReady(f RootfsBoxFacts) error {
	switch rule, word := firstBoxRule(f); rule {
	case ruleClaimControl:
		return refusePlacement(rootfsClaimArmedText)
	case ruleNested:
		return refusePlacement(rootfsNotNestedText)
	case ruleRootfsProbe:
		return refusePlacement(fmt.Sprintf(rootfsProbeNotPassedText, word))
	case ruleOverlapSwaps:
		return refusePlacement(rootfsNoOverlapText)
	}
	return nil
}

// rootfsBlockedWord is the closed check word for rootfs_blocked:
// "claim-control", "nested", the failing probe line's Check (or
// "rootfs-probe" when there is none), or "overlap-swaps"; "" when
// RootfsBoxReady is nil.
func rootfsBlockedWord(f RootfsBoxFacts) string {
	_, word := firstBoxRule(f)
	return word
}

// OwnBoxAllowed is the ownership half, for any row, binary or rootfs
// (exported for Plan 4 and the R8 follow-up owner door; #328 v1 does not
// call it): SingleTenant allows; a non-fleet box refuses (RFS-2-C03, or
// RFS-2-C12 naming the pool when Pools is set); a fleet box with no
// FleetOwner, an owner read that fails, or an owner record naming another
// account refuses (RFS-2-C04, RFS-2-C04 with the error, RFS-2-C05). A
// dedicated pool is never ownership: a pool is a placement label, not one
// customer's box. Wraps ErrRootfsPlacement.
func OwnBoxAllowed(f RootfsBoxFacts, rt registry.Route) error {
	if f.SingleTenant {
		return nil
	}
	if f.Fleet == "" {
		if f.Pools != "" {
			return refusePlacement(fmt.Sprintf(rootfsPoolBoxText, f.Pools))
		}
		return refusePlacement(rootfsSharedBoxText)
	}
	if f.FleetOwner == nil {
		return refusePlacement(rootfsOwnerUnknownText)
	}
	ok, err := f.FleetOwner(release.RouteAccount(rt))
	if err != nil {
		return fmt.Errorf("%w: %s: %v", ErrRootfsPlacement, rootfsOwnerUnknownText, err)
	}
	if !ok {
		return refusePlacement(rootfsNotOwnerText)
	}
	return nil
}

// RootfsPlacementAllowed is the box-side half of spec §5.7: nil for a row
// that is not a rootfs row; else RootfsBoxReady(f), then OwnBoxAllowed(f,
// rt). The owner record is read only for a box whose box-local half holds.
func RootfsPlacementAllowed(f RootfsBoxFacts, rt registry.Route) error {
	if rt.Runtime != registry.RuntimeRootfsV1 {
		return nil
	}
	if err := RootfsBoxReady(f); err != nil {
		return err
	}
	return OwnBoxAllowed(f, rt)
}

// The owner record's read bound and cache lifetimes.
const (
	fleetOwnerReadTimeout = 10 * time.Second
	fleetOwnerPositiveTTL = 5 * time.Minute
	fleetOwnerNegativeTTL = 30 * time.Second
)

type fleetOwnerAnswer struct {
	owns  bool
	until time.Time
}

// fleetOwnerCheck reads release.FleetOwnerKey(acct, fleet) from the
// deployment store, bounded by 10 s, cached 5 minutes on a positive answer
// and 30 s on a negative one. The record read is the judged account's own:
// the key is built from acct and the box's fleet, and the record must name
// both, so no other account's record can vouch for a row (bucket records
// are not a tenancy boundary). An os.ErrNotExist-wrapped error is (false,
// nil) and cached as a negative: every Store answers a missing key so, and
// the fleet door answers another account's key with the same 404. A record
// whose Fleet or Account differ from the key is (false, nil). Any other
// error (a 5xx, a timeout, an S3 AccessDenied on a box whose IAM user lacks
// s3:ListBucket, a record that does not parse) is returned and never
// cached, so it is RFS-2-C04 with the error, never a verdict. An account
// that is not one key segment is (false, nil) without a read.
//
// One read per account at a time (final review I2): callers that miss the
// cache while a read of the same account is in flight wait for that read
// and take its answer, so twenty cold wakes of one account are one GET,
// within the budget of 12 GET per hour per account, and an older answer
// can never overwrite a newer one. The cache is checked and the read
// claimed under the one lock, so a caller that arrives after the read
// completed sees the cached answer. A failed read is shared with the
// callers that waited for it and cached for none: the next caller reads
// again.
//
// ctx (Plan 3 Task 7) bounds the caller: the read a caller starts derives
// its deadline from that caller's ctx, and a caller waiting on another's
// read stops waiting when its own ctx ends. A read that ended with its
// starter's ctx is an error like any other: shared with its waiters, cached
// for none.
func fleetOwnerCheck(store release.Store, fleet string, now func() time.Time) func(ctx context.Context, acct string) (bool, error) {
	var mu sync.Mutex
	cache := map[string]fleetOwnerAnswer{}
	inflight := map[string]*fleetOwnerRead{}
	remember := func(acct string, owns bool, ttl time.Duration) {
		mu.Lock()
		cache[acct] = fleetOwnerAnswer{owns: owns, until: now().Add(ttl)}
		mu.Unlock()
	}
	read := func(ctx context.Context, acct string) (bool, error) {
		key := release.FleetOwnerKey(acct, fleet)
		ctx, cancel := context.WithTimeout(ctx, fleetOwnerReadTimeout)
		defer cancel()
		body, _, err := store.Get(ctx, key)
		if errors.Is(err, os.ErrNotExist) {
			remember(acct, false, fleetOwnerNegativeTTL)
			return false, nil
		}
		if err != nil {
			return false, fmt.Errorf("read %s: %w", key, err)
		}
		var rec release.FleetOwner
		if err := json.Unmarshal(body, &rec); err != nil {
			return false, fmt.Errorf("read %s: %w", key, err)
		}
		if rec.Fleet != fleet || rec.Account != acct {
			remember(acct, false, fleetOwnerNegativeTTL)
			return false, nil
		}
		remember(acct, true, fleetOwnerPositiveTTL)
		return true, nil
	}
	return func(ctx context.Context, acct string) (bool, error) {
		if acct == "" || acct == "." || acct == ".." || strings.ContainsAny(acct, `/\`) {
			return false, nil
		}
		mu.Lock()
		if a, ok := cache[acct]; ok && now().Before(a.until) {
			mu.Unlock()
			return a.owns, nil
		}
		if r, ok := inflight[acct]; ok {
			mu.Unlock()
			select {
			case <-r.done:
				return r.owns, r.err
			case <-ctx.Done():
				return false, ctx.Err()
			}
		}
		r := &fleetOwnerRead{done: make(chan struct{})}
		inflight[acct] = r
		mu.Unlock()
		r.owns, r.err = read(ctx, acct)
		mu.Lock()
		delete(inflight, acct)
		mu.Unlock()
		close(r.done)
		return r.owns, r.err
	}
}

// fleetOwnerRead is one account's read in flight: its answer is published
// by closing done, and every caller that waited takes it.
type fleetOwnerRead struct {
	done chan struct{}
	owns bool
	err  error
}

// singleTenantEnv names the deployment-wide setting the console reads too
// (Plan 4), with the same three values.
const singleTenantEnv = "CARLOS_DEPLOYMENT_SINGLE_TENANT"

var singleTenantWarn sync.Once

// singleTenant is CARLOS_DEPLOYMENT_SINGLE_TENANT: "1" is true; "" and "0"
// are false; anything else is false and logged once. No trimming: the
// console parses it exactly so, and the two must agree.
func singleTenant(getenv func(string) string) bool {
	switch v := getenv(singleTenantEnv); v {
	case "1":
		return true
	case "", "0":
		return false
	default:
		singleTenantWarn.Do(func() {
			log.Printf("agent: %s=%q is not \"\", \"0\" or \"1\"; this deployment is treated as not single-tenant", singleTenantEnv, v)
		})
		return false
	}
}

// boxPools is the dedicated pools this box serves, as the provision tick
// reads CARLOS_POOLS (provision.ParseBoxPools), joined by commas: "" when
// it serves the shared pool alone. The shared pool is no dedicated pool,
// so it is left out.
func boxPools(getenv func(string) string) string {
	var named []string
	for _, p := range provision.ParseBoxPools(getenv("CARLOS_POOLS")) {
		if p != "" {
			named = append(named, p)
		}
	}
	return strings.Join(named, ",")
}

// rootfsReadiness is the control client's /ready/rootfs.
type rootfsReadiness interface {
	ReadyRootfs(ctx context.Context) error
}

// errNoRootfsControl is the readiness answer of a box with no control client.
var errNoRootfsControl = errors.New("no instance control channel")

// agentRootfs is the agent's wiring of the facts: built once in RunAgent,
// read live at every check (the wake's placement and the status tick).
type agentRootfs struct {
	nested  func() error // eb.NestedOK
	control rootfsReadiness
	single  bool
	fleet   string // "" unless the fleet identity resolved
	pools   string
	claim   bool
	overlap bool // swapArming's answer, never asked again
	owner   func(ctx context.Context, acct string) (bool, error)
	// admission is the activator's box-wide rootfs admission
	// (Service.RootfsGates): whether the overlap scheduler armed and the
	// startup sweep completed. nil is neither: the status tick never
	// reports a box rootfs ready that its activator would refuse (#1761).
	admission func() (armed, swept bool)
	// refusal is why the scheduler's arming was refused, "" when it was
	// not (rolloutUnavailable).
	refusal func() string
}

// newAgentRootfs is runAgent's rootfs wiring before its fleet identity: the
// backend's nested gate and control channel, the box's tenancy from getenv,
// the claim switch eb was configured with, and swapArming's answer swapOn,
// never asked twice. The fleet and its owner check are the caller's, and
// so is admission, which needs the Service.
func newAgentRootfs(getenv func(string) string, eb *activator.ExecBackend, swapOn bool) *agentRootfs {
	rf := &agentRootfs{
		nested:  eb.NestedOK,
		single:  singleTenant(getenv),
		pools:   boxPools(getenv),
		claim:   eb.Cfg.HostWrites.Enabled,
		overlap: swapOn,
		refusal: rolloutUnavailable,
	}
	if c, ok := eb.Control.(rootfsReadiness); ok {
		rf.control = c
	}
	return rf
}

// armedRootfs is the agent's rootfs wiring, for the status tick; nil on a
// box with no activator.
var armedRootfs atomic.Pointer[agentRootfs]

// ready asks the control service's /ready/rootfs under DeadlineReady,
// within ctx: the wake's early gate hands the Service's bound, so a
// shutdown ends the ask (Plan 3 Task 7).
func (a *agentRootfs) ready(ctx context.Context) error {
	if a.control == nil {
		return errNoRootfsControl
	}
	ctx, cancel := context.WithTimeout(ctx, instancectl.DeadlineReady)
	defer cancel()
	return a.control.ReadyRootfs(ctx)
}

// arm hands eb the two gates its rootfs start asks (activator.rootfsGates):
// the probe's verdict, and the placement rules over facts read at that
// start. A binary row's placement answers nil before any fact is read, so
// no binary wake pays the nested self-check or a /ready read for it.
func (a *agentRootfs) arm(eb *activator.ExecBackend) {
	eb.RootfsOK = a.ready
	eb.RootfsPlacement = func(ctx context.Context, rt registry.Route) error {
		if rt.Runtime != registry.RuntimeRootfsV1 {
			return nil
		}
		return RootfsPlacementAllowed(a.facts(ctx), rt)
	}
}

// facts builds the facts the wake and the status probe share, from the
// agent's wiring. Called per check (the readiness answer is live). ctx
// bounds the readiness ask and, through FleetOwner, the owner read.
func (a *agentRootfs) facts(ctx context.Context) RootfsBoxFacts {
	f := RootfsBoxFacts{
		SingleTenant: a.single,
		Fleet:        a.fleet,
		Pools:        a.pools,
		ClaimControl: a.claim,
		OverlapSwaps: a.overlap,
		NestedReady:  a.nested != nil && a.nested() == nil,
	}
	if err := a.ready(ctx); err == nil {
		f.RootfsReady = true
	} else {
		f.RootfsBlocked = failingProbeCheck(err)
	}
	if a.fleet != "" && a.owner != nil {
		owner := a.owner
		f.FleetOwner = func(acct string) (bool, error) { return owner(ctx, acct) }
	}
	return f
}

// failingProbeCheck is the first not-ok line's check of a /ready/rootfs
// refusal, or "rootfs-probe" when the answer carries none.
func failingProbeCheck(err error) string {
	var nr *instancectl.NotReadyError
	if errors.As(err, &nr) {
		for _, l := range nr.Report.Lines {
			if l.Verdict != "ok" && l.Check != "" {
				return l.Check
			}
		}
	}
	return blockedRootfsProbe
}

// probe fills the status tick's rootfs_ready and rootfs_blocked from one
// reading of the facts, then the activator's admission: a box whose every
// box-local rule holds is still not rootfs ready until its overlap
// scheduler armed and its startup sweep completed, the same two marks the
// activator requires before it starts any rootfs row (#1761: a managed box
// whose arming was refused refuses managed starts, so must not be
// declared ready). It reads no owner record: ownership is the console's
// to check. A nil wiring leaves both zero.
func (a *agentRootfs) probe(p *status.Probes) {
	if a == nil {
		return
	}
	f := a.facts(context.Background())
	p.RootfsReady = RootfsBoxReady(f) == nil
	p.RootfsBlocked = rootfsBlockedWord(f)
	if p.RootfsReady {
		if word := a.admissionWord(); word != "" {
			p.RootfsReady, p.RootfsBlocked = false, word
		}
	}
}

// admissionWord is the activator's admission as a check word, "" when the
// scheduler armed and the sweep completed: the arming's refusal code when
// it was refused, overlap-unarmed while it has not armed otherwise, and
// startup-sweep while the sweep has not completed.
func (a *agentRootfs) admissionWord() string {
	armed, swept := false, false
	if a.admission != nil {
		armed, swept = a.admission()
	}
	switch {
	case !armed:
		if a.refusal != nil {
			if code := a.refusal(); code != "" {
				return code
			}
		}
		return blockedRolloutUnarmed
	case !swept:
		return blockedStartupSweep
	}
	return ""
}
