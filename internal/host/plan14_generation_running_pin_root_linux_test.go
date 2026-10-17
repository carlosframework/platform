//go:build linux && rootrunner

package host

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/rootstate"
)

func TestPlan14GenerationRunningTenantPinRootRunner(t *testing.T) {
	dir := os.Getenv("PLAN14_E43_RUNNING_CHILD")
	if dir == "" {
		dir = generationRootRunnerDir(t)
		binary, err := os.Executable()
		if err != nil {
			t.Fatal(err)
		}
		cmd := exec.CommandContext(t.Context(), "unshare", "--mount", "--pid", "--fork", "--mount-proc", binary, "-test.run=^TestPlan14GenerationRunningTenantPinRootRunner$", "-test.v", "-test.timeout=2m")
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "PLAN14_E43_RUNNING_CHILD="+dir)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("running tenant pin: %v\n%s", err, out)
		}
		return
	}
	t.Setenv("CARLOS_OPT_DIR", dir)
	if err := os.Chmod(dir, 0755); err != nil {
		t.Fatal(err)
	}
	body, err := os.ReadFile("/bin/sleep")
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range []string{"v1", "v2", "v3"} {
		if err := release.StageArtifact(dir, "bab", v, "shop", body); err != nil {
			t.Fatal(err)
		}
		old := time.Now().Add(-48 * time.Hour)
		if err := os.Chtimes(release.VersionPath(dir, "bab", v, "shop"), old, old); err != nil {
			t.Fatal(err)
		}
	}
	identity := func(path string) rootstate.FileIdentity {
		t.Helper()
		f, err := os.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		id, err := rootstate.Identity(f)
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	store, err := rootstate.Open(filepath.Join(dir, "generations"), true, false)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	ledger := &release.RootGenerations{Store: store}
	x := &release.ReleaseExclusion{Open: func() (rootstate.Store, error) { return rootstate.Open(filepath.Join(dir, "release"), true, false) }}
	boot, err := (generationKernel{proc: "/proc"}).boot()
	if err != nil {
		t.Fatal(err)
	}
	start, err := claimLaunchProcessStart("/proc", os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(body)
	reserve := func(v string) release.GenerationReservation {
		t.Helper()
		path := release.VersionPath(dir, "bab", v, "shop")
		b := release.GenerationBinding{Binding: release.HistoryBinding{Host: "shop.example", Account: "bab", App: "shop"}, Target: release.GenerationOwner{Host: "shop.example", Incarnation: "fixture", Stamp: 1, Session: 1, Box: "box", Enrollment: "en", BootID: boot, ControllerID: "controller"}, Installation: "fixture", Record: "apps/bab/shop/instances/shop.example.json", RecordETag: "fixture", Attempt: v, Inputs: "fixture", Invocation: v, ControllerPID: os.Getpid(), ControllerStart: start, Version: v, Digest: hex.EncodeToString(sum[:]), Path: path, Tree: filepath.Dir(path), Executable: identity(path), TreeIdentity: identity(filepath.Dir(path))}
		var r release.GenerationReservation
		if err := x.With(t.Context(), func(context.Context) error { var err error; r, err = ledger.Reserve(b); return err }); err != nil {
			t.Fatal(err)
		}
		return r
	}
	v1, v3 := reserve("v1"), reserve("v3")
	child := exec.Command(v1.Binding.Path, "120")
	child.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: 65534, Gid: 65534}}
	child.Dir = "/"
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { child.Process.Kill(); child.Wait() }()
	pid := strconv.Itoa(child.Process.Pid)
	deadline := time.Now().Add(5 * time.Second)
	for {
		actual, err := os.Readlink("/proc/" + pid + "/exe")
		if err == nil && actual == v1.Binding.Path {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("tenant never executed staged build: %s %v", actual, err)
		}
		time.Sleep(time.Millisecond)
	}
	status, err := os.ReadFile("/proc/" + pid + "/status")
	if err != nil || !strings.Contains(string(status), "Uid:\t65534\t65534\t65534\t65534") {
		t.Fatalf("tenant uid: %s %v", status, err)
	}
	source := generationPinSource{open: func() (rootstate.Store, error) {
		return rootstate.Open(filepath.Join(dir, "generations"), false, false)
	}, verify: func(ctx context.Context, _ []release.GenerationReservation) error {
		_, _, err := productionGenerationKernelCensus(ctx)
		return err
	}}
	rows := fakeLister{routes: []registry.Route{{Host: "shop.example", Account: "bab", App: "shop", Version: "v2"}}}
	legacy := filepath.Join(dir, "zdd")
	if err := os.Mkdir(legacy, 0755); err != nil {
		t.Fatal(err)
	}
	check := func(label string) {
		t.Helper()
		if err := x.With(t.Context(), func(ctx context.Context) error {
			if pins, err := source.StagedPins(ctx, dir); err == nil || pins != nil {
				t.Fatalf("%s: uncontained tenant certified", label)
			}
			sweepStagedVersions(rows, dir, filepath.Join(legacy, "generations.json"), time.Hour, time.Now(), source)
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		for _, r := range []release.GenerationReservation{v1, v3} {
			got, err := ledger.Read(r.Binding)
			if err != nil || got != r {
				t.Fatalf("%s: reservation changed: %v", label, err)
			}
			raw, err := os.ReadFile(r.Binding.Path)
			if err != nil || sha256.Sum256(raw) != sum || identity(r.Binding.Path) != r.Binding.Executable {
				t.Fatalf("%s: pinned build changed: %v", label, err)
			}
		}
	}
	for _, file := range []string{"generations.json", "generations.seq"} {
		if err := os.WriteFile(filepath.Join(legacy, file), []byte("{}"), 0644); err != nil {
			t.Fatal(err)
		}
	}
	check("empty service publication")
	for _, file := range []string{"generations.json", "generations.seq"} {
		if err := os.Remove(filepath.Join(legacy, file)); err != nil {
			t.Fatal(err)
		}
	}
	check("deleted service publication")
	if err := os.Rename(legacy, legacy+".old"); err != nil {
		t.Fatal(err)
	}
	check("renamed service publication parent")
}
