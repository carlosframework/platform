package instancectl

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/carlosframework/platform/internal/cgroup"
	"github.com/carlosframework/platform/internal/release"
)

// Task 9 fix round 1: a rootfs generation's or worker's files (its drop-in
// directory and exe layout, what sweepGenLeftovers finds it by) go only once
// root has proven the unit gone, through the real client and handler. A
// stop, with kill or without, whose cgroup stays populated, under the host
// slice or in the group systemd reports, keeps them and answers
// ErrGenUnproven; once the cgroup is empty the same stop removes them.
func TestRootfsGenAndWorkerStopKeepFilesUntilProvenGone(t *testing.T) {
	f := rootfsFixture(t)
	c := f.client(t)
	ctx := context.Background()
	if _, err := c.StartRootfs(ctx, f.host, 5, cgroup.TierChildren.MemoryMax, f.img(release.ProcessWeb)); err != nil {
		t.Fatal(err)
	}
	if _, err := c.StartRootfsWorker(ctx, f.host, "jobs", cgroup.TierChildren.MemoryMax, f.img("jobs")); err != nil {
		t.Fatal(err)
	}
	gen, worker := RootfsGenUnitName(f.host, 5), WorkerUnitName(f.host, "jobs")
	files := map[string][]string{
		gen:    {filepath.Join(f.srv.DropInDir, gen+".d"), filepath.Join(f.srv.ExeRoot, GenKey(f.host, 5))},
		worker: {filepath.Join(f.srv.DropInDir, worker+".d"), filepath.Join(f.srv.ExeRoot, WorkerKey(f.host, "jobs"))},
	}
	kept := func(unit string, want bool) {
		t.Helper()
		for _, p := range files[unit] {
			if _, err := os.Stat(p); (err == nil) != want {
				t.Errorf("%s: %s present = %v, want %v", unit, p, err == nil, want)
			}
		}
	}
	kept(gen, true)
	kept(worker, true)
	events := func(rel, body string) {
		t.Helper()
		p := filepath.Join(f.srv.CgroupRoot, rel, "cgroup.events")
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	underSlice := func(unit string) string { return filepath.Join(parentSlices, SliceName(f.host), unit) }

	// Populated under the host slice: the kill and the plain stop are both
	// unproven, and nothing is removed.
	events(underSlice(gen), "populated 1\n")
	if err := c.StopRootfs(ctx, f.host, RoleRun, 5, "", true); !errors.Is(err, ErrGenUnproven) {
		t.Fatalf("killed generation with a populated cgroup: %v, want ErrGenUnproven", err)
	}
	f.ctl.mustHaveCall(t, "kill --signal=SIGKILL "+gen)
	if err := c.StopRootfs(ctx, f.host, RoleRun, 5, "", false); !errors.Is(err, ErrGenUnproven) {
		t.Fatalf("stopped generation with a populated cgroup: %v, want ErrGenUnproven", err)
	}
	kept(gen, true)
	events(underSlice(worker), "populated 1\n")
	if err := c.StopRootfs(ctx, f.host, RoleWorker, 0, "jobs", false); !errors.Is(err, ErrGenUnproven) {
		t.Fatalf("stopped worker with a populated cgroup: %v, want ErrGenUnproven", err)
	}
	kept(worker, true)

	// The host-slice path empty, but systemd reports the generation in a
	// group elsewhere that is still populated: still unproven.
	events(underSlice(gen), "populated 0\n")
	stray := "/system.slice/" + gen
	f.ctl.set("show -p ControlGroup --value "+gen, stray+"\n")
	events(stray, "populated 1\n")
	if err := c.StopRootfs(ctx, f.host, RoleRun, 5, "", true); !errors.Is(err, ErrGenUnproven) {
		t.Fatalf("generation populated in its reported group: %v, want ErrGenUnproven", err)
	}
	kept(gen, true)

	// Proven: the same stops remove the files.
	events(stray, "populated 0\n")
	if err := c.StopRootfs(ctx, f.host, RoleRun, 5, "", true); err != nil {
		t.Fatalf("killed generation, proven gone: %v", err)
	}
	kept(gen, false)
	events(underSlice(worker), "populated 0\n")
	if err := c.StopRootfs(ctx, f.host, RoleWorker, 0, "jobs", false); err != nil {
		t.Fatalf("stopped worker, proven gone: %v", err)
	}
	kept(worker, false)
}
