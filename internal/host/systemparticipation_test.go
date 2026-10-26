package host

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func hostexec(t *testing.T, f *applyFixture) string {
	t.Helper()
	dir := filepath.Join(f.a.dataDir, hostexecDir)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	return dir
}

func assertNotUpdated(t *testing.T, f *applyFixture, why string) {
	t.Helper()
	r := f.result()
	if r == nil || r.Outcome != systemOutcomeDeferred || !strings.Contains(r.Reason, why) {
		t.Fatalf("result = %+v, want deferred naming %q", r, why)
	}
	if r.terminal() {
		t.Fatal("the agent would never retry this promote")
	}
	if bin, _ := os.ReadFile(systemBinaryPath(f.a.optDir)); !strings.Contains(string(bin), "carlos v1") {
		t.Fatal("the binary changed under a refusal")
	}
	if j, _ := readSystemJournal(f.a.optDir); j != nil {
		t.Fatalf("a refusal opened a journal: %+v", j)
	}
	if _, err := os.Stat(updateBegunPath(f.a.optDir)); !os.IsNotExist(err) {
		t.Fatalf("the update-begun marker outlived the refusal: %v", err)
	}
	if f.called("systemctl stop") || f.called("systemctl restart") {
		t.Fatal("a refused update touched a unit")
	}
}

func TestApplyWithoutRegionHAWritesNoMarkerAndIgnoresControllerRecords(t *testing.T) {
	f, _ := applyHappy(t)
	os.WriteFile(filepath.Join(hostexec(t, f), "shop.bab.test.json"), []byte(`{}`), 0o600)
	if err := f.a.Run(context.Background(), false); err != nil {
		t.Fatal(err)
	}
	if r := f.result(); r == nil || r.Outcome != systemOutcomeApplied {
		t.Fatalf("result = %+v: the flag is off, so nothing changes", r)
	}
	if _, err := os.Stat(systemGuardDir(f.a.optDir)); !os.IsNotExist(err) {
		t.Fatalf("the guard directory was created with the flag off: %v", err)
	}
}

// A crash between the marker and the journal leaves a marker with no
// update behind it; the next run, --recover included, clears it.
func TestAStaleUpdateBegunMarkerIsClearedByTheNextRun(t *testing.T) {
	f := newApplyFixture(t, "stable", "v1")
	os.MkdirAll(systemGuardDir(f.a.optDir), 0o755)
	os.WriteFile(updateBegunPath(f.a.optDir), []byte(`{"target":"v2"}`), 0o644)
	if err := f.a.Run(context.Background(), true); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(updateBegunPath(f.a.optDir)); !os.IsNotExist(err) {
		t.Fatalf("stale marker kept: %v", err)
	}
}

// A rollback that could not finish keeps its journal for the next run, and
// the marker with it: the update is not over.
func TestTheMarkerStaysWhileAJournalIsOpen(t *testing.T) {
	f := newApplyFixture(t, "stable", "v1")
	os.MkdirAll(systemGuardDir(f.a.optDir), 0o755)
	os.WriteFile(updateBegunPath(f.a.optDir), []byte(`{"target":"v2"}`), 0o644)
	// A journal recovery cannot act on: no carlos.prev to restore.
	if err := writeJSONDurable(f.a.file("journal.json"), systemJournal{Phase: systemPhaseInstalled, Target: "v2"}, 0o644); err != nil {
		t.Fatal(err)
	}
	_ = f.a.Run(context.Background(), true)
	if j, _ := readSystemJournal(f.a.optDir); j == nil {
		t.Fatal("recovery closed the journal; this test needs one it cannot finish")
	}
	if _, err := os.Stat(updateBegunPath(f.a.optDir)); err != nil {
		t.Fatalf("marker cleared while the journal is still open: %v", err)
	}
}

// Astra plan R1-3: participation defers, it does not refuse. Once the
// operation ends and its record is cleared, the same promote applies. The
// agent's side, re-requesting a deferred apply, is
// TestSystemLegReusesAVerifiedCacheOnARetry. The record is root's own
// participation ledger's (region HA P1a: no longer a .hostexec file read
// under CARLOS_REGION_HA).
func TestApplyDeferredForParticipationAppliesOnceItEnds(t *testing.T) {
	f, req := applyHappy(t)
	if err := f.a.participation.State.Write("shop.example.json", []byte(`{"Schema":1,"Status":"pending"}`)); err != nil {
		t.Fatal(err)
	}
	if err := f.a.Run(context.Background(), false); err != nil {
		t.Fatal(err)
	}
	assertNotUpdated(t, f, "root participation unavailable")
	if err := f.a.participation.State.Remove("shop.example.json"); err != nil {
		t.Fatal(err)
	}
	if err := f.a.Run(context.Background(), false); err != nil {
		t.Fatal(err)
	}
	if r := f.result(); r == nil || r.Outcome != systemOutcomeApplied || !r.matches("stable", "v2", req.PromotedAt) {
		t.Fatalf("result after the operation ended = %+v, want applied", r)
	}
}

// Region HA P1a Task 4: CARLOS_REGION_HA no longer reaches the update
// guard. With the flag on, as root reads it from the unit's environment, an
// update begins exactly as it does with it off: no deferral and no legacy
// update-begun marker, whether or not root participation is required.
func TestBeginExecutableChangeIgnoresRegionHA(t *testing.T) {
	for _, required := range []bool{false, true} {
		t.Run(map[bool]string{false: "not-required", true: "required"}[required], func(t *testing.T) {
			t.Setenv("CARLOS_REGION_HA", "1")
			f := newApplyFixture(t, "stable", "v1")
			f.a.readEnvironment(os.Getenv)
			if !required {
				if err := f.a.participation.State.Remove("census.json"); err != nil {
					t.Fatal(err)
				}
			}
			hostexec(t, f) // present and empty
			if err := f.a.beginExecutableChange(context.Background(), "v2", f.now); err != nil {
				t.Fatalf("deferred: %v", err)
			}
			if _, err := os.Stat(updateBegunPath(f.a.optDir)); !os.IsNotExist(err) {
				t.Fatalf("legacy marker written: %v", err)
			}
		})
	}
}
