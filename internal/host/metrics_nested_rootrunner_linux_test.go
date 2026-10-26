//go:build linux && rootrunner

package host

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/cgroup"
	"github.com/carlosframework/platform/internal/instancectl"
)

// TestRootRunnerNestedUnitsAreSampled runs a unit where instance-control
// puts a nested host's run unit (systemd-run into its per-host slice, so
// systemd makes carlos.slice/carlos-instances.slice/<host slice>/<unit>)
// and reads it with the production reader from the production root. The
// reading has CPU and memory; it is not a leftover when started after the
// snapshot, and is one when the snapshot already held it.
func TestRootRunnerNestedUnitsAreSampled(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Fatal("needs root")
	}
	const host = "rr.nested.example.com"
	unit := instancectl.UnitName(instancectl.RoleRun, host)
	slice := instancectl.SliceName(host)
	before := snapshotNestedUnits(cgroupInstancesSliceDir)
	if before.unswept {
		t.Fatalf("snapshot before the unit = %+v", before)
	}
	out, err := exec.Command("systemd-run", "--unit="+unit, "--slice="+slice, "--property=MemoryAccounting=yes",
		"--property=CPUAccounting=yes", "/bin/sh", "-c", "i=0; while [ $i -lt 2000000 ]; do i=$((i+1)); done; sleep 120").CombinedOutput()
	if err != nil {
		t.Fatalf("systemd-run: %v %s", err, out)
	}
	t.Cleanup(func() { exec.Command("systemctl", "stop", unit).Run() }) //nolint:errcheck
	dir := filepath.Join(cgroupInstancesSliceDir, slice, unit)
	deadline := time.Now().Add(10 * time.Second)
	for {
		if _, err := os.Stat(filepath.Join(dir, "cpu.stat")); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the unit's cgroup %s did not appear", dir)
		}
		time.Sleep(100 * time.Millisecond)
	}
	time.Sleep(time.Second)

	got := nestedUnitReadings(cgroupInstancesSliceDir, []string{host, "flat.example.com"}, before)
	r, ok := got[cgroup.ExecName(host)]
	if !ok || len(got) != 1 {
		t.Fatalf("readings = %+v, want one for %s", got, host)
	}
	if r.cpuUsec == nil || *r.cpuUsec <= 0 || r.memBytes == nil || *r.memBytes <= 0 {
		t.Fatalf("reading = cpu %v mem %v, want both", r.cpuUsec, r.memBytes)
	}
	if r.leftover {
		t.Fatal("a unit started after the snapshot is a leftover")
	}
	after := snapshotNestedUnits(cgroupInstancesSliceDir)
	if !nestedUnitReadings(cgroupInstancesSliceDir, []string{host}, after)[cgroup.ExecName(host)].leftover {
		t.Fatal("a unit the snapshot held is not a leftover")
	}

	// The unit stops and starts again under the same name: a new cgroup id,
	// so no longer the snapshot's.
	if out, err := exec.Command("systemctl", "stop", unit).CombinedOutput(); err != nil {
		t.Fatalf("stop: %v %s", err, out)
	}
	if out, err := exec.Command("systemd-run", "--unit="+unit, "--slice="+slice, "/bin/sleep", "120").CombinedOutput(); err != nil {
		t.Fatalf("systemd-run again: %v %s", err, out)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	for ctx.Err() == nil {
		if r, ok := nestedUnitReadings(cgroupInstancesSliceDir, []string{host}, after)[cgroup.ExecName(host)]; ok && !r.leftover {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatal("a restarted unit kept the earlier cgroup's id")
}
