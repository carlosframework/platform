//go:build linux

package host

// The plan-copies file (plain-backup spec §4.3), written through boxself,
// which reads and writes only on Linux. These share the package-level plans
// cache, so they stay serial.

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/hafresh"
	"github.com/carlosframework/platform/internal/plaincopy"
	"github.com/carlosframework/platform/internal/plans"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// planFileWorld is plansWorld on a carlos-run agent with a clock the test
// sets. allows is what the drill would be told for an account at the
// clock's time.
func planFileWorld(t *testing.T) (s *plansCountingStore, reg *registry.Registry, at func(time.Duration), allows func(string) plaincopy.Reason) {
	t.Helper()
	asAgentEuid(t, 1000)
	s, reg = plansWorld(t)
	t0 := time.Date(2026, 12, 12, 3, 0, 0, 0, time.UTC)
	now, was := t0, plansNow
	plansNow = func() time.Time { return now }
	t.Cleanup(func() { plansNow = was })
	return s, reg, func(d time.Duration) { now = t0.Add(d) },
		func(sqid string) plaincopy.Reason {
			return plaincopy.PlanAllows(true, os.Getenv("CARLOS_DATA_DIR"), sqid, now)
		}
}

func putHistoryDays(t *testing.T, s release.Store, sqid string, days int) {
	t.Helper()
	ctx := context.Background()
	_, etag, err := plans.GetLimits(ctx, s, sqid)
	if err != nil {
		t.Fatal(err)
	}
	r := &plans.Record{Account: sqid, CatalogID: "v1@0123456789ab", Plan: "pro", Revision: 1, Limits: plans.Limits{HistoryDays: days}}
	if _, err := plans.PutLimits(ctx, s, r, etag); err != nil {
		t.Fatal(err)
	}
}

func readPlanFile(t *testing.T) plaincopy.PlanFile {
	t.Helper()
	body, err := os.ReadFile(plaincopy.PlanPath(os.Getenv("CARLOS_DATA_DIR")))
	if err != nil {
		t.Fatal(err)
	}
	var f plaincopy.PlanFile
	if err := json.Unmarshal(body, &f); err != nil {
		t.Fatal(err)
	}
	return f
}

func wantNoPlanFile(t *testing.T) {
	t.Helper()
	if _, err := os.Lstat(plaincopy.PlanPath(os.Getenv("CARLOS_DATA_DIR"))); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a plan-copies file is there: %v", err)
	}
}

// One account's failed read never stamps it fresh, though the pass wrote
// the file: after an hour that account gives no copy and the rest do.
func TestPlanFilePartialPass(t *testing.T) {
	s, reg, at, allows := planFileWorld(t)
	ctx := context.Background()
	putMarker(t, s, true)
	putHistoryDays(t, s, "bab", 30)
	putHistoryDays(t, s, "bdk", 30)
	plansPass(ctx, s, reg, plansNoEnv)
	if a, b := allows("bab"), allows("bdk"); a != plaincopy.OK || b != plaincopy.OK {
		t.Fatalf("at t0: %q, %q, want both ok", a, b)
	}
	t0 := readPlanFile(t).StateAt

	putHistoryDays(t, s, "bab", 0)
	at(30 * time.Minute)
	s.fail[plans.LimitsKey("bab")] = true
	plansPass(ctx, s, reg, plansNoEnv)
	f := readPlanFile(t)
	if want := t0.Add(30 * time.Minute); !f.StateAt.Equal(want) || !f.Accounts["bdk"].ReadAt.Equal(want) {
		t.Fatalf("at t0+30m: %+v, want the marker and bdk stamped %s", f, want)
	}
	if !f.Accounts["bab"].ReadAt.Equal(t0) {
		t.Fatalf("a failed read stamped bab %s, want t0", f.Accounts["bab"].ReadAt)
	}

	at(61 * time.Minute)
	if a, b := allows("bab"), allows("bdk"); a != plaincopy.Plan || b != plaincopy.OK {
		t.Fatalf("at t0+61m: %q, %q, want plan and ok", a, b)
	}

	// The read works again: the downgrade is what it says.
	s.reset()
	plansPass(ctx, s, reg, plansNoEnv)
	if a := allows("bab"); a != plaincopy.Plan {
		t.Fatalf("a downgraded account: %q, want plan", a)
	}
}

// An account whose limits record is gone has no history days, read now.
func TestPlanFileNoRecord(t *testing.T) {
	s, reg, _, allows := planFileWorld(t)
	putMarker(t, s, true)
	putHistoryDays(t, s, "bab", 30)
	plansPass(context.Background(), s, reg, plansNoEnv)
	if a, b := allows("bab"), allows("bdk"); a != plaincopy.OK || b != plaincopy.Plan {
		t.Fatalf("with and without a record: %q, %q, want ok and plan", a, b)
	}
}

func TestPlanFileMarkerFailureKeepsStateAt(t *testing.T) {
	s, reg, at, allows := planFileWorld(t)
	ctx := context.Background()
	putMarker(t, s, true)
	putHistoryDays(t, s, "bab", 7)
	plansPass(ctx, s, reg, plansNoEnv)
	before := readPlanFile(t)

	at(30 * time.Minute)
	s.fail[plans.MarkerKey()] = true
	plansPass(ctx, s, reg, plansNoEnv)
	if after := readPlanFile(t); !reflect.DeepEqual(after, before) {
		t.Fatalf("a failed marker read changed the file to %+v, want %+v", after, before)
	}
	if got := allows("bab"); got != plaincopy.OK {
		t.Fatalf("within the hour: %q, want ok", got)
	}
	at(61 * time.Minute)
	if got := allows("bab"); got != plaincopy.Plan {
		t.Fatalf("past the hour: %q, want plan", got)
	}
}

// Nothing read yet is not off: no file, no copy.
func TestPlanFileColdStartNoOff(t *testing.T) {
	s, reg, _, allows := planFileWorld(t)
	s.fail[plans.MarkerKey()] = true
	plansPass(context.Background(), s, reg, plansNoEnv)
	wantNoPlanFile(t)
	if got := allows("bab"); got != plaincopy.Plan {
		t.Fatalf("%q, want plan", got)
	}
	// With no marker the read succeeds and says off.
	s.reset()
	plansPass(context.Background(), s, reg, plansNoEnv)
	if f := readPlanFile(t); f.State != plaincopy.PlanOff || len(f.Accounts) != 0 {
		t.Fatalf("no marker wrote %+v, want off", f)
	}
	if got := allows("bab"); got != plaincopy.OK {
		t.Fatalf("plans off: %q, want ok", got)
	}
}

// Plans turned on replace an off at once, even when the pass can go no
// further than the marker.
func TestPlanFileTurnedOnReplacesOff(t *testing.T) {
	s, reg, _, allows := planFileWorld(t)
	plansPass(context.Background(), s, reg, plansNoEnv)
	if got := allows("bab"); got != plaincopy.OK {
		t.Fatalf("plans off: %q, want ok", got)
	}
	putMarker(t, s, true)
	s.fail[plans.LimitsKey("bab")] = true
	plansPass(context.Background(), s, reg, plansNoEnv)
	if got := allows("bab"); got != plaincopy.Plan {
		t.Fatalf("plans on, never read: %q, want plan", got)
	}
	plansPass(context.Background(), s, reg, plansOffEnv)
	s.reset()
	putMarker(t, s, false)
	plansPass(context.Background(), s, reg, plansNoEnv)
	putMarker(t, s, true)
	if err := reg.Close(); err != nil {
		t.Fatal(err)
	}
	plansPass(context.Background(), s, reg, plansNoEnv)
	if got := allows("bab"); got != plaincopy.Plan {
		t.Fatalf("plans on, the routes unreadable: %q, want plan", got)
	}
}

func TestPlanFileRemovedWhenLimitsOff(t *testing.T) {
	s, reg, at, allows := planFileWorld(t)
	putMarker(t, s, true)
	putHistoryDays(t, s, "bab", 30)
	plansPass(context.Background(), s, reg, plansNoEnv)
	if got := allows("bab"); got != plaincopy.OK {
		t.Fatalf("setup: %q, want ok", got)
	}
	plansPass(context.Background(), s, reg, plansOffEnv)
	wantNoPlanFile(t)
	if got := allows("bab"); got != plaincopy.Plan {
		t.Fatalf("switched off: %q, want plan", got)
	}

	// Switched on again, a failed read has no earlier success to stand on.
	at(time.Minute)
	s.fail[plans.LimitsKey("bab")] = true
	plansPass(context.Background(), s, reg, plansNoEnv)
	if got := allows("bab"); got != plaincopy.Plan {
		t.Fatalf("switched on again, unread: %q, want plan", got)
	}
}

func TestPlanFileRemovedAtStartupWhenLimitsOff(t *testing.T) {
	for _, tc := range []struct {
		name   string
		euid   int
		limits string
		kept   bool
	}{
		{"switched off", 1000, "off", false},
		{"switched on", 1000, "", true},
		// A root-run agent touches nothing under <data>/monitor (ls284).
		{"switched off, run as root", 0, "off", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			asAgentEuid(t, tc.euid)
			data := t.TempDir()
			if err := plaincopy.WritePlanFile(data, plaincopy.PlanFile{State: plaincopy.PlanOff, StateAt: time.Now()}); err != nil {
				t.Fatal(err)
			}
			present := func() bool {
				_, err := os.Lstat(plaincopy.PlanPath(data))
				return err == nil
			}
			started, there := false, false
			agentEntry(groupEnv(map[string]string{"CARLOS_DATA_DIR": data, "CARLOS_PLAN_LIMITS": tc.limits}),
				resolveGroupBoxReference, nil, func(string, ...any) {},
				func() hafresh.Self { return hafresh.Self{Ref: "jolly-otter"} },
				func() { started, there = true, present() })
			if !started || there != tc.kept {
				t.Fatalf("started %v with the file there %v, want it there %v", started, there, tc.kept)
			}
		})
	}
}

// A root-run agent's pass writes no plan-copies file (ls284).
func TestPlanFileRootAgentWritesNone(t *testing.T) {
	s, reg, _, _ := planFileWorld(t)
	asAgentEuid(t, 0)
	plansPass(context.Background(), s, reg, plansNoEnv)
	wantNoPlanFile(t)
}

// A replacement that cannot be written leaves no earlier grant behind it
// (astra code R1 P1.2): a downgrade the pass has read must not wait out the
// old file's hour.
func TestPlanFileFailedReplacement(t *testing.T) {
	s, reg, at, allows := planFileWorld(t)
	ctx := context.Background()
	putMarker(t, s, true)
	putHistoryDays(t, s, "bab", 30)
	plansPass(ctx, s, reg, plansNoEnv)
	if got := allows("bab"); got != plaincopy.OK {
		t.Fatalf("setup: %q, want ok", got)
	}

	wasWrite, wasRemove := writePlanFile, removePlanFile
	t.Cleanup(func() { writePlanFile, removePlanFile = wasWrite, wasRemove })
	writePlanFile = func(string, plaincopy.PlanFile) error { return errors.New("no space left on device") }
	putHistoryDays(t, s, "bab", 0)
	at(5 * time.Minute)
	plansPass(ctx, s, reg, plansNoEnv)
	wantNoPlanFile(t)
	if got := allows("bab"); got != plaincopy.Plan {
		t.Fatalf("after the failed write: %q, want plan", got)
	}

	// When the old file cannot be removed either, the journal says both.
	removePlanFile = func(string) error { return errors.New("read-only file system") }
	logged := captureLogBuffer(t)
	plansPass(ctx, s, reg, plansNoEnv)
	for _, want := range []string{"no space left on device", "read-only file system"} {
		if !strings.Contains(logged.String(), want) {
			t.Errorf("the journal does not say %q:\n%s", want, logged.String())
		}
	}
}
