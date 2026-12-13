//go:build linux

package host

import (
	"crypto/rand"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/boxself"
	"github.com/carlosframework/platform/internal/dbverify"
	"github.com/carlosframework/platform/internal/hostbox"
	"github.com/carlosframework/platform/internal/plaincopy"
	"github.com/carlosframework/platform/internal/safefile"
)

// TestBoxSelfFilesInClaimCensus: the drill records the agent writes on
// every box, and the drill's local copy of its own record, are classified
// box files, so a claim census over the data dir does not refuse them.
func TestBoxSelfFilesInClaimCensus(t *testing.T) {
	data, opt, units := t.TempDir(), t.TempDir(), t.TempDir()
	if err := boxself.Write(data, boxself.Self{Ref: "g-0123456789abcdef0123", Group: true, At: time.Now()}); err != nil {
		t.Fatal(err)
	}
	if err := boxself.WriteAssignment(data, boxself.Assignment{At: time.Now(), Hosts: map[string]string{"shop.example.com": "g-0123456789abcdef0123"}}); err != nil {
		t.Fatal(err)
	}
	if err := boxself.WriteFile(dbverify.LocalPath(data), []byte(`{"v":2}`), dbverify.LocalMax); err != nil {
		t.Fatal(err)
	}
	roots := map[string]string{"data": data, "opt": opt, "units": units}
	shared := map[string][]string{"data": claimDataCensus(data)}
	if err := hostbox.CheckMigrationRoots(t.Context(), roots, shared, nil); err != nil {
		t.Fatalf("census over the drill records: %v", err)
	}
	// Without their entries the census refuses them, as it refuses any
	// unclassified file.
	shared["data"] = slices.DeleteFunc(slices.Clone(shared["data"]), func(e string) bool {
		return e == hostbox.CensusFile(filepath.ToSlash(filepath.Join("monitor", "self.json")))
	})
	if err := hostbox.CheckMigrationRoots(t.Context(), roots, shared, nil); !errors.Is(err, hostbox.ErrTypedInventory) {
		t.Fatalf("census without self.json's entry: %v", err)
	}
}

// TestClaimCensusPlanFile: the agent's plan decisions for daily copies are
// a classified box file, by their own entry.
func TestClaimCensusPlanFile(t *testing.T) {
	data, opt, units := t.TempDir(), t.TempDir(), t.TempDir()
	if err := plaincopy.WritePlanFile(data, plaincopy.PlanFile{State: plaincopy.PlanOff, StateAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	roots := map[string]string{"data": data, "opt": opt, "units": units}
	shared := map[string][]string{"data": claimDataCensus(data)}
	if err := hostbox.CheckMigrationRoots(t.Context(), roots, shared, nil); err != nil {
		t.Fatalf("census over the plan file: %v", err)
	}
	shared["data"] = slices.DeleteFunc(slices.Clone(shared["data"]), func(e string) bool {
		return e == hostbox.CensusFile("monitor/plan-copies.json")
	})
	if err := hostbox.CheckMigrationRoots(t.Context(), roots, shared, nil); !errors.Is(err, hostbox.ErrTypedInventory) {
		t.Fatalf("census without the plan file's entry: %v", err)
	}
}

// TestCrashedMonitorWriteNeverWedgesClaimCensus: a write that crashed
// between staging and rename leaves safefile's staging directory in
// <data>/monitor. The claim census accepts it meanwhile (and nothing that
// merely looks like one), and the next write, once it is stale, removes it.
func TestCrashedMonitorWriteNeverWedgesClaimCensus(t *testing.T) {
	data, opt, units := t.TempDir(), t.TempDir(), t.TempDir()
	roots := map[string]string{"data": data, "opt": opt, "units": units}
	census := func() error {
		return hostbox.CheckMigrationRoots(t.Context(), roots, map[string][]string{"data": claimDataCensus(data)}, nil)
	}
	if err := boxself.Write(data, boxself.Self{Ref: "jolly-otter", At: time.Now()}); err != nil {
		t.Fatal(err)
	}
	stage := func(dir string) string {
		var nonce [16]byte
		if _, err := rand.Read(nonce[:]); err != nil {
			t.Fatal(err)
		}
		p := filepath.Join(dir, fmt.Sprintf("%s%x", safefile.StagePrefix, nonce))
		if err := os.Mkdir(p, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(p, "data"), []byte(`{"v":1`), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	monitor := filepath.Join(data, "monitor")
	crashed := stage(monitor)
	if err := census(); err != nil {
		t.Fatalf("the census refused a crashed write's stage: %v", err)
	}

	// Only the writer's exact shape is accepted.
	for name, plant := range map[string]func() (undo func()){
		"a stage with a second file": func() func() {
			p := stage(monitor)
			if err := os.WriteFile(filepath.Join(p, "more"), nil, 0o600); err != nil {
				t.Fatal(err)
			}
			return func() { os.RemoveAll(p) }
		},
		"a stage-named symlink": func() func() {
			p := filepath.Join(monitor, safefile.StagePrefix+"00000000000000000000000000000000")
			if err := os.Symlink(t.TempDir(), p); err != nil {
				t.Fatal(err)
			}
			return func() { os.Remove(p) }
		},
		"a near-miss name": func() func() {
			p := filepath.Join(monitor, safefile.StagePrefix+"abc")
			if err := os.Mkdir(p, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(p, "data"), nil, 0o600); err != nil {
				t.Fatal(err)
			}
			return func() { os.RemoveAll(p) }
		},
		"a stage outside monitor": func() func() {
			p := stage(data)
			return func() { os.RemoveAll(p) }
		},
	} {
		undo := plant()
		if err := census(); !errors.Is(err, hostbox.ErrTypedInventory) {
			t.Errorf("%s: census = %v, want ErrTypedInventory", name, err)
		}
		undo()
	}

	// Once stale, the next write removes it, and the census still passes.
	old := time.Now().Add(-time.Hour)
	for _, p := range []string{filepath.Join(crashed, "data"), crashed} {
		if err := os.Chtimes(p, old, old); err != nil {
			t.Fatal(err)
		}
	}
	if err := boxself.Write(data, boxself.Self{Ref: "jolly-otter", At: time.Now()}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(crashed); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the next write left the crashed write's stage: %v", err)
	}
	if err := census(); err != nil {
		t.Fatalf("census after the cleanup: %v", err)
	}
}
