package activator

// Rootfs apps Plan 3 Task D: a rootfs build's declared processes are read
// from its own image's root-staged manifest (Processes), and a box that
// does not run workers or release yet says so once per wake and per swap
// (D8), starting nothing of either.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"maps"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/carlosframework/platform/internal/instancectl"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// Every rootfs manifest names exactly one image, for linux-arm64
// (validateManifest), so the test box reads manifests as an arm64 box,
// as instancectl's tests do. TestProcessesRefusesAPartialOrAbsentManifest
// alone, not parallel, moves it.
func init() { rootfsBoxPlatform = func() string { return "linux-arm64" } }

// declaredProcs is a build declaring web, a worker named jobs and release.
func declaredProcs() map[string]release.Process {
	return map[string]release.Process{
		release.ProcessWeb:     {Command: []string{"/app/serve"}},
		"jobs":                 {Command: []string{"/app/jobs"}},
		release.ProcessRelease: {Command: []string{"/app/migrate"}},
	}
}

// stageDeclared stages acme/shop at ver as root's staging leaves a rootfs
// release for an arm64 box, its manifest declaring procs, and names it. edit, when set, changes the manifest before it is written.
func stageDeclared(t *testing.T, b *ExecBackend, ver string, procs map[string]release.Process, edit func(*release.Manifest)) release.StagedIdentity {
	t.Helper()
	body := []byte("squashfs image of shop " + ver)
	if err := release.StageArtifact(b.OptDir, rootfsTestAcct, ver, rootfsTestApp, body); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(body)
	digest := hex.EncodeToString(sum[:])
	writeDeclaredManifest(t, b, ver, digest, procs, edit)
	return release.StagedIdentity{Version: ver, StagedPath: release.VersionPath(b.OptDir, rootfsTestAcct, ver, rootfsTestApp), Digest: digest}
}

// writeDeclaredManifest writes ver's manifest sibling naming digest for
// an arm64 box, declaring procs.
func writeDeclaredManifest(t *testing.T, b *ExecBackend, ver, digest string, procs map[string]release.Process, edit func(*release.Manifest)) {
	t.Helper()
	m := release.Manifest{Schema: 1, App: rootfsTestApp, Version: ver, Kind: release.KindRootfs,
		Artifacts: map[string]release.Artifact{release.RootfsArtifactKey: {File: release.RootfsArtifactFile, SHA256: digest, Size: 1}},
		Processes: procs}
	if edit != nil {
		edit(&m)
	}
	raw, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	if err := release.StageManifest(b.OptDir, rootfsTestAcct, ver, rootfsTestApp, raw); err != nil {
		t.Fatal(err)
	}
}

// refusedRead fails t unless err is a marked rootfs refusal with no
// processes: never "no processes".
func refusedRead(t *testing.T, name string, procs map[string]release.Process, err error) {
	t.Helper()
	if err == nil || procs != nil {
		t.Errorf("%s: Processes = %v, %v; want a refusal and no processes", name, procs, err)
		return
	}
	if !errors.Is(err, errRootfsRefused) {
		t.Errorf("%s: %v is not marked as a rootfs refusal", name, err)
	}
	if v := verdictOf(err); v != gateNoOwnership {
		t.Errorf("%s: verdictOf = %d, want gateNoOwnership (a refusal is never the build's failure)", name, v)
	}
}

// [pf 1.9] The processes are those of the manifest beside the image the
// identity names, and only when that manifest is a rootfs one naming the
// image's digest.
func TestProcessesBelongToTheImage(t *testing.T) {
	t.Parallel()
	eb, _ := newRootfsBackend(t)
	rt := rootfsRoute(eb)
	want := declaredProcs()
	b := stageDeclared(t, eb, "v2", want, nil)
	got, err := eb.Processes(rt, b)
	if err != nil {
		t.Fatalf("B's own manifest: %v", err)
	}
	if !maps.EqualFunc(got, want, func(x, y release.Process) bool { return slices.Equal(x.Command, y.Command) }) {
		t.Fatalf("B's processes = %+v, want %+v", got, want)
	}
	// The digest is compared as root compares it (EqualFold).
	upper := b
	upper.Digest = strings.ToUpper(b.Digest)
	if _, err := eb.Processes(rt, upper); err != nil {
		t.Fatalf("an upper-case digest of the same image: %v", err)
	}

	// C's manifest names another image's digest: C's processes are not
	// the image's.
	c := stageDeclared(t, eb, "v3", want, nil)
	writeDeclaredManifest(t, eb, "v3", strings.Repeat("ab", 32), want, nil)
	procs, err := eb.Processes(rt, c)
	refusedRead(t, "a manifest naming another digest", procs, err)

	// B's image under C's version: the manifest read is C's, whose digest
	// is not B's.
	mixed := c
	mixed.Digest = b.Digest
	procs, err = eb.Processes(rt, mixed)
	refusedRead(t, "another version's digest", procs, err)

	// An identity whose staged path is not the version's own: root starts
	// nothing from it, and its manifest is not the one beside the image.
	moved := b
	moved.StagedPath = c.StagedPath
	procs, err = eb.Processes(rt, moved)
	refusedRead(t, "a staged path that is not the version's", procs, err)

	// A binary manifest beside the image.
	sum := stageRootfsImage(t, eb, "v4", "binary")
	bin := release.StagedIdentity{Version: "v4", StagedPath: release.VersionPath(eb.OptDir, rootfsTestAcct, "v4", rootfsTestApp), Digest: sum}
	procs, err = eb.Processes(rt, bin)
	refusedRead(t, "a binary manifest", procs, err)
}

// entryAwake reports whether host's entry is awake.
func entryAwake(a *Service, host string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	e := a.entries[host]
	return e != nil && e.state == actAwake
}

// [Astra R1 3] A missing sibling, a manifest with no image for this box,
// an unreadable manifest and a partial identity are each refused, never
// read as "no processes declared". Not parallel: it moves the box's
// platform.
func TestProcessesRefusesAPartialOrAbsentManifest(t *testing.T) {
	eb, _ := newRootfsBackend(t)
	rt := rootfsRoute(eb)

	// The image with no sibling: ReadStagedManifest's (nil, nil).
	body := []byte("squashfs image of shop v2")
	if err := release.StageArtifact(eb.OptDir, rootfsTestAcct, "v2", rootfsTestApp, body); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(body)
	bare := release.StagedIdentity{Version: "v2", StagedPath: release.VersionPath(eb.OptDir, rootfsTestAcct, "v2", rootfsTestApp), Digest: hex.EncodeToString(sum[:])}
	if m, err := release.ReadStagedManifest(eb.OptDir, rootfsTestAcct, "v2", rootfsTestApp); m != nil || err != nil {
		t.Fatalf("the fixture has a sibling: %v, %v", m, err)
	}
	procs, err := eb.Processes(rt, bare)
	refusedRead(t, "no sibling", procs, err)

	// A rootfs manifest naming no image for this box's platform: an arm64
	// image read on an amd64 box.
	other := stageDeclared(t, eb, "v3", declaredProcs(), nil)
	if _, err := eb.Processes(rt, other); err != nil {
		t.Fatalf("on an arm64 box: %v", err)
	}
	arm := rootfsBoxPlatform
	rootfsBoxPlatform = func() string { return "linux-amd64" }
	procs, err = eb.Processes(rt, other)
	rootfsBoxPlatform = arm
	refusedRead(t, "no box artifact", procs, err)
	if err != nil && !strings.Contains(err.Error(), "no image for this box's platform") {
		t.Errorf("no box artifact: %v, want the platform's refusal", err)
	}

	// A sibling that does not parse.
	torn := stageDeclared(t, eb, "v4", declaredProcs(), nil)
	if err := os.WriteFile(release.StagedManifestPath(eb.OptDir, rootfsTestAcct, "v4", rootfsTestApp), []byte(`{"schema":1,"app":"sh`), 0o644); err != nil {
		t.Fatal(err)
	}
	procs, err = eb.Processes(rt, torn)
	refusedRead(t, "a torn sibling", procs, err)

	// A partial identity is refused before any read, even against a
	// manifest that would pass.
	good := stageDeclared(t, eb, "v5", declaredProcs(), nil)
	if _, err := eb.Processes(rt, good); err != nil {
		t.Fatalf("the whole identity: %v", err)
	}
	for name, id := range map[string]release.StagedIdentity{
		"no digest":      {Version: good.Version, StagedPath: good.StagedPath},
		"no version":     {StagedPath: good.StagedPath, Digest: good.Digest},
		"no staged path": {Version: good.Version, Digest: good.Digest},
	} {
		procs, err := eb.Processes(rt, id)
		refusedRead(t, name, procs, err)
		if !errors.Is(err, errPartialStagedIdentity) {
			t.Errorf("%s: %v, want the partial identity's refusal, before the manifest is read", name, err)
		}
	}
}

// The ProcessReader seam over the rootfs launch fixture: the real
// backend's Processes, over the rig's own row, as its other seams are.
func (b *rootfsLaunch) Processes(_ registry.Route, id release.StagedIdentity) (map[string]release.Process, error) {
	return b.eb.Processes(b.rt, id)
}

// logLines captures the standard logger from here to t's end, behind a
// lock: a wake's goroutines log while the test reads.
type logLines struct {
	mu  sync.Mutex
	buf strings.Builder
}

func captureLogLines(t *testing.T) *logLines {
	t.Helper()
	l := &logLines{}
	prev, flags := log.Writer(), log.Flags()
	log.SetOutput(writerFunc(func(p []byte) (int, error) {
		l.mu.Lock()
		defer l.mu.Unlock()
		return l.buf.Write(p)
	}))
	log.SetFlags(0)
	t.Cleanup(func() { log.SetOutput(prev); log.SetFlags(flags) })
	return l
}

// count is how many captured lines are line exactly.
func (l *logLines) count(line string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	n := 0
	for _, got := range strings.Split(l.buf.String(), "\n") {
		if got == line {
			n++
		}
	}
	return n
}

// matching is how many captured lines carry every one of parts.
func (l *logLines) matching(parts ...string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	n := 0
	for _, got := range strings.Split(l.buf.String(), "\n") {
		all := true
		for _, p := range parts {
			all = all && strings.Contains(got, p)
		}
		if all {
			n++
		}
	}
	return n
}

func (l *logLines) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.String()
}

func workersLine(host, build, names string) string {
	return "activator: " + host + ": build " + build + " declares workers (" + names + "); this box does not run workers yet"
}

// releaseLine is D8's release line, which Group R removed (R3): a test
// asserts it is never logged.
func releaseLine(host, build string) string {
	return "activator: " + host + ": build " + build + " declares a release process; this box does not run it yet, so the app's web command must prepare its own database"
}

// onlyWebAsked fails t if root was asked for anything but web: no worker
// start, no command, no binary start, and every rootfs image web's.
func onlyWebAsked(t *testing.T, ctl *stagedRootfsCtl) {
	t.Helper()
	noBinaryStart(t, ctl)
	noCallStarts(t, ctl.fakeControl, "start-rootfs-worker", "cmd-rootfs")
	ctl.fakeControl.mu.Lock()
	imgs := append(ctl.fakeControl.rootfsImages[:0:0], ctl.fakeControl.rootfsImages...)
	ctl.fakeControl.mu.Unlock()
	for _, img := range imgs {
		if img.Process != release.ProcessWeb || len(img.Argv) != 0 {
			t.Errorf("root was asked for %+v, want web only", img)
		}
	}
}

// D8, as Groups R and W leave it: the workers a build declares are run
// (W1 at a wake, W2 at an overlap swap's handover; the tick starts both)
// and D8's workers line is gone; its release process is run by every wake
// and swap site (R1 to R3), so no line names it either [pf R1.17, W2.5]. Here the release is the
// row's good build's, not due, so nothing of it runs either. Not
// parallel: it captures the standard logger.
func TestDeclaredProcessesAreLoggedNotRun(t *testing.T) {
	t.Run("wake", func(t *testing.T) {
		logs := captureLogLines(t)
		lb, ctl := newRootfsLaunch(t, &fakeSwapBackend{fakeBackend: &fakeBackend{}})
		next := stageDeclared(t, lb.eb, "v2", map[string]release.Process{
			release.ProcessWeb: {Command: []string{"/app/serve"}}, "jobs": {Command: []string{"/app/jobs"}},
			"mailer": {Command: []string{"/app/mail"}}, release.ProcessRelease: {Command: []string{"/app/migrate"}},
		}, nil)
		ctl.setServe(serveVersions(t, lb.eb, lb.rt, 0, "v2"))
		a, rt, evs := rootfsPlanned(t, lb, WakePlan{Boot: next, Mode: ModeOverlap}, registry.RuntimeRootfsV1)
		rt.GoodVersion, rt.GoodDigest = next.Version, next.Digest
		done, err := a.beginRequest(context.Background(), rt)
		if err != nil {
			t.Fatalf("the wake: %v; calls:\n%s", err, ctl.joined())
		}
		done()
		evs.wait(t, GenHealthy)
		onlyStart(t, ctl, next)
		// Group W (W1.12; Paul's ruling, W1 round 2): the wake starts no
		// worker; the tick's first pass on the awake entry starts the
		// declared workers, through root's worker start, and D8's workers
		// line is no longer logged. No command, no binary start, and
		// root's images are web's, then the two workers' (in either
		// order: the tick starts them side by side).
		noCallStarts(t, ctl.fakeControl, "start-rootfs-worker")
		a.rootfsTick()
		waitFor(t, "the tick's worker starts", func() bool {
			a.mu.Lock()
			defer a.mu.Unlock()
			e := a.entries[rt.Host]
			if e == nil {
				return false
			}
			for _, wk := range e.rootfsWorkers {
				if wk.starting || wk.proc == nil {
					return false
				}
			}
			return len(e.rootfsWorkers) == 2
		})
		noBinaryStart(t, ctl)
		noCallStarts(t, ctl.fakeControl, "cmd-rootfs")
		for _, w := range []string{"jobs", "mailer"} {
			ctl.mustHaveCallPrefix(t, "start-rootfs-worker "+lb.rt.Host+" "+w+" ")
		}
		ctl.fakeControl.mu.Lock()
		var procs []string
		for _, img := range ctl.fakeControl.rootfsImages {
			procs = append(procs, img.Process)
		}
		ctl.fakeControl.mu.Unlock()
		if len(procs) > 1 {
			slices.Sort(procs[1:]) // the tick starts the workers side by side
		}
		if want := []string{release.ProcessWeb, "jobs", "mailer"}; !slices.Equal(procs, want) {
			t.Errorf("root's images ran %v, want %v", procs, want)
		}
		if n := logs.count(workersLine(rt.Host, "v2", "jobs, mailer")) + logs.matching(rt.Host, "does not run workers yet"); n != 0 {
			t.Errorf("the workers line was logged %d times, want none; logs:\n%s", n, logs)
		}
		noReleaseLine(t, logs, rt.Host)
		if !entryAwake(a, rt.Host) {
			t.Fatal("the instance is not awake after its wake")
		}
	})
	t.Run("swap", func(t *testing.T) {
		logs := captureLogLines(t)
		// Group W (W2, with Paul's ruling): the incumbent (a staged
		// rootfs v1) runs jobs; v2, the attempt's build, declares jobs
		// and release, and is the row's good build, so its release is not
		// due. Step 8 stops and proves v1's jobs before it registers
		// v2's, launches nothing, and the next tick starts v2's jobs.
		f, lb, ctl, at := rootfsWorkerFixture(t, declaredProcs(), declaredProcs())
		g1 := f.incumbent.N
		var regMu sync.Mutex
		var atStop []string
		ctl.fakeControl.stopHook = func(_ string, role instancectl.Role) {
			if role == instancectl.RoleWorker {
				reg := registered(f.a, f.host)
				regMu.Lock()
				atStop = append(atStop, reg...)
				regMu.Unlock()
			}
		}
		before := len(ctl.callList())
		res := f.a.Swap(context.Background(), at, f.newest)
		if res.Outcome != SwapDone {
			t.Fatalf("Swap = %+v, want done; calls:\n%s", res, ctl.joined())
		}
		onlyStart(t, ctl, release.StagedIdentity{Version: "v2", StagedPath: at.StagedPath, Digest: at.Digest})
		if g, _ := f.a.genStateForTest(f.host); g.Build != "v2" {
			t.Fatalf("serving %+v, want v2", g)
		}
		calls := ctl.callList()[before:]
		if slices.ContainsFunc(calls, func(c string) bool { return strings.HasPrefix(c, "start-rootfs-worker ") }) {
			t.Fatalf("the swap launched a worker; the tick alone starts them; calls:\n%s", strings.Join(calls, "\n"))
		}
		if !slices.Contains(calls, "stop-rootfs "+lb.rt.Host+" role=worker gen=0 worker=jobs kill=false") {
			t.Fatalf("v1's jobs was not stopped; calls:\n%s", strings.Join(calls, "\n"))
		}
		regMu.Lock()
		stopSaw := slices.Clone(atStop)
		regMu.Unlock()
		// Root is asked twice per proof (the stop, then the handle's own
		// listener close); each time only v1's jobs is registered.
		want := fmt.Sprintf("jobs gen%d started", g1)
		if len(stopSaw) == 0 || slices.ContainsFunc(stopSaw, func(r string) bool { return r != want }) {
			t.Errorf("at v1's jobs' stop the entry had %v registered, want %q alone: the new set registered before the old was proven", stopSaw, want)
		}
		if got, want := registered(f.a, f.host), []string{fmt.Sprintf("jobs gen%d pending", res.Gen.N)}; !slices.Equal(got, want) {
			t.Fatalf("registered %v after the swap, want %v", got, want)
		}
		if s := strayNames(f.a, f.host); len(s) != 0 {
			t.Fatalf("strays %v: v1's jobs was not proven", s)
		}
		tickWorkers(t, f.a, f.host)
		calls = ctl.callList()[before:]
		if !slices.ContainsFunc(calls, func(c string) bool {
			return strings.HasPrefix(c, "start-rootfs-worker "+lb.rt.Host+" jobs ") && strings.HasSuffix(c, "process=jobs version=v2")
		}) {
			t.Fatalf("the tick did not start v2's jobs; calls:\n%s", strings.Join(calls, "\n"))
		}
		noBinaryStart(t, ctl)
		noCallStarts(t, ctl.fakeControl, "cmd-rootfs")
		if n := logs.count(workersLine(f.host, "v2", "jobs")) + logs.matching(f.host, "does not run workers yet"); n != 0 {
			t.Errorf("the workers line was logged %d times, want none; logs:\n%s", n, logs)
		}
		noReleaseLine(t, logs, f.host)
	})
	t.Run("web only", func(t *testing.T) {
		logs := captureLogLines(t)
		f, lb, ctl, at := rootfsSwapFixture(t, ModeOverlap)
		writeDeclaredManifest(t, lb.eb, "v2", at.Digest, map[string]release.Process{release.ProcessWeb: {Command: []string{"/app/serve"}}}, nil)
		ctl.setServe(serveVersions(t, lb.eb, lb.rt, 0, "v2"))
		if res := f.a.Swap(context.Background(), at, f.newest); res.Outcome != SwapDone {
			t.Fatalf("Swap = %+v, want done", res)
		}
		if n := logs.matching(f.host, "declares"); n != 0 {
			t.Errorf("a build declaring web alone logged %d declared-process lines; logs:\n%s", n, logs)
		}
	})
	t.Run("refused read", func(t *testing.T) {
		logs := captureLogLines(t)
		fb := &fakeSwapBackend{fakeBackend: &fakeBackend{}}
		lb, ctl := newRootfsLaunch(t, fb)
		// v2's manifest names another image's digest. Group R reads the
		// declared processes of the build about to boot before the lease
		// [pf R3.7]: the wake is refused there, and nothing is taken or
		// started (it no longer serves with the read refused).
		next := stageDeclared(t, lb.eb, "v2", declaredProcs(), func(m *release.Manifest) {
			m.Artifacts[release.RootfsArtifactKey] = release.Artifact{File: release.RootfsArtifactFile, SHA256: strings.Repeat("ef", 32), Size: 1}
		})
		good := stagedRootfsIdentity(t, lb.eb, "v3")
		ctl.setServe(serveVersions(t, lb.eb, lb.rt, 0, "v2"))
		a, rt, _ := rootfsPlanned(t, lb, WakePlan{Boot: next, Mode: ModeOverlap, FirstWake: true, Fallback: &good}, registry.RuntimeRootfsV1)
		_, err := a.beginRequest(context.Background(), rt)
		if !errors.Is(err, errRootfsNotAdmitted) || !strings.Contains(err.Error(), "the staged manifest names digest") {
			t.Fatalf("the wake: %v, want the manifest's refusal before the lease; calls:\n%s", err, ctl.joined())
		}
		if n := fb.acquireCount(); n != 0 {
			t.Errorf("%d lease acquires for a refused read, want none", n)
		}
		if starts := ctl.started(); len(starts) != 0 {
			t.Errorf("root was asked for %+v", starts)
		}
		if n := logs.matching(rt.Host, "declares"); n != 0 {
			t.Errorf("a refused read still logged %d declared-process lines; logs:\n%s", n, logs)
		}
	})
}

// noReleaseLine fails t if the hook logged anything of a release process
// for host: Group R runs it, so D8's line is gone [pf R1.17].
func noReleaseLine(t *testing.T, logs *logLines, host string) {
	t.Helper()
	if n := logs.count(releaseLine(host, "v2")) + logs.matching(host, "declares a release process"); n != 0 {
		t.Errorf("the release line was logged %d times, want none; logs:\n%s", n, logs)
	}
}

// [Astra R1 4] Through the production composition: the Service's backend
// is a SplitBackend, whose ProcessReader forwards an exec-backed row to
// the ExecBackend and refuses a unit-backed one.
func TestProcessesThroughTheProductionBackend(t *testing.T) {
	logs := captureLogLines(t)
	eb, _ := newRootfsBackend(t)
	pb := productionBackend(t, eb)
	a := newTrackedService(t, Config{Bucket: "test-bucket"}, pb, nil)
	t.Cleanup(func() { a.Shutdown(context.Background()) })
	rt := rootfsRoute(eb)
	id := stageDeclared(t, eb, "v2", declaredProcs(), nil)
	pr, ok := a.backend.(ProcessReader)
	if !ok {
		t.Fatal("the production backend is not a ProcessReader")
	}
	got, err := pr.Processes(rt, id)
	if err != nil || len(got) != 3 {
		t.Fatalf("an exec-backed row: %v, %v; want the three declared processes", got, err)
	}
	unit := rt
	unit.Backing = registry.BackingUnit
	procs, err := pr.Processes(unit, id)
	refusedRead(t, "a unit-backed row", procs, err)
	if !errors.Is(err, errNoRootfsControl) {
		t.Errorf("a unit-backed row: %v, want errNoRootfsControl", err)
	}

	// The workers' registration (a wake's or a swap's handover) reads
	// through the same seam. An entry that is not the host's registers
	// nothing, so only the read and its diagnostics run. A readable
	// declaration logs no line (D8's workers line is gone).
	g := Gen{N: 3, Build: id.Version, StagedPath: id.StagedPath, Digest: id.Digest}
	declare := func(rt registry.Route, g Gen) {
		a.registerRootfsWorkers(&actEntry{host: rt.Host}, rt, g, func() bool { return true })
	}
	quiet := logs.matching(rt.Host)
	declare(rt, g)
	if n := logs.count(workersLine(rt.Host, "v2", "jobs")) + logs.matching(rt.Host) - quiet; n != 0 {
		t.Errorf("a readable declaration through the production backend logged %d lines; logs:\n%s", n, logs)
	}
	noReleaseLine(t, logs, rt.Host)
	declare(unit, g)
	if n := logs.matching("activator: "+rt.Host+": build v2", "declared processes", "rootfs"); n != 1 {
		t.Errorf("a unit-backed row's refused read: %d lines, want 1; logs:\n%s", n, logs)
	}
	// A partial generation is refused before any read, and logs once.
	declare(rt, Gen{N: 4, Build: "v2"})
	if n := logs.matching("activator: "+rt.Host+": build v2", "declared processes", "names no staged image"); n != 1 {
		t.Errorf("a partial generation's refused read: %d lines, want 1; logs:\n%s", n, logs)
	}
	// A binary row: nothing read, nothing logged.
	bin := rt
	bin.Runtime = ""
	before := logs.matching(rt.Host)
	declare(bin, g)
	if n := logs.matching(rt.Host); n != before {
		t.Errorf("a binary row logged; logs:\n%s", logs)
	}
}
