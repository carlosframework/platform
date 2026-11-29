//go:build linux && rootrunner

package demobuild

import (
	"archive/tar"
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/demo"
	"github.com/carlosframework/platform/internal/execsandbox"
)

// Published at https://go.dev/dl/?mode=json&include=all on 2026-11-09.
// This fixture explicitly permits this HTTPS download (including the HTTPS
// redirect to dl.google.com) and no module downloads or other test traffic.
const rootrunnerGoSHA = "3f4227ce7b206a513e794f1393adb473a07b46e94d18bd15d1c684bbb7319797"
const rootrunnerStarter = "package main\nimport \"fmt\"\nfunc main(){fmt.Println(\"gvisor stdlib witness\")}\n"

func TestRootGVisorBuildAdapter(t *testing.T) { rootrunnerBuild(t, false) }

// rootrunnerCandidateEnv names a measurement candidate bounding set, as
// systemctl shows one (F4 round 1). The host harness sets it only while a
// test-only drop-in carries that candidate.
const rootrunnerCandidateEnv = "CARLOS_F4_CANDIDATE_CAPS"

// rootrunnerCandidateContract is the measurement's test-only contract: the
// unit must read back exactly the candidate (else the variant is an
// infrastructure failure, F4_INFRA), and the production readback then
// sees the pinned set in its place, so a candidate is never refused as
// policy before runsc runs. Every other property and command is still
// production's to check. F4_STARTED marks that runsc was started.
func rootrunnerCandidateContract(t *testing.T, candidate string) {
	t.Helper()
	pinned := execsandbox.GVisorHardening()["CapabilityBoundingSet"]
	ctl := systemctl
	systemctl = func(ctx context.Context, args ...string) (string, error) {
		out, err := ctl(ctx, args...)
		if err != nil || len(args) < 2 {
			return out, err
		}
		if args[0] == "start" && strings.HasPrefix(args[len(args)-1], "carlos-demo-build-gvisor@") {
			t.Logf("F4_STARTED %s", args[len(args)-1])
		}
		if args[0] != "show" {
			return out, err
		}
		lines := strings.Split(out, "\n")
		for i, line := range lines {
			value, ok := strings.CutPrefix(line, "CapabilityBoundingSet=")
			if !ok {
				continue
			}
			if value != candidate {
				t.Logf("F4_INFRA candidate not effective on %v: %q, want %q", args, value, candidate)
				return out, fmt.Errorf("F4_INFRA candidate bounding set not effective: %q", value)
			}
			lines[i] = "CapabilityBoundingSet=" + pinned
		}
		return strings.Join(lines, "\n"), nil
	}
	t.Cleanup(func() { systemctl = ctl })
}
func TestRootGVisorBuildSystemdCaptureAdapter(t *testing.T) { rootrunnerBuild(t, true) }
func rootrunnerBuild(t *testing.T, capture bool) {
	if os.Geteuid() != 0 || runtime.GOARCH != "arm64" {
		t.Fatal("requires the authorized arm64 root runner")
	}
	if candidate := os.Getenv(rootrunnerCandidateEnv); candidate != "" {
		rootrunnerCandidateContract(t, candidate)
	}
	root := "/var/lib/carlos/task9-build"
	if err := os.Mkdir(root, 0700); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(root); err != nil {
			t.Error(err)
		}
	})
	bundle := "/opt/carlos/demo-toolchain"
	if err := os.Mkdir(bundle, 0755); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(bundle); err != nil {
			t.Error(err)
		}
	})
	rootrunnerToolchain(t, bundle)
	native := filepath.Join(root, "native")
	if err := os.Mkdir(native, 0755); err != nil {
		t.Fatal(err)
	}
	mod := "module demo.local/app\n\ngo 1.26.10\n"
	for name, body := range map[string]string{"go.mod": mod, "main.go": rootrunnerStarter} {
		if err := os.WriteFile(filepath.Join(native, name), []byte(body), 0444); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, bundle+"/bin/go", "build", "-mod=readonly", "-trimpath", "-buildvcs=false", "-o", root+"/native-app", ".")
	cmd.Dir = native
	// Leave GOCACHE, GOMODCACHE and GOTMPDIR unset for the native warm-up.
	cmd.Env = []string{"HOME=/root", "PATH=" + bundle + "/bin:/usr/bin:/bin", "GOTOOLCHAIN=local", "GOPROXY=off", "GOSUMDB=off", "GOWORK=off", "GOENV=off", "CGO_ENABLED=0", "GOOS=linux", "GOARCH=arm64", "GOROOT=" + bundle, "GOTELEMETRY=off"}
	start := time.Now()
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("native build: %s %v", out, err)
	}
	t.Logf("native warm-up: %s", time.Since(start))
	nativeBytes, err := os.ReadFile(root + "/native-app")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ValidateOutput(bytes.NewReader(nativeBytes)); err != nil {
		t.Fatal(err)
	}
	cacheCmd := exec.CommandContext(ctx, bundle+"/bin/go", "env", "GOCACHE")
	cacheCmd.Env = cmd.Env
	out, err := cacheCmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	rootrunnerCopyTree(t, strings.TrimSpace(string(out)), bundle+"/cache")
	if err := os.Mkdir(bundle+"/mod", 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(bundle+"/mod/stdlib-fixture", []byte("No private module closure is claimed by this fixture.\n"), 0444); err != nil {
		t.Fatal(err)
	}
	lock, err := DefaultLock()
	if err != nil {
		t.Fatal(err)
	}
	rootrunnerManifest(t, bundle, lock)
	digest, err := CheckBundle(bundle, lock)
	if err != nil {
		t.Fatal("CheckBundle", err)
	}
	t.Logf("CheckBundle SHA256=%s", digest)
	if err := os.Mkdir(BuildRoot, 0700); err != nil {
		t.Fatal(err)
	}
	pin, err := execsandbox.RunscFor("linux-arm64")
	if err != nil {
		t.Fatal(err)
	}
	var verifier execsandbox.RunscVerifier
	w := &Worker{family: execsandbox.FamilyGVisor, root: BuildRoot, lock: lock, cfg: demo.Config{ToolchainDir: bundle}, slots: make(chan struct{}, 1), proof: func(context.Context) error { return verifier.Verify(execsandbox.RunscPath(pin), pin) }}
	// Only construction/admission is fixture-backed. No unit, mount, output or
	// termination operation is replaced. Initialize and private modules are deferred.
	t.Cleanup(func() {
		ctx, c := context.WithTimeout(context.Background(), 20*time.Second)
		defer c()
		if err := w.recover(ctx); err != nil {
			t.Error("recovery cleanup", err)
			return
		}
		if err := os.Remove(BuildRoot); err != nil {
			t.Error(err)
		}
	})
	prepare := func(body string) (buildLayout, func() error) {
		t.Helper()
		id, err := NewJobID()
		if err != nil {
			t.Fatal(err)
		}
		dir := filepath.Join(BuildRoot, id, "1")
		l, err := layoutFor(BuildRoot, dir, execsandbox.FamilyGVisor)
		if err != nil {
			t.Fatal(err)
		}
		cleanup, err := w.prepareUnit(ctx, dir, rootrunnerSource(t, mod, body))
		if capture {
			if cleanup == nil {
				t.Fatal("capture preparation did not create cleanup", err)
			}
			if _, e := os.Stat(filepath.Join(unitRoot, l.unit+".d/50-job.conf")); e != nil {
				t.Fatal("capture missing installed production drop-in", e)
			}
			if _, e := execsandbox.ReadBundle(l.id); e != nil {
				t.Fatal("capture missing production bundle", e)
			}
			t.Logf("diagnostic-only direct start after prepareUnit returned %v; no acceptance claim", err)
			return l, cleanup
		}
		if err != nil {
			t.Fatalf("production prepareUnit: %v (unit %s)", err, l.unit)
		}
		if err := w.assertUnit(ctx, l); err != nil {
			t.Fatal("production assertUnit", err)
		}
		return l, cleanup
	}
	l, cleanup := prepare(rootrunnerStarter)
	if capture {
		rootrunnerCaptureBuild(t, ctx, l.unit, "before")
		if out, err := systemctl(ctx, "start", "--no-block", l.unit); err != nil {
			t.Fatal(out, err)
		}
		rootrunnerCaptureBuild(t, ctx, l.unit, "active")
		if err := cleanup(); err != nil {
			t.Fatal(err)
		}
		return
	}
	rootrunnerOwnership(t, l)
	// Observe real kernel budgets while the warm compiler is running. The
	// production budget gate uses systemctl, whose MemoryHigh stays exact.
	observedBudget := false
	ctl := systemctl
	systemctl = func(ctx context.Context, args ...string) (string, error) {
		out, err := ctl(ctx, args...)
		if err == nil && !observedBudget && len(args) > 1 && args[0] == "show" && args[1] == l.unit && showProperties(out)["ActiveState"] == "active" {
			for path, want := range map[string]string{
				filepath.Join(buildCgroupRoot, l.unit, "memory.high"): fmt.Sprint(execsandbox.KernelMemoryHigh(996566625)),
				filepath.Join(buildCgroupRoot, l.unit, "memory.max"):  "1107296256",
				filepath.Join(buildCgroupRoot, "memory.max"):          "1107296256",
				filepath.Join(buildCgroupRoot, "memory.high"):         "max",
			} {
				raw, e := os.ReadFile(path)
				got := strings.TrimSpace(string(raw))
				t.Logf("kernel build budget %s got=%q want=%q read=%v", path, got, want, e)
				if e != nil || got != want {
					return out, fmt.Errorf("kernel build budget %s got %q want %q: %v", path, got, want, e)
				}
			}
			observedBudget = true
		}
		return out, err
	}
	defer func() { systemctl = ctl }()
	start = time.Now()
	built, err := w.runUnit(ctx, l.dir, lock)
	built.Release() // the bytes stay readable; only the transfer turn goes back
	elapsed := time.Since(start)
	if err != nil {
		b, _ := os.ReadFile(l.work + "/diagnostics")
		t.Fatalf("production runUnit: %v diagnostics=%s", err, b)
	}
	if elapsed >= 60*time.Second {
		t.Fatalf("warm gVisor build exceeded 60s: %s", elapsed)
	}
	if !observedBudget {
		t.Fatal("warm build did not expose a running kernel budget")
	}
	if !bytes.Equal(nativeBytes, built.Binary) {
		t.Fatalf("native/gVisor mismatch: native=%x guest=%s", sha256.Sum256(nativeBytes), built.SHA256)
	}
	t.Logf("warm gVisor build: %s, equal output SHA256=%s", elapsed, built.SHA256)
	if err := cleanup(); err != nil {
		t.Fatal("production cleanUnit", err)
	}
	rootrunnerBuildGone(t, l)
	rootrunnerBuildStreams(t, ctx, w, lock, prepare)
	// The native source remains tiny; a live 40 MiB data symbol forces the guest
	// linker to exceed RLIMIT_FSIZE without widening source or output policy.
	large := "package main\nimport \"os\"\nvar data = [40<<20]byte{1}\nfunc main(){os.Stdout.Write(data[:])}\n"
	l, cleanup = prepare(large)
	if _, err := w.runUnit(ctx, l.dir, lock); err == nil {
		t.Fatal("guest output above 32 MiB accepted")
	}
	diagnostics, err := os.ReadFile(l.work + "/diagnostics")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.ToLower(string(diagnostics)), "file too large") && !strings.Contains(string(diagnostics), "file size limit exceeded") {
		t.Fatalf("not an RLIMIT_FSIZE refusal: %s", diagnostics)
	}
	t.Logf("guest RLIMIT_FSIZE refusal: %s", diagnostics)
	if err := cleanup(); err != nil {
		t.Fatal(err)
	}
	l, cleanup = prepare(strings.Replace(large, "40<<20", "20<<20", 1))
	buildCtx, stop := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { out, err := w.runUnit(buildCtx, l.dir, lock); out.Release(); done <- err }()
	active := false
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		out, err := systemctl(ctx, "show", l.unit, "-p", "MainPID,ActiveState")
		if err != nil {
			t.Fatal(err)
		}
		p := showProperties(out)
		if p["ActiveState"] == "active" && p["MainPID"] != "0" {
			active = true
			break
		}
	}
	if !active {
		stop()
		<-done
		t.Fatal("cancel witness did not reach a running compiler")
	}
	start = time.Now()
	stop()
	err = <-done
	proof, proofErr := systemctl(ctx, "show", l.unit, "-p", "ActiveState,SubState,MainPID,ControlPID,Job")
	if proofErr != nil || !buildInactive(showProperties(proof)) {
		t.Fatalf("cancel returned before unit termination: %s %v", proof, proofErr)
	}
	if err := emptyBuildCgroup(l.unit); err != nil {
		t.Fatal("cancel returned before empty cgroup", err)
	}
	elapsed = time.Since(start)
	if err == nil || elapsed > 6*time.Second {
		t.Fatalf("cancelled build result=%v stop=%s", err, elapsed)
	}
	if err := cleanup(); err != nil {
		t.Fatal(err)
	}
	rootrunnerBuildGone(t, l)
	t.Logf("cancelled build stop: %s", elapsed)
	l, _ = prepare(rootrunnerStarter)
	if err := w.recover(ctx); err != nil {
		t.Fatal("production recovery", err)
	}
	rootrunnerBuildGone(t, l)
}

func rootrunnerSource(t *testing.T, mod, body string) Source {
	t.Helper()
	var b bytes.Buffer
	gz := gzip.NewWriter(&b)
	tw := tar.NewWriter(gz)
	var files []SourceFile
	for _, f := range []struct{ name, body string }{{"go.mod", mod}, {"main.go", body}} {
		if err := tw.WriteHeader(&tar.Header{Name: f.name, Mode: 0444, Size: int64(len(f.body)), Format: tar.FormatUSTAR}); err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(tw, f.body); err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256([]byte(f.body))
		files = append(files, SourceFile{Path: f.name, Size: int64(len(f.body)), SHA256: hex.EncodeToString(sum[:])})
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return Source{Archive: b.Bytes(), Files: files}
}

func rootrunnerToolchain(t *testing.T, root string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "GET", "https://go.dev/dl/go1.26.10.linux-arm64.tar.gz", nil)
	if err != nil {
		t.Fatal(err)
	}
	client := &http.Client{CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if len(via) > 2 || req.URL.Scheme != "https" || req.URL.Host != "dl.google.com" {
			return fmt.Errorf("toolchain redirect refused")
		}
		return nil
	}}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatal(resp.Status)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 63827527))
	if err != nil || len(raw) != 63827526 {
		t.Fatal("Go archive size", len(raw), err)
	}
	if fmt.Sprintf("%x", sha256.Sum256(raw)) != rootrunnerGoSHA {
		t.Fatal("Go archive SHA256 mismatch")
	}
	gz, err := gzip.NewReader(bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	var expanded int64
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		name := strings.TrimPrefix(strings.TrimSuffix(h.Name, "/"), "go/")
		if h.Name == "go/" {
			continue
		}
		if name == "" || name == "." || strings.HasPrefix(name, "/") || filepath.Clean(name) != name || strings.HasPrefix(name, "../") {
			t.Fatal("archive path", h.Name)
		}
		path := filepath.Join(root, name)
		if h.Typeflag == tar.TypeDir {
			if err := os.MkdirAll(path, 0755); err != nil {
				t.Fatal(err)
			}
			continue
		}
		if h.Typeflag != tar.TypeReg || h.Size < 0 || h.Size > 96<<20 {
			t.Fatal("archive member", h.Name)
		}
		expanded += h.Size
		if expanded > 512<<20 {
			t.Fatal("expanded archive bounds")
		}
		if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
			t.Fatal(err)
		}
		mode := os.FileMode(0444)
		if h.Mode&0111 != 0 {
			mode = 0555
		}
		f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
		if err != nil {
			t.Fatal(err)
		}
		n, e := io.Copy(f, tr)
		closeErr := f.Close()
		if e != nil || closeErr != nil || n != h.Size {
			t.Fatal(e, closeErr, n)
		}
	}
}
func rootrunnerCopyTree(t *testing.T, from, to string) {
	t.Helper()
	err := filepath.WalkDir(from, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(from, path)
		if err != nil {
			return err
		}
		dest := filepath.Join(to, rel)
		if d.IsDir() {
			return os.MkdirAll(dest, 0755)
		}
		if !d.Type().IsRegular() {
			return fmt.Errorf("nonregular cache member %s", path)
		}
		in, err := os.Open(path)
		if err != nil {
			return err
		}
		defer in.Close()
		out, err := os.OpenFile(dest, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0444)
		if err != nil {
			return err
		}
		_, err = io.Copy(out, in)
		closeErr := out.Close()
		if err != nil {
			return err
		}
		return closeErr
	})
	if err != nil {
		t.Fatal(err)
	}
}
func rootrunnerManifest(t *testing.T, dir string, lock Lock) {
	t.Helper()
	var rows []string
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return os.Chmod(path, 0755)
		}
		st, err := d.Info()
		if err != nil {
			return err
		}
		if !st.Mode().IsRegular() {
			return ErrBuild
		}
		mode := os.FileMode(0444)
		if st.Mode()&0111 != 0 {
			mode = 0555
		}
		if err := os.Chmod(path, mode); err != nil {
			return err
		}
		f, err := os.Open(path)
		if err != nil {
			return err
		}
		hash := sha256.New()
		n, err := io.Copy(hash, f)
		f.Close()
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		rows = append(rows, fmt.Sprintf("%s\t%04o\t%d\t%x\n", rel, mode, n, hash.Sum(nil)))
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(rows)
	raw := "go\t" + ToolchainVersion + "\nmodules\t" + lock.ModulesDigest() + "\n" + strings.Join(rows, "")
	if err := os.WriteFile(dir+"/MANIFEST", []byte(raw), 0444); err != nil {
		t.Fatal(err)
	}
}
func rootrunnerOwnership(t *testing.T, l buildLayout) {
	t.Helper()
	for _, name := range []string{"src", "cache-upper", "cache-work", "out", "tmp", "home", "cache"} {
		st, err := os.Stat(l.work + "/" + name)
		if err != nil {
			t.Fatal(err)
		}
		owner := st.Sys().(*syscall.Stat_t)
		want := uint32(0)
		if name == "out" || name == "tmp" || name == "home" || name == "cache" {
			want = 65534
		}
		if owner.Uid != want || owner.Gid != want {
			t.Fatalf("%s ownership %d:%d", name, owner.Uid, owner.Gid)
		}
	}
	err := filepath.WalkDir(cacheUpperDir(l), func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() {
			return fmt.Errorf("warm file copied up before build: %s", path)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Log("real overlay: private directories owned by 65534; source and backing wrappers root-owned; no warm files copied up")
}
func rootrunnerBuildGone(t *testing.T, l buildLayout) {
	t.Helper()
	if err := emptyBuildCgroup(l.unit); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{l.dir, execsandbox.BundleDir(l.id), execsandbox.RootfsDir(l.id)} {
		if _, err := os.Lstat(path); !os.IsNotExist(err) {
			t.Fatalf("cleanup left %s: %v", path, err)
		}
	}
	if mountedAt(l.work) || mountedAt(l.cache) {
		t.Fatal("cleanup left mounts")
	}
}

func rootrunnerCaptureBuild(t *testing.T, ctx context.Context, unit, state string) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); ; {
		out, err := systemctl(ctx, "show", "--no-pager", unit)
		if err != nil {
			t.Fatal(out, err)
		}
		p := showProperties(out)
		if state != "active" || p["ActiveState"] == "active" && p["MainPID"] != "0" && p["MainPID"] != "" {
			fmt.Printf("TASK9_CAPTURE build-%s.show %s\n", state, base64.StdEncoding.EncodeToString([]byte(out)))
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("build capture never active: %s", out)
		}
		time.Sleep(10 * time.Millisecond)
	}
	for suffix, args := range map[string][]string{"all.show": {"show", "--all", "--no-pager", unit}, "cat": {"cat", "--no-pager", unit}} {
		out, err := systemctl(ctx, args...)
		if err != nil {
			t.Fatal(out, err)
		}
		fmt.Printf("TASK9_CAPTURE build-%s.%s %s\n", state, suffix, base64.StdEncoding.EncodeToString([]byte(out)))
	}
}

// rootrunnerBuildStreams is F9 R1's witness for the build unit (Fable N5):
// the guest's compile error reaches the diagnostics file the demo API
// shows its visitor, and runsc run's own error reaches the unit's journal
// and not that file. The runsc error is a bundle spec that no longer
// parses when runsc run reads it, after production verified it. Since F9
// R2 (Fable P2) it also witnesses that the guest's stdout and stderr both
// append to the file (rootrunnerBuildBothStreams).
func rootrunnerBuildStreams(t *testing.T, ctx context.Context, w *Worker, lock Lock, prepare func(string) (buildLayout, func() error)) {
	t.Helper()
	l, cleanup := prepare("package main\nfunc main() { undefinedName() }\n")
	failed, err := w.runUnit(ctx, l.dir, lock)
	failed.Release()
	raw, readErr := os.ReadFile(l.work + "/diagnostics")
	if err == nil || readErr != nil || !strings.Contains(string(raw), "main.go:2") || !slices.ContainsFunc(failed.Diagnostics, func(d Diagnostic) bool { return d.File == "main.go" }) {
		t.Fatalf("compile error: build %v, diagnostics %q %v, shown %+v", err, raw, readErr, failed.Diagnostics)
	}
	t.Logf("F9_WITNESS build compile error reached the diagnostics file: %q shown %+v", raw, failed.Diagnostics)
	if err := cleanup(); err != nil {
		t.Fatal(err)
	}
	rootrunnerBuildGone(t, l)

	l, cleanup = prepare(rootrunnerStarter)
	before := time.Now()
	ctl := systemctl
	systemctl = func(ctx context.Context, args ...string) (string, error) {
		if len(args) > 1 && args[0] == "start" && args[len(args)-1] == l.unit {
			if err := os.WriteFile(filepath.Join(execsandbox.BundleDir(l.id), "config.json"), []byte("{"), 0600); err != nil {
				return "", err
			}
		}
		return ctl(ctx, args...)
	}
	broken, err := w.runUnit(ctx, l.dir, lock)
	broken.Release()
	systemctl = ctl
	if err == nil {
		t.Fatal("a build with an unreadable spec succeeded")
	}
	// Follow the unit's journal until runsc's error arrives: journalctl
	// -f says when it does, so nothing polls.
	runscErr := "FetchSpec failed: reading spec"
	follow, stopFollow := context.WithTimeout(ctx, 15*time.Second)
	defer stopFollow()
	cmd := exec.CommandContext(follow, "journalctl", "--no-pager", "-o", "cat", "-f", "-u", l.unit, "--since", "@"+strconv.FormatInt(before.Unix()-1, 10))
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	var journal strings.Builder
	found := false
	for lines := bufio.NewScanner(stdout); !found && lines.Scan(); {
		journal.WriteString(lines.Text() + "\n")
		found = strings.Contains(lines.Text(), runscErr)
	}
	stopFollow()
	_ = cmd.Wait()
	if !found {
		t.Fatalf("the unit's journal never got runsc's error:\n%s", journal.String())
	}
	raw, err = os.ReadFile(l.work + "/diagnostics")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "FetchSpec") || strings.Contains(string(raw), "reading spec") || strings.Contains(string(raw), "runsc") {
		t.Fatalf("runsc's error reached the diagnostics file:\n%s", raw)
	}
	t.Logf("F9_WITNESS build runsc error %q in the unit journal only; diagnostics file %q\njournal:\n%s", runscErr, raw, journal.String())
	if err := cleanup(); err != nil {
		t.Fatal(err)
	}
	rootrunnerBuildGone(t, l)
	rootrunnerBuildBothStreams(t, ctx, w, lock, prepare)
}

// rootrunnerBuildBothStreams is F9 R2's witness (Fable P2): the guest's
// stdout and stderr, gVisor's fds 1 and 2 over the one diagnostics file,
// both reach it intact and in order. go version writes a line to stderr
// for each path it cannot stat and a line to stdout for each Go binary,
// one write a line, in argument order, so the guest alternates streams.
// Without O_APPEND each fd writes from its own offset and the lines
// overwrite each other. The guest's argv is swapped in the bundle when
// systemctl starts the unit, after production verified the bundle; the
// unit, its OpenFile= and runsc's --pass-fd are production's.
func rootrunnerBuildBothStreams(t *testing.T, ctx context.Context, w *Worker, lock Lock, prepare func(string) (buildLayout, func() error)) {
	t.Helper()
	l, cleanup := prepare(rootrunnerStarter)
	goBin := "/opt/carlos/demo-toolchain/bin/go"
	args := []string{goBin, "version", "/work/src/witness-stderr-1", goBin, "/work/src/witness-stderr-2", goBin}
	ctl := systemctl
	systemctl = func(ctx context.Context, a ...string) (string, error) {
		if len(a) > 1 && a[0] == "start" && a[len(a)-1] == l.unit {
			path := filepath.Join(execsandbox.BundleDir(l.id), "config.json")
			raw, err := os.ReadFile(path)
			if err != nil {
				return "", err
			}
			var spec map[string]any
			if err := json.Unmarshal(raw, &spec); err != nil {
				return "", err
			}
			process, ok := spec["process"].(map[string]any)
			if !ok {
				return "", fmt.Errorf("bundle has no process: %s", raw)
			}
			process["args"] = args
			if raw, err = json.Marshal(spec); err != nil {
				return "", err
			}
			if err := os.WriteFile(path, raw, 0600); err != nil {
				return "", err
			}
		}
		return ctl(ctx, a...)
	}
	out, err := w.runUnit(ctx, l.dir, lock)
	out.Release()
	systemctl = ctl
	raw, readErr := os.ReadFile(l.work + "/diagnostics")
	if readErr != nil {
		t.Fatal(readErr)
	}
	lines := strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n")
	ok := len(lines) == 4
	for i, missing := range []string{"/work/src/witness-stderr-1", "", "/work/src/witness-stderr-2", ""} {
		if !ok {
			break
		}
		if missing != "" {
			ok = strings.Contains(lines[i], missing) && strings.Contains(lines[i], "no such file")
		} else {
			ok = strings.HasPrefix(lines[i], goBin+": go1.")
		}
	}
	if !ok {
		t.Fatalf("the guest's stdout and stderr did not both reach the diagnostics file intact (build %v):\n%q", err, raw)
	}
	t.Logf("F9_WITNESS build guest stdout and stderr both appended to the diagnostics file (build %v): %q", err, raw)
	if err := cleanup(); err != nil {
		t.Fatal(err)
	}
	rootrunnerBuildGone(t, l)
}
