package activator

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/instancectl"
)

// queuingControl is root's channel during an edge restart (#292): a start
// whose job systemd has queued blocks until the client gives up, and the
// job outlives that. Only a stop of the unit replaces it.
type queuingControl struct {
	*fakeControl
	mu     sync.Mutex
	queued bool
}

func (q *queuingControl) Start(ctx context.Context, host string, role instancectl.Role, max int64) (instancectl.StartResponse, error) {
	q.rec("start " + host + " " + string(role))
	q.mu.Lock()
	q.queued = true
	q.mu.Unlock()
	<-ctx.Done()
	return instancectl.StartResponse{Unit: instancectl.UnitName(role, host), Sandbox: "systemd", InvocationID: ""}, ctx.Err()
}

func (q *queuingControl) Stop(ctx context.Context, host string, role instancectl.Role) error {
	q.mu.Lock()
	q.queued = false
	q.mu.Unlock()
	return q.fakeControl.Stop(ctx, host, role)
}

func (q *queuingControl) stillQueued() bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.queued
}

// A legacy start that is cancelled while root's start job is queued comes
// back marked, so the wake's cleanup knows the job may still run; the
// proof stops the unit, which clears the job, and only then passes.
func TestACancelledLegacyStartIsMarkedAndItsStopClearsTheQueuedJob(t *testing.T) {
	q := &queuingControl{fakeControl: &fakeControl{}}
	unit := &fakeUnit{}
	unit.set("inactive", "", false, false)
	b, rt := nestedBackend(t, &fakeControl{}, unit)
	b.Control = q

	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		for !q.stillQueued() {
			time.Sleep(5 * time.Millisecond)
		}
		cancel()
	}()
	p, _, err := b.Start(ctx, rt)
	if err == nil || p != nil {
		t.Fatalf("Start = %v, %v; want no process and an error", p, err)
	}
	if !legacyStartMayRun(err) {
		t.Fatalf("a cancelled legacy start is not marked as one whose job may run: %v", err)
	}
	if !q.stillQueued() {
		t.Fatal("the fake lost its queued job on cancellation; it must model a job that survives")
	}

	pctx, pcancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer pcancel()
	if err := b.LegacyRunGone(pctx, rt); err != nil {
		t.Fatalf("LegacyRunGone: %v", err)
	}
	if q.stillQueued() {
		t.Fatal("the proof passed with the start job still queued")
	}
	if !strings.Contains(q.joined(), "stop "+rt.Host+" run") {
		t.Fatalf("the run unit was not stopped through instance-control; calls:\n%s", q.joined())
	}
}

// The proof fails, and so keeps the lease, while the unit is not stopped
// or its cgroup still holds a process.
func TestLegacyRunGoneRefusesWhileTheUnitRuns(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		active    string
		populated bool
	}{
		{"active", "active", true},
		{"deactivating", "deactivating", true},
		{"inactive with processes left", "inactive", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			unit := &fakeUnit{}
			unit.set(tc.active, "inv", true, tc.populated)
			b, rt := nestedBackend(t, &fakeControl{}, unit)
			ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
			defer cancel()
			if err := b.LegacyRunGone(ctx, rt); err == nil {
				t.Fatal("LegacyRunGone proved a unit that still runs")
			}
		})
	}
}

// The legacy proof's gVisor sibling is never named to systemctl on a box
// where systemd does not hold it and it has no cgroup or drop-in: a
// `systemctl show` would load its commandless template and log "Refusing".
// Listed, or with a drop-in, it keeps the full proof.
func TestLegacyRunGoneSkipsAnUnloadedGVisorSibling(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		listed    bool
		dropIn    bool
		listErr   bool
		wantNamed bool
	}{
		{name: "unlisted"},
		{name: "listed", listed: true, wantNamed: true},
		{name: "drop-in", dropIn: true, wantNamed: true},
		{name: "listing error", listErr: true, wantNamed: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			unit := &fakeUnit{}
			unit.set("inactive", "", false, false)
			b, rt := nestedBackend(t, &fakeControl{}, unit)
			sibling := instancectl.GVisorUnitName(rt.Host)
			b.GVisorDropInDir = t.TempDir()
			if tc.dropIn {
				if err := os.Mkdir(filepath.Join(b.GVisorDropInDir, sibling+".d"), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			var globs []string
			b.UnitsListed = func(_ context.Context, glob string) (string, error) {
				globs = append(globs, glob)
				if tc.listErr {
					return "", errors.New("bus")
				}
				if tc.listed {
					return sibling + " loaded inactive dead x\n", nil
				}
				return "", nil
			}
			var mu sync.Mutex
			var asked []string
			b.UnitState = func(ctx context.Context, u string) (string, string, error) {
				mu.Lock()
				asked = append(asked, u)
				mu.Unlock()
				return unit.state(ctx, u)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			if err := b.LegacyRunGone(ctx, rt); err != nil {
				t.Fatal(err)
			}
			named := slices.Contains(asked, sibling)
			if named != tc.wantNamed {
				t.Fatalf("gVisor sibling asked = %v, want %v (asked %v)", named, tc.wantNamed, asked)
			}
			if !slices.Contains(asked, instancectl.UnitName(instancectl.RoleRun, rt.Host)) {
				t.Fatalf("native run not proven: %v", asked)
			}
			for _, g := range globs {
				if g != instancectl.UnitPrefixGVisor+"*.service" {
					t.Fatalf("listing asked %q, not the family glob", g)
				}
			}
		})
	}
}
