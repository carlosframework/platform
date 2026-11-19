// The stamped half of the root config pass (spec §3.2): for a route that
// names its unit, render the env file, make the unit read it through a
// marker-owned drop-in, and restart the unit through a pending marker that
// survives any failure between the two. Everything that touches systemd
// comes in through UnitOps, so the whole protocol runs in tests against a
// temp dir and a fake.
package appconfig

import (
	"bytes"
	"crypto/ecdh"
	"fmt"
	"path/filepath"
	"sort"
	"strings"

	"github.com/carlosframework/platform/internal/registry"
)

// UnitState is one unit's answer to `systemctl show -p Id,LoadState,
// EnvironmentFiles`. EnvFiles are paths only, in order, with systemd's
// "(ignore_errors=yes)" annotation already stripped by the prober.
type UnitState struct {
	ID        string
	LoadState string
	EnvFiles  []string
}

// UnitOps is the root pass's seam onto systemd and the filesystem it may
// not touch in tests. A nil *UnitOps means "this pass has no unit ops":
// stamped routes are skipped with a log line, carlos-app@ routes are
// delivered exactly as before.
type UnitOps struct {
	// DropInRoot is /etc/systemd/system in production.
	DropInRoot string
	// BaseEnvDir is where a unit's base file lives (DefaultUnitBaseDir in
	// production): the first of the two EnvironmentFile lines the drop-in
	// carries (console config design §4.1). Root writes a base file at
	// provisioning; this pass only ever reads one, for its names.
	BaseEnvDir string
	// Lock serialises config passes across processes (spec §3.2, codex
	// R2-3). An error means another pass holds it: do nothing this pass.
	Lock func() (unlock func(), err error)
	// NamedUnitsPath is the root-owned declaration file (invariant A,
	// declarations.go; DefaultNamedUnitsPath in production). A stamped
	// route is delivered to, and a drop-in kept or removed, only on what
	// this file declares; the registry never authorises.
	NamedUnitsPath string
	// trustedRoot anchors every trusted read and directory check
	// (invariant C, rootRead, trustedDir): "/" in production (left empty),
	// whose owner root is then the owner every component must have; a
	// test sets a directory it owns.
	trustedRoot string
	// Probe answers Id, LoadState and EnvironmentFiles for every unit in
	// one systemctl invocation. A missing unit answers LoadState
	// "not-found". An error means the probe itself failed and nothing
	// about any unit is known this pass.
	Probe func(units []string) (map[string]UnitState, error)
	// Reload is `systemctl daemon-reload`.
	Reload func() error
	// Restart is `systemctl restart <unit>` — restart, not try-restart:
	// a marked unit owes a restart even when it is inactive.
	Restart func(unit string) error
	// Outcome, when set, is called exactly once per declared host per pass,
	// after planning AND application finish, with the host's FINAL state:
	// "delivered" (config current, whether or not anything changed or
	// restarted), "refused" with the same reason the pass prints (the last
	// refusal wins over an earlier success), or "no-route" (declared, but
	// no stamped registry row selects it this pass). An unresolvable
	// config is "refused". Implementation: accumulate a map keyed by host
	// during the pass, emit once at the end. (Astra plan R1 #3.)
	//
	// The reason is the line the pass printed for the host after its
	// "  <host>: " prefix (or the unit's, or "config sync: ", where that
	// is the line's prefix). Declared hosts are the declaration snapshot
	// the pass loaded; with none loaded, nothing is reported.
	Outcome func(host, unit, state, reason string)
}

// stampedPlan is what the pass decided about the stamped routes on this
// box before touching anything: which unit each delivered host maps to,
// and why each refused host was refused.
type stampedPlan struct {
	// unitOf maps a delivered host to its (canonical) unit.
	unitOf map[string]string
	// refused maps a host to its reason; printed per route in the loop.
	refused map[string]string
	// probe is the pre-mutation probe answer for every delivered unit.
	probe map[string]UnitState
	// decls is the declaration file as loaded this pass, the authority for
	// every write, restart and removal below; nil when it could not be read,
	// in which case nothing is delivered and nothing is reaped.
	decls *declarations
	// idle are the declared units no delivering route names this pass: their
	// drop-ins stay, and the pass says so.
	idle []string
	// referenced maps a host to the unit whose surviving carlos drop-in
	// still loads that host's env file (census R3-E1): such a file is
	// neither rewritten by another row nor reaped while the drop-in stands.
	referenced map[string]string
	// outcomes accumulates each declared host's state for UnitOps.Outcome;
	// nil when there is no hook or no declaration snapshot.
	outcomes *unitOutcomes
}

// The states UnitOps.Outcome reports.
const (
	OutcomeDelivered = "delivered"
	OutcomeRefused   = "refused"
	OutcomeNoRoute   = "no-route"
)

// unitOutcomes is one pass's per-declared-host state (UnitOps.Outcome),
// recorded at the pass's own print sites and emitted once at the end. A
// refusal always replaces what was recorded before it; a delivery never
// replaces a refusal. A declared host with nothing recorded is no-route.
// Every method is safe on nil.
type unitOutcomes struct {
	decls   *declarations
	emitTo  func(host, unit, state, reason string)
	final   map[string]unitOutcome
	routed  map[string]bool // hosts a registry row this pass selects
	emitted bool
}

type unitOutcome struct{ state, reason string }

func newUnitOutcomes(ops *UnitOps, decls *declarations, routes []registry.Route) *unitOutcomes {
	if ops == nil || ops.Outcome == nil || decls == nil {
		return nil
	}
	o := &unitOutcomes{decls: decls, emitTo: ops.Outcome, final: map[string]unitOutcome{}, routed: map[string]bool{}}
	for _, rt := range routes {
		if syncable(rt) || Stamped(rt) {
			o.routed[rt.Host] = true
		}
	}
	return o
}

func (o *unitOutcomes) refuse(host, reason string) {
	if o == nil {
		return
	}
	o.final[host] = unitOutcome{OutcomeRefused, reason}
}

func (o *unitOutcomes) deliver(host string) {
	if o == nil || o.final[host].state == OutcomeRefused {
		return
	}
	o.final[host] = unitOutcome{state: OutcomeDelivered}
}

// abandon is a pass that stops before its end (the tripwire, an error):
// every declared host a row selects and nothing refused yet is refused
// with reason, since whatever was prepared for it was never applied.
func (o *unitOutcomes) abandon(reason string) {
	if o == nil {
		return
	}
	for host := range o.decls.byHost {
		if o.routed[host] && o.final[host].state != OutcomeRefused {
			o.refuse(host, reason)
		}
	}
}

// emit calls the hook once per declared host, in host order, and only
// the first time it is called in a pass.
func (o *unitOutcomes) emit() {
	if o == nil || o.emitted {
		return
	}
	o.emitted = true
	hosts := make([]string, 0, len(o.decls.byHost))
	for host := range o.decls.byHost {
		hosts = append(hosts, host)
	}
	sort.Strings(hosts)
	for _, host := range hosts {
		got, ok := o.final[host]
		if !ok {
			got = unitOutcome{state: OutcomeNoRoute}
		}
		o.emitTo(host, o.decls.byHost[host].Unit, got.state, got.reason)
	}
}

// say prints one line of the pass, "  <prefix>: <msg>", and returns msg:
// the reason an outcome carries is the text the pass printed.
func say(prefix, format string, args ...any) string {
	msg := fmt.Sprintf(format, args...)
	fmt.Printf("  %s: %s\n", prefix, msg)
	return msg
}

// declaredHostRefusal is invariant A at the dispatch (round 3 P1-1, census
// E1): a host a declaration names is written ONLY through the
// declaration-gated stamped path, by the row that is exactly that
// declaration's stamp. Any other row for that host (unit backing, a
// cleared stamp, another unit, another account or app) is refused with the
// reason and its env file left untouched. "" admits the row.
func (p stampedPlan) declaredHostRefusal(rt registry.Route) string {
	if p.decls == nil {
		return ""
	}
	d, declared := p.decls.byHost[rt.Host]
	if loader, loaded := p.referenced[rt.Host]; loaded && (!declared || d.Unit != loader) {
		// A former binding's drop-in still loads this file (census
		// R3-E1): no row may rewrite it until that drop-in is reaped.
		return fmt.Sprintf("%s's env file is still loaded by %s's drop-in, which no current declaration retires; nothing may rewrite it until that drop-in is reaped; env file left untouched", rt.Host, loader)
	}
	if !declared {
		return ""
	}
	if !stampedForDelivery(rt) {
		return fmt.Sprintf("%s is declared for %s (%s/%s) and is written only through that declaration; this row is not a deliverable stamp (backing %q, unit %q), and a registry row alone never authorises delivery; env file left untouched", rt.Host, d.Unit, d.account(), d.App, rt.Backing, rt.Unit)
	}
	if _, err := p.decls.DeclaredBinding(rt); err != nil {
		return fmt.Sprintf("%s is declared for %s (%s/%s) and is written only through that declaration; not declared for this row: %v; a registry row alone never authorises delivery; env file left untouched", rt.Host, d.Unit, d.account(), d.App, err)
	}
	return ""
}

// planStamped applies the rail (spec §3.2) to every stamped route in
// routes, in this order: shape, unit name, hostname, one-route-per-unit,
// the declaration (invariant A, DeclaredBinding), then the batched systemd
// probe (loaded, and the stamp is the canonical name), then the
// unmanaged-file guard (console config design §4.1) for a unit that has no
// carlos drop-in yet. The declaration comes before the probe so that a
// unit the registry alone names is never even asked about. Refusals are
// collected, never printed here: the route loop prints them beside the
// route so a log reads in one place.
func planStamped(routes []registry.Route, envDir string, ops *UnitOps) stampedPlan {
	p := stampedPlan{unitOf: map[string]string{}, refused: map[string]string{}, probe: map[string]UnitState{}}
	decls, declErr := loadDeclarations(ops)
	p.decls = decls
	p.outcomes = newUnitOutcomes(ops, decls, routes)
	if decls != nil {
		p.referenced = referencedEnvHosts(ops, envDir)
	}
	byUnit := map[string][]string{}
	rowOf := map[string]registry.Route{}
	for _, rt := range routes {
		if !stampedForDelivery(rt) {
			continue
		}
		rowOf[rt.Host] = rt
		if r := stampShapeReason(rt); r != "" {
			p.refused[rt.Host] = r
			continue
		}
		if r := unitNameReason(rt.Unit); r != "" {
			p.refused[rt.Host] = r
			continue
		}
		if !BareHostname(rt.Host) {
			p.refused[rt.Host] = HostRailReason(rt.Host)
			continue
		}
		byUnit[rt.Unit] = append(byUnit[rt.Unit], rt.Host)
	}
	var units []string
	for unit, hosts := range byUnit {
		if len(hosts) > 1 {
			sort.Strings(hosts)
			for _, h := range hosts {
				p.refused[h] = fmt.Sprintf("two or more routes name %s (%v); one unit takes one route's config", unit, hosts)
			}
			continue
		}
		host := hosts[0]
		if declErr != nil {
			p.refused[host] = fmt.Sprintf("the declaration file could not be read (%v); a registry row alone never authorises delivery", declErr)
			continue
		}
		if _, err := decls.DeclaredBinding(rowOf[host]); err != nil {
			p.refused[host] = fmt.Sprintf("not declared: %v; a registry row alone never authorises delivery. Declare the unit for this route in %s and the route converges on the next pass", err, ops.NamedUnitsPath)
			continue
		}
		units = append(units, unit)
	}
	sort.Strings(units)
	// Declared units no delivering route names: their drop-ins stay
	// (reaping keys on declarations), and the pass says so every time.
	if decls != nil {
		delivering := map[string]bool{}
		for _, unit := range units {
			delivering[unit] = true
		}
		for unit, d := range decls.byUnit {
			if !delivering[unit] {
				p.idle = append(p.idle, fmt.Sprintf("%s: declared for %s (%s/%s) but no deliverable route names it; nothing delivered and its drop-in stays", unit, d.Host, d.account(), d.App))
			}
		}
		sort.Strings(p.idle)
	}
	if len(units) == 0 {
		return p
	}
	states, err := ops.Probe(units)
	if err != nil {
		for _, unit := range units {
			p.refused[byUnit[unit][0]] = fmt.Sprintf("systemd probe failed (%v); nothing is known about %s this pass", err, unit)
		}
		return p
	}
	for _, unit := range units {
		host := byUnit[unit][0]
		st, ok := states[unit]
		switch {
		case !ok || st.LoadState != "loaded":
			p.refused[host] = fmt.Sprintf("%s is not loaded by systemd (%s); install the unit and the route converges on the next pass", unit, st.LoadState)
		case st.ID != unit:
			p.refused[host] = fmt.Sprintf("%s is an alias of %s; stamp the canonical unit name", unit, st.ID)
		default:
			// Never reset a file away silently (§4.1). Before the FIRST
			// drop-in for this unit, its effective EnvironmentFile list is
			// the operator's: every path in it must be one of the two the
			// drop-in will list, or the reset would drop values the unit
			// starts from. Once a marker-bearing drop-in exists the list is
			// carlos's and the drift check (applyStamped) is the one that
			// watches it; an unmarked file at the path is prepareStamped's
			// refusal. A drop-in that cannot be read is refused here too:
			// whether the list is ours is then unknown.
			_, exists, marked, err := readDropIn(ops, unit)
			if err != nil {
				p.refused[host] = fmt.Sprintf("read drop-in for %s: %v", unit, err)
				continue
			}
			if !exists || !marked {
				base, bundle := baseEnvPath(ops.BaseEnvDir, unit), filepath.Join(envDir, host+".env")
				if foreign := unmanagedEnvFiles(st.EnvFiles, base, bundle); len(foreign) > 0 {
					p.refused[host] = fmt.Sprintf("%s loads environment files carlos does not manage (%s); the first drop-in would reset them away. Move their values into %s or the route's config, remove them from the unit, and the route converges on the next pass",
						unit, strings.Join(foreign, ", "), base)
					continue
				}
			}
			p.unitOf[host] = unit
			p.probe[unit] = st
		}
	}
	return p
}

// unitWork is what one delivered unit's preparation left behind, for the
// reload/restart half to act on.
type unitWork struct {
	host string
	rt   registry.Route
	// ok: both files converged this pass (changed or unchanged). False
	// means a refusal or write failure was printed and this unit may be
	// reloaded but must not be restarted this pass. Three states, not two
	// (spec §3.2, codex R2-2): a refusal, a render error and a write error
	// all leave ok false; "nothing changed" and "changed" both leave it
	// true — it is the marker, not this flag, that says whether a restart
	// is owed.
	ok bool
}

// prepareStamped converges one stamped route's env file and drop-in
// (spec §3.2 step 1): compare both first, write the pending marker before
// any mutation, then the env file, then the drop-in. Returns ok as
// unitWork.ok describes.
func prepareStamped(rt registry.Route, unit string, m *Manifest, defaultMissing bool, priv *ecdh.PrivateKey, envDir string, ops *UnitOps, plan stampedPlan) unitWork {
	w := unitWork{host: rt.Host, rt: rt}
	// The decider, again, at the write (invariant A): nothing is rendered
	// for a route the declaration does not bind to this unit.
	if plan.decls == nil {
		return w
	}
	if _, err := plan.decls.DeclaredBinding(rt); err != nil || rt.Unit != unit {
		plan.outcomes.refuse(rt.Host, say(rt.Host, "delivery blocked: not declared: %v", err))
		return w
	}
	hr, refusal, _ := prepareHostSaying(rt, m, defaultMissing, priv, envDir)
	if hr == nil {
		plan.outcomes.refuse(rt.Host, refusal)
		return w
	}
	path, rendered, cur, existed := hr.path, hr.rendered, hr.cur, hr.existed
	// A carriage return in a value is a second assignment to systemd
	// (review round 1 P1-2): refused for a stamped route at render, by
	// name, before either layer is compared.
	if name := carriageReturnVar(rendered); name != "" {
		plan.outcomes.refuse(rt.Host, say(rt.Host, "delivery blocked: the value of %s contains a carriage return, which systemd reads as a line break; set it without one and the route converges on the next pass", name))
		return w
	}
	// One owner per variable (§4.1): a name stated by both the base file
	// and the bundle is refused, every pass, before anything is written.
	// Names only; no value from either layer is read for this or printed.
	base := baseEnvPath(ops.BaseEnvDir, unit)
	baseNames, err := envFileNames(ops, base)
	if err != nil {
		plan.outcomes.refuse(rt.Host, say(rt.Host, "delivery blocked: %s: %v; the base file must be root's, plain NAME=value lines, and readable without following a link", base, err))
		return w
	}
	if both := overlappingNames(baseNames, rendered); len(both) > 0 {
		plan.outcomes.refuse(rt.Host, say(rt.Host, "delivery blocked: %s and the route's config both set %s; one layer owns each variable. Remove the name from one of them and the route converges on the next pass",
			base, strings.Join(both, ", ")))
		return w
	}
	if err := ensureDropInDir(ops, unit); err != nil {
		plan.outcomes.refuse(rt.Host, say(rt.Host, "delivery blocked: drop-in directory for %s: %v", unit, err))
		return w
	}
	curDrop, dropExists, marked, err := readDropIn(ops, unit)
	if err != nil {
		plan.outcomes.refuse(rt.Host, say(rt.Host, "delivery blocked: read drop-in for %s: %v", unit, err))
		return w
	}
	if dropExists && !marked {
		plan.outcomes.refuse(rt.Host, say(rt.Host, "%s holds a %s that is %v; delivery is blocked until it is moved",
			dropInDir(ops.DropInRoot, unit), DropInFile, errNotOurs))
		return w
	}
	wantDrop := renderDropIn(envDir, ops.BaseEnvDir, unit, rt.Host)
	envChanged := !(existed && bytes.Equal(cur, rendered))
	dropChanged := !(dropExists && bytes.Equal(curDrop, wantDrop))
	if !envChanged && !dropChanged {
		w.ok = true
		plan.outcomes.deliver(rt.Host)
		return w
	}
	if err := writePending(ops.DropInRoot, unit); err != nil {
		plan.outcomes.refuse(rt.Host, say(rt.Host, "record pending restart for %s: %v (nothing written)", unit, err))
		return w
	}
	if envChanged {
		if failed := commitHostSaying(rt.Host, path, rendered); failed != "" {
			plan.outcomes.refuse(rt.Host, failed)
			return w
		}
	}
	if dropChanged {
		if err := writeDropIn(ops.DropInRoot, unit, wantDrop); err != nil {
			plan.outcomes.refuse(rt.Host, say(rt.Host, "write drop-in for %s: %v", unit, err))
			return w
		}
		fmt.Printf("  %s: drop-in written for %s\n", rt.Host, unit)
	}
	if envChanged {
		fmt.Printf("  %s: config updated for %s\n", rt.Host, unit)
	}
	w.ok = true
	plan.outcomes.deliver(rt.Host)
	return w
}

// reapDropIns (spec §3.2 reaping, step 2, as ruled in §12): for every
// marker-bearing drop-in whose unit NO DECLARATION names any more, record
// the reload it owes FIRST, then remove the drop-in (codex R3-2). Keyed on
// the declaration file, never on registry rows: changing, clearing or
// deleting a row stops delivery and is reported, and removes nothing. A
// declaration file that could not be read is no authority to remove
// anything. Unmarked files and symlinked directories are never touched.
func reapDropIns(plan stampedPlan, ops *UnitOps) {
	if plan.decls == nil {
		fmt.Printf("  drop-ins: the declaration file could not be read; nothing reaped this pass\n")
		return
	}
	units, skipped, unreadable := listMarkedDropIns(ops)
	for _, unit := range skipped {
		fmt.Printf("  %s: %s is not a plain directory; not entered\n", unit, dropInDir(ops.DropInRoot, unit))
	}
	// Unreadable, not skipped: the directory is fine but its drop-in file
	// could not be read through rootRead (a symlink, a foreign owner, a
	// writable mode, a directory where the file should be, ...), so whether
	// it is ours and whether it is marked is unknown — printed and left
	// exactly as it is, never reaped on a guess.
	unreadableUnits := make([]string, 0, len(unreadable))
	for unit := range unreadable {
		unreadableUnits = append(unreadableUnits, unit)
	}
	sort.Strings(unreadableUnits)
	for _, unit := range unreadableUnits {
		fmt.Printf("  %s: drop-in unreadable (%v); not reaped\n", unit, unreadable[unit])
	}
	for _, unit := range units {
		if plan.decls.declares(unit) {
			continue
		}
		if err := writePending(ops.DropInRoot, unit); err != nil {
			fmt.Printf("  %s: record reload owed: %v (drop-in kept)\n", unit, err)
			continue
		}
		if err := removeDropIn(ops.DropInRoot, unit); err != nil {
			fmt.Printf("  %s: remove drop-in: %v\n", unit, err)
			continue
		}
		fmt.Printf("  %s: no declaration names this unit, removed its drop-in; reload owed\n", unit)
	}
}

// envFilesMatch: the unit's effective EnvironmentFile list must be EXACTLY
// the two paths the drop-in lists, the base file then the bundle, and
// nothing else (spec §3.2 step 4 as amended by console config design §4.1;
// codex R3-3). Presence or last position is not enough: a later drop-in
// that resets the list and re-adds a legacy file before carlos's would
// resurrect an unset key, and one that reorders the two would let the
// bundle be overridden by the base file.
func envFilesMatch(got []string, base, bundle string) bool {
	return len(got) == 2 && got[0] == base && got[1] == bundle
}

// applyStamped is spec §3.2 steps 3 to 7: one reload if anything is
// pending, then per marked unit verify and restart, then drift for the
// rest. Order matters: reload before any verification, verification
// before any restart, and a unit that failed or was refused this pass is
// never restarted however old its marker.
func applyStamped(envDir string, ops *UnitOps, plan stampedPlan, work map[string]unitWork) {
	for _, line := range plan.idle {
		fmt.Printf("  %s\n", line)
	}
	pending := listPending(ops.DropInRoot)
	marked := map[string]bool{}
	for _, unit := range pending {
		marked[unit] = true
	}
	if len(pending) > 0 {
		if err := ops.Reload(); err != nil {
			for _, unit := range pending {
				msg := say(unit, "daemon-reload failed (%v); reload and restart still owed", err)
				if w, prepared := work[unit]; prepared && w.ok {
					plan.outcomes.refuse(w.host, msg)
				}
			}
			// The unmarked units still end on their planning probes, so a
			// drifted one is never reported delivered; this exit has never
			// printed drift, and still does not.
			refuseDrifted(envDir, ops, plan, work, marked, false)
			return
		}
	}
	for _, unit := range pending {
		w, prepared := work[unit]
		_, exists, isMarked, err := readDropIn(ops, unit)
		if err != nil {
			msg := say(unit, "read drop-in: %v; restart still owed", err)
			if prepared && w.ok {
				plan.outcomes.refuse(w.host, msg)
			}
			continue
		}
		switch {
		case prepared && !w.ok:
			// Prepared this pass and something failed (env write, drop-in
			// write): the marker is intent that has not been met. Keep it
			// whether or not a drop-in exists yet (codex R3-1).
			fmt.Printf("  %s: restart still owed, but delivery to %s failed this pass; retrying next pass\n", unit, w.host)
			continue
		case !exists || !isMarked:
			// Reaped (or never ours): the reload it owed has happened; it
			// is not owned and is never restarted from here.
			if err := removePending(ops.DropInRoot, unit); err != nil {
				fmt.Printf("  %s: clear pending marker: %v\n", unit, err)
			}
			continue
		case !prepared:
			fmt.Printf("  %s: restart still owed, but its route was refused this pass; retrying next pass\n", unit)
			continue
		}
		states, err := ops.Probe([]string{unit})
		if err != nil {
			plan.outcomes.refuse(w.host, say(unit, "post-reload probe failed (%v); restart still owed", err))
			continue
		}
		if st, ok := states[unit]; !ok || st.LoadState != "loaded" {
			plan.outcomes.refuse(w.host, say(w.host, "%s is not loaded after reload (%s); restart still owed", unit, st.LoadState))
			continue
		}
		base, want := baseEnvPath(ops.BaseEnvDir, unit), filepath.Join(envDir, w.host+".env")
		if !envFilesMatch(states[unit].EnvFiles, base, want) {
			plan.outcomes.refuse(w.host, say(w.host, "delivery blocked: %s reads %v after reload, want exactly [%s %s]; a later drop-in owns the EnvironmentFile list",
				unit, states[unit].EnvFiles, base, want))
			continue
		}
		// The decider, again, before the restart (invariant A).
		if plan.decls == nil {
			continue
		}
		if _, err := plan.decls.DeclaredBinding(w.rt); err != nil {
			plan.outcomes.refuse(w.host, say(w.host, "restart of %s refused: not declared: %v", unit, err))
			continue
		}
		if err := ops.Restart(unit); err != nil {
			plan.outcomes.refuse(w.host, say(w.host, "config updated but restart of %s failed: %v; restart still owed", unit, err))
			continue
		}
		// A marker that cannot be cleared after the restart costs one more
		// restart next pass; the unit runs this config now, so the host
		// stays delivered.
		if err := removePending(ops.DropInRoot, unit); err != nil {
			fmt.Printf("  %s: clear pending marker for %s: %v\n", w.host, unit, err)
			continue
		}
		fmt.Printf("  %s: config updated, %s restarted\n", w.host, unit)
		plan.outcomes.deliver(w.host)
	}
	refuseDrifted(envDir, ops, plan, work, marked, true)
}

// refuseDrifted is drift (step 7): an unmarked, delivered unit whose
// pre-mutation probe shows anything but carlos's file is running what the
// operator configured. Its host is refused, and with report the pass says
// so, every pass; it never fights it.
func refuseDrifted(envDir string, ops *UnitOps, plan stampedPlan, work map[string]unitWork, marked map[string]bool, report bool) {
	units := make([]string, 0, len(work))
	for unit := range work {
		units = append(units, unit)
	}
	sort.Strings(units)
	for _, unit := range units {
		w := work[unit]
		if marked[unit] || !w.ok {
			continue
		}
		base, want := baseEnvPath(ops.BaseEnvDir, unit), filepath.Join(envDir, w.host+".env")
		if st, ok := plan.probe[unit]; ok && !envFilesMatch(st.EnvFiles, base, want) {
			const format = "delivery blocked: %s reads %v, want exactly [%s %s]; a later drop-in owns the EnvironmentFile list"
			msg := fmt.Sprintf(format, unit, st.EnvFiles, base, want)
			if report {
				msg = say(w.host, format, unit, st.EnvFiles, base, want)
			}
			plan.outcomes.refuse(w.host, msg)
		}
	}
}
