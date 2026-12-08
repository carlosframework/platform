package instancectl

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// workerSliceEvents writes host's worker slice with the given
// cgroup.events body under root, and returns the slice's directory.
func workerSliceEvents(t *testing.T, root, host, worker, body string) string {
	t.Helper()
	dir := filepath.Join(root, parentSlices, WorkerSliceName(host, worker))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "cgroup.events"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

// The claim unit's idle proof is of the whole copy: its run unit's group
// and every worker slice physically present. Claims refuse workers, so a
// populated worker slice under a claim host is a stray, and a stray is
// not "empty" (spec §6.5; anti-goal 2).
func TestClaimUnitCgroupEmptySeesAWorkerSlice(t *testing.T) {
	ctx := context.Background()
	for _, worker := range []string{"sidekiq", "mail-jobs"} {
		t.Run(worker, func(t *testing.T) {
			u, ctl, in, _ := claimUnitFixture(t)
			if err := u.cgroupEmpty(in.Host); err != nil {
				t.Fatalf("no worker slice: %v", err)
			}
			// Only a worker slice runs: the run unit's own group is empty.
			dir := workerSliceEvents(t, u.CgroupRoot, in.Host, worker, "populated 1\nfrozen 0\n")
			if err := u.cgroupEmpty(in.Host); !errors.Is(err, ErrClaimUnitBusy) {
				t.Fatalf("a populated worker slice: cgroupEmpty = %v, want ErrClaimUnitBusy", err)
			}
			if err := u.Gone(ctx, in.Host, ""); !errors.Is(err, ErrClaimUnitBusy) {
				t.Fatalf("a populated worker slice: Gone = %v, want ErrClaimUnitBusy", err)
			}
			if _, err := u.Start(ctx, in); !errors.Is(err, ErrClaimUnitBusy) {
				t.Fatalf("a populated worker slice: Start = %v, want ErrClaimUnitBusy", err)
			}
			if strings.Contains(ctl.joined(), "start ") {
				t.Fatalf("the start went ahead beside a populated worker slice:\n%s", ctl.joined())
			}
			// Another copy's worker slice is not this copy's.
			workerSliceEvents(t, u.CgroupRoot, "other.example", worker, "populated 1\n")
			populateDir(t, dir, "populated 0\nfrozen 0\n")
			if err := u.cgroupEmpty(in.Host); err != nil {
				t.Fatalf("an idle worker slice: %v", err)
			}
			// Unreadable is an error, and never empty.
			if err := os.Remove(filepath.Join(dir, "cgroup.events")); err != nil {
				t.Fatal(err)
			}
			if err := os.Mkdir(filepath.Join(dir, "cgroup.events"), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := u.cgroupEmpty(in.Host); err == nil || errors.Is(err, ErrClaimUnitBusy) {
				t.Fatalf("an unreadable worker slice: cgroupEmpty = %v, want a read error", err)
			}
		})
	}
}

func populateDir(t *testing.T, dir, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, "cgroup.events"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// An absent parent slice is nothing running: empty. A parent that cannot
// be listed is an error, never empty.
func TestClaimUnitCgroupEmptyParentAbsentOrUnreadable(t *testing.T) {
	u, _, in, _ := claimUnitFixture(t)
	u.CgroupRoot = t.TempDir()
	if err := u.cgroupEmpty(in.Host); err != nil {
		t.Fatalf("an absent parent: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(u.CgroupRoot, filepath.Dir(parentSlices)), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(u.CgroupRoot, parentSlices), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := u.cgroupEmpty(in.Host); err == nil {
		t.Fatal("an unreadable parent read as empty")
	}
}

// Stop's own wait runs before the launch state is cleared, so it grants
// that: it waits for every worker slice too, and a populated one refuses.
func TestClaimUnitStopSeesAWorkerSlice(t *testing.T) {
	ctx := context.Background()
	for _, worker := range []string{"sidekiq", "mail-jobs"} {
		t.Run(worker, func(t *testing.T) {
			u, ctl, in, _ := claimUnitFixture(t)
			u.UnitRoot, u.DataRoot = t.TempDir(), t.TempDir()
			u.WaitBudget = 50 * time.Millisecond
			dir := workerSliceEvents(t, u.CgroupRoot, in.Host, worker, "populated 1\nfrozen 0\n")
			// The run unit stops and its own group is empty; only the
			// worker slice still runs.
			err := u.Stop(ctx, in.Host)
			if err == nil {
				t.Fatal("Stop returned while a worker slice was populated")
			}
			if !errors.Is(err, ErrClaimUnitBusy) {
				t.Fatalf("Stop = %v, want ErrClaimUnitBusy", err)
			}
			if strings.Contains(ctl.joined(), "daemon-reload") {
				t.Fatalf("the launch state was cleared beside a populated worker slice:\n%s", ctl.joined())
			}
			// Unreadable: an error at once, and nothing cleared.
			if err := os.Remove(filepath.Join(dir, "cgroup.events")); err != nil {
				t.Fatal(err)
			}
			if err := os.Mkdir(filepath.Join(dir, "cgroup.events"), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := u.Stop(ctx, in.Host); err == nil || errors.Is(err, ErrClaimUnitBusy) {
				t.Fatalf("an unreadable worker slice: Stop = %v, want a read error", err)
			}
			if strings.Contains(ctl.joined(), "daemon-reload") {
				t.Fatalf("the launch state was cleared beside an unreadable worker slice:\n%s", ctl.joined())
			}
			// The worker ends once Stop is under way: Stop returns and
			// clears. under closes at the stop's first read of the unit.
			if err := os.Remove(filepath.Join(dir, "cgroup.events")); err != nil {
				t.Fatal(err)
			}
			populateDir(t, dir, "populated 1\n")
			u.WaitBudget = 10 * time.Second
			under := make(chan struct{})
			var once sync.Once
			u.Systemctl = func(ctx context.Context, args ...string) (string, error) {
				if args[0] == "show" {
					once.Do(func() { close(under) })
				}
				return ctl.run(ctx, args...)
			}
			done := make(chan error, 1)
			go func() { done <- u.Stop(ctx, in.Host) }()
			<-under
			populateDir(t, dir, "populated 0\n")
			if err := <-done; err != nil {
				t.Fatalf("Stop once the worker slice emptied: %v", err)
			}
			if !strings.Contains(ctl.joined(), "daemon-reload") {
				t.Fatalf("Stop did not clear the launch state once everything was empty:\n%s", ctl.joined())
			}
		})
	}
}
