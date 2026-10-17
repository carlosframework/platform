//go:build linux && rootrunner

package host

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/hostbox"
	"github.com/carlosframework/platform/internal/hostclaim"
	"github.com/carlosframework/platform/internal/hostguard"
	"github.com/carlosframework/platform/internal/instancectl"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/rootparticipation"
	"github.com/carlosframework/platform/internal/rootstate"
)

func TestPlan14GenerationExactRetirementRootRunner(t *testing.T) {
	const childKey = "PLAN14_E35_EXACT_RETIREMENT_CHILD"
	dir := os.Getenv(childKey)
	if dir == "" {
		dir = generationRootRunnerDir(t)
		generationRunnerRegistryUser(t)
		binary, err := os.Executable()
		if err != nil {
			t.Fatal(err)
		}
		cmd := exec.CommandContext(t.Context(), "unshare", "--mount", "--pid", "--fork", "--mount-proc", binary, "-test.run=^TestPlan14GenerationExactRetirementRootRunner$", "-test.v", "-test.timeout=2m")
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), childKey+"="+dir)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("isolated exact retirement: %v\n%s", err, out)
		} else {
			t.Logf("%s", out)
		}
		return
	}
	if os.Geteuid() != 0 {
		t.Fatal("designated runner must execute as root")
	}
	t.Setenv("CARLOS_OPT_DIR", dir)
	t.Setenv("CARLOS_DATA_DIR", filepath.Join(dir, "data"))
	for _, path := range []string{dataDir(), filepath.Join(dir, "host-locks")} {
		if err := os.Mkdir(path, 0755); err != nil {
			t.Fatal(err)
		}
	}
	ctx := t.Context()
	open := func(name string) rootstate.Store {
		t.Helper()
		s, err := rootstate.Open(filepath.Join(dir, name), true, false)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { s.Close() })
		return s
	}
	fences, census, generations, exclusion := open("fences"), open("census"), open("generations"), open("exclusion")
	write := func(s rootstate.Store, name string, value any) {
		t.Helper()
		raw, err := json.Marshal(value)
		if err == nil {
			err = s.Write(name, raw)
		}
		if err != nil {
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
	start := func(path string) (int, string, func()) {
		t.Helper()
		cmd := exec.CommandContext(ctx, path, "90")
		cmd.Dir = dir
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		joined := false
		join := func() {
			if !joined {
				_ = cmd.Process.Kill()
				_ = cmd.Wait()
				joined = true
			}
		}
		t.Cleanup(join)
		raw, err := generationRead(filepath.Join("/proc", strconv.Itoa(cmd.Process.Pid), "stat"))
		if err != nil {
			t.Fatal(err)
		}
		stamp, err := generationStart(raw)
		if err != nil {
			t.Fatal(err)
		}
		return cmd.Process.Pid, stamp, join
	}
	boot, err := (generationKernel{proc: "/proc"}).boot()
	if err != nil {
		t.Fatal(err)
	}
	rec := provision.Record{Schema: 1, Host: filepath.Base(dir) + ".example", Account: "bab", App: "shop", Kind: "service", Addr: "127.0.0.1:8080", Channel: "stable", CreatedAt: time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)}
	store := release.NewDirStore(filepath.Join(dir, "deployment"))
	plan14PutRecord(t, store, rec)
	inc, err := hostclaim.Incarnation(rec.Account, rec.App, rec.Host, rec.CreatedAt)
	if err != nil {
		t.Fatal(err)
	}
	in := hostguard.RootInstallation{Artifacts: hostguard.InstallationArtifacts{Schema: 1}, Host: rec.Host, Account: rec.Account, App: rec.App, Record: provision.RecordKey(rec.Account, rec.App, rec.Host), Incarnation: inc, Stamp: 1, Box: "runner", Enrollment: "en", Migration: 1, InventoryRevision: 1}
	// Enrollment, installation, journal closure and group identities are fixtures.
	// Kernel references, private stores, reconciliation and sweep are production.
	write(fences, in.Host+".json", map[string]any{"Schema": 1, "Installation": in, "State": map[string]any{"v": 1, "host": in.Host, "incarnation": inc, "active_stamp": in.Stamp}})
	write(census, "census.json", rootparticipation.Census{Schema: 1, Box: in.Box, Enrollment: in.Enrollment, Migration: 1, Revision: 1, LaunchRevision: 1, Complete: true})
	journalPath := filepath.Join(dir, "journals.db")
	journal, err := hostbox.OpenLaunchJournal(journalPath)
	if err != nil {
		t.Fatal(err)
	}
	defer journal.Close()
	service, err := hostbox.NewJournalService(journal)
	if err != nil {
		t.Fatal(err)
	}
	payload := hostbox.StopInventory{Complete: true, Host: in.Host, Incarnation: inc, InstallationStamp: 1, Box: in.Box, Enrollment: in.Enrollment, DirectoryRevision: "1", Entries: []hostbox.StopInventoryEntry{{Kind: "route", ArtifactID: "route", ManagedRoot: "registry", RelativePath: in.Host, RowIdentity: "row", Ownership: "owner", Materialization: "materialized"}}}
	if err := service.Inventory.WriteStopInventory(ctx, payload); err != nil {
		t.Fatal(err)
	}
	uid, gid := generationRunnerRegistryUser(t)
	if err := os.Chown(dataDir(), uid, gid); err != nil {
		t.Fatal(err)
	}
	reg, err := openRegistryChild(filepath.Join(dataDir(), "registry.db"), uid, gid)
	if err != nil {
		t.Fatal(err)
	}
	defer reg.Close()
	row := registry.Route{Host: in.Host, Account: in.Account, App: in.App, Version: "v2", ClaimOwnership: registry.ClaimOwnership{ClaimIncarnation: inc, ClaimStamp: 1, ClaimOwner: "owner", ClaimRowID: "row"}}
	if err := reg.Upsert(row); err != nil {
		t.Fatal(err)
	}
	if err := reg.Close(); err != nil {
		t.Fatal(err)
	}
	rows := fakeLister{routes: []registry.Route{row}}
	body, err := os.ReadFile("/bin/sleep")
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(body)
	for _, version := range []string{"v1", "v2", "v3"} {
		if err := release.StageArtifact(dir, in.Account, version, in.App, body); err != nil {
			t.Fatal(err)
		}
		when := time.Now().Add(-48 * time.Hour)
		if err := os.Chtimes(release.VersionPath(dir, in.Account, version, in.App), when, when); err != nil {
			t.Fatal(err)
		}
	}
	controllerPID, controllerStart, joinController := start("/bin/sleep")
	ledger := &release.RootGenerations{Store: generations}
	reserve := func(version string) (release.GenerationReservation, hostbox.LaunchReservation) {
		t.Helper()
		target := hostguard.FenceTarget{Host: in.Host, Incarnation: inc, Stamp: 1, Session: 1, Box: in.Box, Enrollment: in.Enrollment, BootID: boot, ControllerID: version}
		path := release.VersionPath(dir, in.Account, version, in.App)
		parent := hostbox.LaunchGroup{RelativePath: "fixture-prelaunch", Device: 1, Inode: 1}
		if err := journal.Prelaunch(ctx, hostbox.LaunchInventory{Target: target, ControllerPID: controllerPID, ProcessStart: controllerStart, Groups: []hostbox.LaunchGroup{parent}, NoState: true}); err != nil {
			t.Fatal(err)
		}
		b := release.GenerationBinding{Binding: release.HistoryBinding{Host: in.Host, Account: in.Account, App: in.App}, Target: generationOwner(target), Installation: rootHistoryInstallation(in), Record: in.Record, RecordETag: "fixture", Attempt: "main", Inputs: "fixture", Invocation: version, ControllerPID: controllerPID, ControllerStart: controllerStart, Version: version, Digest: hex.EncodeToString(sum[:]), Path: path, Tree: filepath.Dir(path), Executable: identity(path), TreeIdentity: identity(filepath.Dir(path))}
		var r release.GenerationReservation
		if err := rootstate.WithRelease(ctx, exclusion, func() error { var err error; r, err = ledger.Reserve(b); return err }); err != nil {
			t.Fatal(err)
		}
		unit := hostbox.LaunchReservation{ID: b.Attempt, Role: "main", Target: target, Inputs: b.Inputs, InvocationID: b.Invocation, Executable: hostbox.LaunchFile{Device: b.Executable.Device, Inode: b.Executable.Inode}, Group: hostbox.LaunchGroup{RelativePath: instancectl.ClaimUnitControlGroup(in.Host)}}
		return r, unit
	}
	v1, unit := reserve("v1")
	v3, _ := reserve("v3")
	if err := journal.IntendUnit(ctx, unit); err != nil {
		t.Fatal(err)
	}
	_, _, joinTenant := start(v1.Binding.Path)
	// Leave Started absent to exercise a process launched before that commit.
	verifier := generationRetirement{guard: hostguard.Guard{DataDir: dataDir(), LockDir: filepath.Join(dir, "host-locks"), Root: hostguard.NewRootAuthority(fences)}, journal: journal, kernel: productionGenerationAbsence}
	source := generationPinSource{open: func() (rootstate.Store, error) {
		return rootstate.Open(filepath.Join(dir, "generations"), false, false)
	}, retire: func(ctx context.Context, g *release.RootGenerations) error {
		records, err := g.Reservations(ctx)
		if err != nil {
			return err
		}
		return verifier.retireAll(ctx, g, records)
	}}
	source.reconcile = (generationReconciler{read: func(ctx context.Context) (generationInventory, error) {
		snapshot, err := generationInventoryAt(ctx, filepath.Join(dir, "census"), filepath.Join(dir, "fences"), journalPath)
		if err == nil {
			snapshot, err = generationRequiredInventory(ctx, store, snapshot, nil)
		}
		if err == nil {
			snapshot, err = productionGenerationRegistryInventory(ctx, snapshot)
		}
		return snapshot, err
	}, kernel: productionGenerationKernelCensus}).reconcile
	readV1 := func() release.GenerationReservation {
		t.Helper()
		r, err := ledger.Read(v1.Binding)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	refuse := func(label string) {
		t.Helper()
		err := rootstate.WithRelease(ctx, exclusion, func() error {
			pins, err := source.StagedPins(ctx, dir)
			if err == nil || pins != nil {
				t.Fatalf("%s certified: %v %v", label, pins, err)
			}
			sweepStagedVersions(rows, dir, filepath.Join(dir, "legacy", "generations.json"), 6*time.Hour, time.Now(), source)
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		if readV1().Retirement != "" || !staged(t, dir, "v1") || !staged(t, dir, "v3") {
			t.Fatalf("%s lost an outstanding pin", label)
		}
		raw, err := os.ReadFile(v1.Binding.Path)
		if err != nil || sha256.Sum256(raw) != sum || identity(v1.Binding.Path) != v1.Binding.Executable {
			t.Fatalf("%s changed V1's bytes or inode: %v", label, err)
		}
	}
	refuse("live launch")
	if err := journal.SettleUnit(ctx, unit.Target, unit.ID); err != nil {
		t.Fatal(err)
	}
	if err := journal.CloseWriters(ctx, unit.Target); err != nil {
		t.Fatal(err)
	}
	refuse("closed journal with live controller")
	joinController()
	refuse("joined controller with live executable")
	joinTenant()
	file, err := os.Open(v1.Binding.Path)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	refuse("joined processes with open descriptor")
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	if err := rootstate.WithRelease(ctx, exclusion, func() error {
		pins, err := source.StagedPins(ctx, dir)
		if err != nil {
			return err
		}
		for path, want := range map[string]bool{v1.Binding.Path: false, v3.Binding.Path: true} {
			if got, err := pins.Refers(path); err != nil || got != want {
				t.Fatalf("exact retirement pin %s: %v %v", path, got, err)
			}
		}
		sweepStagedVersions(rows, dir, filepath.Join(dir, "legacy", "generations.json"), 72*time.Hour, time.Now(), source)
		if !staged(t, dir, "v1") {
			t.Fatal("retirement bypassed grace")
		}
		sweepStagedVersions(rows, dir, filepath.Join(dir, "legacy", "generations.json"), 6*time.Hour, time.Now(), source)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if staged(t, dir, "v1") || !staged(t, dir, "v2") || !staged(t, dir, "v3") {
		t.Fatal("sweep did not remove only retired V1")
	}
	if got, err := ledger.Read(v3.Binding); err != nil || got != v3 {
		t.Fatalf("pending V3 changed: %+v %v", got, err)
	}
	if err := journal.CloseWriters(ctx, hostguard.FenceTarget{Host: v3.Binding.Target.Host, Incarnation: v3.Binding.Target.Incarnation, Stamp: v3.Binding.Target.Stamp, Session: v3.Binding.Target.Session, Box: v3.Binding.Target.Box, Enrollment: v3.Binding.Target.Enrollment, BootID: v3.Binding.Target.BootID, ControllerID: v3.Binding.Target.ControllerID}); err != nil {
		t.Fatal(err)
	}
	if err := rootstate.WithRelease(ctx, exclusion, func() error {
		pins, err := source.StagedPins(ctx, dir)
		if err != nil {
			return err
		}
		if pinned, err := pins.Refers(v3.Binding.Path); err != nil || pinned {
			t.Fatalf("cancelled prelaunch pin: %v %v", pinned, err)
		}
		return nil
	}); err != nil {
		t.Fatal("prelaunch cancellation with production kernel", err)
	}
	if _, err := ledger.Reserve(v3.Binding); err == nil {
		t.Fatal("cancelled prelaunch replayed")
	}
	if readV1().Retirement == "" {
		t.Fatal("missing retirement tombstone")
	}
	if _, err := ledger.Reserve(v1.Binding); err == nil {
		t.Fatal("retired reservation replayed")
	}
	if err := journal.IntendUnit(ctx, unit); err == nil {
		t.Fatal("closed launch replayed")
	}
}
