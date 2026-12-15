//go:build linux

package instancectl

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/carlosframework/platform/internal/cgroup"
)

// (a) and (c): on a fleet box the web and a rootfs worker (a Classic
// sidekiq) are started by the agent through this service. Their starts are
// marked before systemd is asked; the edge restarts (the marks go, so
// systemd's own relaunch is skipped); and the new agent's first starts,
// at once, are marked again: nothing reads the old edge's identity, so
// nothing can refuse them.
func TestFleetWorkerComesBackAfterAnEdgeRestart(t *testing.T) {
	f := processSizeBox(t)
	dir := marksDir(t)
	w := &markWitness{dir: dir, next: f.srv.Systemctl}
	f.srv.StartMarks = dir
	f.srv.Systemctl = f.srv.guardStarts(w.run)
	f.warm(t)
	web := RootfsUnitName(RoleRun, f.host)
	worker := WorkerUnitName(f.host, "sidekiq")
	start := func() {
		t.Helper()
		if status, body := f.post(t, "/start", f.startQuery(RoleRun, "web", 0)); status != 200 {
			t.Fatalf("web start: %d %s", status, body)
		}
		if status, body := f.post(t, "/start", f.workerQuery("sidekiq", cgroup.TierChildren.MemoryMax)); status != 200 {
			t.Fatalf("worker start: %d %s", status, body)
		}
	}
	start()
	// The edge restarts: carlos-edge.service's ExecStartPre empties the
	// directory and keeps it.
	edgeStartForgets(t, dir)
	for _, u := range []string{web, worker} {
		if _, err := os.Stat(filepath.Join(dir, u)); !os.IsNotExist(err) {
			t.Fatalf("%s still marked after the edge's start: %v", u, err)
		}
	}
	start()
	w.marked(t, web, true, true, true) // warm, then the two starts
	w.marked(t, worker, true, true)
}
