// Bounded build-output retention for demo apps (demo disk bound plan,
// slice 1; spec 2026-11-29-demo-disk-bound-design.md §15 Q4).
//
// Every demo update stages a new build of up to 32 MiB under
// <opt>/versions/<ver>/<account>/<app>, and before this nothing removed one
// until the demo's purge: up to 61 builds a demo. Retention deletes a demo
// app's outputs that nothing on the box still names, after every adoption of
// a demo version and on the hourly pass, and the pending-output cleanup
// below keeps at most one unpinned output a demo app has not adopted.
//
// The deletion-safety contract:
//   - what may be deleted is decided from root's own facts only: the box's
//     demo account from host.env (demo.BoxConfig, the whole tuple valid)
//     and the tmp-demo-<public name> outputs root lists under
//     <ver>/<demo account>/ in its own version store, each name validated
//     (demo.ValidPublicName: one path component, no "." or "..") before it
//     is used in any path. The demo account is the dedicated holding
//     account (README, demo setup); the console reserves the tmp-demo-
//     prefix for demos in every account (reservedAppName) and never places
//     a demo in the ops account. Registry rows are the service's, so they
//     only ADD protection: their pins, and a row that runs one of these
//     apps as anything but a valid demo binding keeps all of its builds;
//   - pins from every source, read in full: the live links (and their
//     previous links), every registry row's Version, PrevVersion and
//     GoodVersion and its settings references (release.BoxPins), the
//     generations file (release.GenerationPins) and root's generation
//     ledger (productionRootGenerationPins). A source that does not read in
//     full deletes nothing, except that an app whose own settings
//     references did not read (release.IncompleteRefsError) holds only
//     that app. A pin keeps every output at, inside or beneath it, under
//     the store's spelling or its real path, so a reserved tree
//     (<ver>/<account>, <ver>) keeps everything in it;
//   - only with the adopt pass lock held (lockAdoptPass), which RunAdopt
//     holds from before the first pin read until after the last removal;
//   - per app: <ver>/<account>/<app> and its .manifest.json, beneath the
//     version store with no symlinks, as purgeDemoVersions removes them.
//     Never a whole version directory, which can hold other apps; the
//     time-graced sweep (release.SweepStaged) stays the only remover of
//     those;
//   - pending outputs: a version staged after every version the app's live
//     links name is in flight. Retention keeps the newest one and removes
//     older ones (a box upgraded with failed outputs piled up); names it
//     cannot order are kept and counted as backlog;
//   - non-demo apps are never touched.
//
// Outside the lock and the hook: the agent's own stage passes (adoptLoop
// and fastTick in agent.go, passLegs.run in changeindex.go) stage without
// lockAdoptPass and without beforeStage, and a move's held stage
// (heldStagePass, release.stageHeld in internal/release/materializeheld.go)
// stages without beforeStage. This is safe only because a hardened demo
// box's agent cannot write the version store: there every demo stage is
// root's adopt pass, relayed through carlos-stage.service. Where an agent
// could write the store, neither the pending-output bound nor the lock
// would hold, and a cleanup could remove a build an agent pass is
// adopting.
//
// Admission and holds: a demo route is adopted, reused or restaged only by
// a pass that holds the lock on a correctly configured demo box
// (admitRoute, release.WithRouteAdmission, before the pass touches it). An
// app held by a registry row that is not a valid demo binding, or by
// unread settings references, keeps every build, is named with the reason
// in the record and in box status, and stages nothing new until the hold
// clears.
//
// The backlog is an accounting invariant (demoBacklog), not a by-product of
// what retention may delete: for each app, the larger of the outputs it
// keeps above its bound (8 plus those a generation reserves), however they
// are pinned or held, and the outputs retention should have removed and
// did not.
//
// The bound per demo app is (8 + G + R) x 32 MiB: six registry and
// settings pins (Version, PrevVersion, GoodVersion, the settings pin,
// LastExecuted, the resolved target), the previous link (after a failed
// adoption rolls back it names the failed build, which no row names), one
// pending output, G generations-file pins for the app, and R, the reserved
// trees on the box that cover one of the app's outputs. A root
// generation's Tree is the directory of its executable, <ver>/<demo
// account>, shared by every demo, and demo versions all count from 1, so
// one native demo's reservation at demo.n keeps every demo's demo.n output:
// R can be as large as the number of distinct reserved versions on the box.
//   - gVisor demos (no generations): G = R = 0, 256 MiB a demo, 5.0 GiB for
//     20.
//   - native demos, one reservation each at distinct versions and G = 1:
//     R <= 20 with 20 demos, (8 + 1 + 20) x 32 MiB = 928 MiB a demo, about
//     18.1 GiB for 20.
//
// Assumptions: executable bytes only (manifests, directories and
// filesystem overhead are extra); the live link names the row's Version,
// which is not so after a repoint whose registry stamp failed
// (release.adoptHost): then the live link's build is one more until the
// next stamp.
package host

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/carlosframework/platform/internal/demo"
	"github.com/carlosframework/platform/internal/instancefs"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/rootstate"
)

// demoRetentionDir is root's public record of the last retention run, which
// the agent reads for box status. Root-owned and written by descriptor
// (rootstate), so nothing the agent can write is ever read back by root as
// a pin or a decision: the record is status only.
const (
	demoRetentionDir    = "/var/lib/carlos-release/demo-retention"
	demoRetentionRecord = "status"
)

// demoRetentionStatus is the record: what the last run left, and the
// backlog, the demo outputs held beyond the bound because a run could not
// delete them, with when that began.
type demoRetentionStatus struct {
	Schema       int       `json:"schema"`
	At           time.Time `json:"at"`
	Outputs      int       `json:"outputs"`
	OutputBytes  int64     `json:"output_bytes"`
	Backlog      int       `json:"backlog"`
	BacklogSince time.Time `json:"backlog_since,omitzero"`
	Reason       string    `json:"reason,omitempty"`
	// Held is every held app as "<app>: <why>": it keeps every build and
	// its updates are refused until the hold is cleared.
	Held []string `json:"held,omitempty"`
}

type demoRetention struct {
	box demo.Config
	// boxErr: host.env says this is a demo box (CARLOS_DEMO_BOX) but its
	// demo settings are invalid (demo.BoxConfig).
	boxErr   error
	reg      routeLister
	optDir   string
	genPath  string
	rootPins release.PinSource
	// locked: the caller holds the adopt pass lock. Without it retention
	// deletes nothing and the pending-output cleanup refuses the stage.
	locked bool
	record func() (rootstate.Store, error)
	now    func() time.Time
	remove func(dir, name string) error
	logf   func(string, ...any)
	// Witness seams: called before the first pin read of a selection and
	// before each removal.
	onPins   func()
	onRemove func(path string)
}

// productionDemoRetention is RunAdopt's: the box's demo settings from
// host.env, the version store and generations file, root's generation
// ledger and its public record directory.
func productionDemoRetention(reg routeLister, rootPins release.PinSource, locked bool) *demoRetention {
	box, err := demo.BoxConfig(os.Getenv)
	if err != nil {
		log.Printf("adopt: demo build retention off: %v", err)
		box = demo.Config{}
	}
	return &demoRetention{box: box, boxErr: err, reg: reg, optDir: release.OptDir(), genPath: release.GenerationsPath(dataDir()),
		rootPins: rootPins, locked: locked, now: time.Now, remove: instancefs.RemoveAllBeneath, logf: log.Printf,
		record: func() (rootstate.Store, error) { return rootstate.Open(demoRetentionDir, true, true) }}
}

type demoAppKey struct{ acct, app string }

// demoOutput is one app's build at one version: the executable and its
// manifest, either of which may be all that is left.
type demoOutput struct {
	demoAppKey
	version string
	bytes   int64
	// pinned: a pin names it or a path above or inside it, or it is the
	// version about to be staged.
	pinned bool
	// held says why nothing of its app is removed and its app stages
	// nothing new: a registry row runs the app as something other than a
	// valid demo binding, or its settings references did not read in full
	// (release.IncompleteRefsError). "" when neither.
	held string
	// inFlight: staged after every version its app's live links name.
	inFlight bool
	// reserved: a generations-file or root generation pin covers it, so it
	// counts toward its app's G + R rather than against the bound.
	reserved bool
}

// demoOutputBound is the outputs a demo app may keep besides those a
// generation reserves: six registry and settings pins, the previous link
// and one pending output (the 8 of 8 + G + R).
const demoOutputBound = 8

func (o demoOutput) path(optDir string) string {
	return release.VersionPath(optDir, o.acct, o.version, o.app)
}

// spellings is the output's path under the store's own name and, when its
// directory resolves, under its real path.
func (o demoOutput) spellings(optDir string) []string {
	exe := o.path(optDir)
	out := []string{exe}
	if real, err := filepath.EvalSymlinks(filepath.Dir(exe)); err == nil {
		if p := filepath.Join(real, o.app); p != exe {
			out = append(out, p)
		}
	}
	return out
}

// errDemoAccountIsOps refuses a demo box whose demo account is the ops
// account: its builds would share <ver>/ with every ops app (VersionPath's
// pre-accounts layout), and the console never places a demo there
// (internal/console demo_store.go refuses the ops account), so such a box is
// misconfigured. Every demo stage is refused and retention deletes nothing.
var errDemoAccountIsOps = errors.New("the demo account is the ops account, which never holds demos; demo builds are refused on this box until CARLOS_DEMO_ACCOUNT names the holding account")

// demoAccount is the account whose tmp-demo- apps are this box's demos:
// host.env's CARLOS_DEMO_ACCOUNT, which demo.BoxConfig validated with the
// rest of the tuple, and never the ops account.
func (r *demoRetention) demoAccount() (string, error) {
	acct := r.box.Account
	if acct == release.OpsAccount {
		return "", errDemoAccountIsOps
	}
	if !oneStoreName(acct) {
		return "", fmt.Errorf("the demo account %q is not one path name", acct)
	}
	return acct, nil
}

// oneStoreName: s is exactly one path component, neither "." nor "..".
func oneStoreName(s string) bool {
	return s != "" && s != "." && s != ".." && !strings.ContainsAny(s, "/\\\x00")
}

// validDemoName reports whether app is a demo app name the console makes:
// tmp-demo- and a public name (demo.ValidPublicName, words and two digits
// joined by hyphens), so one path component with no dots. Checked before a
// name is used in any path.
func validDemoName(app string) bool {
	name, ok := strings.CutPrefix(app, demo.AppPrefix)
	return ok && oneStoreName(app) && demo.ValidPublicName(name)
}

// validDemoRow reports whether rt is a complete, valid demo binding of this
// box (demo.Config.ValidateBinding over its descriptor). Only a row that is
// not protects anything more: it never makes a build eligible.
func (r *demoRetention) validDemoRow(rt registry.Route) bool {
	d := demo.Descriptor{ID: rt.DemoID, Host: rt.DemoHost, Lifetime: rt.DemoLifetime, ExpiresAt: rt.DemoExpiresAt}
	return rt.IsDemo() && r.box.ValidateBinding(d, release.RouteAccount(rt), rt.App, rt.Host, rt.DemoLifetime, r.box.Fleet) == nil
}

// demoGeneration reads the console's demo version name (v0.0.0-demo.<n>,
// internal/console's demoVersion) as its generation.
func demoGeneration(v string) (uint64, bool) {
	rest, ok := strings.CutPrefix(v, "v0.0.0-demo.")
	if !ok {
		return 0, false
	}
	n, err := strconv.ParseUint(rest, 10, 64)
	if err != nil || strconv.FormatUint(n, 10) != rest {
		return 0, false
	}
	return n, true
}

// inFlight: v was staged after every version the app's live links name. A
// name this cannot order is in flight: the cautious answer.
func inFlight(v string, adopted []string) bool {
	g, ok := demoGeneration(v)
	if !ok {
		return true
	}
	for _, a := range adopted {
		n, ok := demoGeneration(a)
		if !ok {
			return true
		}
		if n >= g {
			return false
		}
	}
	return true
}

// pinSet is every pin path from every source. strict: any source that does
// not read in full is an error, except BoxPins' IncompleteRefsError, whose
// pins are complete for every app it does not cover and which is returned
// for the caller to hold those apps. Otherwise (the backlog estimate) a
// failed source adds nothing.
func (r *demoRetention) pinSet(ctx context.Context, routes []registry.Route, strict bool) (out, reserved []string, _ *release.IncompleteRefsError, _ error) {
	add := func(name string, paths release.StagedPaths, err error) error {
		if err != nil {
			if strict {
				return fmt.Errorf("%s: %w", name, err)
			}
			return nil
		}
		for p := range paths {
			out = append(out, filepath.Clean(p))
		}
		return nil
	}
	// The generation sources' pins are also kept apart: they are G and R.
	addReserved := func(name string, paths release.StagedPaths, err error) error {
		if err == nil {
			for p := range paths {
				reserved = append(reserved, filepath.Clean(p))
			}
		}
		return add(name, paths, err)
	}
	box, err := release.BoxPins(r.optDir, routes)
	var inc *release.IncompleteRefsError
	if errors.As(err, &inc) && box != nil {
		err = nil
	} else {
		inc = nil
	}
	if err := add("live links and registry rows", box, err); err != nil {
		return nil, nil, nil, err
	}
	if !strict {
		// BoxPins answers nothing when one live link does not read; the
		// estimate still knows what the rows name.
		for _, rt := range routes {
			refs, _ := release.SettingsRefs(rt)
			for _, v := range append([]string{rt.Version, rt.PrevVersion, rt.GoodVersion}, refs...) {
				if rt.App != "" && release.ValidVersion(v) {
					out = append(out, release.VersionPath(r.optDir, release.RouteAccount(rt), v, rt.App))
				}
			}
		}
	}
	prev, err := linkTargets(filepath.Join(r.optDir, "previous"))
	if err := add("previous links", prev, err); err != nil {
		return nil, nil, nil, err
	}
	gen, err := release.GenerationPins(r.genPath, func() ([]registry.Route, error) { return routes, nil }).StagedPins(ctx, r.optDir)
	if err := addReserved("generations file", gen, err); err != nil {
		return nil, nil, nil, err
	}
	var root release.StagedPaths
	err = os.ErrPermission
	if r.rootPins != nil {
		root, err = r.rootPins.StagedPins(ctx, r.optDir)
	}
	if err := addReserved("root generation pins", root, err); err != nil {
		return nil, nil, nil, err
	}
	return out, reserved, inc, nil
}

// linkTargets is every link's target in dir (<opt>/previous or <opt>/live,
// both root's), as release.LivePins reads them for the sweep, at the path
// it names and its real path.
func linkTargets(dir string) (release.StagedPaths, error) {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return release.StagedPaths{}, nil
	}
	if err != nil {
		return nil, err
	}
	pins := release.StagedPaths{}
	for _, e := range entries {
		link := filepath.Join(dir, e.Name())
		target, err := os.Readlink(link)
		if err != nil {
			return nil, err
		}
		if !filepath.IsAbs(target) {
			target = filepath.Join(dir, target)
		}
		pins[filepath.Clean(target)] = true
		real, err := filepath.EvalSymlinks(link)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
		if err == nil {
			pins[real] = true
		}
	}
	return pins, nil
}

// pinned: a pin names the output or its manifest, a path inside it, or a
// directory above it (a root generation's reserved Tree, <ver>/<account>
// or <ver>, keeps everything in it, as generationWriteCheck refuses writes
// there), under the store's own spelling or its real path.
func pinned(pins []string, optDir string, o demoOutput) bool {
	var names []string
	for _, p := range o.spellings(optDir) {
		names = append(names, p, p+".manifest.json")
	}
	for _, p := range pins {
		for _, n := range names {
			if within(n, p) || within(p, n) {
				return true
			}
		}
	}
	return false
}

// within: path is base or beneath it.
func within(path, base string) bool {
	return path == base || strings.HasPrefix(path, strings.TrimSuffix(base, string(filepath.Separator))+string(filepath.Separator))
}

// listOutputs is root's own listing of the demo account's outputs in the
// version store: every <ver>/<acct>/<name> (and its manifest) whose name is
// a valid demo app name (only that app, when only is set). Names come from
// the listing and are validated before any further use, so nothing a
// registry row says reaches a path here.
func (r *demoRetention) listOutputs(acct, only string) ([]demoOutput, error) {
	root := filepath.Join(r.optDir, "versions")
	versions, err := os.ReadDir(root)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []demoOutput
	for _, v := range versions {
		if !v.IsDir() || !release.ValidVersion(v.Name()) {
			continue
		}
		entries, err := os.ReadDir(filepath.Join(root, v.Name(), acct))
		// ENOTDIR: <ver>/<account> is an ops app's file of that name.
		if errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) {
			continue
		}
		if err != nil {
			return nil, err
		}
		at := map[string]int{}
		for _, e := range entries {
			app := strings.TrimSuffix(e.Name(), ".manifest.json")
			if !validDemoName(app) || (only != "" && app != only) {
				continue
			}
			info, err := e.Info()
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			if err != nil {
				return nil, err
			}
			i, ok := at[app]
			if !ok {
				i = len(out)
				at[app] = i
				out = append(out, demoOutput{demoAppKey: demoAppKey{acct, app}, version: v.Name()})
			}
			if info.Mode().IsRegular() {
				out[i].bytes += info.Size()
			}
		}
	}
	return out, nil
}

// Why an app is held (demoOutput.held).
const (
	heldByRow  = "a registry row runs it as something other than a valid demo"
	heldByRefs = "its settings references could not be read in full"
)

// demoSelection is one look at the store for the demo account's apps.
type demoSelection struct {
	// outs is every output present, marked.
	outs []demoOutput
	// hold says why an app is held, "" when it is not, for any app,
	// whether or not it has outputs.
	hold func(app string) string
	// held is every held app of the demo account, outputs or not, as
	// "<app>: <why>".
	held []string
}

// selection is one look at the store for the demo account's apps (only,
// when set). except is the version about to be staged, which is kept.
func (r *demoRetention) selection(ctx context.Context, only, except string, strict bool) (sel demoSelection, err error) {
	if r.onPins != nil {
		r.onPins()
	}
	acct, err := r.demoAccount()
	if err != nil {
		return sel, err
	}
	if r.reg == nil {
		return sel, os.ErrPermission
	}
	routes, err := r.reg.List()
	if err != nil {
		return sel, fmt.Errorf("list routes: %w", err)
	}
	pins, reserved, inc, err := r.pinSet(ctx, routes, strict)
	if err != nil {
		return sel, err
	}
	live, liveErr := linkTargets(filepath.Join(r.optDir, "live"))
	if liveErr != nil {
		if strict {
			return sel, fmt.Errorf("live links: %w", liveErr)
		}
		live = release.StagedPaths{}
	}
	guarded := map[string]bool{}
	for _, rt := range routes {
		if release.RouteAccount(rt) == acct && !r.validDemoRow(rt) {
			guarded[rt.App] = true
		}
	}
	hold := func(app string) string {
		switch {
		case guarded[app]:
			return heldByRow
		case inc != nil && inc.Covers(acct, app):
			return heldByRefs
		}
		return ""
	}
	outs, err := r.listOutputs(acct, only)
	if err != nil {
		return sel, err
	}
	adopted := map[string][]string{}
	for _, o := range outs {
		for _, p := range o.spellings(r.optDir) {
			if live[p] {
				adopted[o.app] = append(adopted[o.app], o.version)
				break
			}
		}
	}
	if liveErr != nil {
		// The estimate, with the live links unread: what the rows say was
		// adopted. It only counts.
		for _, rt := range routes {
			if release.RouteAccount(rt) == acct && release.ValidVersion(rt.Version) {
				adopted[rt.App] = append(adopted[rt.App], rt.Version)
			}
		}
	}
	for i := range outs {
		o := &outs[i]
		o.pinned = o.version == except || pinned(pins, r.optDir, *o)
		o.held = hold(o.app)
		o.inFlight = inFlight(o.version, adopted[o.app])
		o.reserved = pinned(reserved, r.optDir, *o)
	}
	var held []string
	note := func(app string) {
		if why := hold(app); why != "" && !slices.Contains(held, app+": "+why) {
			held = append(held, app+": "+why)
		}
	}
	for _, rt := range routes {
		if release.RouteAccount(rt) == acct && validDemoName(rt.App) && (only == "" || rt.App == only) {
			note(rt.App)
		}
	}
	for _, o := range outs {
		note(o.app)
	}
	sort.Strings(held)
	return demoSelection{outs: outs, hold: hold, held: held}, nil
}

// planRemovals is what retention removes from outs: every output nothing
// pins that is not its app's newest pending output, and nothing of a held
// app. unremoved counts, per app, what it should remove and keeps: a held
// app's outputs it would otherwise remove, and pending outputs beyond one
// where the names cannot be ordered.
func planRemovals(outs []demoOutput) (remove []int, unremoved map[string]int) {
	unremoved = map[string]int{}
	pending := map[string][]int{}
	var apps []string
	for i, o := range outs {
		switch {
		case o.pinned:
		case o.inFlight:
			if pending[o.app] == nil {
				apps = append(apps, o.app)
			}
			pending[o.app] = append(pending[o.app], i)
		case o.held != "":
			unremoved[o.app]++
		default:
			remove = append(remove, i)
		}
	}
	for _, app := range apps {
		idx := pending[app]
		newest, ordered := -1, true
		var top uint64
		for _, i := range idx {
			g, ok := demoGeneration(outs[i].version)
			if !ok {
				ordered = false
				break
			}
			if newest < 0 || g > top {
				newest, top = i, g
			}
		}
		if !ordered {
			unremoved[app] += len(idx) - 1
			continue
		}
		for _, i := range idx {
			switch {
			case i == newest:
			case outs[i].held != "":
				unremoved[app]++
			default:
				remove = append(remove, i)
			}
		}
	}
	sort.Ints(remove)
	return remove, unremoved
}

// demoBacklog is the accounting invariant behind the backlog: for each app,
// the larger of the outputs it keeps above its bound (demoOutputBound plus
// those a generation reserves), however they are pinned or held, and the
// outputs retention should have removed and did not. So an app above its
// bound always shows, whatever kept its outputs.
func demoBacklog(kept []demoOutput, unremoved map[string]int) int {
	count, reserved := map[string]int{}, map[string]int{}
	for _, o := range kept {
		count[o.app]++
		if o.reserved {
			reserved[o.app]++
		}
	}
	for app := range unremoved {
		if _, ok := count[app]; !ok {
			count[app] = 0
		}
	}
	total := 0
	for app, n := range count {
		total += max(n-demoOutputBound-reserved[app], unremoved[app], 0)
	}
	return total
}

// removeOutput deletes one output beneath its version directory, the
// executable first, as purgeDemoVersions does.
func (r *demoRetention) removeOutput(o demoOutput) error {
	exe := o.path(r.optDir)
	if r.onRemove != nil {
		r.onRemove(exe)
	}
	for _, name := range []string{o.app, o.app + ".manifest.json"} {
		if err := r.remove(filepath.Dir(exe), name); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return nil
}

// demoRetentionResult is one run's outcome, for the log and the record.
type demoRetentionResult struct {
	removed     []string
	outputs     int
	outputBytes int64
	backlog     int
	// held is every held app, as "<app>: <why>" (demoSelection.held).
	held []string
	err  error
}

// retain is one retention run, deleting only under the lock and on a
// complete pin set.
func (r *demoRetention) retain(ctx context.Context) demoRetentionResult {
	var res demoRetentionResult
	var sel demoSelection
	if !r.locked {
		res.err = errors.New("the adopt pass lock is not held")
	} else {
		sel, res.err = r.selection(ctx, "", "", true)
	}
	if res.err != nil {
		// Deletes nothing. The backlog is estimated on what does read.
		est, err := r.selection(ctx, "", "", false)
		if err != nil {
			res.backlog = -1
			return res
		}
		remove, unremoved := planRemovals(est.outs)
		for _, i := range remove {
			unremoved[est.outs[i].app]++
		}
		res.backlog, res.held = demoBacklog(est.outs, unremoved), est.held
		for _, o := range est.outs {
			res.outputs++
			res.outputBytes += o.bytes
		}
		return res
	}
	outs := sel.outs
	remove, unremoved := planRemovals(outs)
	gone := map[int]bool{}
	var failed []error
	for _, i := range remove {
		o := outs[i]
		if err := r.removeOutput(o); err != nil {
			failed = append(failed, fmt.Errorf("%s: %w", o.path(r.optDir), err))
			unremoved[o.app]++
			continue
		}
		gone[i] = true
		res.removed = append(res.removed, o.app+"@"+o.version)
	}
	var kept []demoOutput
	for i, o := range outs {
		if !gone[i] {
			kept = append(kept, o)
			res.outputs++
			res.outputBytes += o.bytes
		}
	}
	res.backlog, res.held = demoBacklog(kept, unremoved), sel.held
	if len(sel.held) > 0 {
		failed = append(failed, fmt.Errorf("kept every build of %s", strings.Join(sel.held, "; ")))
	}
	if len(failed) > 0 {
		res.err = errors.Join(failed...)
	}
	return res
}

// run is retention as RunAdopt calls it: retain, log, and record.
func (r *demoRetention) run(ctx context.Context) demoRetentionResult {
	if r == nil || !r.box.BoxMode() {
		return demoRetentionResult{}
	}
	res := r.retain(ctx)
	if len(res.removed) > 0 {
		r.logf("adopt: demo build retention: removed %d demo builds, %d kept (%d bytes): %v", len(res.removed), res.outputs, res.outputBytes, res.removed)
	}
	if res.err != nil {
		r.logf("adopt: demo build retention kept every build it could not prove was unused: %v (backlog %d)", res.err, res.backlog)
	}
	r.saveStatus(res)
	return res
}

// saveStatus records res, carrying the backlog's start across runs. A
// record that cannot be written is logged: it is status, never a gate.
func (r *demoRetention) saveStatus(res demoRetentionResult) {
	if r.record == nil {
		return
	}
	s, err := r.record()
	if err != nil {
		r.logf("adopt: demo build retention: record: %v", err)
		return
	}
	defer s.Close()
	now := r.now().UTC()
	var prev demoRetentionStatus
	if raw, err := s.Read(demoRetentionRecord); err == nil {
		_ = json.Unmarshal(raw, &prev)
	}
	next := demoRetentionStatus{Schema: 1, At: now, Outputs: res.outputs, OutputBytes: res.outputBytes, Backlog: res.backlog, Held: res.held}
	if res.backlog < 0 {
		// Nothing read at all: keep the last known numbers.
		next.Outputs, next.OutputBytes, next.Backlog, next.Held = prev.Outputs, prev.OutputBytes, max(prev.Backlog, 1), prev.Held
	}
	if res.err != nil {
		next.Reason = res.err.Error()
	}
	if next.Backlog > 0 {
		next.BacklogSince = now
		if prev.Backlog > 0 && !prev.BacklogSince.IsZero() {
			next.BacklogSince = prev.BacklogSince
		}
	}
	raw, err := json.Marshal(next)
	if err == nil {
		err = s.Write(demoRetentionRecord, raw)
	}
	if err != nil {
		r.logf("adopt: demo build retention: record: %v", err)
	}
}

// beforeStage is the pending-output cleanup (plan slice 1, step 4), run
// through release.WithBeforeStage before a new output is staged: for a
// demo app, every staged output of that app that nothing pins (a failed
// job's leftover) goes first. If that cannot run in full, the stage is
// refused and nothing is deleted; the next attempt retries.
//
// path is the VersionPath about to be written, in either layout
// (<ver>/<account>/<app>, or the ops account's <ver>/<app>). A path that is
// not the demo account's tmp-demo- app is left to stage. One that is, on a
// box that cannot bound it (the demo account is the ops account, or the
// name is not a demo name), is refused.
func (r *demoRetention) beforeStage(ctx context.Context, path string) error {
	if r == nil || !r.box.BoxMode() {
		return nil
	}
	ver, k, ok := r.outputAt(path)
	if !ok || k.acct != r.box.Account || !strings.HasPrefix(k.app, demo.AppPrefix) {
		return nil
	}
	if _, err := r.demoAccount(); err != nil {
		return fmt.Errorf("demo build cleanup: %w", err)
	}
	if !validDemoName(k.app) {
		return fmt.Errorf("demo build cleanup: %q is not a demo app name, so its build is not staged", k.app)
	}
	if !r.locked {
		return errors.New("demo build cleanup: the adopt pass lock is not held")
	}
	sel, err := r.selection(ctx, k.app, ver, true)
	if err != nil {
		return fmt.Errorf("demo build cleanup: %w", err)
	}
	outs := sel.outs
	if why := sel.hold(k.app); why != "" {
		return fmt.Errorf("demo build cleanup: %s: %s, so its build is not staged", k.app, why)
	}
	for _, o := range outs {
		if o.pinned {
			continue
		}
		if err := r.removeOutput(o); err != nil {
			return fmt.Errorf("demo build cleanup: %s: %w", o.path(r.optDir), err)
		}
		r.logf("adopt: demo build cleanup: removed %s@%s, which nothing pins, before staging %s", o.app, o.version, ver)
	}
	return nil
}

// admitRoute is the demo admission, asked of every route before the
// release pass does anything with it (release.WithRouteAdmission), so no
// pass can stage, restage, reuse or adopt a demo output unless it holds the
// adopt pass lock on a correctly configured demo box. Without it a pass
// that could not take the lock could adopt an output a locked pass is
// removing. A demo route here is a tmp-demo- app of the demo account; on a
// box whose demo settings do not validate, any tmp-demo- app. Every other
// route is admitted.
func (r *demoRetention) admitRoute(rt registry.Route) error {
	if r == nil || !strings.HasPrefix(rt.App, demo.AppPrefix) {
		return nil
	}
	if r.boxErr != nil {
		return fmt.Errorf("host.env sets CARLOS_DEMO_BOX, but the demo settings (CARLOS_DEMO_BOX, CARLOS_DEMO_ACCOUNT, CARLOS_DEMO_FLEET, CARLOS_DEMO_DOMAIN) are invalid (%v), so no demo build is adopted", r.boxErr)
	}
	if !r.box.BoxMode() || release.RouteAccount(rt) != r.box.Account {
		return nil
	}
	if _, err := r.demoAccount(); err != nil {
		return err
	}
	if !validDemoName(rt.App) {
		return fmt.Errorf("%q is not a demo app name, so its builds are not adopted", rt.App)
	}
	if !r.locked {
		return errors.New("this pass does not hold the adopt pass lock, so no demo build is adopted; the next pass tries again")
	}
	return nil
}

// outputAt reads path as a canonical VersionPath in either layout: the
// version, account and app it names.
func (r *demoRetention) outputAt(path string) (string, demoAppKey, bool) {
	rel, err := filepath.Rel(filepath.Join(r.optDir, "versions"), path)
	if err != nil {
		return "", demoAppKey{}, false
	}
	parts := strings.Split(rel, string(filepath.Separator))
	var k demoAppKey
	switch len(parts) {
	case 2:
		k = demoAppKey{release.OpsAccount, parts[1]}
	case 3:
		k = demoAppKey{parts[1], parts[2]}
	default:
		return "", demoAppKey{}, false
	}
	ver := parts[0]
	if !release.ValidVersion(ver) || release.VersionPath(r.optDir, k.acct, ver, k.app) != filepath.Clean(path) {
		return "", demoAppKey{}, false
	}
	return ver, k, true
}

// demoAdoptions is the demo account's tmp-demo- routes' adopted versions by
// host, read before a pass so afterPass can tell whether it adopted one.
// It decides only whether retention runs, never what it removes. nil when
// there is nothing to compare (no demo box, or the registry did not list).
func (r *demoRetention) demoAdoptions() map[string]string {
	if r == nil || !r.box.BoxMode() || r.reg == nil {
		return nil
	}
	routes, err := r.reg.List()
	if err != nil {
		return nil
	}
	out := map[string]string{}
	for _, rt := range routes {
		if release.RouteAccount(rt) == r.box.Account && strings.HasPrefix(rt.App, demo.AppPrefix) {
			out[rt.Host] = rt.Version
		}
	}
	return out
}

// adoptPassRetention is the demo build retention a root adopt pass runs,
// from its mode flags and whether it took the adopt pass lock: none on a
// -config-only or -restart-only pass, which adopts nothing; locked only
// when the lock was taken (without it retention deletes nothing and a demo
// stage is refused); hourly (retention runs even when the pass adopted no
// demo version) unless -stage-only. build makes the retention for a lock
// state.
func adoptPassRetention(configOnly, restartOnly, stageOnly bool, lockErr error, build func(locked bool) *demoRetention) (*demoRetention, bool) {
	if configOnly || restartOnly {
		return nil, false
	}
	return build(lockErr == nil), !stageOnly
}

// adoptPassAround is runAdoptUnderRootRelease's release pass inside the
// demo build retention its mode and lock allow (adoptPassRetention). build
// makes the retention for a lock state (productionDemoRetentionFor).
func adoptPassAround(ctx context.Context, configOnly, restartOnly, stageOnly bool, lockErr error, build func(locked bool) *demoRetention, pass func(demo ...release.PassOption) error) func() error {
	r, hourly := adoptPassRetention(configOnly, restartOnly, stageOnly, lockErr, build)
	return r.around(ctx, hourly, pass)
}

// productionDemoRetentionFor is adoptPassAround's build on this box.
func productionDemoRetentionFor(reg routeLister, rootPins release.PinSource) func(locked bool) *demoRetention {
	return func(locked bool) *demoRetention { return productionDemoRetention(reg, rootPins, locked) }
}

// afterPass runs retention after a pass that adopted a demo version, and
// on every hourly pass as the backstop. before is demoAdoptions from before
// the pass; nil (unknown) counts as an adoption.
func (r *demoRetention) afterPass(ctx context.Context, hourly bool, before map[string]string) {
	if r == nil || !r.box.BoxMode() {
		return
	}
	if !hourly && before != nil {
		after := r.demoAdoptions()
		changed := after == nil
		for host, v := range after {
			if before[host] != v {
				changed = true
			}
		}
		if !changed {
			return
		}
	}
	r.run(ctx)
}

// around is one release pass as RunAdopt runs it on any box: pass gets the
// demo admission (WithRouteAdmission, admitRoute) and the pending-output
// cleanup (WithBeforeStage) as its options, and retention runs after it
// when it adopted a demo version, or on the hourly pass.
func (r *demoRetention) around(ctx context.Context, hourly bool, pass func(demo ...release.PassOption) error) func() error {
	return func() error {
		before := r.demoAdoptions()
		err := pass(release.WithRouteAdmission(r.admitRoute), release.WithBeforeStage(r.beforeStage))
		r.afterPass(ctx, hourly, before)
		return err
	}
}
