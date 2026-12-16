//go:build linux

package instancectl

// Binary-app jit (#405, spec rev 5 "The invariant"): every binary start
// reads its host's owner once, decides jit from that owner's root-staged
// manifest of the staged build the start names (a live-link start never
// gets jit), and passes the unit through jitOwnerGate, which writes the
// owner-stamped drop-in or strictly removes it before systemd starts the
// unit. The same gate runs before every egress try-restart.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/cgroup"
	"github.com/carlosframework/platform/internal/execsandbox"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

const bjHost = "shop.example.com"

var (
	bjOwnerA = jitOwner{Acct: "acme", App: "shop"}
	bjOwnerB = jitOwner{Acct: "bolt", App: "cart"}
)

// bjFix is a binary box: a version store, an exe root, a drop-in
// directory, and a systemctl fake with a model of what systemd loaded
// (loaded: MemoryDenyWriteExecute per unit, rebuilt from disk on every
// daemon-reload for every unit it knows and every drop-in directory, and
// read from disk the first time a unit is referenced). The Server is
// reached through its Handler, so no socket is needed.
type bjFix struct {
	host              string
	opt, exe, dropins string
	s                 *Server
	ctl               *fakeCtl

	mu      sync.Mutex
	owners  []jitOwner // HostApp's answers in turn; the last repeats
	ownerAt int
	loaded  map[string]string
	atStart map[string]string // a unit's jit drop-in bytes at its last start; "" absent
	started map[string]bool
	inv     map[string]int
	// loadedAtStart is the MemoryDenyWriteExecute systemd held a unit
	// loaded with at its last start.
	loadedAtStart map[string]string
	// flip injects a disagreement after submission: each start of a unit
	// named here leaves systemd holding it loaded with the opposite of
	// what its files say.
	flip map[string]bool
	// staleStarts is how many of a unit's next starts leave its invocation
	// as it was (a stale RemainAfterExit run the start did not replace).
	staleStarts map[string]int
	// startHook, when set, runs as a start of unit is answered, outside
	// f.mu, with n the number of that unit's starts so far (1 for the
	// first): a test makes one submission take time there.
	startHook func(unit string, n int)
	starts    map[string]int
}

func newBJ(t *testing.T, owners ...jitOwner) *bjFix {
	t.Helper()
	return newBJAt(t, bjHost, owners...)
}

// newBJAt is newBJ for host.
func newBJAt(t *testing.T, host string, owners ...jitOwner) *bjFix {
	t.Helper()
	f := &bjFix{host: host, opt: t.TempDir(), exe: t.TempDir(), dropins: t.TempDir(), owners: owners,
		loaded: map[string]string{}, atStart: map[string]string{}, started: map[string]bool{}, inv: map[string]int{},
		loadedAtStart: map[string]string{}, flip: map[string]bool{}, staleStarts: map[string]int{}, starts: map[string]int{}}
	f.ctl = &fakeCtl{answers: map[string]string{
		"show -p InvocationID,Result,ExecMainStatus,ExecMainCode": "InvocationID=feed\nResult=success\nExecMainStatus=0\nExecMainCode=exited\n",
	}, fail: map[string]error{}}
	f.ctl.dynamic = f.dynamic
	f.s = &Server{
		Systemctl: f.ctl.run, removeSandbox: func(string) error { return nil },
		DropInDir: f.dropins, ExeRoot: f.exe, OptDir: f.opt, CgroupRoot: filepath.Join(t.TempDir(), "cgroup"),
		Logf: t.Logf,
		HostApp: func(h string) (string, string, error) {
			f.mu.Lock()
			defer f.mu.Unlock()
			if h != f.host || len(f.owners) == 0 {
				return "", "", errors.New("no such route")
			}
			o := f.owners[min(f.ownerAt, len(f.owners)-1)]
			f.ownerAt++
			return o.Acct, o.App, nil
		},
		// Warmed: this service has reloaded before, so nothing is owed.
		jitReloadedOnce: true,
	}
	return f
}

func (f *bjFix) hostAppCalls() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.ownerAt
}

func (f *bjFix) dropInPath(unit string) string {
	return filepath.Join(f.dropins, unit+".d", JITDropInName)
}

// mdweOnDisk is what systemd would load for unit from the files now.
func (f *bjFix) mdweOnDisk(unit string) string {
	if b, err := os.ReadFile(f.dropInPath(unit)); err == nil && strings.Contains(string(b), "MemoryDenyWriteExecute=no") {
		return "no"
	}
	return "yes"
}

func (f *bjFix) dynamic(args []string) (string, bool) {
	line := strings.Join(args, " ")
	if args[0] == "start" {
		f.mu.Lock()
		f.starts[args[len(args)-1]]++
		n, hook := f.starts[args[len(args)-1]], f.startHook
		f.mu.Unlock()
		if hook != nil {
			hook(args[len(args)-1], n)
		}
	}
	unit := args[len(args)-1]
	f.mu.Lock()
	defer f.mu.Unlock()
	switch {
	case args[0] == "start":
		b, err := os.ReadFile(f.dropInPath(unit))
		if err != nil {
			b = nil
		}
		f.atStart[unit] = string(b)
		f.started[unit] = true
		f.ensureLoaded(unit)
		f.loadedAtStart[unit] = f.loaded[unit]
		if f.staleStarts[unit] > 0 {
			f.staleStarts[unit]--
		} else {
			f.inv[unit]++
		}
		if f.flip[unit] {
			f.loaded[unit] = otherMDWE(f.mdweOnDisk(unit))
		}
		return "", true
	case args[0] == "daemon-reload":
		known := map[string]bool{}
		for u := range f.loaded {
			known[u] = true
		}
		entries, _ := os.ReadDir(f.dropins)
		for _, e := range entries {
			if u, ok := strings.CutSuffix(e.Name(), ".d"); ok {
				known[u] = true
			}
		}
		for u := range known {
			f.loaded[u] = f.mdweOnDisk(u)
		}
		return "", true
	case strings.HasPrefix(line, "show -p InvocationID --value "):
		return f.invText(unit) + "\n", true
	case strings.HasPrefix(line, "show -p InvocationID,MemoryDenyWriteExecute "):
		f.ensureLoaded(unit)
		return "InvocationID=" + f.invText(unit) + "\nMemoryDenyWriteExecute=" + f.loaded[unit] + "\n", true
	case strings.HasPrefix(line, "show -p MemoryDenyWriteExecute --value "):
		f.ensureLoaded(unit)
		return f.loaded[unit] + "\n", true
	case strings.HasPrefix(line, "show -p InvocationID,Result,ExecMainStatus,ExecMainCode,MemoryDenyWriteExecute "):
		f.ensureLoaded(unit)
		return "InvocationID=feed\nResult=success\nExecMainStatus=0\nExecMainCode=exited\nMemoryDenyWriteExecute=" + f.loaded[unit] + "\n", true
	case strings.HasPrefix(line, "show -p Slice,NeedDaemonReload"):
		u := args[3]
		f.ensureLoaded(u)
		return "Slice=" + SliceName(f.host) + "\nNeedDaemonReload=no\n" + genMemoryShow + "MemoryDenyWriteExecute=" + f.loaded[u] + "\n" + genSliceAtTier, true
	}
	return "", false
}

// ensureLoaded loads unit from the files the first time it is referenced,
// as systemd does for a unit it does not hold. Under f.mu.
func (f *bjFix) ensureLoaded(unit string) {
	if _, ok := f.loaded[unit]; !ok {
		f.loaded[unit] = f.mdweOnDisk(unit)
	}
}

// invText is unit's current invocation as show --value prints it. Under
// f.mu.
func (f *bjFix) invText(unit string) string {
	if f.inv[unit] == 0 {
		return ""
	}
	return "inv" + strconv.Itoa(f.inv[unit])
}

func otherMDWE(v string) string {
	if v == "no" {
		return "yes"
	}
	return "no"
}

// stage stages o's build of ver, and its binary manifest declaring jit.
func (f *bjFix) stage(t *testing.T, o jitOwner, ver string, jit bool) StagedExe {
	t.Helper()
	acct := release.RouteAccount(registry.Route{Account: o.Acct})
	x := f.stageBuild(t, acct, ver, o.App)
	f.stageManifest(t, acct, ver, o.App, bjManifest(o.App, ver, x.Digest, jit))
	return x
}

func (f *bjFix) stageBuild(t *testing.T, acct, ver, app string) StagedExe {
	t.Helper()
	path := release.VersionPath(f.opt, acct, ver, app)
	return StagedExe{Path: path, Version: ver, Digest: writeStaged(t, path, "build "+acct+"/"+app+" "+ver)}
}

func (f *bjFix) stageManifest(t *testing.T, acct, ver, app string, m release.Manifest) {
	t.Helper()
	raw, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	if err := release.StageManifest(f.opt, acct, ver, app, raw); err != nil {
		t.Fatal(err)
	}
}

func bjManifest(app, ver, digest string, jit bool) release.Manifest {
	return release.Manifest{Schema: 1, App: app, Version: ver, Kind: "binary", JIT: jit,
		Artifacts: map[string]release.Artifact{"linux-amd64": {File: app, SHA256: digest, Size: 1}}}
}

// link points the host's live link at target.
func (f *bjFix) link(t *testing.T, target string) {
	t.Helper()
	repointLiveLink(t, f.opt, f.host, target)
}

func (f *bjFix) plant(t *testing.T, unit, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(f.dropInPath(unit)), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(f.dropInPath(unit), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// blockRemoval makes the unit's jit drop-in a non-empty directory, which
// no removal can take.
func (f *bjFix) blockRemoval(t *testing.T, unit string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(f.dropInPath(unit), "x"), 0o755); err != nil {
		t.Fatal(err)
	}
}

func (f *bjFix) atStartOf(unit string) (string, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	b, ok := f.atStart[unit]
	return b, f.started[unit] && ok
}

// bjRole is one binary start: its request path, its unit and the link its
// mount is laid out at.
type bjRole struct {
	name, path, unit, app string
}

func bjRoles(f *bjFix) []bjRole {
	h := f.host
	iid := provision.InstanceID(h)
	mem := "&memory_max=" + strconv.FormatInt(cgroup.TierDefault.MemoryMax, 10)
	return []bjRole{
		{"run", "/start?host=" + h + "&role=run" + mem, UnitName(RoleRun, h), filepath.Join(f.exe, iid, "app")},
		{"sidecar", "/start?host=" + h + "&role=sidecar" + mem, UnitName(RoleSidecar, h), filepath.Join(f.exe, iid, "app")},
		{"seed", "/seed?host=" + h + mem, UnitName(RoleSeed, h), filepath.Join(f.exe, iid, "app")},
		{"gen", "/start?host=" + h + "&role=run&gen=7" + mem, GenUnitName(h, 7), filepath.Join(f.exe, GenKey(h, 7), "app")},
		{"cmd", "/cmd?host=" + h + mem, UnitName(RoleCmd, h), filepath.Join(f.exe, iid, CmdExeApp)},
		{"tty", "/tty?host=" + h + mem, UnitName(RoleTTY, h), filepath.Join(f.exe, iid, TTYExeApp)},
	}
}

func bjRoleNamed(f *bjFix, name string) bjRole {
	for _, r := range bjRoles(f) {
		if r.name == name {
			return r
		}
	}
	panic(name)
}

func withExe(path string, x StagedExe) string {
	return path + "&exe=" + url.QueryEscape(x.Path) + "&version=" + url.QueryEscape(x.Version) + "&digest=" + x.Digest
}

func (f *bjFix) post(path string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	f.s.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodPost, path, nil))
	return rec
}

func (f *bjFix) mustPost(t *testing.T, path string) {
	t.Helper()
	if rec := f.post(path); rec.Code != http.StatusOK {
		t.Fatalf("POST %s = %d: %s\ncalls:\n%s", path, rec.Code, rec.Body.String(), f.ctl.joined())
	}
}

// bjCallIndex is the index of the first recorded call that starts with
// prefix, or -1.
func bjCallIndex(c *fakeCtl, prefix string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	for i, l := range c.calls {
		if strings.HasPrefix(l, prefix) {
			return i
		}
	}
	return -1
}

// startedUnit reports whether any recorded call starts unit.
func startedUnit(c *fakeCtl, unit string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, l := range c.calls {
		if strings.HasPrefix(l, "start ") && strings.HasSuffix(l, " "+unit) {
			return true
		}
	}
	return false
}

// Every binary role, with jit and without, named by a staged exe and by
// the live link: at systemctl start the unit's drop-in is the owner's
// stamped one exactly when the start names the staged build and its
// manifest declares jit, and absent otherwise (a drop-in a previous jit
// start left is removed first). Rule 6 (spec rev 5): a start on the live
// link never gets jit, even when the link is exactly the owner's own
// staged jit build; the positive control is the same release named by its
// exe. The mount is laid out as it is today: the staged path, or the live
// link.
func TestBinaryJITStartWritesTheDropInAndANonJITRemovesIt(t *testing.T) {
	for _, role := range []string{"run", "sidecar", "seed", "gen", "cmd", "tty"} {
		for _, jit := range []bool{true, false} {
			for _, byExe := range []bool{true, false} {
				t.Run(fmt.Sprintf("%s/jit=%v/exe=%v", role, jit, byExe), func(t *testing.T) {
					f := newBJ(t, bjOwnerA)
					x := f.stage(t, bjOwnerA, "v1", jit)
					f.link(t, x.Path)
					r := bjRoleNamed(f, role)
					granted := jit && byExe
					if !granted {
						f.plant(t, r.unit, JITDropInFor(bjOwnerA))
					}
					path, mount := r.path, filepath.Join(LiveDir, bjHost)
					if byExe {
						path, mount = withExe(r.path, x), x.Path
					}
					f.mustPost(t, path)
					got, ok := f.atStartOf(r.unit)
					if !ok {
						t.Fatalf("%s was not started:\n%s", r.unit, f.ctl.joined())
					}
					want := ""
					if granted {
						want = JITDropInFor(bjOwnerA)
					}
					if got != want {
						t.Fatalf("the drop-in at start = %q, want %q", got, want)
					}
					if got := f.loadedAtStart[r.unit]; got != mdweFor(granted) {
						t.Fatalf("started loaded with MemoryDenyWriteExecute=%s, want %s", got, mdweFor(granted))
					}
					if target, err := os.Readlink(r.app); err != nil || target != mount {
						t.Fatalf("the mount = %q (%v), want %q", target, err, mount)
					}
				})
			}
		}
	}
}

// Rule 4: the drop-in carries its owner. One the box holds that is not
// this owner's stamp (the rootfs bytes, unstamped, or another owner's) is
// rewritten as this owner's and systemd reloaded before the start.
func TestUnstampedOrForeignDropInIsReplacedBeforeStart(t *testing.T) {
	for name, planted := range map[string]string{"unstamped": JITDropIn, "foreign": JITDropInFor(bjOwnerB)} {
		t.Run(name, func(t *testing.T) {
			f := newBJ(t, bjOwnerA)
			x := f.stage(t, bjOwnerA, "v1", true)
			f.link(t, x.Path)
			r := bjRoleNamed(f, "run")
			f.plant(t, r.unit, planted)
			f.mustPost(t, withExe(r.path, x))
			if got, _ := f.atStartOf(r.unit); got != JITDropInFor(bjOwnerA) {
				t.Fatalf("the drop-in at start = %q, want the owner's", got)
			}
			reload, start := bjCallIndex(f.ctl, "daemon-reload"), bjCallIndex(f.ctl, "start "+r.unit)
			if reload < 0 || reload > start {
				t.Fatalf("no daemon-reload before the start:\n%s", f.ctl.joined())
			}
		})
	}
}

// Rule 4's second half: a start reads the owner once. HostApp answers A,
// then B (the host reassigned while the start was paused): A's jit start,
// naming A's staged build, validates, decides and stamps for A alone. A
// later start for B without jit removes A's drop-in; B's jit start
// stamps it as B's.
func TestStartPausedAcrossReassignmentStampsTheOwnerItRead(t *testing.T) {
	f := newBJ(t, bjOwnerA, bjOwnerB)
	xa := f.stage(t, bjOwnerA, "v1", true)
	r := bjRoleNamed(f, "run")
	f.mustPost(t, withExe(r.path, xa))
	if got, _ := os.ReadFile(f.dropInPath(r.unit)); string(got) != JITDropInFor(bjOwnerA) {
		t.Fatalf("A's start left %q, want A's stamp", got)
	}
	if n := f.hostAppCalls(); n != 1 {
		t.Fatalf("one start read the owner %d times, want once", n)
	}
	xb := f.stage(t, bjOwnerB, "v1", false)
	f.mustPost(t, withExe(r.path, xb))
	if got, _ := f.atStartOf(r.unit); got != "" {
		t.Fatalf("B's start without jit ran with %q", got)
	}
	xb2 := f.stage(t, bjOwnerB, "v2", true)
	f.mustPost(t, withExe(r.path, xb2))
	if got, _ := f.atStartOf(r.unit); got != JITDropInFor(bjOwnerB) {
		t.Fatalf("B's jit start ran with %q, want B's stamp", got)
	}
}

// A host reused by another owner never inherits the drop-in a unit of the
// previous one left: the run unit and generation 7, each with the old
// owner's drop-in planted, start without it, or with the new owner's.
func TestReusedHostNeverInheritsAJITDropIn(t *testing.T) {
	for _, role := range []string{"run", "gen"} {
		for _, jit := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/jit=%v", role, jit), func(t *testing.T) {
				f := newBJ(t, bjOwnerA)
				x := f.stage(t, bjOwnerA, "v1", jit)
				f.link(t, x.Path)
				r := bjRoleNamed(f, role)
				f.plant(t, r.unit, JITDropInFor(bjOwnerB))
				f.mustPost(t, withExe(r.path, x))
				want := ""
				if jit {
					want = JITDropInFor(bjOwnerA)
				}
				if got, _ := f.atStartOf(r.unit); got != want {
					t.Fatalf("the drop-in at start = %q, want %q", got, want)
				}
			})
		}
	}
}

// Rule 2: when the drop-in cannot be removed the start is refused, for
// every role, before systemctl start.
func TestStartRefusedWhenTheDropInCannotBeRemoved(t *testing.T) {
	for _, role := range []string{"run", "sidecar", "seed", "gen", "cmd", "tty"} {
		t.Run(role, func(t *testing.T) {
			f := newBJ(t, bjOwnerA)
			x := f.stage(t, bjOwnerA, "v1", false)
			f.link(t, x.Path)
			r := bjRoleNamed(f, role)
			f.blockRemoval(t, r.unit)
			rec := f.post(r.path)
			if rec.Code != http.StatusBadGateway {
				t.Fatalf("status = %d (%s), want 502", rec.Code, rec.Body.String())
			}
			if startedUnit(f.ctl, r.unit) {
				t.Fatalf("a start whose drop-in could not be removed reached systemctl start:\n%s", f.ctl.joined())
			}
		})
	}
}

// Versions whose names begin with two dots are versions (P1-4): one that
// declares jit gets it through a staged exe. Through the live link it gets
// none, as every live-link start (rule 6).
func TestDotDotVersionGetsJITThroughItsStagedExe(t *testing.T) {
	for _, byExe := range []bool{true, false} {
		t.Run(fmt.Sprintf("exe=%v", byExe), func(t *testing.T) {
			f := newBJ(t, bjOwnerA)
			x := f.stage(t, bjOwnerA, "..v2", true)
			f.link(t, x.Path)
			r := bjRoleNamed(f, "run")
			path := r.path
			if byExe {
				path = withExe(path, x)
			}
			f.mustPost(t, path)
			want := ""
			if byExe {
				want = JITDropInFor(bjOwnerA)
			}
			if got, _ := f.atStartOf(r.unit); got != want {
				t.Fatalf("the drop-in at start = %q, want %q", got, want)
			}
		})
	}
}

// The legacy account mapping holds for a staged exe: an owner whose
// registry account is a legacy name (not a sqid) reads as ops, so its
// build under the ops path is its own and gets jit. An ordinary account
// naming the ops path names someone else's build and is refused (403)
// before anything is read or started. (A start on the live link gets no
// jit at all, rule 6: TestBinaryJITStartWritesTheDropInAndANonJITRemovesIt.)
func TestLegacyAccountGetsJITThroughTheOpsPath(t *testing.T) {
	legacy := jitOwner{Acct: "paul@keymail.dev", App: "shop"}
	for name, tc := range map[string]struct {
		owner jitOwner
		code  int
	}{
		"an invalid legacy account reads as ops (honoured)": {legacy, http.StatusOK},
		"an ordinary account on the ops path":               {bjOwnerA, http.StatusForbidden},
	} {
		t.Run(name, func(t *testing.T) {
			f := newBJ(t, tc.owner)
			x := f.stage(t, jitOwner{Acct: release.OpsAccount, App: "shop"}, "v2", true)
			r := bjRoleNamed(f, "run")
			rec := f.post(withExe(r.path, x))
			if rec.Code != tc.code {
				t.Fatalf("status = %d (%s), want %d", rec.Code, rec.Body.String(), tc.code)
			}
			if tc.code != http.StatusOK {
				if startedUnit(f.ctl, r.unit) {
					t.Fatalf("a refused start reached systemctl start:\n%s", f.ctl.joined())
				}
				return
			}
			if got, _ := f.atStartOf(r.unit); got != JITDropInFor(tc.owner) {
				t.Fatalf("the drop-in at start = %q, want the legacy owner's", got)
			}
		})
	}
}

// A manifest that is missing, unreadable, or a rootfs release's grants no
// jit to a binary start; a binary one that declares it does (the control),
// through the start that names its staged exe (a live-link start gets none,
// rule 6).
func TestUnreadableOrRootfsManifestGrantsNoJIT(t *testing.T) {
	for name, tc := range map[string]struct {
		manifest func(f *bjFix, t *testing.T, x StagedExe)
		jit      bool
	}{
		"binary jit (control)": {func(f *bjFix, t *testing.T, x StagedExe) {
			f.stageManifest(t, "acme", "v1", "shop", bjManifest("shop", "v1", x.Digest, true))
		}, true},
		"missing": {func(*bjFix, *testing.T, StagedExe) {}, false},
		"unparsable": {func(f *bjFix, t *testing.T, x StagedExe) {
			if err := os.WriteFile(release.StagedManifestPath(f.opt, "acme", "v1", "shop"), []byte(`{"jit": true`), 0o644); err != nil {
				t.Fatal(err)
			}
		}, false},
		"unreadable (a directory)": {func(f *bjFix, t *testing.T, x StagedExe) {
			if err := os.Mkdir(release.StagedManifestPath(f.opt, "acme", "v1", "shop"), 0o755); err != nil {
				t.Fatal(err)
			}
		}, false},
		"rootfs with jit": {func(f *bjFix, t *testing.T, x StagedExe) {
			f.stageManifest(t, "acme", "v1", "shop", release.Manifest{Schema: 1, App: "shop", Version: "v1", Kind: release.KindRootfs, JIT: true,
				Artifacts: map[string]release.Artifact{release.RootfsArtifactKey: {File: release.RootfsArtifactFile, SHA256: x.Digest, Size: 1}},
				Processes: map[string]release.Process{release.ProcessWeb: {Command: []string{"/app/serve"}, WorkingDir: "/app"}}})
			// The premise: a valid rootfs manifest that declares jit, not
			// one the read refuses (which the cases above cover).
			if m, err := release.ReadStagedManifest(f.opt, "acme", "v1", "shop"); err != nil || m == nil || m.Kind != release.KindRootfs || !m.JIT {
				t.Fatalf("the rootfs manifest reads as %+v, %v", m, err)
			}
		}, false},
	} {
		t.Run(name, func(t *testing.T) {
			f := newBJ(t, bjOwnerA)
			x := f.stageBuild(t, "acme", "v1", "shop")
			tc.manifest(f, t, x)
			f.link(t, x.Path)
			r := bjRoleNamed(f, "run")
			for _, byExe := range []bool{false, true} {
				path := r.path
				if byExe {
					path = withExe(path, x)
				}
				f.mustPost(t, path)
				want := ""
				if tc.jit && byExe {
					want = JITDropInFor(bjOwnerA)
				}
				if got, _ := f.atStartOf(r.unit); got != want {
					t.Fatalf("%s: the drop-in at start = %q, want %q", path, got, want)
				}
			}
		})
	}
}

// Root decides from what root staged, never from the request: a jit=1 in
// the query of a start whose manifest does not declare jit writes
// nothing. The control: the same request with a jit manifest writes it.
func TestBinaryJITComesOnlyFromTheStagedManifest(t *testing.T) {
	for _, staged := range []bool{false, true} {
		t.Run(fmt.Sprintf("manifest jit=%v", staged), func(t *testing.T) {
			f := newBJ(t, bjOwnerA)
			x := f.stage(t, bjOwnerA, "v1", staged)
			f.link(t, x.Path)
			r := bjRoleNamed(f, "run")
			f.mustPost(t, withExe(r.path, x)+"&jit=1")
			_, err := os.Stat(f.dropInPath(r.unit))
			if staged != (err == nil) {
				t.Fatalf("manifest jit=%v, drop-in present=%v", staged, err == nil)
			}
		})
	}
}

// Decision 8 and genView: on a warmed service, with no jit file, no debt,
// and the slice and tier already right, systemd still holding the unit
// loaded with MemoryDenyWriteExecute=no is reason enough to reload before
// a start without jit.
func TestGenViewMDWEAloneForcesAReload(t *testing.T) {
	f := newBJ(t, bjOwnerA)
	x := f.stage(t, bjOwnerA, "v1", false)
	f.link(t, x.Path)
	r := bjRoleNamed(f, "gen")
	f.loaded[r.unit] = "no"
	if f.s.jitReloadOwed() {
		t.Fatal("the fixture owes a reload already")
	}
	f.mustPost(t, r.path)
	reload, start := bjCallIndex(f.ctl, "daemon-reload"), bjCallIndex(f.ctl, "start "+r.unit)
	if reload < 0 || start < 0 || reload > start {
		t.Fatalf("no daemon-reload before the start:\n%s", f.ctl.joined())
	}
	if f.loaded[r.unit] != "yes" {
		t.Fatalf("the unit started loaded with MemoryDenyWriteExecute=%s", f.loaded[r.unit])
	}
}

// Generation retirement takes the generation's jit drop-in and, having
// removed one, owes the next start a reload.
func TestRemoveGenFilesTakesTheDropInAndOwesAReload(t *testing.T) {
	f := newBJ(t, bjOwnerA)
	unit := GenUnitName(bjHost, 7)
	f.plant(t, unit, JITDropInFor(bjOwnerA))
	if f.s.jitReloadOwed() {
		t.Fatal("the fixture owes a reload already")
	}
	if _, err := f.s.removeGenFiles(unit); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(f.dropInPath(unit)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the jit drop-in survived retirement: %v", err)
	}
	if !f.s.jitReloadOwed() {
		t.Fatal("a removed jit drop-in owes no reload")
	}
}

// Decision 7: a demo box refuses a jit release with demo.ErrPolicy (403)
// before gVisor preparation or any layout: native run, native generation
// and gVisor run. systemctl is never called and nothing is written.
func TestDemoBoxRefusesAJITBinaryRelease(t *testing.T) {
	for _, tc := range []struct {
		name   string
		gvisor bool
		role   string
	}{{"native run", false, "run"}, {"native gen", false, "gen"}, {"gvisor", true, "run"}} {
		t.Run(tc.name, func(t *testing.T) {
			f := newBJ(t, bjOwnerA)
			x := f.stage(t, bjOwnerA, "v1", true)
			f.link(t, x.Path)
			f.s.DemoBox = true
			if tc.gvisor {
				f.s.SandboxEffective = execsandbox.EffectiveGVisor
				f.s.HostDemo = func(string) (*registry.Route, error) { return &registry.Route{DemoID: "demo"}, nil }
				f.s.SandboxBaseline = func() error { return nil }
				f.s.SandboxRunsc = func(context.Context) error { return nil }
				// A gVisor runtime that passed its probe (gvisorStartFixture's).
				f.s.gvisorIdentityTest = func() (string, error) { return "runtime-identity", nil }
				f.s.gvisorProbeIdentity, f.s.probed, f.s.report = "runtime-identity", true, ProbeReport{Ready: true}
			}
			r := bjRoleNamed(f, tc.role)
			rec := f.post(withExe(r.path, x))
			if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "DEMO-POLICY") {
				t.Fatalf("status = %d (%s), want 403 DEMO-POLICY", rec.Code, rec.Body.String())
			}
			if calls := f.ctl.joined(); calls != "" {
				t.Fatalf("a refused demo start called systemctl:\n%s", calls)
			}
			entries, _ := os.ReadDir(f.dropins)
			if len(entries) != 0 {
				t.Fatalf("a refused demo start wrote under the drop-in directory: %v", entries)
			}
		})
	}
}

// Rule 3: the isolation probe never gets the drop-in. Its start runs (so
// the check below is not vacuous) and nothing is written for it.
func TestBinaryProbeNeverGetsTheJITDropIn(t *testing.T) {
	f := newBJ(t, bjOwnerA)
	f.stage(t, bjOwnerA, "v1", true)
	f.s.ProbeOut = filepath.Join(t.TempDir(), "probe.out")
	f.s.FixtureOK = func() error { return nil }
	f.s.LocalAddrs = boxAddrs
	f.s.RunProbe(context.Background())
	if !startedUnit(f.ctl, probeUnit) {
		t.Fatalf("the probe unit did not start:\n%s", f.ctl.joined())
	}
	if _, err := os.Stat(f.dropInPath(probeUnit)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the probe has a jit drop-in: %v", err)
	}
	if b, ok := f.atStartOf(probeUnit); !ok || b != "" {
		t.Fatalf("the probe started with %q (started %v)", b, ok)
	}
}

// clearBinaryJITDropIn is the binary units' removal alone: a rootfs
// unit's drop-in is the rootfs proof's to take, so it is refused and left.
func TestClearBinaryJITDropInRefusesRootfsUnits(t *testing.T) {
	f := newBJ(t, bjOwnerA)
	for _, unit := range []string{
		RootfsUnitName(RoleRun, bjHost), RootfsGenUnitName(bjHost, 7), WorkerUnitName(bjHost, "jobs"),
		RootfsUnitName(RoleCmd, bjHost), RootfsUnitName(RoleTTY, bjHost),
	} {
		f.plant(t, unit, JITDropIn)
		if removed, err := f.s.clearBinaryJITDropIn(unit); err == nil || removed {
			t.Errorf("%s: removed=%v err=%v, want a refusal", unit, removed, err)
		}
		if _, err := os.Stat(f.dropInPath(unit)); err != nil {
			t.Errorf("%s: the rootfs drop-in went: %v", unit, err)
		}
	}
	if f.s.jitReloadOwed() {
		t.Fatal("a refusal owes a reload")
	}
	unit := UnitName(RoleSidecar, bjHost)
	f.plant(t, unit, JITDropInFor(bjOwnerA))
	if removed, err := f.s.clearBinaryJITDropIn(unit); err != nil || !removed {
		t.Fatalf("a binary unit's drop-in: removed=%v err=%v", removed, err)
	}
	if !f.s.jitReloadOwed() {
		t.Fatal("a removal owes no reload")
	}
	if removed, err := f.s.clearBinaryJITDropIn(unit); err != nil || removed {
		t.Fatalf("an absent drop-in: removed=%v err=%v", removed, err)
	}
}

// egressJITBox is a host slice running the binary sidecar, revoked to
// empty with nothing on carlos-instances.slice, so egress restarts it.
// The control service's systemctl (the gate's reload) and the asserter's
// (its try-restart) share one call log.
func egressJITBox(t *testing.T, owner jitOwner) (*Server, *EgressAsserter, *egressCtl, string) {
	t.Helper()
	slice, sidecar := SliceName(egressHost), UnitName(RoleSidecar, egressHost)
	root := t.TempDir()
	cgroupSlice(t, root, slice, true)
	cgroupService(t, root, slice, sidecar, true)
	ctl := newEgressCtl()
	ctl.setHeld(slice, "10.0.5.20/32")
	ctl.setHeld(InstancesSlice, "")
	ctl.active[sidecar] = "active"
	shared := func(ctx context.Context, args ...string) (string, error) {
		if len(args) == 1 && args[0] == "daemon-reload" {
			ctl.mu.Lock()
			ctl.calls = append(ctl.calls, "daemon-reload")
			ctl.mu.Unlock()
			return "", nil
		}
		return ctl.run(ctx, args...)
	}
	s := &Server{Systemctl: shared, DropInDir: t.TempDir(), Logf: t.Logf, jitReloadedOnce: true,
		HostApp: func(h string) (string, string, error) {
			if h != egressHost {
				return "", "", errors.New("no such route")
			}
			return owner.Acct, owner.App, nil
		}}
	e := newEgressAsserter(ctl, staticSource(EgressPolicy{}, nil))
	e.Systemctl, e.CgroupRoot = shared, root
	e.RestartGate = s.restartGate
	return s, e, ctl, sidecar
}

// Review focus 1: the host was reassigned (now B) while A's sidecar runs
// with A's drop-in. A revoke's restart first removes A's drop-in and
// reloads, then restarts. A drop-in that cannot be removed (a non-empty
// directory) skips the restart, keeps the revoke due and reports it.
func TestEgressRevokeRestartRemovesAForeignOwnersDropInFirst(t *testing.T) {
	t.Run("removed, reloaded, restarted", func(t *testing.T) {
		s, e, ctl, sidecar := egressJITBox(t, bjOwnerB)
		path := filepath.Join(s.DropInDir, sidecar+".d", JITDropInName)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(JITDropInFor(bjOwnerA)), 0o644); err != nil {
			t.Fatal(err)
		}
		mustAssert(t, e, egressHost)
		if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("A's drop-in survived B's revoke: %v", err)
		}
		calls := ctl.takeCalls()
		reload, restart := -1, -1
		for i, c := range calls {
			if c == "daemon-reload" && reload < 0 {
				reload = i
			}
			if c == "try-restart "+sidecar && restart < 0 {
				restart = i
			}
		}
		if reload < 0 || restart < 0 || reload > restart {
			t.Fatalf("want daemon-reload before try-restart %s:\n%s", sidecar, strings.Join(calls, "\n"))
		}
	})
	t.Run("a dangling symlink (Astra task review P2-6)", func(t *testing.T) {
		s, e, ctl, sidecar := egressJITBox(t, bjOwnerB)
		path := filepath.Join(s.DropInDir, sidecar+".d", JITDropInName)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(filepath.Join(t.TempDir(), "gone.conf"), path); err != nil {
			t.Fatal(err)
		}
		mustAssert(t, e, egressHost)
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("the unverified entry survived the restart's gate: %v", err)
		}
		calls := strings.Join(ctl.takeCalls(), "\n")
		reload, restart := strings.Index(calls, "daemon-reload"), strings.Index(calls, "try-restart "+sidecar)
		if reload < 0 || restart < 0 || reload > restart {
			t.Fatalf("want daemon-reload before try-restart %s:\n%s", sidecar, calls)
		}
	})
	t.Run("a drop-in that cannot be removed", func(t *testing.T) {
		s, e, ctl, sidecar := egressJITBox(t, bjOwnerB)
		if err := os.MkdirAll(filepath.Join(s.DropInDir, sidecar+".d", JITDropInName, "x"), 0o755); err != nil {
			t.Fatal(err)
		}
		err := e.Assert(context.Background(), egressHost)
		if err == nil || !strings.Contains(err.Error(), sidecar) {
			t.Fatalf("Assert = %v, want the failure reported for %s", err, sidecar)
		}
		for _, c := range ctl.takeCalls() {
			if strings.HasPrefix(c, "try-restart ") {
				t.Fatalf("restarted although the gate refused: %s", c)
			}
		}
		if !e.isRestartDue(SliceName(egressHost)) {
			t.Fatal("the revoke is not kept due")
		}
		if rep := e.Reports()[egressHost]; rep.State != EgressFailing {
			t.Fatalf("report = %+v, want failing", rep)
		}
	})
}

// The current owner's own drop-in survives an egress restart untouched,
// with no reload.
func TestEgressRestartKeepsTheCurrentOwnersDropIn(t *testing.T) {
	s, e, ctl, sidecar := egressJITBox(t, bjOwnerB)
	path := filepath.Join(s.DropInDir, sidecar+".d", JITDropInName)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(JITDropInFor(bjOwnerB)), 0o644); err != nil {
		t.Fatal(err)
	}
	mustAssert(t, e, egressHost)
	if got, err := os.ReadFile(path); err != nil || string(got) != JITDropInFor(bjOwnerB) {
		t.Fatalf("the owner's drop-in = %q, %v", got, err)
	}
	calls := ctl.takeCalls()
	restarted := false
	for _, c := range calls {
		if c == "daemon-reload" {
			t.Fatalf("an unchanged drop-in reloaded systemd:\n%s", strings.Join(calls, "\n"))
		}
		restarted = restarted || c == "try-restart "+sidecar
	}
	if !restarted {
		t.Fatalf("the sidecar was not restarted:\n%s", strings.Join(calls, "\n"))
	}
}

// Astra branch review R3 P1-3: the owner line is unambiguous. Two registry
// rows whose raw values merely concatenate to the same "<acct>/<app>" text
// never share a stamp: the host's current row is not eligible (an app that
// is not a valid app name, or an account holding the separator), so a
// revoke's restart removes the drop-in and reloads first, although its
// bytes are exactly what JITDropInFor would write for the current row. The
// control: a legacy account name (the ops mapping) keeps its own stamp
// with no reload.
func TestEgressRestartNeverKeepsAStampWhoseOwnerTextCollides(t *testing.T) {
	for name, tc := range map[string]struct {
		current, earlier jitOwner
		kept             bool
	}{
		"an app holding the separator": {jitOwner{Acct: "acme", App: "evil/shop"}, jitOwner{Acct: "acme/evil", App: "shop"}, false},
		"an account holding it":        {jitOwner{Acct: "acme/evil", App: "shop"}, jitOwner{Acct: "acme", App: "evil/shop"}, false},
		"a legacy account (control)":   {jitOwner{Acct: "paul@keymail.dev", App: "shop"}, jitOwner{Acct: "paul@keymail.dev", App: "shop"}, true},
	} {
		t.Run(name, func(t *testing.T) {
			if JITDropInFor(tc.current) != JITDropInFor(tc.earlier) {
				t.Fatal("the premise: both rows' stamps are the same bytes")
			}
			s, e, ctl, sidecar := egressJITBox(t, tc.current)
			path := filepath.Join(s.DropInDir, sidecar+".d", JITDropInName)
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte(JITDropInFor(tc.earlier)), 0o644); err != nil {
				t.Fatal(err)
			}
			mustAssert(t, e, egressHost)
			calls := ctl.takeCalls()
			reload, restart := slices.Index(calls, "daemon-reload"), slices.Index(calls, "try-restart "+sidecar)
			if restart < 0 {
				t.Fatalf("the sidecar was not restarted:\n%s", strings.Join(calls, "\n"))
			}
			_, err := os.Stat(path)
			if tc.kept {
				if err != nil || reload >= 0 {
					t.Fatalf("the legacy owner's own stamp: present err=%v, reload at %d:\n%s", err, reload, strings.Join(calls, "\n"))
				}
				return
			}
			if !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("a stamp whose text collides survived the restart's gate: %v", err)
			}
			if reload < 0 || reload > restart {
				t.Fatalf("want daemon-reload before try-restart %s:\n%s", sidecar, strings.Join(calls, "\n"))
			}
		})
	}
}

// bindEgressFence hands the asserter the control service's restart gate:
// the gate it installs is the one that removes a foreign owner's drop-in.
func TestBindEgressFenceWiresTheRestartGate(t *testing.T) {
	ctl := &fakeCtl{}
	dropins := t.TempDir()
	s := &Server{Systemctl: ctl.run, DropInDir: dropins, Logf: t.Logf, jitReloadedOnce: true,
		HostApp: func(string) (string, string, error) { return bjOwnerB.Acct, bjOwnerB.App, nil }}
	s.Egress = &EgressAsserter{}
	s.bindEgressFence()
	if s.Egress.RestartGate == nil {
		t.Fatal("bindEgressFence left the asserter without a restart gate")
	}
	unit := UnitName(RoleSidecar, bjHost)
	path := filepath.Join(dropins, unit+".d", JITDropInName)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(JITDropInFor(bjOwnerA)), 0o644); err != nil {
		t.Fatal(err)
	}
	release, err := s.Egress.RestartGate(context.Background(), bjHost, SliceName(bjHost), unit)
	if err != nil {
		t.Fatal(err)
	}
	release()
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the wired gate left a foreign owner's drop-in: %v", err)
	}
	if !ctlCalled(ctl, "daemon-reload") {
		t.Fatalf("the wired gate did not reload:\n%s", ctl.joined())
	}
}

// Astra task review P1-2: B's revoke removed A's drop-in, but the reload
// failed, so the revoke stays due (persisted in DueDir) while systemd still
// holds the sidecar loaded with MemoryDenyWriteExecute=no. A FRESH control
// service retrying the revoke finds no file and no removal of its own, and
// still reloads before the try-restart, so the restart runs with "yes".
func TestEgressRevokeRetriedByAFreshControllerReloadsFirst(t *testing.T) {
	slice, sidecar := SliceName(egressHost), UnitName(RoleSidecar, egressHost)
	root, dropins, due := t.TempDir(), t.TempDir(), t.TempDir()
	cgroupSlice(t, root, slice, true)
	cgroupService(t, root, slice, sidecar, true)
	ctl := newEgressCtl()
	ctl.setHeld(slice, "10.0.5.20/32")
	ctl.setHeld(InstancesSlice, "")
	ctl.active[sidecar] = "active"
	path := filepath.Join(dropins, sidecar+".d", JITDropInName)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(JITDropInFor(bjOwnerA)), 0o644); err != nil {
		t.Fatal(err)
	}
	// systemd's model: what the sidecar is loaded with, changed only by a
	// successful daemon-reload; what each try-restart ran with.
	var mu sync.Mutex
	loaded, reloadFails := "no", true
	var restartedWith []string
	shared := func(ctx context.Context, args ...string) (string, error) {
		mu.Lock()
		switch {
		case len(args) == 1 && args[0] == "daemon-reload":
			fails := reloadFails
			if !fails {
				loaded = "yes"
				if b, err := os.ReadFile(path); err == nil && strings.Contains(string(b), "MemoryDenyWriteExecute=no") {
					loaded = "no"
				}
			}
			mu.Unlock()
			ctl.mu.Lock()
			ctl.calls = append(ctl.calls, "daemon-reload")
			ctl.mu.Unlock()
			if fails {
				return "Failed to reload daemon", errors.New("exit status 1")
			}
			return "", nil
		case len(args) == 2 && args[0] == "try-restart" && args[1] == sidecar:
			restartedWith = append(restartedWith, loaded)
		}
		mu.Unlock()
		return ctl.run(ctx, args...)
	}
	controller := func(warm bool) (*Server, *EgressAsserter) {
		s := &Server{Systemctl: shared, DropInDir: dropins, Logf: t.Logf, jitReloadedOnce: warm,
			HostApp: func(string) (string, string, error) { return bjOwnerB.Acct, bjOwnerB.App, nil }}
		e := newEgressAsserter(ctl, staticSource(EgressPolicy{}, nil))
		e.Systemctl, e.CgroupRoot, e.DueDir = shared, root, due
		e.RestartGate = s.restartGate
		return s, e
	}

	_, first := controller(true)
	if err := first.Assert(context.Background(), egressHost); err == nil {
		t.Fatal("the first controller's revoke reported done although its reload failed")
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("A's drop-in is still there: %v", err)
	}
	if len(restartedWith) != 0 {
		t.Fatalf("restarted after a failed reload: %v", restartedWith)
	}

	mu.Lock()
	reloadFails = false
	mu.Unlock()
	ctl.takeCalls()
	_, fresh := controller(false)
	mustAssert(t, fresh, egressHost)
	calls := strings.Join(ctl.takeCalls(), "\n")
	reload, restart := strings.Index(calls, "daemon-reload"), strings.Index(calls, "try-restart "+sidecar)
	if reload < 0 || restart < 0 || reload > restart {
		t.Fatalf("the fresh controller did not reload before its try-restart:\n%s", calls)
	}
	if len(restartedWith) != 1 || restartedWith[0] != "yes" {
		t.Fatalf("the sidecar restarted loaded with MemoryDenyWriteExecute=%v, want yes", restartedWith)
	}
}

// Astra branch review R3 P1-1: a jit drop-in's removal and the reload it
// owes are one step to every decision that can skip a reload. Each
// remover is suspended right after its file has gone (jitRemovalHook),
// and there, before it returns, a revoke tries to restart the unit: it
// must reload first. Removing first and recording the debt after would
// let the revoke see no file and no debt and try-restart the unit on the
// grant systemd still holds loaded.
//   - B's start gate removes A's stamp (wantNone) while B's revoke of the
//     sidecar restarts it: the whole egress revoke runs in the gap.
//   - a revoke's own gate removes A's stamp (wantKeep) while another
//     revoke of the same owner restarts the unit.
//   - generation retirement takes the generation's stamp, and, apart,
//     its directory once a stamp was written there after the strict
//     removal (a start of the generation's gate in between).
//   - a rootfs removal (removeJITDropIn) owes the reload in the gap.
func TestARemovalOwesItsReloadBeforeItsFileGoes(t *testing.T) {
	plant := func(t *testing.T, s *Server, unit string) string {
		t.Helper()
		path := filepath.Join(s.DropInDir, unit+".d", JITDropInName)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(JITDropInFor(bjOwnerA)), 0o644); err != nil {
			t.Fatal(err)
		}
		return path
	}
	// inGap arms s's removal hook: the first removal of unit that took
	// its file runs check there, once (a removal check itself makes
	// finds nothing and passes on).
	inGap := func(s *Server, unit string, path string, check func()) *atomic.Bool {
		var ran atomic.Bool
		s.jitRemovalHook = func(u string) {
			if u != unit {
				return
			}
			if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
				return
			}
			if ran.CompareAndSwap(false, true) {
				check()
			}
		}
		return &ran
	}
	reloadedBeforeRestart := func(t *testing.T, calls []string, unit string) {
		t.Helper()
		reload, restart := slices.Index(calls, "daemon-reload"), slices.Index(calls, "try-restart "+unit)
		if reload < 0 || restart < 0 || reload > restart {
			t.Fatalf("in the gap, want daemon-reload before try-restart %s:\n%s", unit, strings.Join(calls, "\n"))
		}
	}
	// gapRestart is a revoke's restart of unit made in the gap through the
	// gate egress uses: the gate, then the try-restart it guards.
	gapRestart := func(t *testing.T, s *Server, ctl *egressCtl, unit string) []string {
		t.Helper()
		ctl.takeCalls()
		release, err := s.restartGate(context.Background(), egressHost, SliceName(egressHost), unit)
		if err != nil {
			t.Fatalf("restartGate in the gap: %v", err)
		}
		_, _ = ctl.run(context.Background(), "try-restart", unit)
		release()
		return ctl.takeCalls()
	}

	t.Run("a start's gate, and the egress revoke in the gap", func(t *testing.T) {
		s, e, ctl, sidecar := egressJITBox(t, bjOwnerB)
		path := plant(t, s, sidecar)
		var calls []string
		ran := inGap(s, sidecar, path, func() {
			ctl.takeCalls()
			mustAssert(t, e, egressHost)
			calls = ctl.takeCalls()
		})
		if _, err := s.jitOwnerGate(context.Background(), egressHost, sidecar, bjOwnerB, wantNone, false); err != nil {
			t.Fatal(err)
		}
		if !ran.Load() {
			t.Fatal("the revoke never ran in the gap")
		}
		reloadedBeforeRestart(t, calls, sidecar)
	})
	t.Run("a revoke's gate, and another revoke in the gap", func(t *testing.T) {
		s, _, ctl, sidecar := egressJITBox(t, bjOwnerB)
		path := plant(t, s, sidecar)
		var calls []string
		ran := inGap(s, sidecar, path, func() { calls = gapRestart(t, s, ctl, sidecar) })
		release, err := s.restartGate(context.Background(), egressHost, SliceName(egressHost), sidecar)
		if err != nil {
			t.Fatal(err)
		}
		release()
		if !ran.Load() {
			t.Fatal("the second revoke never ran in the gap")
		}
		reloadedBeforeRestart(t, calls, sidecar)
	})
	t.Run("generation retirement's strict removal", func(t *testing.T) {
		s, _, ctl, _ := egressJITBox(t, bjOwnerB)
		unit := GenUnitName(egressHost, 7)
		path := plant(t, s, unit)
		var calls []string
		ran := inGap(s, unit, path, func() { calls = gapRestart(t, s, ctl, unit) })
		if _, err := s.removeGenFiles(unit); err != nil {
			t.Fatal(err)
		}
		if !ran.Load() {
			t.Fatal("the revoke never ran in the gap")
		}
		reloadedBeforeRestart(t, calls, unit)
	})
	t.Run("generation retirement's directory, holding a stamp written since", func(t *testing.T) {
		s, _, ctl, _ := egressJITBox(t, bjOwnerB)
		unit := GenUnitName(egressHost, 7)
		path := filepath.Join(s.DropInDir, unit+".d", JITDropInName)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		var calls []string
		var hooks int
		s.jitRemovalHook = func(u string) {
			if u != unit {
				return
			}
			hooks++
			switch hooks {
			case 1: // the strict removal found nothing; a start writes A's stamp
				plant(t, s, unit)
			case 2: // the directory, and the stamp in it, have gone
				if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
					t.Errorf("the directory's removal left the stamp: %v", err)
				}
				calls = gapRestart(t, s, ctl, unit)
			}
		}
		if _, err := s.removeGenFiles(unit); err != nil {
			t.Fatal(err)
		}
		if hooks < 2 {
			t.Fatalf("the directory's removal never reached the gap (%d)", hooks)
		}
		reloadedBeforeRestart(t, calls, unit)
		if !s.jitReloadOwed() {
			t.Fatal("taking a directory that held a stamp owes no reload once it returns")
		}
	})
	t.Run("a rootfs removal", func(t *testing.T) {
		s, _, _, _ := egressJITBox(t, bjOwnerB)
		unit := RootfsUnitName(RoleRun, egressHost)
		path := plant(t, s, unit)
		var owed bool
		ran := inGap(s, unit, path, func() { owed = s.jitReloadOwed() })
		if !s.removeJITDropIn(unit) {
			t.Fatal("nothing removed")
		}
		if !ran.Load() || !owed {
			t.Fatalf("in the gap: ran=%v owed=%v, want the reload owed", ran.Load(), owed)
		}
	})
	// The control: a removal that finds no file owes nothing once it
	// returns, so a start without jit costs no reload.
	t.Run("an absent drop-in owes nothing (control)", func(t *testing.T) {
		s, _, _, sidecar := egressJITBox(t, bjOwnerB)
		if removed, err := s.clearBinaryJITDropIn(sidecar); err != nil || removed {
			t.Fatalf("removed=%v err=%v", removed, err)
		}
		if s.removeJITDropIn(RootfsUnitName(RoleRun, egressHost)) {
			t.Fatal("a rootfs removal took a file that was not there")
		}
		if s.jitReloadOwed() {
			t.Fatal("a removal that took nothing owes a reload")
		}
	})
}

// Astra task review P1-3: an owner whose registry app is not a valid app
// name (here one holding parent components) never makes root build a
// manifest path, so no manifest is read. A start on the live link reads
// none for any owner (rule 6). The control: a valid owner's start naming
// its staged exe reads one.
func TestAnInvalidRegistryAppTriggersNoManifestRead(t *testing.T) {
	for name, tc := range map[string]struct {
		owner jitOwner
		reads bool
	}{
		"a valid app (control)":         {bjOwnerA, true},
		"an app with parent components": {jitOwner{Acct: "acme", App: "../../../outside"}, false},
		"an app that is not a name":     {jitOwner{Acct: "acme", App: "Shop.v2"}, false},
	} {
		for _, byExe := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s/exe=%v", name, byExe), func(t *testing.T) {
				f := newBJ(t, tc.owner)
				// The build and a jit manifest where the owner's values
				// would put them, staged by hand around StageArtifact's
				// own name checks.
				path := release.VersionPath(f.opt, "acme", "v1", tc.owner.App)
				x := StagedExe{Path: path, Version: "v1", Digest: writeStaged(t, path, "build")}
				raw, _ := json.Marshal(bjManifest("shop", "v1", x.Digest, true))
				if err := os.WriteFile(path+".manifest.json", raw, 0o644); err != nil {
					t.Fatal(err)
				}
				f.link(t, path)
				reads := 0
				f.s.readStagedManifest = func(optDir, acct, ver, app string) (*release.Manifest, error) {
					reads++
					return release.ReadStagedManifest(optDir, acct, ver, app)
				}
				r := bjRoleNamed(f, "run")
				p := r.path
				if byExe {
					p = withExe(p, x)
				}
				f.post(p)
				if want := tc.reads && byExe; (reads > 0) != want {
					t.Fatalf("manifest reads = %d, want any: %v", reads, want)
				}
			})
		}
	}
}

// Astra branch review R3 P2-7: a start naming a staged exe is validated
// against its owner (the owner's own VersionPath and the attempt's digest)
// before root reads the manifest the request's version selects. Every
// binary role, with the owner's canonical path and a jit manifest staged
// beside it but a digest the build does not have, is refused 403 with no
// manifest read, nothing laid out and nothing started. The control: the
// same request with the build's digest reads the manifest and starts.
func TestAStagedExeIsValidatedBeforeItsManifestIsRead(t *testing.T) {
	for _, role := range []string{"run", "sidecar", "seed", "gen", "cmd", "tty"} {
		for _, valid := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/valid=%v", role, valid), func(t *testing.T) {
				f := newBJ(t, bjOwnerA)
				x := f.stage(t, bjOwnerA, "v1", true)
				if !valid {
					x.Digest = strings.Repeat("0", len(x.Digest))
				}
				reads := 0
				f.s.readStagedManifest = func(optDir, acct, ver, app string) (*release.Manifest, error) {
					reads++
					return release.ReadStagedManifest(optDir, acct, ver, app)
				}
				r := bjRoleNamed(f, role)
				rec := f.post(withExe(r.path, x))
				if valid {
					if rec.Code != http.StatusOK || reads == 0 {
						t.Fatalf("status = %d (%s), manifest reads = %d; want 200 and a read", rec.Code, rec.Body.String(), reads)
					}
					return
				}
				if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), ErrStagedExe.Error()) {
					t.Fatalf("status = %d (%s), want 403 naming the staged exe", rec.Code, rec.Body.String())
				}
				if reads != 0 {
					t.Fatalf("an exe root refused had its manifest read %d times", reads)
				}
				if startedUnit(f.ctl, r.unit) {
					t.Fatalf("a refused start reached systemctl start:\n%s", f.ctl.joined())
				}
				if _, err := os.Lstat(r.app); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("a refused start laid out its mount: %v", err)
				}
			})
		}
	}
}

// P1-1 ruling (option 1): a host's owner is read and registered as one
// step (claimHostOwner), and a different owner's start or egress restart is
// refused while a start is in flight.

// claimsHeld is the number of hosts with a registration or a waiter.
func claimsHeld(s *Server) int {
	s.hostClaimsMu.Lock()
	defer s.hostClaimsMu.Unlock()
	return len(s.hostClaims)
}

func callCount(c *fakeCtl) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.calls)
}

// A's start is registered and paused before its gate; the host is then
// reassigned to B. B's start is refused with 409 and touches nothing (no
// systemctl call, A's unit's drop-in and B's mount as they were). A
// completes with its own stamp; B's retry succeeds and its gate removes
// A's stamp. A one-shot (cmd, tty) holds its role's lock while paused, so
// B's refused attempt is a run start there; B's retry is always A's role.
func TestOverlappingOwnersAreRefusedUntilTheStartInFlightEnds(t *testing.T) {
	for _, role := range []string{"run", "sidecar", "seed", "gen", "cmd", "tty"} {
		t.Run(role, func(t *testing.T) {
			f := newBJ(t, bjOwnerA, bjOwnerB)
			xa := f.stage(t, bjOwnerA, "v1", true)
			xb := f.stage(t, bjOwnerB, "v1", false)
			r := bjRoleNamed(f, role)
			other := r
			if role == "cmd" || role == "tty" {
				other = bjRoleNamed(f, "run")
			}
			// Only the first gate pauses; any later one (B's, were it not
			// refused) runs straight through, so a broken refusal fails
			// this test instead of hanging it.
			paused, resume := make(chan struct{}), make(chan struct{})
			var first atomic.Bool
			f.s.jitGateHook = func(host, unit string) {
				if first.CompareAndSwap(false, true) {
					close(paused)
					<-resume
				}
			}
			done := make(chan *httptest.ResponseRecorder, 1)
			go func() { done <- f.post(withExe(r.path, xa)) }()
			<-paused

			calls := callCount(f.ctl)
			mount, _ := os.Readlink(other.app)
			rec := f.post(withExe(other.path, xb))
			if rec.Code != http.StatusConflict {
				close(resume)
				<-done
				t.Fatalf("B's start during A's = %d (%s), want 409", rec.Code, rec.Body.String())
			}
			if strings.Contains(rec.Body.String(), bjOwnerA.Acct+"/"+bjOwnerA.App) || strings.Contains(rec.Body.String(), bjOwnerA.Acct) {
				t.Errorf("the refusal names the other owner: %s", rec.Body.String())
			}
			if n := callCount(f.ctl); n != calls {
				t.Errorf("B's refused start made %d systemctl calls:\n%s", n-calls, f.ctl.joined())
			}
			if now, _ := os.Readlink(other.app); now != mount {
				t.Errorf("B's refused start moved the mount: %q, was %q", now, mount)
			}
			if _, err := os.Lstat(f.dropInPath(r.unit)); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("B's refused start wrote a drop-in: %v", err)
			}

			close(resume)
			if rec := <-done; rec.Code != http.StatusOK {
				t.Fatalf("A's start = %d: %s", rec.Code, rec.Body.String())
			}
			if got, _ := f.atStartOf(r.unit); got != JITDropInFor(bjOwnerA) {
				t.Fatalf("A's start ran with %q, want A's stamp", got)
			}
			f.mustPost(t, withExe(r.path, xb))
			if got, _ := f.atStartOf(r.unit); got != "" {
				t.Fatalf("B's retry ran with %q, want no drop-in", got)
			}
			if _, err := os.Lstat(f.dropInPath(r.unit)); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("B's retry left A's stamp: %v", err)
			}
			if n := claimsHeld(f.s); n != 0 {
				t.Fatalf("%d registrations left after every start returned", n)
			}
		})
	}
}

// Condition 2: egress holds the same registration across its gate and its
// try-restart. While A's start is in flight (the registration it holds),
// a revoke of the host, now B's, does not try-restart A's sidecar: the
// revoke stays due and is reported failing, and A's drop-in is untouched.
// Once A's start ends the retried revoke restarts it, B's gate first.
func TestEgressRestartForAnotherOwnerWaitsForTheStartInFlight(t *testing.T) {
	s, e, ctl, sidecar := egressJITBox(t, bjOwnerB)
	var mu sync.Mutex
	cur := bjOwnerA
	s.HostApp = func(h string) (string, string, error) {
		mu.Lock()
		defer mu.Unlock()
		if h != egressHost {
			return "", "", errors.New("no such route")
		}
		return cur.Acct, cur.App, nil
	}
	// A's start: registered, its stamp written, its systemctl start to come.
	_, _, releaseA, err := s.claimHostOwner(egressHost)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(s.DropInDir, sidecar+".d", JITDropInName)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(JITDropInFor(bjOwnerA)), 0o644); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	cur = bjOwnerB
	mu.Unlock()

	err = e.Assert(context.Background(), egressHost)
	if err == nil || !strings.Contains(err.Error(), sidecar) {
		t.Fatalf("Assert = %v, want the restart of %s reported failed", err, sidecar)
	}
	for _, c := range ctl.takeCalls() {
		if strings.HasPrefix(c, "try-restart ") || c == "daemon-reload" {
			t.Fatalf("egress acted during A's start: %s", c)
		}
	}
	if !e.isRestartDue(SliceName(egressHost)) {
		t.Fatal("the revoke is not kept due")
	}
	if rep := e.Reports()[egressHost]; rep.State != EgressFailing {
		t.Fatalf("report = %+v, want failing", rep)
	}
	if got, err := os.ReadFile(path); err != nil || string(got) != JITDropInFor(bjOwnerA) {
		t.Fatalf("A's drop-in during its start = %q, %v", got, err)
	}

	releaseA()
	mustAssert(t, e, egressHost)
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("B's retried revoke left A's drop-in: %v", err)
	}
	calls := strings.Join(ctl.takeCalls(), "\n")
	reload, restart := strings.Index(calls, "daemon-reload"), strings.Index(calls, "try-restart "+sidecar)
	if reload < 0 || restart < 0 || reload > restart {
		t.Fatalf("want daemon-reload before try-restart %s:\n%s", sidecar, calls)
	}
	if n := claimsHeld(s); n != 0 {
		t.Fatalf("%d registrations left after the restart", n)
	}
}

// Condition 3: two starts of the same owner on one host run at once: both
// are inside their gates together, and both succeed.
func TestSameOwnerStartsRunConcurrently(t *testing.T) {
	f := newBJ(t, bjOwnerA)
	x := f.stage(t, bjOwnerA, "v1", true)
	f.link(t, x.Path)
	var arrived sync.WaitGroup
	arrived.Add(2)
	both := make(chan struct{})
	go func() { arrived.Wait(); close(both) }()
	var stuck atomic.Bool
	f.s.jitGateHook = func(host, unit string) {
		arrived.Done()
		select {
		case <-both:
		case <-time.After(10 * time.Second):
			stuck.Store(true)
		}
	}
	recs := make(chan *httptest.ResponseRecorder, 2)
	// Two units with mounts of their own (the run and sidecar units share
	// the host's app mount).
	for _, role := range []string{"run", "gen"} {
		go func(path string) { recs <- f.post(path) }(bjRoleNamed(f, role).path)
	}
	for range 2 {
		if rec := <-recs; rec.Code != http.StatusOK {
			t.Errorf("a same-owner start = %d: %s", rec.Code, rec.Body.String())
		}
	}
	if stuck.Load() {
		t.Fatal("the two same-owner starts were never inside their gates together")
	}
	if n := claimsHeld(f.s); n != 0 {
		t.Fatalf("%d registrations left", n)
	}
}

// Every way out of a start releases its registration: after a refusal
// (403), a failure (502) and a conflict (409), a different owner's start
// succeeds and nothing stays registered.
func TestOwnerRegistrationIsReleasedOnEveryExit(t *testing.T) {
	t.Run("a refusal (403)", func(t *testing.T) {
		f := newBJ(t, bjOwnerA, bjOwnerB)
		xa := f.stage(t, bjOwnerA, "v1", false)
		xa.Digest = strings.Repeat("0", 64)
		r := bjRoleNamed(f, "run")
		if rec := f.post(withExe(r.path, xa)); rec.Code != http.StatusForbidden {
			t.Fatalf("A's start = %d (%s), want 403", rec.Code, rec.Body.String())
		}
		f.mustPost(t, withExe(r.path, f.stage(t, bjOwnerB, "v1", false)))
		if n := claimsHeld(f.s); n != 0 {
			t.Fatalf("%d registrations left", n)
		}
	})
	t.Run("a failure (502)", func(t *testing.T) {
		f := newBJ(t, bjOwnerA, bjOwnerB)
		r := bjRoleNamed(f, "run")
		f.blockRemoval(t, r.unit)
		if rec := f.post(withExe(r.path, f.stage(t, bjOwnerA, "v1", false))); rec.Code != http.StatusBadGateway {
			t.Fatalf("A's start = %d (%s), want 502", rec.Code, rec.Body.String())
		}
		f.mustPost(t, withExe(bjRoleNamed(f, "sidecar").path, f.stage(t, bjOwnerB, "v1", false)))
		if n := claimsHeld(f.s); n != 0 {
			t.Fatalf("%d registrations left", n)
		}
	})
	t.Run("a conflict (409)", func(t *testing.T) {
		f := newBJ(t, bjOwnerA, bjOwnerB)
		_, _, releaseA, err := f.s.claimHostOwner(bjHost)
		if err != nil {
			t.Fatal(err)
		}
		r := bjRoleNamed(f, "run")
		xb := f.stage(t, bjOwnerB, "v1", false)
		if rec := f.post(withExe(r.path, xb)); rec.Code != http.StatusConflict {
			t.Fatalf("B's start = %d (%s), want 409", rec.Code, rec.Body.String())
		}
		releaseA()
		releaseA() // release is safe to call twice
		if n := claimsHeld(f.s); n != 0 {
			t.Fatalf("%d registrations left after A's release", n)
		}
		f.mustPost(t, withExe(r.path, xb))
		if n := claimsHeld(f.s); n != 0 {
			t.Fatalf("%d registrations left", n)
		}
	})
}

// unnamedSliceBox is a hashed host's slice running its run unit, with an
// asserter that has no name for it (a restarted controller), wired to f's
// control service. A revoke of the slice therefore goes through the
// sweep's unnamed path (closeUnnamed, closeByRestart) and passes the
// restart gate with host "". pauseAfterGate, when set, holds that restart
// once its gate has registered and returned, before its try-restart.
func unnamedSliceBox(t *testing.T, f *bjFix) (e *EgressAsserter, ctl *egressCtl, unit string, pauseAfterGate func() (paused, resume chan struct{})) {
	t.Helper()
	slice := SliceName(f.host)
	unit = UnitName(RoleRun, f.host)
	root := t.TempDir()
	cgroupSlice(t, root, slice, true)
	cgroupService(t, root, slice, unit, true)
	ctl = newEgressCtl()
	ctl.setHeld(slice, "10.0.5.20/32")
	ctl.active[unit] = "active"
	e = newEgressAsserter(ctl, staticSource(EgressPolicy{}, nil))
	e.CgroupRoot = root
	var hold atomic.Pointer[[2]chan struct{}]
	e.RestartGate = func(ctx context.Context, host, slice, u string) (func(), error) {
		if host != "" {
			t.Errorf("the slice was named %q; this box needs it unnamed", host)
		}
		release, err := f.s.restartGate(ctx, host, slice, u)
		if p := hold.Swap(nil); p != nil && err == nil {
			close(p[0])
			<-p[1]
		}
		return release, err
	}
	return e, ctl, unit, func() (chan struct{}, chan struct{}) {
		p := &[2]chan struct{}{make(chan struct{}), make(chan struct{})}
		hold.Store(p)
		return p[0], p[1]
	}
}

// Paul's ruling on Astra's re-review, P1-1: registrations are keyed by
// instance ID, and an unnamed slice's restart registers the unknown owner.
// So a restart of a hashed slice no host is known for and a start of the
// host that slice belongs to (reassigned to B) always meet, whichever
// comes first, and the loser writes nothing.
func TestUnnamedSliceRestartAndAStartOfItsInstanceCollide(t *testing.T) {
	if provision.InstanceID(longEgressHost) == longEgressHost {
		t.Fatal("longEgressHost must have a hashed instance id")
	}
	t.Run("the revoke first: the start is refused", func(t *testing.T) {
		f := newBJAt(t, longEgressHost, bjOwnerB)
		xb := f.stage(t, bjOwnerB, "v1", true)
		r := bjRoleNamed(f, "run")
		e, ctl, unit, pause := unnamedSliceBox(t, f)
		f.plant(t, unit, JITDropInFor(bjOwnerA)) // A's stamp from before the reassignment
		paused, resume := pause()
		done := make(chan struct{})
		go func() { e.Sweep(context.Background()); close(done) }()
		<-paused
		if _, err := os.Lstat(f.dropInPath(unit)); !errors.Is(err, os.ErrNotExist) {
			close(resume)
			<-done
			t.Fatalf("the unnamed restart's gate kept A's stamp: %v", err)
		}
		calls := callCount(f.ctl)
		rec := f.post(withExe(r.path, xb))
		if rec.Code != http.StatusConflict {
			close(resume)
			<-done
			t.Fatalf("B's start during the unnamed restart = %d (%s), want 409", rec.Code, rec.Body.String())
		}
		if n := callCount(f.ctl); n != calls {
			t.Errorf("B's refused start made %d systemctl calls:\n%s", n-calls, f.ctl.joined())
		}
		if _, err := os.Lstat(f.dropInPath(unit)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("B's refused start wrote a drop-in: %v", err)
		}
		close(resume)
		<-done
		if !slices.Contains(ctl.takeCalls(), "try-restart "+unit) {
			t.Fatal("the unnamed restart did not finish its try-restart")
		}
		f.mustPost(t, withExe(r.path, xb))
		if got, _ := f.atStartOf(unit); got != JITDropInFor(bjOwnerB) {
			t.Fatalf("B's retry ran with %q, want B's stamp", got)
		}
		if n := claimsHeld(f.s); n != 0 {
			t.Fatalf("%d registrations left", n)
		}
	})
	t.Run("the start first: the revoke stays due", func(t *testing.T) {
		f := newBJAt(t, longEgressHost, bjOwnerB)
		xb := f.stage(t, bjOwnerB, "v1", true)
		r := bjRoleNamed(f, "run")
		e, ctl, unit, _ := unnamedSliceBox(t, f)
		f.plant(t, unit, JITDropInFor(bjOwnerA))
		paused, resume := make(chan struct{}), make(chan struct{})
		var first atomic.Bool
		f.s.jitGateHook = func(host, u string) {
			if first.CompareAndSwap(false, true) {
				close(paused)
				<-resume
			}
		}
		done := make(chan *httptest.ResponseRecorder, 1)
		go func() { done <- f.post(withExe(r.path, xb)) }()
		<-paused
		calls := callCount(f.ctl)
		e.Sweep(context.Background())
		for _, c := range ctl.takeCalls() {
			if strings.HasPrefix(c, "try-restart ") {
				close(resume)
				<-done
				t.Fatalf("the unnamed restart ran during B's start: %s", c)
			}
		}
		if n := callCount(f.ctl); n != calls {
			t.Errorf("the refused restart's gate made %d systemctl calls:\n%s", n-calls, f.ctl.joined())
		}
		if got, err := os.ReadFile(f.dropInPath(unit)); err != nil || string(got) != JITDropInFor(bjOwnerA) {
			t.Errorf("the refused restart touched the drop-in: %q, %v", got, err)
		}
		if !e.isRestartDue(SliceName(f.host)) {
			t.Error("the refused restart's revoke is not kept due")
		}
		close(resume)
		if rec := <-done; rec.Code != http.StatusOK {
			t.Fatalf("B's start = %d: %s", rec.Code, rec.Body.String())
		}
		if got, _ := f.atStartOf(unit); got != JITDropInFor(bjOwnerB) {
			t.Fatalf("B's start ran with %q, want B's stamp", got)
		}
		e.Sweep(context.Background())
		if !slices.Contains(ctl.takeCalls(), "try-restart "+unit) {
			t.Fatal("the retried revoke did not restart the unit once B's start ended")
		}
		if n := claimsHeld(f.s); n != 0 {
			t.Fatalf("%d registrations left", n)
		}
	})
}

// Task 4: the check after the start, the seed's checks before each
// submission, and the start line.

// bjCallsOf is the recorded calls that start with prefix and name unit.
func bjCallsOf(c *fakeCtl, prefix, unit string) []int {
	c.mu.Lock()
	defer c.mu.Unlock()
	var at []int
	for i, l := range c.calls {
		if strings.HasPrefix(l, prefix) && strings.HasSuffix(l, " "+unit) {
			at = append(at, i)
		}
	}
	return at
}

// bjSetFail makes every call starting with prefix fail (nil clears it).
func (f *bjFix) setFail(prefix string, err error) {
	f.ctl.mu.Lock()
	defer f.ctl.mu.Unlock()
	if err == nil {
		delete(f.ctl.fail, prefix)
		return
	}
	f.ctl.fail[prefix] = err
}

// populate makes unit's cgroup under the host slice report processes, so
// a wait on it can only time out (on a short budget), naming the unit.
func (f *bjFix) populate(t *testing.T, unit string) {
	t.Helper()
	dir := filepath.Join(f.s.CgroupRoot, parentSlices, SliceName(f.host), unit)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "cgroup.events"), []byte("populated 1\nfrozen 0\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	f.s.cgroupWaitBudget = 50 * time.Millisecond
}

// Decision 8: a binary unit that systemd started with a
// MemoryDenyWriteExecute other than the start's decision is stopped and
// refused (502), and the reload is owed. The disagreement is injected
// only after submission (flip), so every check before the start passed.
// Standing units (run, sidecar, cmd, tty) keep their drop-in. A
// generation whose kill is proven loses its files, the drop-in included;
// one whose kill is unproven keeps them and answers statusGenUnproven.
// The control: the same start without the injection succeeds.
func TestBinaryJITMismatchStopsTheUnit(t *testing.T) {
	for _, role := range []string{"run", "sidecar", "cmd", "tty"} {
		for _, jit := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s/jit=%v", role, jit), func(t *testing.T) {
				f := newBJ(t, bjOwnerA)
				x := f.stage(t, bjOwnerA, "v1", jit)
				f.link(t, x.Path)
				r := bjRoleNamed(f, role)
				f.flip[r.unit] = true
				rec := f.post(withExe(r.path, x))
				if rec.Code != http.StatusBadGateway || !strings.Contains(rec.Body.String(), "MemoryDenyWriteExecute") {
					t.Fatalf("status = %d (%s), want 502 naming MemoryDenyWriteExecute\n%s", rec.Code, rec.Body.String(), f.ctl.joined())
				}
				starts, stops := bjCallsOf(f.ctl, "start ", r.unit), bjCallsOf(f.ctl, "stop ", r.unit)
				if len(starts) != 1 || len(stops) == 0 || stops[len(stops)-1] < starts[0] {
					t.Fatalf("want one start and a stop after it:\n%s", f.ctl.joined())
				}
				if !f.s.jitReloadOwed() {
					t.Fatal("a mismatch owes no reload")
				}
				got, err := os.ReadFile(f.dropInPath(r.unit))
				if jit && (err != nil || string(got) != JITDropInFor(bjOwnerA)) {
					t.Fatalf("a standing unit's drop-in was not kept: %q, %v", got, err)
				}
				if !jit && !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("a start without jit left a drop-in: %q, %v", got, err)
				}
			})
		}
		t.Run(role+"/control", func(t *testing.T) {
			f := newBJ(t, bjOwnerA)
			x := f.stage(t, bjOwnerA, "v1", true)
			f.link(t, x.Path)
			r := bjRoleNamed(f, role)
			f.mustPost(t, withExe(r.path, x))
			if stops := bjCallsOf(f.ctl, "stop ", r.unit); len(stops) != 0 {
				t.Fatalf("an agreeing start was stopped:\n%s", f.ctl.joined())
			}
		})
	}
	t.Run("gen/proven", func(t *testing.T) {
		f := newBJ(t, bjOwnerA)
		x := f.stage(t, bjOwnerA, "v1", true)
		f.link(t, x.Path)
		r := bjRoleNamed(f, "gen")
		f.flip[r.unit] = true
		rec := f.post(withExe(r.path, x))
		if rec.Code != http.StatusBadGateway || !strings.Contains(rec.Body.String(), "MemoryDenyWriteExecute") {
			t.Fatalf("status = %d (%s), want 502 naming MemoryDenyWriteExecute\n%s", rec.Code, rec.Body.String(), f.ctl.joined())
		}
		if stops := bjCallsOf(f.ctl, "stop ", r.unit); len(stops) == 0 {
			t.Fatalf("the generation was not stopped:\n%s", f.ctl.joined())
		}
		if _, err := os.Stat(f.dropInPath(r.unit)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("a proven generation kept its drop-in: %v", err)
		}
		if !f.s.jitReloadOwed() {
			t.Fatal("a mismatch owes no reload")
		}
	})
	t.Run("gen/unproven", func(t *testing.T) {
		f := newBJ(t, bjOwnerA)
		x := f.stage(t, bjOwnerA, "v1", true)
		f.link(t, x.Path)
		r := bjRoleNamed(f, "gen")
		f.flip[r.unit] = true
		f.setFail("stop "+r.unit, errors.New("job for the unit failed"))
		rec := f.post(withExe(r.path, x))
		if rec.Code != statusGenUnproven || !strings.Contains(rec.Body.String(), "MemoryDenyWriteExecute") || !strings.Contains(rec.Body.String(), "termination unproven") {
			t.Fatalf("status = %d (%s), want %d, unproven, naming MemoryDenyWriteExecute", rec.Code, rec.Body.String(), statusGenUnproven)
		}
		if got, err := os.ReadFile(f.dropInPath(r.unit)); err != nil || string(got) != JITDropInFor(bjOwnerA) {
			t.Fatalf("an unproven generation lost its drop-in: %q, %v", got, err)
		}
		if !f.s.jitReloadOwed() {
			t.Fatal("a mismatch owes no reload")
		}
	})
}

// The seed's start blocks until the oneshot exits, so its unit is checked
// before each submission, the first and the stale-invocation retry: a
// disagreeing MemoryDenyWriteExecute submits nothing more, owes the
// reload and answers 502, after a detached stop and the empty-cgroup wait
// when an invocation exists. A failed or disagreeing final result show
// gets the same cleanup before its 502. The wait is seen through a cgroup
// that stays populated: its timeout names the unit in the answer.
func TestSeedIsCheckedBeforeEachSubmission(t *testing.T) {
	seed := func(t *testing.T) (*bjFix, bjRole) {
		f := newBJ(t, bjOwnerA)
		x := f.stage(t, bjOwnerA, "v1", false)
		f.link(t, x.Path)
		return f, bjRoleNamed(f, "seed")
	}
	t.Run("first, no invocation", func(t *testing.T) {
		f, r := seed(t)
		// systemd holds the unit loaded with jit, no file says so and no
		// reload is owed: nothing before the start would notice.
		f.loaded[r.unit] = "no"
		if f.s.jitReloadOwed() {
			t.Fatal("the fixture owes a reload already")
		}
		rec := f.post(r.path)
		if rec.Code != http.StatusBadGateway || !strings.Contains(rec.Body.String(), "MemoryDenyWriteExecute") {
			t.Fatalf("status = %d (%s), want 502 naming MemoryDenyWriteExecute", rec.Code, rec.Body.String())
		}
		if startedUnit(f.ctl, r.unit) {
			t.Fatalf("a disagreeing seed was submitted:\n%s", f.ctl.joined())
		}
		if !f.s.jitReloadOwed() {
			t.Fatal("a refused seed owes no reload")
		}
		// The owed reload is what the next attempt makes, and it then runs.
		f.mustPost(t, r.path)
		if reload, start := bjCallIndex(f.ctl, "daemon-reload"), bjCallIndex(f.ctl, "start "+r.unit); reload < 0 || reload > start {
			t.Fatalf("the retry did not reload before its start:\n%s", f.ctl.joined())
		}
		if got := f.loadedAtStart[r.unit]; got != "yes" {
			t.Fatalf("the retry started with MemoryDenyWriteExecute=%s", got)
		}
	})
	t.Run("first, a stale invocation", func(t *testing.T) {
		f, r := seed(t)
		f.loaded[r.unit] = "no"
		f.inv[r.unit] = 1
		f.populate(t, r.unit)
		rec := f.post(r.path)
		if rec.Code != http.StatusBadGateway || !strings.Contains(rec.Body.String(), "MemoryDenyWriteExecute") {
			t.Fatalf("status = %d (%s), want 502 naming MemoryDenyWriteExecute", rec.Code, rec.Body.String())
		}
		if startedUnit(f.ctl, r.unit) {
			t.Fatalf("a disagreeing seed was submitted:\n%s", f.ctl.joined())
		}
		if len(bjCallsOf(f.ctl, "stop ", r.unit)) == 0 || !strings.Contains(rec.Body.String(), "processes remain in "+r.unit) {
			t.Fatalf("no stop and wait (%s):\n%s", rec.Body.String(), f.ctl.joined())
		}
		if !f.s.jitReloadOwed() {
			t.Fatal("a refused seed owes no reload")
		}
	})
	t.Run("stale-invocation retry", func(t *testing.T) {
		f, r := seed(t)
		// The first start leaves a stale invocation in place, and systemd
		// then holds the unit loaded with jit: the retry must not run.
		f.inv[r.unit], f.staleStarts[r.unit], f.flip[r.unit] = 1, 1, true
		f.populate(t, r.unit)
		rec := f.post(r.path)
		if rec.Code != http.StatusBadGateway || !strings.Contains(rec.Body.String(), "MemoryDenyWriteExecute") {
			t.Fatalf("status = %d (%s), want 502 naming MemoryDenyWriteExecute\n%s", rec.Code, rec.Body.String(), f.ctl.joined())
		}
		starts, stops := bjCallsOf(f.ctl, "start ", r.unit), bjCallsOf(f.ctl, "stop ", r.unit)
		if len(starts) != 1 {
			t.Fatalf("the retry was submitted on a disagreeing unit (%d starts):\n%s", len(starts), f.ctl.joined())
		}
		if len(stops) == 0 || stops[len(stops)-1] < starts[0] || !strings.Contains(rec.Body.String(), "processes remain in "+r.unit) {
			t.Fatalf("no stop and wait after the start (%s):\n%s", rec.Body.String(), f.ctl.joined())
		}
		if !f.s.jitReloadOwed() {
			t.Fatal("a refused retry owes no reload")
		}
	})
	t.Run("failed final show", func(t *testing.T) {
		f, r := seed(t)
		f.setFail("show -p InvocationID,Result", errors.New("bus timeout"))
		f.populate(t, r.unit)
		rec := f.post(r.path)
		if rec.Code != http.StatusBadGateway || !strings.Contains(rec.Body.String(), "bus timeout") {
			t.Fatalf("status = %d (%s), want 502 naming the failed show", rec.Code, rec.Body.String())
		}
		starts, stops := bjCallsOf(f.ctl, "start ", r.unit), bjCallsOf(f.ctl, "stop ", r.unit)
		if len(starts) != 1 || len(stops) == 0 || stops[len(stops)-1] < starts[0] || !strings.Contains(rec.Body.String(), "processes remain in "+r.unit) {
			t.Fatalf("no stop and wait after the start (%s):\n%s", rec.Body.String(), f.ctl.joined())
		}
		if !f.s.jitReloadOwed() {
			t.Fatal("a failed final show owes no reload")
		}
	})
	t.Run("disagreeing final show", func(t *testing.T) {
		f, r := seed(t)
		f.flip[r.unit] = true
		f.populate(t, r.unit)
		rec := f.post(r.path)
		if rec.Code != http.StatusBadGateway || !strings.Contains(rec.Body.String(), "MemoryDenyWriteExecute") {
			t.Fatalf("status = %d (%s), want 502 naming MemoryDenyWriteExecute", rec.Code, rec.Body.String())
		}
		starts, stops := bjCallsOf(f.ctl, "start ", r.unit), bjCallsOf(f.ctl, "stop ", r.unit)
		if len(starts) != 1 || len(stops) == 0 || stops[len(stops)-1] < starts[0] || !strings.Contains(rec.Body.String(), "processes remain in "+r.unit) {
			t.Fatalf("no stop and wait after the start (%s):\n%s", rec.Body.String(), f.ctl.joined())
		}
		if !f.s.jitReloadOwed() {
			t.Fatal("a disagreeing final show owes no reload")
		}
	})
}

// Review focus 5: instance-control restarted (a fresh Server, which has
// never reloaded) while systemd still holds a unit loaded with
// MemoryDenyWriteExecute=no, and no file changes for this start. The
// first binary start of every role reloads before it submits, and the
// unit starts with yes.
func TestFirstBinaryStartAfterAControlRestartReloads(t *testing.T) {
	for _, role := range []string{"run", "sidecar", "seed", "gen", "cmd", "tty"} {
		t.Run(role, func(t *testing.T) {
			f := newBJ(t, bjOwnerA)
			f.s.jitReloadedOnce = false
			x := f.stage(t, bjOwnerA, "v1", false)
			f.link(t, x.Path)
			r := bjRoleNamed(f, role)
			f.loaded[r.unit] = "no"
			f.mustPost(t, r.path)
			reload, start := bjCallIndex(f.ctl, "daemon-reload"), bjCallsOf(f.ctl, "start ", r.unit)
			if reload < 0 || len(start) == 0 || reload > start[0] {
				t.Fatalf("no daemon-reload before the first start:\n%s", f.ctl.joined())
			}
			if got := f.loadedAtStart[r.unit]; got != "yes" {
				t.Fatalf("the unit started loaded with MemoryDenyWriteExecute=%s", got)
			}
		})
	}
}

// A jit start on a warmed service whose reload fails after it wrote the
// drop-in is refused (502, nothing submitted) and owes the reload. The
// identical retry changes no file (asserted: the drop-in's bytes are the
// same before it), yet it reloads because of that debt, and starts with
// jit. A generation is not here: its refusal takes its files, so its
// retry rewrites them (TestFailedGenReloadTakesItsFilesAndTheRetryRewrites);
// its debt alone is TestGenReloadDebtAloneReloadsBeforeSubmission (Astra
// Task 4 review P2-4).
func TestFailedReloadThenIdenticalJITRetryReloads(t *testing.T) {
	for _, role := range []string{"run", "sidecar", "seed", "cmd", "tty"} {
		t.Run(role, func(t *testing.T) {
			f := newBJ(t, bjOwnerA)
			x := f.stage(t, bjOwnerA, "v1", true)
			f.link(t, x.Path)
			r := bjRoleNamed(f, role)
			f.setFail("daemon-reload", errors.New("bus timeout"))
			if rec := f.post(withExe(r.path, x)); rec.Code != http.StatusBadGateway {
				t.Fatalf("status = %d (%s), want 502", rec.Code, rec.Body.String())
			}
			if startedUnit(f.ctl, r.unit) {
				t.Fatalf("a start whose reload failed was submitted:\n%s", f.ctl.joined())
			}
			if !f.s.jitReloadOwed() {
				t.Fatal("a failed reload after a change owes nothing")
			}
			if got, err := os.ReadFile(f.dropInPath(r.unit)); err != nil || string(got) != JITDropInFor(bjOwnerA) {
				t.Fatalf("the refused start did not leave the drop-in the retry would write: %q, %v", got, err)
			}
			f.setFail("daemon-reload", nil)
			before := callCount(f.ctl)
			f.mustPost(t, withExe(r.path, x))
			f.ctl.mu.Lock()
			retry := slices.Clone(f.ctl.calls[before:])
			f.ctl.mu.Unlock()
			if i := slices.Index(retry, "daemon-reload"); i < 0 {
				t.Fatalf("the identical retry did not reload:\n%s", strings.Join(retry, "\n"))
			}
			if got := f.loadedAtStart[r.unit]; got != "no" {
				t.Fatalf("the retry started with MemoryDenyWriteExecute=%s, want no", got)
			}
		})
	}
}

// Decision 8: stopping a standing unit, and sweeping it, leave its drop-in
// where it is; the next start re-decides through the gate, and one
// without jit starts with none.
func TestStopsAndSweepsLeaveTheDropInAndTheNextStartReDecides(t *testing.T) {
	for _, tc := range []struct{ role, how string }{
		{"run", "stop"}, {"sidecar", "stop"}, {"cmd", "stop"}, {"tty", "stop"}, {"seed", "its own stop"}, {"run", "sweep"},
	} {
		t.Run(tc.role+"/"+tc.how, func(t *testing.T) {
			f := newBJ(t, bjOwnerA)
			x := f.stage(t, bjOwnerA, "v1", true)
			f.link(t, x.Path)
			r := bjRoleNamed(f, tc.role)
			f.ctl.set("show -p ActiveState --value", "inactive\n")
			f.mustPost(t, withExe(r.path, x))
			switch tc.how {
			case "stop":
				role, _, _ := ParseUnitName(r.unit)
				if rec := f.post("/stop?host=" + f.host + "&role=" + string(role)); rec.Code != http.StatusNoContent {
					t.Fatalf("stop = %d: %s", rec.Code, rec.Body.String())
				}
			case "sweep":
				f.ctl.set("list-units", r.unit+" loaded active running x\n")
				if rec := f.post("/sweep"); rec.Code != http.StatusOK {
					t.Fatalf("sweep = %d: %s", rec.Code, rec.Body.String())
				}
			}
			if len(bjCallsOf(f.ctl, "stop ", r.unit)) == 0 {
				t.Fatalf("the unit was not stopped:\n%s", f.ctl.joined())
			}
			if got, err := os.ReadFile(f.dropInPath(r.unit)); err != nil || string(got) != JITDropInFor(bjOwnerA) {
				t.Fatalf("the %s took the drop-in: %q, %v", tc.how, got, err)
			}
			x2 := f.stage(t, bjOwnerA, "v2", false)
			f.link(t, x2.Path)
			f.mustPost(t, withExe(r.path, x2))
			if got, _ := f.atStartOf(r.unit); got != "" {
				t.Fatalf("the next start without jit ran with %q", got)
			}
			if got := f.loadedAtStart[r.unit]; got != "yes" {
				t.Fatalf("the next start ran loaded with MemoryDenyWriteExecute=%s", got)
			}
		})
	}
}

// Decision 9: a binary start's log line names the unit, the version it
// decided from and the tier, and ends that part with " jit" exactly when
// the unit runs with jit.
func TestBinaryStartLineNamesTheVersionAndJIT(t *testing.T) {
	for _, role := range []string{"run", "sidecar", "seed", "gen", "cmd", "tty"} {
		for _, jit := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s/jit=%v", role, jit), func(t *testing.T) {
				f := newBJ(t, bjOwnerA)
				var mu sync.Mutex
				var lines []string
				f.s.Logf = func(format string, args ...any) {
					mu.Lock()
					defer mu.Unlock()
					lines = append(lines, fmt.Sprintf(format, args...))
				}
				x := f.stage(t, bjOwnerA, "v1", jit)
				f.link(t, x.Path)
				r := bjRoleNamed(f, role)
				f.mustPost(t, withExe(r.path, x))
				head := fmt.Sprintf("started %s from v1 memory.max=%d", r.unit, cgroup.TierDefault.MemoryMax)
				mu.Lock()
				defer mu.Unlock()
				var line string
				for _, l := range lines {
					if strings.Contains(l, "started "+r.unit) {
						line = l
					}
				}
				_, rest, ok := strings.Cut(line, head)
				if !ok {
					t.Fatalf("no start line %q in:\n%s", head, strings.Join(lines, "\n"))
				}
				if got := rest == " jit" || strings.HasPrefix(rest, " jit "); got != jit {
					t.Fatalf("the start line %q marks jit=%v, want %v", line, got, jit)
				}
			})
		}
	}
}

// Astra Task 4 review P2-4, the generation's half of the failed-reload
// case: its refusal takes its files (the jit drop-in included) and owes
// the reload, so its retry rewrites them, reloads and starts with jit.
func TestFailedGenReloadTakesItsFilesAndTheRetryRewrites(t *testing.T) {
	f := newBJ(t, bjOwnerA)
	x := f.stage(t, bjOwnerA, "v1", true)
	f.link(t, x.Path)
	r := bjRoleNamed(f, "gen")
	f.setFail("daemon-reload", errors.New("bus timeout"))
	if rec := f.post(withExe(r.path, x)); rec.Code != http.StatusBadGateway {
		t.Fatalf("status = %d (%s), want 502", rec.Code, rec.Body.String())
	}
	if startedUnit(f.ctl, r.unit) {
		t.Fatalf("a start whose reload failed was submitted:\n%s", f.ctl.joined())
	}
	if _, err := os.Stat(f.dropInPath(r.unit)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the refused generation kept its jit drop-in: %v", err)
	}
	if !f.s.jitReloadOwed() {
		t.Fatal("the refused generation owes no reload")
	}
	f.setFail("daemon-reload", nil)
	f.mustPost(t, withExe(r.path, x))
	if reload, start := bjCallIndex(f.ctl, "daemon-reload"), bjCallsOf(f.ctl, "start ", r.unit); len(start) != 1 || reload < 0 || reload > start[0] {
		t.Fatalf("no reload before the retry's start:\n%s", f.ctl.joined())
	}
	if got := f.loadedAtStart[r.unit]; got != "no" {
		t.Fatalf("the retry started with MemoryDenyWriteExecute=%s, want no", got)
	}
}

// Astra Task 4 review P2-4: reload debt alone makes a generation start
// reload. The generation's jit drop-in is already the owner's stamp and
// systemd already holds it loaded with no, so no file changes and the
// view applies; only the debt can call the reload, and it comes before
// the submission. The control: the same start without the debt makes
// no reload.
func TestGenReloadDebtAloneReloadsBeforeSubmission(t *testing.T) {
	for _, owed := range []bool{true, false} {
		t.Run(fmt.Sprintf("owed=%v", owed), func(t *testing.T) {
			f := newBJ(t, bjOwnerA)
			x := f.stage(t, bjOwnerA, "v1", true)
			f.link(t, x.Path)
			r := bjRoleNamed(f, "gen")
			f.plant(t, r.unit, JITDropInFor(bjOwnerA))
			f.loaded[r.unit] = "no"
			if f.s.jitReloadOwed() {
				t.Fatal("the fixture owes a reload already")
			}
			if owed {
				f.s.markJITReloadOwed()
			}
			f.mustPost(t, withExe(r.path, x))
			reload, start := bjCallIndex(f.ctl, "daemon-reload"), bjCallsOf(f.ctl, "start ", r.unit)
			if len(start) != 1 {
				t.Fatalf("want one start:\n%s", f.ctl.joined())
			}
			if owed && (reload < 0 || reload > start[0]) {
				t.Fatalf("the debt did not reload before the submission:\n%s", f.ctl.joined())
			}
			if !owed && reload >= 0 {
				t.Fatalf("a debt-free start with nothing changed reloaded:\n%s", f.ctl.joined())
			}
			if got, err := os.ReadFile(f.dropInPath(r.unit)); err != nil || string(got) != JITDropInFor(bjOwnerA) {
				t.Fatalf("the drop-in = %q, %v", got, err)
			}
			if got := f.loadedAtStart[r.unit]; got != "no" {
				t.Fatalf("started with MemoryDenyWriteExecute=%s, want no", got)
			}
		})
	}
}

// Astra Task 4 review P1-1 and re-review P2-7: a seed's stale-invocation
// retry is a full seed run (systemd lets it take TimeoutStartSec=120), so
// the context the retry's start is given must outlast that, and what
// follows the retry gets a fresh, live cleanup context of its own. The
// test reads the contexts systemctl is handed directly. The retry is made
// to outlive the cleanup budget (50 ms) deterministically: its start
// returns only once the cleanup context it followed is done. The seed then
// still reads its result, checks it and answers 200.
func TestSeedRetryOutlivingTheCleanupBudgetIsStillChecked(t *testing.T) {
	f := newBJ(t, bjOwnerA)
	x := f.stage(t, bjOwnerA, "v1", false)
	f.link(t, x.Path)
	r := bjRoleNamed(f, "seed")
	f.inv[r.unit], f.staleStarts[r.unit] = 1, 1
	f.s.seedCleanupBudget = 50 * time.Millisecond
	type call struct {
		line  string
		ctx   context.Context
		left  time.Duration // time to the context's deadline as the call began; -1 none
		live  bool          // the context was live as the call began
		after bool          // the context was still live when the call returned
	}
	var mu sync.Mutex
	var calls []call
	starts := 0
	f.s.Systemctl = func(ctx context.Context, args ...string) (string, error) {
		c := call{line: strings.Join(args, " "), ctx: ctx, left: -1, live: ctx.Err() == nil}
		if dl, ok := ctx.Deadline(); ok {
			c.left = time.Until(dl)
		}
		mu.Lock()
		var before context.Context
		if len(calls) > 0 {
			before = calls[len(calls)-1].ctx
		}
		retry := args[0] == "start" && args[len(args)-1] == r.unit && starts == 1
		if args[0] == "start" && args[len(args)-1] == r.unit {
			starts++
		}
		mu.Unlock()
		out, err := f.ctl.run(ctx, args...)
		if retry && before != nil {
			// The retry outlives the cleanup context it followed.
			<-before.Done()
		}
		c.after = ctx.Err() == nil
		mu.Lock()
		calls = append(calls, c)
		mu.Unlock()
		return out, err
	}
	rec := f.post(r.path)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d (%s), want 200\n%s", rec.Code, rec.Body.String(), f.ctl.joined())
	}
	mu.Lock()
	defer mu.Unlock()
	at := -1
	n := 0
	for i, c := range calls {
		if c.line == "start "+r.unit {
			if n++; n == 2 {
				at = i
			}
		}
	}
	if at < 1 || at == len(calls)-1 {
		t.Fatalf("no retry with calls around it:\n%s", f.ctl.joined())
	}
	retry, cleanup := calls[at], calls[at-1].ctx
	if retry.left < 120*time.Second {
		t.Fatalf("the retry's start had %v to its deadline, want at least the unit's 120s start timeout", retry.left)
	}
	if retry.ctx == cleanup || !retry.after {
		t.Fatalf("the retry ran on the cleanup context before it (same=%v, live at its end=%v)", retry.ctx == cleanup, retry.after)
	}
	sawResult := false
	for _, c := range calls[at+1:] {
		if c.ctx == retry.ctx || c.ctx == cleanup || !c.live {
			t.Fatalf("%q after the retry ran on the retry's or the expired cleanup context, or a dead one (retry's=%v, cleanup's=%v, live=%v)", c.line, c.ctx == retry.ctx, c.ctx == cleanup, c.live)
		}
		if c.left < 0 || c.left > f.s.seedCleanupBudget {
			t.Fatalf("%q after the retry had %v to its deadline, want a fresh cleanup budget", c.line, c.left)
		}
		if strings.HasPrefix(c.line, "show -p InvocationID,Result,ExecMainStatus,ExecMainCode,MemoryDenyWriteExecute ") {
			sawResult = true
		}
	}
	if !sawResult {
		t.Fatalf("the retry's result was not read and checked:\n%s", f.ctl.joined())
	}
}

// Astra Task 4 review P1-1: a retry that leaves the stale invocation in
// place, or whose invocation cannot be read, never answers before the
// unit is stopped and waited on, and the reload is owed: the retry was
// submitted and its protection was never verified.
func TestSeedRetryThatKeepsOrHidesItsInvocationIsStoppedAndWaitedOn(t *testing.T) {
	for _, tc := range []string{"unchanged", "unreadable"} {
		t.Run(tc, func(t *testing.T) {
			f := newBJ(t, bjOwnerA)
			x := f.stage(t, bjOwnerA, "v1", false)
			f.link(t, x.Path)
			r := bjRoleNamed(f, "seed")
			f.inv[r.unit] = 1
			switch tc {
			case "unchanged":
				f.staleStarts[r.unit] = 2
			case "unreadable":
				f.staleStarts[r.unit] = 1
				f.startHook = func(unit string, n int) {
					if unit == r.unit && n == 2 {
						f.setFail("show -p InvocationID --value", errors.New("bus timeout"))
					}
				}
			}
			f.populate(t, r.unit)
			rec := f.post(r.path)
			if rec.Code != http.StatusBadGateway || !strings.Contains(rec.Body.String(), "processes remain in "+r.unit) {
				t.Fatalf("status = %d (%s), want 502 after the wait\n%s", rec.Code, rec.Body.String(), f.ctl.joined())
			}
			starts, stops := bjCallsOf(f.ctl, "start ", r.unit), bjCallsOf(f.ctl, "stop ", r.unit)
			if len(starts) != 2 || len(stops) == 0 || stops[len(stops)-1] < starts[1] {
				t.Fatalf("no stop after the retry:\n%s", f.ctl.joined())
			}
			if !f.s.jitReloadOwed() {
				t.Fatal("an unverified retry owes no reload")
			}
		})
	}
}

// Astra Task 4 review P2-2: the seed's invocation lookup before its first
// submission tells proven absence from an unknown state. When the lookup
// fails and the unit's MemoryDenyWriteExecute disagrees, an invocation may
// exist, so the refusal stops it and waits; when the lookup proves no
// invocation, there is nothing to stop.
func TestSeedRefusalStopsWhenItsInvocationIsUnknown(t *testing.T) {
	for _, unknown := range []bool{true, false} {
		t.Run(fmt.Sprintf("lookup fails=%v", unknown), func(t *testing.T) {
			f := newBJ(t, bjOwnerA)
			x := f.stage(t, bjOwnerA, "v1", false)
			f.link(t, x.Path)
			r := bjRoleNamed(f, "seed")
			f.loaded[r.unit] = "no"
			if unknown {
				f.inv[r.unit] = 1
				f.setFail("show -p InvocationID --value", errors.New("bus timeout"))
				f.populate(t, r.unit)
			}
			rec := f.post(r.path)
			if rec.Code != http.StatusBadGateway || !strings.Contains(rec.Body.String(), "MemoryDenyWriteExecute") {
				t.Fatalf("status = %d (%s), want 502 naming MemoryDenyWriteExecute", rec.Code, rec.Body.String())
			}
			if startedUnit(f.ctl, r.unit) {
				t.Fatalf("a disagreeing seed was submitted:\n%s", f.ctl.joined())
			}
			stopped := len(bjCallsOf(f.ctl, "stop ", r.unit)) > 0
			if stopped != unknown {
				t.Fatalf("stopped = %v, want %v:\n%s", stopped, unknown, f.ctl.joined())
			}
			if unknown && !strings.Contains(rec.Body.String(), "processes remain in "+r.unit) {
				t.Fatalf("no wait after the stop: %s", rec.Body.String())
			}
			if !f.s.jitReloadOwed() {
				t.Fatal("a refused seed owes no reload")
			}
		})
	}
}

// Astra Task 4 review P3-5: a seed whose start failed and whose final
// show then disagrees is still refused and cleaned up on the MDWE check,
// and the answer keeps the start's own failure beside it.
func TestSeedMDWERefusalKeepsTheStartError(t *testing.T) {
	f := newBJ(t, bjOwnerA)
	x := f.stage(t, bjOwnerA, "v1", false)
	f.link(t, x.Path)
	r := bjRoleNamed(f, "seed")
	f.ctl.mu.Lock()
	f.ctl.before = map[string]func(){"start": func() {
		f.mu.Lock()
		f.loaded[r.unit] = "no" // what a unit systemd could not load shows
		f.mu.Unlock()
	}}
	f.ctl.mu.Unlock()
	f.setFail("start "+r.unit, errors.New("Unit failed to load"))
	rec := f.post(r.path)
	body := rec.Body.String()
	if rec.Code != http.StatusBadGateway || !strings.Contains(body, "MemoryDenyWriteExecute") || !strings.Contains(body, "start: ") || !strings.Contains(body, "Unit failed to load") {
		t.Fatalf("status = %d (%s), want 502 naming the MDWE refusal and the start's failure", rec.Code, body)
	}
	if len(bjCallsOf(f.ctl, "stop ", r.unit)) == 0 {
		t.Fatalf("the unit was not stopped:\n%s", f.ctl.joined())
	}
	if !f.s.jitReloadOwed() {
		t.Fatal("the refusal owes no reload")
	}
}
