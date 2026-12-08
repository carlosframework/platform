package instancectl

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/provision"
)

// A worker slice is "carlos-instances-" + Escape(iid + ":" + worker) +
// ".slice" (spec §6.3): a sibling of the copy's slice, with no raw "-"
// after the prefix, so systemd never reads it as a child of anything but
// carlos-instances.slice.
func TestWorkerSliceName(t *testing.T) {
	const host = "shop-a.example.com"
	for worker, want := range map[string]string{
		"sidekiq":   `carlos-instances-shop\x2da.example.com:sidekiq.slice`,
		"mail-jobs": `carlos-instances-shop\x2da.example.com:mail\x2djobs.slice`,
	} {
		got := WorkerSliceName(host, worker)
		if got != want {
			t.Errorf("WorkerSliceName(%q, %q) = %q, want %q", host, worker, got, want)
		}
		if body := strings.TrimPrefix(got, "carlos-instances-"); strings.Contains(body, "-") {
			t.Errorf("%q has a raw '-' after the prefix: systemd would nest it", got)
		}
		iid, name, ok := ParseWorkerSliceName(got)
		if !ok || iid != host || name != worker {
			t.Errorf("ParseWorkerSliceName(%q) = %q, %q, %v; want %q, %q, true", got, iid, name, ok, host, worker)
		}
		if c := CopySliceOf(got); c != SliceName(host) {
			t.Errorf("CopySliceOf(%q) = %q, want %q", got, c, SliceName(host))
		}
		if unit := WorkerUnitName(host, worker); len(got) >= len(unit) {
			t.Errorf("the slice %q is not shorter than the unit %q", got, unit)
		}
	}
	if _, _, ok := ParseWorkerSliceName(SliceName(host)); ok {
		t.Errorf("ParseWorkerSliceName accepted the copy's slice %q", SliceName(host))
	}
	if c := CopySliceOf(SliceName(host)); c != SliceName(host) {
		t.Errorf("CopySliceOf changed the copy's slice: %q", c)
	}

	// A hashed instance ID ("_" + 22 bytes + "-" + hex) round-trips too.
	long := strings.Repeat("a", provision.MaxInstanceID) + ".example.com"
	iid := provision.InstanceID(long)
	got := WorkerSliceName(long, "mail-jobs")
	if got != WorkerSliceNameOf(iid, "mail-jobs") {
		t.Fatalf("WorkerSliceName and WorkerSliceNameOf disagree: %q", got)
	}
	if pi, pn, ok := ParseWorkerSliceName(got); !ok || pi != iid || pn != "mail-jobs" {
		t.Errorf("ParseWorkerSliceName(%q) = %q, %q, %v", got, pi, pn, ok)
	}
	if c := CopySliceOf(got); c != SliceName(long) {
		t.Errorf("CopySliceOf(%q) = %q, want %q", got, c, SliceName(long))
	}

	// Only the canonical spelling is a worker slice.
	for _, s := range []string{
		`carlos-instances-shop-a.example.com:sidekiq.slice`,        // raw '-': a different name
		`carlos-instances-shop\x2da.example.com:mail-jobs.slice`,   // worker name not escaped
		`carlos-instances-shop\x2da.example.com:sidekiq`,           // no suffix
		`carlos-instances-shop\x2da.example.com:9.slice`,           // a generation's suffix
		`carlos-instances-shop\x2da.example.com:Sidekiq\x21.slice`, // not a worker name
		`carlos-instances-shop\x2da.example.com\x3asidekiq.slice`,  // ':' escaped
		`carlos-instance-shop\x2da.example.com:sidekiq.slice`,      // wrong prefix
	} {
		if _, _, ok := ParseWorkerSliceName(s); ok {
			t.Errorf("ParseWorkerSliceName accepted %q", s)
		}
		if c := CopySliceOf(s); c != s {
			t.Errorf("CopySliceOf(%q) = %q, want it unchanged", s, c)
		}
	}
}

// workerUnitGroups builds the worker slice from the DECODED instance ID:
// joining ParseWorkerUnitName's escaped ID would double-escape it.
func TestWorkerUnitGroupsIsCanonical(t *testing.T) {
	const host = "shop-a.example.com"
	unit := WorkerUnitName(host, "mail-jobs")
	got := workerUnitGroups(unit)
	want := `/carlos.slice/carlos-instances.slice/carlos-instances-shop\x2da.example.com:mail\x2djobs.slice/` + unit
	if len(got) != 1 || got[0] != want {
		t.Fatalf("workerUnitGroups(%q) = %q, want [%q]", unit, got, want)
	}
	for _, other := range []string{
		RootfsGenUnitName(host, 3),
		RootfsUnitName(RoleRun, host),
		"carlos-instance-rootfs-worker@shop-a.example.com:mail-jobs.service", // not canonical
		"",
	} {
		if g := workerUnitGroups(other); g != nil {
			t.Errorf("workerUnitGroups(%q) = %q, want nil", other, g)
		}
	}
}

// cgroupTree is a temp cgroup root holding the parent slice and the
// given child slices, each with a cgroup.events reading populated.
func cgroupTree(t *testing.T, slices map[string]bool) string {
	t.Helper()
	root := t.TempDir()
	parent := filepath.Join(root, parentSlices)
	if err := os.MkdirAll(parent, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, populated := range slices {
		dir := filepath.Join(parent, name)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		v := "populated 0\nfrozen 0\n"
		if populated {
			v = "populated 1\nfrozen 0\n"
		}
		if err := os.WriteFile(filepath.Join(dir, "cgroup.events"), []byte(v), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func TestHostSlices(t *testing.T) {
	const host, other = "shop-a.example.com", "shop-b.example.com"
	root := cgroupTree(t, map[string]bool{
		SliceName(host):                                     false,
		WorkerSliceName(host, "sidekiq"):                    false,
		WorkerSliceName(host, "mail-jobs"):                  false,
		SliceName(other):                                    true,
		WorkerSliceName(other, "sidekiq"):                   true,
		`carlos-instances-shop-a.example.com:sidekiq.slice`: true, // not canonical
	})
	// A file named like a slice is not a slice.
	if err := os.WriteFile(filepath.Join(root, parentSlices, WorkerSliceName(host, "stray")), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	got, err := HostSlices(root, host)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{SliceName(host), WorkerSliceName(host, "mail-jobs"), WorkerSliceName(host, "sidekiq")}
	if !slices.Equal(got, want) {
		t.Fatalf("HostSlices = %q, want %q", got, want)
	}
	empty, err := HostSlicesEmpty(root, host)
	if err != nil || !empty {
		t.Fatalf("HostSlicesEmpty = %v, %v; want true, nil", empty, err)
	}
	// The other host's populated slices are its own.
	if empty, err := HostSlicesEmpty(root, other); err != nil || empty {
		t.Fatalf("HostSlicesEmpty(other) = %v, %v; want false, nil", empty, err)
	}
}

// No parent slice yet: nothing has ever run, so the copy's slice alone,
// and it is empty.
func TestHostSlicesAbsentParent(t *testing.T) {
	const host = "shop-a.example.com"
	root := t.TempDir()
	got, err := HostSlices(root, host)
	if err != nil || !slices.Equal(got, []string{SliceName(host)}) {
		t.Fatalf("HostSlices = %q, %v; want [%q], nil", got, err, SliceName(host))
	}
	if empty, err := HostSlicesEmpty(root, host); err != nil || !empty {
		t.Fatalf("HostSlicesEmpty = %v, %v; want true, nil", empty, err)
	}
}

// Any listing error other than absence is an error, never "no slices".
func TestHostSlicesUnreadableParent(t *testing.T) {
	const host = "shop-a.example.com"
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, filepath.Dir(parentSlices)), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, parentSlices), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if got, err := HostSlices(root, host); err == nil {
		t.Fatalf("HostSlices = %q, nil; want an error", got)
	}
	if empty, err := HostSlicesEmpty(root, host); err == nil || empty {
		t.Fatalf("HostSlicesEmpty = %v, %v; want false and an error", empty, err)
	}
}

// An empty copy slice is not an empty host while a worker slice runs.
func TestHostSlicesEmptyWorkerOnly(t *testing.T) {
	const host = "shop-a.example.com"
	root := cgroupTree(t, map[string]bool{
		SliceName(host):                  false,
		WorkerSliceName(host, "sidekiq"): true,
	})
	if empty, err := HostSlicesEmpty(root, host); err != nil || empty {
		t.Fatalf("HostSlicesEmpty = %v, %v; want false, nil", empty, err)
	}
}

// A slice whose cgroup.events cannot be read is an error, not empty.
func TestHostSlicesEmptyUnreadableEvents(t *testing.T) {
	const host = "shop-a.example.com"
	root := cgroupTree(t, map[string]bool{SliceName(host): false})
	worker := filepath.Join(root, parentSlices, WorkerSliceName(host, "sidekiq"))
	if err := os.MkdirAll(filepath.Join(worker, "cgroup.events"), 0o755); err != nil {
		t.Fatal(err) // a directory where the file should be: unreadable
	}
	if empty, err := HostSlicesEmpty(root, host); err == nil || empty {
		t.Fatalf("HostSlicesEmpty = %v, %v; want false and an error", empty, err)
	}
}
