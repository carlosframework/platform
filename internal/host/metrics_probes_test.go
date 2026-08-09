package host

import (
	"os"
	"path/filepath"
	"testing"
)

// TestListCarlosUnitsFindsFlatAndNestedUnits pins the cgroup layout systemd
// actually produces: the platform's fixed units sit directly under
// system.slice, but an INSTANTIATED unit (carlos-app@<host>.service, and
// internal/host/units/carlos-app@.service sets no Slice=) is placed by
// systemd inside an implicit per-template slice —
// system.slice/system-carlos\x2dapp.slice/carlos-app@<host>.service. Reading
// only the top level would find every platform unit and not one tenant, which
// is exactly the set the per-unit tables and owner metrics exist for. A
// non-CARLOS directory at either level must stay invisible.
func TestListCarlosUnitsFindsFlatAndNestedUnits(t *testing.T) {
	root := t.TempDir()
	mk := func(parts ...string) string {
		t.Helper()
		dir := filepath.Join(append([]string{root}, parts...)...)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		return dir
	}

	flatDir := mk("carlos-edge.service")
	nestedDir := mk(`system-carlos\x2dapp.slice`, "carlos-app@x.example.com.service")
	// Decoys: a non-CARLOS unit at each level, and a nested slice that holds
	// nothing of ours.
	mk("sshd.service")
	mk(`system-carlos\x2dapp.slice`, "sshd.service")
	mk("system-getty.slice", "getty@tty1.service")

	got := listCarlosUnits(root)
	dirs := map[string]string{}
	for _, u := range got {
		if _, dup := dirs[u.name]; dup {
			t.Fatalf("unit %q discovered twice: %+v", u.name, got)
		}
		dirs[u.name] = u.dir
	}

	if len(got) != 2 {
		t.Fatalf("discovered %d units, want 2 (one flat, one nested): %+v", len(got), got)
	}
	if dirs["carlos-edge.service"] != flatDir {
		t.Errorf("carlos-edge.service dir = %q, want %q", dirs["carlos-edge.service"], flatDir)
	}
	if dirs["carlos-app@x.example.com.service"] != nestedDir {
		t.Errorf("carlos-app@x.example.com.service dir = %q, want %q (the per-template slice)", dirs["carlos-app@x.example.com.service"], nestedDir)
	}
}

// TestReadUnitRawReadsFromUnitDir pins that a unit's cgroup files are read
// from the directory listCarlosUnits reported for it — the nested case, since
// a reader that rebuilt the path as <root>/<unit> would find nothing there.
func TestReadUnitRawReadsFromUnitDir(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, `system-carlos\x2dapp.slice`, "carlos-app@x.example.com.service")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	write := func(name, body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("cpu.stat", "usage_usec 12345\nuser_usec 1\n")
	write("memory.current", "4096\n")
	// memory.peak and io.stat deliberately absent: each read fails on its own.

	units := listCarlosUnits(root)
	if len(units) != 1 {
		t.Fatalf("discovered %d units, want 1: %+v", len(units), units)
	}
	raw := readUnitRaw(units[0].dir)
	if raw.cpuUsec == nil || *raw.cpuUsec != 12345 {
		t.Errorf("cpuUsec = %v, want 12345", raw.cpuUsec)
	}
	if raw.memBytes == nil || *raw.memBytes != 4096 {
		t.Errorf("memBytes = %v, want 4096", raw.memBytes)
	}
	if raw.memPeakBytes != nil || raw.readBytes != nil || raw.writeBytes != nil {
		t.Errorf("absent files must stay nil, got peak=%v r=%v w=%v", raw.memPeakBytes, raw.readBytes, raw.writeBytes)
	}
}

// TestListExecCgroupsFindsPerHostDirs pins the delegated subtree's scan:
// carlos-exec@<host> dirs with live members come out with their names
// VERBATIM as sample keys (deliberately not dressed up as .service units —
// an operator who takes a dashboard row to systemctl must not be told a
// unit exists that doesn't). The agent's own supervise leaf and foreign
// names are invisible; so is a MEMBER-LESS dir (empty or missing
// cgroup.procs) — a failed seed's leftover must read as absent, never as a
// live instance at zero. An empty root — the no-delegation state — scans
// nothing.
func TestListExecCgroupsFindsPerHostDirs(t *testing.T) {
	root := t.TempDir()
	mk := func(name, procs string) string {
		t.Helper()
		dir := filepath.Join(root, name)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if procs != "" {
			if err := os.WriteFile(filepath.Join(dir, "cgroup.procs"), []byte(procs), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		return dir
	}
	execDir := mk("carlos-exec@keymail.dev", "1234\n")
	mk("supervise", "1\n")
	mk("carlos-exec@", "99\n")                 // no host — not one of ours
	mk("random-dir", "77\n")                   // foreign name
	mk("carlos-exec@failed.example.com", "\n") // member-less: whitespace-only procs
	mk("carlos-exec@aborted.example.com", "")  // member-less: no procs file at all

	got := listExecCgroups(root)
	if len(got) != 1 {
		t.Fatalf("discovered %d cgroups, want 1: %+v", len(got), got)
	}
	if got[0].name != "carlos-exec@keymail.dev" || got[0].dir != execDir {
		t.Fatalf("got %+v, want name carlos-exec@keymail.dev dir %s", got[0], execDir)
	}

	if out := listExecCgroups(""); out != nil {
		t.Fatalf("empty root must scan nothing, got %+v", out)
	}
}
