//go:build linux

package demobuild

import (
	"context"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/execsandbox"
)

func TestGVisorBuildBundle(t *testing.T) {
	w, j, _, _ := workerFixture(t)
	w.cfg.ToolchainDir = "/opt/carlos/demo-toolchain"
	l, err := layoutFor(w.root, filepath.Join(w.root, j.ID, "1"), execsandbox.FamilyGVisor)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := w.gvisorBuildBundle(l)
	if err != nil {
		t.Fatal(err)
	}
	var s execsandbox.Spec
	if err = json.Unmarshal(raw, &s); err != nil {
		t.Fatal(err)
	}
	if s.Root.Path != execsandbox.RootfsDir(l.id) || !s.Root.Readonly || s.Process.User.UID != 65534 || s.Process.User.GID != 65534 || s.Process.User.Umask == nil || *s.Process.User.Umask != 0077 {
		t.Fatal(s)
	}
	if !reflect.DeepEqual(s.Process.Args, []string{"/opt/carlos/demo-toolchain/bin/go", "build", "-mod=readonly", "-trimpath", "-buildvcs=false", "-o", "/work/out/app", "."}) || s.Process.Cwd != "/work/src" {
		t.Fatal(s.Process)
	}
	if !reflect.DeepEqual(s.Process.Env, append(BuildEnvironment(), "GOMEMLIMIT=966367638")) || !reflect.DeepEqual(s.Process.Rlimits, []execsandbox.Rlimit{{Type: "RLIMIT_FSIZE", Soft: 33554432, Hard: 33554432}}) {
		t.Fatal(s.Process)
	}
	want := map[string]string{"/opt/carlos/demo-toolchain": w.cfg.ToolchainDir, "/work/src": l.work + "/src", "/work/out": l.work + "/out", "/work/tmp": l.work + "/tmp", "/work/home": l.work + "/home", "/work/cache": l.cache}
	if len(s.Mounts) != 11 {
		t.Fatal(s.Mounts)
	}
	for _, m := range s.Mounts[5:] {
		if want[m.Destination] != m.Source {
			t.Fatal(m)
		}
		delete(want, m.Destination)
		ro := m.Destination == "/work/src" || m.Destination == "/opt/carlos/demo-toolchain"
		if containsField(strings.Join(m.Options, " "), "ro") != ro {
			t.Fatal(m)
		}
	}
	if len(want) != 0 {
		t.Fatal(want)
	}
	l.unit = "caller.service"
	if _, err := w.gvisorBuildBundle(l); err == nil {
		t.Fatal("accepted supplied unit")
	}
}

func TestGVisorBuildOwnership(t *testing.T) {
	work := t.TempDir()
	for _, d := range []string{"out", "tmp", "home", "src", "cache/aa", "cache-upper/view", "cache-work", "toolchain/cache/aa"} {
		if err := os.MkdirAll(filepath.Join(work, d), 0755); err != nil {
			t.Fatal(err)
		}
	}
	lower := filepath.Join(work, "toolchain/cache/aa/seed")
	if err := os.WriteFile(lower, []byte("seed bytes"), 0444); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(lower, filepath.Join(work, "cache/aa/seed")); err != nil {
		t.Fatal(err)
	}
	before, _ := os.Stat(lower)
	seen := map[string]bool{}
	err := ownBuildDirectories(buildLayout{work: work, cache: work + "/cache"}, func(f *os.File, uid, gid int) error {
		st, err := f.Stat()
		if err != nil {
			return err
		}
		if !st.IsDir() || uid != 65534 || gid != 65534 {
			t.Fatal(f.Name(), uid, gid)
		}
		rel, _ := filepath.Rel(work, f.Name())
		seen[rel] = true
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(seen, map[string]bool{"out": true, "tmp": true, "home": true, "cache": true, "cache/aa": true}) {
		t.Fatal(seen)
	}
	for p := range seen {
		st, _ := os.Stat(filepath.Join(work, p))
		if st.Mode().Perm() != 0700 {
			t.Fatal(p, st.Mode())
		}
	}
	after, _ := os.Stat(lower)
	raw, _ := os.ReadFile(lower)
	upper, _ := os.ReadDir(work + "/cache-upper")
	if !os.SameFile(before, after) || string(raw) != "seed bytes" || len(upper) != 1 || upper[0].Name() != "view" {
		t.Fatal("lower changed or file copied up")
	}
}

func TestGVisorBuildCacheUpperOwnershipBoundary(t *testing.T) {
	l := buildLayout{work: "/work", family: execsandbox.FamilyGVisor}
	if got := cacheUpperDir(l); got != "/work/cache-upper/view" {
		t.Fatal("overlay root would change cache-upper ownership", got)
	}
	l.family = execsandbox.FamilySystemd
	if got := cacheUpperDir(l); got != "/work/cache-upper" {
		t.Fatal("native cache layout changed", got)
	}
}

func TestGVisorBuildBudget(t *testing.T) {
	fakeUnitController(t)
	for n := 1; n <= 4; n++ {
		p := SlicePropertiesFor(n, execsandbox.FamilyGVisor)
		if p["MemoryMax"] != int64(n)*1107296256 || p["TasksMax"] != int64(n)*192 || p["CPUQuota"] != int64(n)*50 || p["MemorySwapMax"] != 0 {
			t.Fatal(p)
		}
		systemctl = func(context.Context, ...string) (string, error) {
			return fmt.Sprintf("MemoryMax=%d\nMemorySwapMax=0\nTasksMax=%d\nCPUQuotaPerSecUSec=%s\n", n*1107296256, n*192, quotaString(n)), nil
		}
		w := &Worker{family: execsandbox.FamilyGVisor, slots: make(chan struct{}, n)}
		if err := w.assertBudget(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
}

func TestGVisorBuildRecoveryBothFamilies(t *testing.T) {
	for _, blocked := range []bool{false, true} {
		t.Run(fmt.Sprint(blocked), func(t *testing.T) {
			fakeUnitController(t)
			w, j, _, _ := workerFixture(t)
			dir := filepath.Join(w.root, j.ID, "1")
			os.MkdirAll(dir+"/work", 0700)
			stops := map[string]bool{}
			removed := false
			w.removeSandbox = func(id string) error {
				if len(stops) != 2 || blocked {
					t.Fatal("bundle removed before both proofs", stops)
				}
				removed = true
				return nil
			}
			gvisor, lerr := layoutFor(w.root, dir, execsandbox.FamilyGVisor)
			if lerr != nil {
				t.Fatal(lerr)
			}
			systemctl = func(_ context.Context, args ...string) (string, error) {
				if args[0] == "list-units" {
					// Running, or holding a queued stop job: loaded either way.
					return gvisor.unit + " loaded active running x\n", nil
				}
				if args[0] == "stop" && strings.HasSuffix(args[len(args)-1], ".service") {
					stops[args[len(args)-1]] = true
				}
				if args[0] == "show" {
					if strings.HasSuffix(args[1], ".service") && !stops[args[1]] {
						return "LoadState=loaded\nActiveState=active\nSubState=running\nMainPID=123\nControlPID=0\nJob=\n", nil
					}
					job := ""
					if blocked && strings.Contains(args[1], "gvisor") {
						job = "7"
					}
					return "LoadState=not-found\nActiveState=inactive\nSubState=dead\nMainPID=0\nControlPID=0\nJob=" + job + "\n", nil
				}
				if args[0] == "stop" && strings.HasSuffix(args[len(args)-1], ".mount") && len(stops) != 2 {
					t.Fatal("unmounted before stopping both", stops)
				}
				return "", nil
			}
			ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
			defer cancel()
			err := w.recover(ctx)
			if blocked {
				if err == nil {
					t.Fatal("accepted pending stop job")
				}
				if _, e := os.Stat(dir); e != nil {
					t.Fatal("lost work", e)
				}
			} else if err != nil || len(stops) != 2 || !removed {
				t.Fatal(err, stops)
			}
		})
	}
}

func TestGVisorBuildWindow(t *testing.T) {
	if BuildWindow != 180*time.Second {
		t.Fatal(BuildWindow)
	}
	for _, path := range []string{"../host/units/carlos-demo-build@.service", "../host/units/carlos-demo-build-gvisor@.service"} {
		raw, err := os.ReadFile(path)
		if err != nil || !strings.Contains(string(raw), "RuntimeMaxSec=180\n") {
			t.Fatal(path, err)
		}
	}
}

func TestGVisorBuildUnitReadback(t *testing.T) {
	w, j, _, _ := workerFixture(t)
	l, err := layoutFor(w.root, filepath.Join(w.root, j.ID, "1"), execsandbox.FamilyGVisor)
	if err != nil {
		t.Fatal(err)
	}
	drop, err := gvisorBuildDropIn(l)
	if err != nil {
		t.Fatal(err)
	}
	pin, err := execsandbox.RunscFor(runtime.GOOS + "-" + runtime.GOARCH)
	if err != nil {
		t.Fatal(err)
	}
	start := "ExecStart=" + execsandbox.RunscPath(pin) + " --root=/run/carlos-runsc --ignore-cgroups --network=none --host-uds=create --overlay2=none --platform=systrap --directfs=true run --bundle /run/carlos-control/oci/" + l.id + " " + l.id + "\n"
	if !strings.Contains(drop, start) {
		t.Fatalf("changed build recipe: %s", drop)
	}
	if err = gvisorBuildSource(drop, l); err != nil {
		t.Fatal(err)
	}
	p := gvisorBuildShownFixture(t, l)
	render := func() string {
		var b strings.Builder
		for key, value := range p {
			fmt.Fprintf(&b, "%s=%s\n", key, value)
		}
		return b.String()
	}
	if err = gvisorBuildShown(render(), l); err != nil {
		t.Fatal(err, render())
	}
	if p["MemoryHigh"] != "996566625" {
		t.Fatal("systemctl MemoryHigh was rounded", p["MemoryHigh"])
	}
	p["MemoryHigh"] = fmt.Sprint(execsandbox.KernelMemoryHigh(996566625))
	if err := gvisorBuildShown(render(), l); err == nil {
		t.Fatal("accepted rounded systemctl MemoryHigh")
	}
	p["MemoryHigh"] = "996566625"
	for key := range p {
		t.Run(key, func(t *testing.T) {
			old := p[key]
			p[key] = "wrong"
			defer func() { p[key] = old }()
			if gvisorBuildShown(render(), l) == nil {
				t.Fatal("accepted changed property")
			}
		})
	}
	for _, change := range [][2]string{{"--overlay2=none", "--overlay2=root:memory"}, {"--network=none", "--network=host"}, {"--platform=systrap", "--platform=kvm"}, {" --platform=systrap", ""}, {"--directfs=true", "--directfs=false"}, {" --directfs=true", ""}, {"--bundle ", "--bundle '/"}, {"StandardOutput=append:", "StandardOutput=truncate:"}, {"/diagnostics", "/elsewhere"}, {"ExecStop=\n", "ExecStop=/bin/true\n"}} {
		if gvisorBuildSource(strings.ReplaceAll(drop, change[0], change[1]), l) == nil {
			t.Fatal("accepted source mutation", change)
		}
	}
}

func TestGVisorBuildDiagnostics(t *testing.T) {
	dir := t.TempDir()
	i := &runInvocation{family: execsandbox.FamilyGVisor, dir: dir, startWait: func(context.Context) error {
		raw := "runsc: error creating container\nW1109 01:02:03.123 runtime warning\nmain.go:3:4: undefined: missing\n" + strings.Repeat("runsc runtime warning\n", 4000)
		if err := os.WriteFile(filepath.Join(dir, "diagnostics"), []byte(raw), 0600); err != nil {
			t.Fatal(err)
		}
		return ErrBuild
	}, stop: func() error { return nil }}
	out, err := Run(context.WithValue(t.Context(), runContextKey{}, i), dir, testLock(t))
	if err == nil || !out.DiagnosticsTruncated || len(out.Diagnostics) != 1 || out.Diagnostics[0].File != "main.go" || out.Diagnostics[0].Message != "undefined: missing" {
		t.Fatal(out, err)
	}
}

func TestGVisorBuildReadinessRetries(t *testing.T) {
	w, j, key, src := workerFixture(t)
	w.family = execsandbox.FamilyGVisor
	attempts, runs := 0, 0
	w.proof = func(context.Context) error {
		attempts++
		if attempts == 1 {
			return execsandbox.ErrRunsc
		}
		return nil
	}
	w.run = func(ctx context.Context, dir string, _ Lock) (BuildOutput, error) {
		runs++
		l, err := layoutFor(w.root, dir, w.SandboxFamily())
		if err != nil || l.family != execsandbox.FamilyGVisor {
			t.Fatal(l, err)
		}
		deadline, ok := ctx.Deadline()
		if !ok || !deadline.Equal(j.Deadline) {
			t.Fatal(deadline, j.Deadline)
		}
		return BuildOutput{}, nil
	}
	j.Deadline = time.Now().Add(180 * time.Second)
	wire, err := SignJob(key, j)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = w.Build(t.Context(), wire, neverRead{t}); err == nil {
		t.Fatal("readiness failure admitted")
	}
	if _, err = w.Build(t.Context(), wire, strings.NewReader(string(src))); err != nil {
		t.Fatal(err)
	}
	if attempts != 2 || runs != 1 || w.SandboxFamily() != execsandbox.FamilyGVisor {
		t.Fatal(attempts, runs)
	}
}

func TestGVisorBuildInitializationRecoversBeforeBundle(t *testing.T) {
	fakeUnitController(t)
	w, j, _, _ := workerFixture(t)
	w.ready = false
	w.cfg.ToolchainDir = "/nonexistent-toolchain"
	dir := filepath.Join(w.root, j.ID, "1")
	if err := os.MkdirAll(dir+"/work", 0700); err != nil {
		t.Fatal(err)
	}
	if err := w.Initialize(t.Context()); err == nil || w.available() {
		t.Fatal("invalid toolchain ready", err)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatal("toolchain refusal prevented recovery", err)
	}
}

func TestGVisorBuildStopProof(t *testing.T) {
	for _, fault := range []string{"queued-job", "main-pid", "control-pid", "populated", "duplicate-populated"} {
		t.Run(fault, func(t *testing.T) {
			fakeUnitController(t)
			w, j, _, _ := workerFixture(t)
			l, err := layoutFor(w.root, filepath.Join(w.root, j.ID, "1"), execsandbox.FamilyGVisor)
			if err != nil {
				t.Fatal(err)
			}
			ctl := systemctl
			systemctl = func(ctx context.Context, args ...string) (string, error) {
				if args[0] == "kill" {
					t.Fatal("extra kill could terminate runtime deletion")
				}
				if args[0] == "list-units" {
					// A unit with a job or a process is loaded.
					return l.unit + " loaded active running x\n", nil
				}
				out, err := ctl(ctx, args...)
				if fault == "missing-job" {
					out = strings.ReplaceAll(out, "Job=\n", "")
				}
				if fault == "queued-job" {
					out = strings.ReplaceAll(out, "Job=\n", "Job=3\n")
				}
				if fault == "main-pid" {
					out = strings.ReplaceAll(out, "MainPID=0", "MainPID=10")
				}
				if fault == "control-pid" {
					out = strings.ReplaceAll(out, "ControlPID=0", "ControlPID=10")
				}
				return out, err
			}
			if strings.Contains(fault, "populated") {
				dir := filepath.Join(buildCgroupRoot, l.unit)
				if err := os.Mkdir(dir, 0700); err != nil {
					t.Fatal(err)
				}
				raw := "populated 1\n"
				if fault == "duplicate-populated" {
					raw += "populated 0\n"
				}
				if err := os.WriteFile(filepath.Join(dir, "cgroup.events"), []byte(raw), 0600); err != nil {
					t.Fatal(err)
				}
			}
			ctx, cancel := context.WithTimeout(t.Context(), 25*time.Millisecond)
			defer cancel()
			if err := stopBuildContext(ctx, l); err == nil {
				t.Fatal("accepted failed stop proof")
			}
		})
	}
}

func TestGVisorBuildRecoveryMultipleAttempts(t *testing.T) {
	fakeUnitController(t)
	w, j, _, _ := workerFixture(t)
	for _, attempt := range []string{"1", "2"} {
		if err := os.MkdirAll(filepath.Join(w.root, j.ID, attempt, "work"), 0700); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.recover(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(w.root, j.ID)); !os.IsNotExist(err) {
		t.Fatal("attempt survived", err)
	}
}

func gvisorBuildShownFixture(t *testing.T, l buildLayout) map[string]string {
	t.Helper()
	p := gvisorBuildProperties(l)
	p["BindsTo"] = strconv.Quote(l.workMount) + " " + strconv.Quote(l.cacheMount) + " carlos-instance-control.service"
	p["After"] = p["BindsTo"] + " basic.target"
	p["ReadWritePaths"] = "/run/carlos-runsc " + l.work + "/out " + l.work + "/tmp " + l.work + "/home " + l.cache
	commands, err := gvisorBuildCommands(l)
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range buildCommandKeys {
		p[key] = ""
		for _, cmd := range commands[key] {
			ignore := "no"
			if cmd.ignore {
				ignore = "yes"
			}
			p[key] += "{ path=" + cmd.args[0] + " ; argv[]=" + strings.Join(cmd.args, " ") + " ; ignore_errors=" + ignore + " ; start_time=[n/a] ; stop_time=[n/a] ; pid=0 ; code=(null) ; status=0/0 }"
		}
	}

	return p
}

func TestGVisorBuildEscapedDependencies257(t *testing.T) {
	// Captured in root-runner 20261109T065308-ac3157, systemd 257.
	const job = "EcNZo0rAO_s8uvmghpbUaZI8VAyb1P3pS0LJiZ6I4Kc"
	l, err := layoutFor(BuildRoot, filepath.Join(BuildRoot, job, "1"), execsandbox.FamilyGVisor)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile("testdata/systemd257-build-bindsto.show")
	if err != nil {
		t.Fatal(err)
	}
	captured := strings.TrimSuffix(strings.TrimPrefix(string(raw), "BindsTo="), "\n")
	p := gvisorBuildShownFixture(t, l)
	render := func() string {
		var b strings.Builder
		for k, v := range p {
			fmt.Fprintf(&b, "%s=%s\n", k, v)
		}
		return b.String()
	}
	// After uses the same list encoding; the captured property is BindsTo.
	p["BindsTo"] = captured
	p["After"] = captured + " basic.target"
	if err := gvisorBuildShown(render(), l); err != nil {
		t.Fatal("captured dependency names rejected", err)
	}
	for _, key := range []string{"BindsTo", "After"} {
		old := p[key]
		for _, bad := range []string{
			strings.Replace(old, "-work.mount", "-other.mount", 1),
			strings.Replace(old, "carlos-instance-control.service", "unrelated.service", 1),
			old + ` "unterminated`,
			strings.Replace(old, `\\x2d`, `\x2d`, 1),
		} {
			p[key] = bad
			if gvisorBuildShown(render(), l) == nil {
				t.Fatal("accepted changed or malformed dependency", key, bad)
			}
		}
		p[key] = old
	}
}

func TestGVisorBuildEmptyDefaults(t *testing.T) {
	w, j, _, _ := workerFixture(t)
	l, err := layoutFor(w.root, filepath.Join(w.root, j.ID, "1"), execsandbox.FamilyGVisor)
	if err != nil {
		t.Fatal(err)
	}
	p := gvisorBuildShownFixture(t, l)
	for k, v := range p {
		if v == "" {
			delete(p, k)
		}
	}
	render := func() string {
		var b strings.Builder
		for k, v := range p {
			fmt.Fprintf(&b, "%s=%s\n", k, v)
		}
		return b.String()
	}
	if err := gvisorBuildShown(render(), l); err != nil {
		t.Fatal(err)
	}
	for k, v := range p {
		delete(p, k)
		if gvisorBuildShown(render(), l) == nil {
			t.Fatal("accepted missing set property", k)
		}
		p[k] = v
	}
	for _, k := range []string{"ExecCondition", "ExecStartPost", "ExecReload", "ExecStop", "BindPaths", "BindReadOnlyPaths", "RootDirectory", "RootImage"} {
		p[k] = "/unexpected"
		if gvisorBuildShown(render(), l) == nil {
			t.Fatal("accepted nonempty default", k)
		}
		delete(p, k)
	}
}

func TestGVisorCapturedBuild257(t *testing.T) {
	capturedPin, err := execsandbox.RunscFor("linux-arm64")
	if err != nil {
		t.Fatal(err)
	}
	localPin, err := execsandbox.RunscFor("linux-" + runtime.GOARCH)
	if err != nil {
		t.Fatal(err)
	}
	for _, state := range []string{"before", "active"} {
		for _, suffix := range []string{"show", "all.show"} {
			t.Run(state+"/"+suffix, func(t *testing.T) {
				raw, err := os.ReadFile("../host/testdata/gvisor-systemd257/build-" + state + "." + suffix)
				if err != nil {
					t.Fatal(err)
				}
				text := strings.ReplaceAll(string(raw), execsandbox.RunscPath(capturedPin), execsandbox.RunscPath(localPin))
				key := strings.TrimSuffix(strings.TrimPrefix(showProperties(text)["Id"], "carlos-demo-build-gvisor@"), ".service")
				hexID, attempt, ok := strings.Cut(key, "_")
				if !ok {
					t.Fatal(key)
				}
				id, err := hex.DecodeString(hexID)
				if err != nil {
					t.Fatal(err)
				}
				l, err := layoutFor(BuildRoot, filepath.Join(BuildRoot, base64.RawURLEncoding.EncodeToString(id), attempt), execsandbox.FamilyGVisor)
				if err != nil {
					t.Fatal(err)
				}
				if err := gvisorBuildShown(text, l); err != nil {
					t.Fatal("captured build refused", err)
				}
				cat, err := os.ReadFile("../host/testdata/gvisor-systemd257/build-" + state + ".cat")
				if err != nil {
					t.Fatal(err)
				}
				source := strings.ReplaceAll(string(cat), execsandbox.RunscPath(capturedPin), execsandbox.RunscPath(localPin))
				if err := gvisorBuildSource(source, l); err != nil {
					t.Fatal(err)
				}
				for key, want := range gvisorBuildProperties(l) {
					if want == "" {
						continue
					}
					var lines []string
					for _, line := range strings.Split(text, "\n") {
						if !strings.HasPrefix(line, key+"=") {
							lines = append(lines, line)
						}
					}
					if gvisorBuildShown(strings.Join(lines, "\n"), l) == nil {
						t.Fatal("accepted missing set property", key)
					}
				}
			})
		}
	}
}
