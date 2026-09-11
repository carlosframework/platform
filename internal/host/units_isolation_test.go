package host

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func readUnit(t *testing.T, name string) string {
	t.Helper()
	b, err := unitsFS.ReadFile("units/" + name)
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return string(b)
}

// The outer memory wall moves from the edge unit to carlos.slice
// (isolated-exec design §4.3): it bounds the agent plus every awake
// instance as before, but instances are now sibling units, not children.
func TestCarlosSliceCarriesTheOuterWall(t *testing.T) {
	s := readUnit(t, "carlos.slice")
	for _, want := range []string{"[Slice]", "MemoryHigh=70%", "MemoryMax=80%"} {
		if !strings.Contains(s, want) {
			t.Errorf("carlos.slice lacks %q", want)
		}
	}
	e := readUnit(t, "carlos-edge.service")
	if !strings.Contains(e, "Slice=carlos.slice") {
		t.Error("carlos-edge.service is not in carlos.slice")
	}
	for _, never := range []string{"MemoryHigh=", "MemoryMax="} {
		if strings.Contains(e, never) {
			t.Errorf("carlos-edge.service still carries %q; the wall is the slice's now", never)
		}
	}
	// What must NOT change on the edge unit.
	for _, keep := range []string{"OOMPolicy=continue", "Delegate=cpu memory io pids", "User=carlos",
		"AmbientCapabilities=CAP_NET_BIND_SERVICE", "ReadWritePaths=/data /run/carlos", "RestrictNamespaces=yes"} {
		if !strings.Contains(e, keep) {
			t.Errorf("carlos-edge.service lost %q", keep)
		}
	}
	i := readUnit(t, "carlos-instances.slice")
	if !strings.Contains(i, "[Slice]") {
		t.Error("carlos-instances.slice has no [Slice] section")
	}
	for _, never := range []string{"MemoryHigh=", "MemoryMax="} {
		if strings.Contains(i, never) {
			t.Errorf("carlos-instances.slice carries %q; the walls are carlos.slice and the per-host slices", never)
		}
	}
}

// The three mounts: a bind of a raw directory onto its protected view,
// nosymfollow, with DefaultDependencies=no and explicit ordering, because
// the default ordering (before local-fs.target) and tmpfiles (after it)
// would form a cycle systemd breaks by dropping the mount (codex R2-2).
func TestInstanceMountsAreShapedForNosymfollow(t *testing.T) {
	cases := map[string][2]string{
		"data-instances.mount":       {"/data/.instances", "/data/instances"},
		"run-carlos-instances.mount": {"/run/carlos/.instances", "/run/carlos/instances"},
		"run-carlos-logs.mount":      {"/run/carlos/.logs", "/run/carlos/logs"},
	}
	for name, ww := range cases {
		m := readUnit(t, name)
		for _, want := range []string{
			"What=" + ww[0], "Where=" + ww[1], "Type=none",
			"Options=bind,nosymfollow,nosuid,nodev,noexec",
			"DefaultDependencies=no",
			"After=", "systemd-tmpfiles-setup.service",
			"Before=", "carlos-edge.service",
			"Conflicts=umount.target", "Before=umount.target",
			"WantedBy=multi-user.target",
		} {
			if !strings.Contains(m, want) {
				t.Errorf("%s lacks %q", name, want)
			}
		}
		if ww[0] == ww[1] {
			t.Errorf("%s binds a directory onto itself; the migration rename would fail with EXDEV (codex R4-2)", name)
		}
	}
	d := readUnit(t, "data-instances.mount")
	for _, want := range []string{"RequiresMountsFor=/data", "local-fs.target", "carlos-litestream.service"} {
		if !strings.Contains(d, want) {
			t.Errorf("data-instances.mount lacks %q", want)
		}
	}
	e := readUnit(t, "carlos-edge.service")
	for _, want := range []string{"Requires=data-instances.mount run-carlos-instances.mount run-carlos-logs.mount",
		"After=network-online.target data-instances.mount run-carlos-instances.mount run-carlos-logs.mount"} {
		if !strings.Contains(e, want) {
			t.Errorf("carlos-edge.service lacks %q: an edge that starts without the mounts must not start", want)
		}
	}
	l := readUnit(t, "carlos-litestream.service")
	if !strings.Contains(l, "After=network-online.target data-instances.mount") {
		t.Error("carlos-litestream.service is not ordered after data-instances.mount")
	}
}

// Every unit file, whatever its suffix, is embedded: a .slice or .mount
// left out of the glob would be silently absent from every box.
func TestEmbeddedUnitsIncludeSlicesAndMounts(t *testing.T) {
	names, err := unitNames()
	if err != nil {
		t.Fatal(err)
	}
	have := map[string]bool{}
	for _, n := range names {
		have[n] = true
	}
	for _, want := range []string{"carlos.slice", "carlos-instances.slice", "data-instances.mount", "run-carlos-instances.mount", "run-carlos-logs.mount"} {
		if !have[want] {
			t.Errorf("%s is not embedded (bootstrap.go's go:embed glob)", want)
		}
	}
}

// tmpfiles creates the raw directories and the mountpoints every boot
// (/run is tmpfs), with the modes the design gives them (§3.1, §3.2):
// the socket trees keep the carlos-sockets group and setgid (issue #103),
// the log tree and data trees are the agent's alone, and the control
// directory is root's so no carlos process can create anything in it.
func TestTmpfilesCreatesTheInstanceTrees(t *testing.T) {
	for _, want := range []string{
		"d /data/.instances 0700 carlos carlos -",
		"d /data/instances 0755 carlos carlos -",
		"d /data/layout 0700 carlos carlos -",
		"d /run/carlos/.instances 2750 carlos carlos-sockets -",
		"d /run/carlos/instances 2750 carlos carlos-sockets -",
		"d /run/carlos/.logs 0700 carlos carlos -",
		"d /run/carlos/logs 0700 carlos carlos -",
		"d /run/carlos-control 0750 root carlos -",
		"f /etc/carlos/probe-secret 0640 root carlos - probe",
	} {
		if !strings.Contains(tmpfilesConf, want+"\n") {
			t.Errorf("tmpfilesConf lacks %q", want)
		}
	}
	// The existing lines stay: the flat socket dir and the apps subtree.
	for _, keep := range []string{"d /run/carlos 2750 carlos carlos-sockets -", "d /run/carlos/apps 0750 carlos carlos -"} {
		if !strings.Contains(tmpfilesConf, keep+"\n") {
			t.Errorf("tmpfilesConf lost %q", keep)
		}
	}
}

// bootstrap -root <dir> creates the same directories in the staging tree
// (a live run's chown -R covers them), so a fresh box has them before the
// mounts try to bind them.
func TestBootstrapCreatesTheInstanceDirectories(t *testing.T) {
	root := t.TempDir()
	if err := bootstrap(root, nil); err != nil {
		t.Fatalf("bootstrap: %v", err)
	}
	for _, d := range []string{"data/.instances", "data/instances", "data/layout", "run/carlos/.instances", "run/carlos/instances", "run/carlos/.logs", "run/carlos/logs", "run/carlos-control"} {
		if fi, err := os.Stat(filepath.Join(root, d)); err != nil || !fi.IsDir() {
			t.Errorf("%s: %v", d, err)
		}
	}
}

// The mounts are enabled AND started by the plan: `systemctl enable` on a
// mount unit writes a symlink for the next boot and nothing else, the same
// trap timers and path units fell into (codex R1-14). A socket unit the
// same. The relay is still the only service the plan starts.
func TestSystemctlPlanStartsMountsAndSockets(t *testing.T) {
	plan := systemctlPlan([]string{"carlos-edge.service", "data-instances.mount", "run-carlos-instances.mount", "run-carlos-logs.mount", "carlos-adopt.timer", "carlos-instance-control.socket"})
	var started []string
	for _, args := range plan {
		if args[0] == "start" {
			started = append(started, args[1:]...)
		}
	}
	got := strings.Join(started, " ")
	for _, want := range []string{"data-instances.mount", "run-carlos-instances.mount", "run-carlos-logs.mount", "carlos-adopt.timer", "carlos-instance-control.socket"} {
		if !strings.Contains(got, want) {
			t.Errorf("plan does not start %s: %v", want, plan)
		}
	}
	if strings.Contains(got, "carlos-edge.service") {
		t.Errorf("plan starts the edge: %v", plan)
	}
}

func TestEnabledUnitsIncludeTheMounts(t *testing.T) {
	have := map[string]bool{}
	for _, u := range enabledUnits {
		have[u] = true
	}
	for _, want := range []string{"data-instances.mount", "run-carlos-instances.mount", "run-carlos-logs.mount"} {
		if !have[want] {
			t.Errorf("enabledUnits lacks %s", want)
		}
	}
}
