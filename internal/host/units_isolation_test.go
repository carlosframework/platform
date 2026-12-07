package host

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/execsandbox"
	"github.com/carlosframework/platform/internal/instancectl"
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
	// What must NOT change on the edge unit. The bounding set and
	// NoNewPrivileges= are here because dropping RestrictSUIDSGID= (below)
	// rests on them: with no CAP_CHOWN, CAP_FSETID or CAP_SETUID a set-id
	// file the agent makes is owned by carlos, and under no_new_privs its
	// own children ignore the bit.
	for _, keep := range []string{"OOMPolicy=continue", "Delegate=cpu memory io pids", "User=carlos",
		"AmbientCapabilities=CAP_NET_BIND_SERVICE", "CapabilityBoundingSet=CAP_NET_BIND_SERVICE", "NoNewPrivileges=yes",
		"ReadWritePaths=/data /run/carlos", "RestrictNamespaces=yes"} {
		if !strings.Contains(e, keep) {
			t.Errorf("carlos-edge.service lost %q", keep)
		}
	}
	// RestrictSUIDSGID= makes openat2 answer ENOSYS, and the agent runs in
	// this unit: its nested opens and every rename of the layout pass are
	// openat2 calls (#126, the plan 4 blocker). The probe cannot see this
	// unit's text, so the test pins it.
	for _, line := range strings.Split(e, "\n") {
		if strings.HasPrefix(line, "RestrictSUIDSGID=") {
			t.Errorf("carlos-edge.service carries %q, which blocks openat2 for the agent", line)
		}
	}
	// The same argument needs every other unit that runs as carlos, or
	// could execute something under /data, to ignore set-id bits too:
	// /data itself carries no nosuid, so NoNewPrivileges= on each of them
	// is what makes a set-id file the agent could make worthless to them.
	for _, name := range []string{"carlos-app@.service", "carlos-relay.service", "carlos-litestream.service",
		"carlos-hibernate-verify.service", "carlos-restore-verify.service"} {
		if !strings.Contains(readUnit(t, name), "NoNewPrivileges=yes") {
			t.Errorf("%s lacks NoNewPrivileges=yes; the edge unit's dropped RestrictSUIDSGID= rests on it", name)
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
		"d /data/instances 0700 carlos carlos -",
		"d /data/layout 0700 carlos carlos -",
		"d /run/carlos/.instances 2750 carlos carlos-sockets -",
		"d /run/carlos/instances 2750 carlos carlos-sockets -",
		"d /run/carlos/.logs 0700 carlos carlos -",
		"d /run/carlos/logs 0700 carlos carlos -",
		"d /run/carlos-control 0750 root carlos -",
		"d /run/carlos/hostguard 2770 carlos carlos -",
		"d /data/hostguard 2770 carlos carlos -",
		"f /etc/carlos/probe-secret 0640 root carlos - probe",
		"f /dev/shm/carlos-probe 0644 root root - probe",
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

// The three tenant templates and the probe carry one namespace: byte-
// identical hardening blocks, so a property proven by the probe is the
// property a tenant gets (design §4.2, §8.5).
func TestInstanceTemplatesShareOneNamespace(t *testing.T) {
	block := func(name string) string {
		u := readUnit(t, name)
		start := strings.Index(u, "# --- the namespace")
		end := strings.Index(u, "# --- per-service resources")
		if start < 0 || end < 0 || end < start {
			t.Fatalf("%s: namespace block markers missing", name)
		}
		return u[start:end]
	}
	ref := block("carlos-instance@.service")
	for _, name := range []string{"carlos-instance-gen@.service", "carlos-instance-seed@.service", "carlos-instance-sidecar@.service", "carlos-instance-cmd@.service", "carlos-instance-tty@.service", "carlos-instance-probe.service"} {
		if block(name) != ref {
			t.Errorf("%s namespace block differs from carlos-instance@.service", name)
		}
	}
	for _, want := range []string{
		"ProtectSystem=strict", "TemporaryFileSystem=/data:ro", "TemporaryFileSystem=/run/carlos:ro",
		"TemporaryFileSystem=/var/cache:ro", "TemporaryFileSystem=/var/lib:ro", "InaccessiblePaths=/etc/carlos",
		"TemporaryFileSystem=/dev/shm:mode=1777,nosuid,nodev",
		"ProtectControlGroups=yes", "ProtectProc=invisible", "ProcSubset=pid", "PrivatePIDs=yes",
		"RestrictNamespaces=yes", "NoNewPrivileges=yes", "CapabilityBoundingSet=",
		"IPAddressDeny=localhost ", " 169.254.169.254/32 ", " fd00:ec2::254/128 ", "PrivateIPC=yes", "MemoryDenyWriteExecute=yes",
		// PrivateDevices= binds the host's /dev/pts into the private /dev
		// (rootfs Plan 6): hidden, so no tenant reaches a host terminal.
		"TemporaryFileSystem=/dev/pts:ro",
	} {
		if !strings.Contains(ref, want) {
			t.Errorf("namespace block lacks %q", want)
		}
	}
	// RestrictSUIDSGID= makes openat2 answer ENOSYS, and every instancefs
	// open inside the namespace is an openat2 (#126, first roll).
	for _, line := range strings.Split(ref, "\n") {
		if strings.HasPrefix(line, "RestrictSUIDSGID=") {
			t.Errorf("namespace block carries %q, which breaks openat2", line)
		}
	}
	for name, wants := range map[string][]string{
		"carlos-instance@.service": {"ExecStart=/opt/carlos/carlos instance-exec run %I", "ExecStopPost=/opt/carlos/carlos instance-exit run %I",
			"BindPaths=/data/instances/%I /run/carlos/instances/%I", "StandardOutput=file:/run/carlos/logs/%I.run.sock",
			// The instance's own data directory, where a flat child's
			// relative paths now resolve (#256 D); the IE box's emergency
			// drop-in 50-workdir-incident-256.conf carries this exact line,
			// so removing it changes nothing.
			"WorkingDirectory=/data/instances/%I",
			"Slice=carlos-instances-%i.slice", "Restart=no", "KillMode=mixed", "TimeoutStopSec=20", "BindsTo=carlos-edge.service",
			"Requires=data-instances.mount run-carlos-instances.mount run-carlos-logs.mount", "OOMScoreAdjust=500", "OOMPolicy=kill", "TasksMax=256", "Type=simple",
			// The trampoline's init exits 128+n for a death by signal n (#126).
			"SuccessExitStatus=129 130 141 143"},
		"carlos-instance-gen@.service": {"ExecStart=/opt/carlos/carlos instance-exec run %I", "ExecStopPost=/opt/carlos/carlos instance-exit run %I",
			"Restart=no", "KillMode=mixed", "TimeoutStopSec=20", "BindsTo=carlos-edge.service",
			"Requires=data-instances.mount run-carlos-instances.mount run-carlos-logs.mount", "OOMScoreAdjust=500", "OOMPolicy=kill", "TasksMax=256", "Type=simple",
			"SuccessExitStatus=129 130 141 143"},
		"carlos-instance-seed@.service": {"Type=oneshot", "RemainAfterExit=yes", "TimeoutStartSec=120", "ExecStart=/opt/carlos/carlos instance-exec seed %I",
			"ExecStopPost=/opt/carlos/carlos instance-exit seed %I", "StandardOutput=file:/run/carlos/logs/%I.seed.sock",
			"KillMode=mixed", "TimeoutStopSec=20", "WorkingDirectory=/data/instances/%I"},
		"carlos-instance-cmd@.service": {"Type=oneshot", "RemainAfterExit=yes", "TimeoutStartSec=6h5m", "ExecStart=/opt/carlos/carlos instance-exec cmd %I",
			"ExecStopPost=/opt/carlos/carlos instance-exit cmd %I", "StandardOutput=file:/run/carlos/logs/%I.cmd.sock",
			"StandardError=file:/run/carlos/logs/%I.cmd-err.sock", "KillMode=mixed", "TimeoutStopSec=20", "WorkingDirectory=/data/instances/%I"},
		// One interactive session (rootfs Plan 6): the cmd unit's shape,
		// stdin from the agent's socket and no SuccessExitStatus=.
		"carlos-instance-tty@.service": {"Type=oneshot", "RemainAfterExit=yes", "TimeoutStartSec=6h5m",
			"ExecStart=/opt/carlos/carlos instance-exec tty %I", "StandardInput=file:/run/carlos/logs/%I.tty.sock", "Slice=carlos-instances-%i.slice",
			"KillMode=mixed", "TimeoutStopSec=20", "WorkingDirectory=/data/instances/%I", "User=carlos"},
		"carlos-instance-sidecar@.service": {"Type=simple", "ExecStart=/opt/carlos/carlos instance-exec sidecar %I",
			"ExecStopPost=/opt/carlos/carlos instance-exit sidecar %I", "StandardOutput=file:/run/carlos/logs/%I.sidecar.sock",
			"SuccessExitStatus=129 130 141 143", "WorkingDirectory=/data/instances/%I"},
		"carlos-instance-probe.service": {"Type=oneshot", "ExecStart=/opt/carlos/carlos instance-probe",
			"BindPaths=/data/instances/_probe /run/carlos/instances/_probe", "StandardOutput=truncate:/run/carlos-control/probe.out"},
	} {
		u := readUnit(t, name)
		for _, w := range wants {
			if !strings.Contains(u, w) {
				t.Errorf("%s lacks %q", name, w)
			}
		}
		// Exactly one WorkingDirectory= per tenant template, and none in
		// the probe, whose directory is _probe and whose cwd does not
		// matter: a second line would silently win (#256 D).
		if n := strings.Count(u, "\nWorkingDirectory="); (name != "carlos-instance-probe.service" && n != 1) || (name == "carlos-instance-probe.service" && n != 0) {
			t.Errorf("%s has %d WorkingDirectory= lines", name, n)
		}
		if strings.Contains(u, "ExecStopPost=+") {
			t.Errorf("%s uses ExecStopPost=+: the plus prefix keeps the unit's tmpfs (codex R3-2)", name)
		}
		// A seed a signal ended has not seeded (#126).
		if (name == "carlos-instance-seed@.service" || name == "carlos-instance-cmd@.service" || name == "carlos-instance-tty@.service") && strings.Contains(u, "\nSuccessExitStatus=") {
			t.Errorf("%s counts a signal's exit status as success", name)
		}
		if name != "carlos-instance-probe.service" && !strings.Contains(u, "User=carlos") {
			t.Errorf("%s does not run as carlos", name)
		}
	}
}

func TestControlUnitsShape(t *testing.T) {
	s := readUnit(t, "carlos-instance-control.socket")
	for _, want := range []string{"ListenStream=/run/carlos-control/control.sock", "SocketUser=carlos", "SocketGroup=carlos", "SocketMode=0600", "Accept=no", "WantedBy=sockets.target"} {
		if !strings.Contains(s, want) {
			t.Errorf("socket unit lacks %q", want)
		}
	}
	u := readUnit(t, "carlos-instance-control.service")
	for _, want := range []string{"ExecStart=/opt/carlos/carlos instance-control", "Requires=carlos-instance-control.socket",
		"data-instances.mount", "ProtectSystem=strict", "ReadWritePaths=/run/carlos-control /run/systemd/system", "RestrictAddressFamilies=AF_UNIX", "MemoryMax=256M"} {
		if !strings.Contains(u, want) {
			t.Errorf("control service lacks %q", want)
		}
	}
	for _, never := range []string{"User=", "NoNewPrivileges"} {
		if strings.Contains(u, never) {
			t.Errorf("control service must run as root for systemctl; found %q", never)
		}
	}
	have := map[string]bool{}
	for _, e := range enabledUnits {
		have[e] = true
	}
	if !have["carlos-instance-control.socket"] {
		t.Error("enabledUnits lacks the control socket")
	}
	if have["carlos-instance-control.service"] || have["carlos-instance-probe.service"] || have["carlos-instance@.service"] || have["carlos-instance-gen@.service"] ||
		have["carlos-instance-rootfs-probe.service"] || have["carlos-instance-rootfs@.service"] {
		t.Error("a template, the probe or the socket-activated service must not be enabled")
	}
	for _, want := range []string{"d /data/.instances/_probe 0700 carlos carlos -", "d /run/carlos/.instances/_probe 2750 carlos carlos-sockets -"} {
		if !strings.Contains(tmpfilesConf, want+"\n") {
			t.Errorf("tmpfilesConf lacks %q", want)
		}
	}
}

// The same-uid audit (design §9, codex R9-1, R9-2, R10-1): every tree a
// carlos-uid unit writes, every carlos-owned cgroup, and every credential a
// carlos-group process reads must be hidden from the tenant templates.
func TestSameUIDAuditIsCoveredByTheTemplates(t *testing.T) {
	ns := readUnit(t, "carlos-instance@.service")
	hidden := func(path string) bool {
		for _, line := range strings.Split(ns, "\n") {
			for _, key := range []string{"TemporaryFileSystem=", "InaccessiblePaths="} {
				if strings.HasPrefix(line, key) {
					for _, p := range strings.Fields(strings.TrimPrefix(line, key)) {
						// A "-" prefix makes a missing path a no-op, not a
						// different path: the entry still hides it.
						p = strings.TrimPrefix(strings.TrimSuffix(p, ":ro"), "-")
						if path == p || strings.HasPrefix(path, p+"/") {
							return true
						}
					}
				}
			}
		}
		return false
	}
	names, err := unitNames()
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range names {
		u := readUnit(t, name)
		// The audit is of uid carlos's units: User=carlos as a whole line.
		// carlos-mailer.service runs as its own uid, which a tenant does
		// not share, and its state directory is that uid's alone (0700).
		if !slices.Contains(strings.Split(u, "\n"), "User=carlos") {
			continue
		}
		for _, line := range strings.Split(u, "\n") {
			for _, key := range []string{"ReadWritePaths=", "CacheDirectory=", "StateDirectory=", "RuntimeDirectory="} {
				if !strings.HasPrefix(line, key) {
					continue
				}
				for _, p := range strings.Fields(strings.TrimPrefix(line, key)) {
					switch key {
					case "CacheDirectory=":
						p = "/var/cache/" + p
					case "StateDirectory=":
						p = "/var/lib/" + p
					case "RuntimeDirectory=":
						p = "/run/" + p
					}
					if !hidden(p) && !strings.HasPrefix(p, "/run/carlos/instances/") && !strings.HasPrefix(p, "/data/instances/") {
						t.Errorf("%s writes %s, which the tenant template does not hide", name, p)
					}
				}
			}
		}
		if strings.Contains(u, "Delegate=") && !strings.Contains(ns, "ProtectControlGroups=yes") {
			t.Errorf("%s delegates a cgroup subtree and the template leaves cgroupfs writable", name)
		}
	}
	// Credential inputs a carlos-group process reads (the second table).
	for _, cred := range []string{"/etc/carlos/relay-masters", "/etc/carlos-mailer/keys", "/etc/carlos-pusher/apns.conf", "/etc/carlos-pusher/AuthKey_NS36T57NS4.p8"} {
		if !hidden(cred) {
			t.Errorf("credential input %s is not hidden from tenants", cred)
		}
	}
}

// The cmd template is the seed template outside seven named lines (run
// spec §5.4, codex 4; the executable mount's own sources, merge ruling
// M4): every sandbox line is the seed's, so a command has exactly the
// reach a seed has. Comments and blank lines are free; every
// directive is compared, in order.
func TestCmdTemplateEqualsSeedOutsideTheNamedLines(t *testing.T) {
	directives := func(name string) []string {
		var out []string
		for _, line := range strings.Split(readUnit(t, name), "\n") {
			line = strings.TrimSpace(line)
			if line == "" || strings.HasPrefix(line, "#") {
				continue
			}
			out = append(out, line)
		}
		return out
	}
	swap := map[string]string{
		"Description=carlos exec-backed instance %I (seed)":     "Description=carlos exec-backed instance %I (cmd)",
		"TimeoutStartSec=120":                                   "TimeoutStartSec=6h5m",
		"ExecStart=/opt/carlos/carlos instance-exec seed %I":    "ExecStart=/opt/carlos/carlos instance-exec cmd %I",
		"ExecStopPost=/opt/carlos/carlos instance-exit seed %I": "ExecStopPost=/opt/carlos/carlos instance-exit cmd %I",
		"StandardOutput=file:/run/carlos/logs/%I.seed.sock":     "StandardOutput=file:/run/carlos/logs/%I.cmd.sock",
		"StandardError=inherit":                                 "StandardError=file:/run/carlos/logs/%I.cmd-err.sock",
		"BindReadOnlyPaths=/run/carlos-control/exe/%I/app:/opt/carlos/app /run/carlos-control/exe/%I/live:/opt/carlos/live": "BindReadOnlyPaths=/run/carlos-control/exe/%I/cmd-app:/opt/carlos/app /run/carlos-control/exe/%I/cmd-live:/opt/carlos/live",
	}
	seed, cmd := directives("carlos-instance-seed@.service"), directives("carlos-instance-cmd@.service")
	want := make([]string, len(seed))
	used := map[string]bool{}
	for i, l := range seed {
		if c, ok := swap[l]; ok {
			want[i], used[l] = c, true
			continue
		}
		want[i] = l
	}
	for l := range swap {
		if !used[l] {
			t.Errorf("the seed template no longer has %q; the run spec names it as a cmd difference", l)
		}
	}
	for i := 0; i < len(want) || i < len(cmd); i++ {
		var w, g string
		if i < len(want) {
			w = want[i]
		}
		if i < len(cmd) {
			g = cmd[i]
		}
		if w != g {
			t.Fatalf("directive %d: cmd template has %q, want %q (the seed's line with the named swaps)", i, g, w)
		}
	}
	for _, keep := range []string{"Type=oneshot", "RemainAfterExit=yes", "KillMode=mixed", "TimeoutStopSec=20", "WorkingDirectory=/data/instances/%I"} {
		if !hasDirective(readUnit(t, "carlos-instance-cmd@.service"), keep) {
			t.Errorf("cmd template lacks %q", keep)
		}
	}
}

// The binary probe unit advertises that its namespace hides /dev/pts
// (Task 5 fix round 1): a roll replaces the binary before it installs the
// units, so the new probe enforces pts-private only under a unit that
// says it carries the line. The advertisement sits outside the shared
// block (which stays byte-identical with the tenants'), exactly once, and
// only in the binary probe: no tenant template and not the rootfs probe,
// whose check is unconditional.
func TestOnlyTheBinaryProbeAdvertisesPtsPrivate(t *testing.T) {
	want := "Environment=" + instancectl.ProbePtsPrivateEnv + "=1"
	u := readUnit(t, "carlos-instance-probe.service")
	if n := strings.Count("\n"+u, "\n"+want+"\n"); n != 1 {
		t.Errorf("carlos-instance-probe.service carries %q %d times, want 1", want, n)
	}
	start, end := strings.Index(u, "# --- the namespace"), strings.Index(u, "# --- per-service resources")
	if i := strings.Index(u, want); start < 0 || end < 0 || (i > start && i < end) {
		t.Errorf("the advertisement is inside the shared namespace block")
	}
	if !hasDirective(u, "TemporaryFileSystem=/dev/pts:ro") {
		t.Error("the probe advertises /dev/pts:ro and lacks it")
	}
	for _, name := range []string{"carlos-instance@.service", "carlos-instance-gen@.service", "carlos-instance-seed@.service", "carlos-instance-sidecar@.service", "carlos-instance-cmd@.service", "carlos-instance-tty@.service",
		"carlos-instance-rootfs@.service", "carlos-instance-rootfs-gen@.service", "carlos-instance-rootfs-worker@.service", "carlos-instance-rootfs-cmd@.service", "carlos-instance-rootfs-tty@.service", "carlos-instance-rootfs-probe.service"} {
		if strings.Contains(readUnit(t, name), instancectl.ProbePtsPrivateEnv) {
			t.Errorf("%s carries %s; only the binary probe advertises it", name, instancectl.ProbePtsPrivateEnv)
		}
	}
}

// Both probes advertise the tenant syscall filter (#527 Q5), outside their
// shared blocks, and carry it; no tenant unit advertises anything.
func TestBothProbesAdvertiseTheSyscallFilter(t *testing.T) {
	want := "Environment=" + instancectl.ProbeSyscallFilterEnv + "=1"
	for name, marks := range map[string][2]string{
		"carlos-instance-probe.service":        {"# --- the namespace", "# --- per-service resources"},
		"carlos-instance-rootfs-probe.service": {rootfsBlockStart, "# --- per-service resources"},
	} {
		u := readUnit(t, name)
		if n := strings.Count("\n"+u, "\n"+want+"\n"); n != 1 {
			t.Errorf("%s carries %q %d times, want 1", name, want, n)
		}
		start, end := strings.Index(u, marks[0]), strings.Index(u, marks[1])
		if i := strings.Index(u, want); start < 0 || end < 0 || (i > start && i < end) {
			t.Errorf("%s: the advertisement is inside the shared block", name)
		}
		for _, d := range syscallBlock {
			if !hasDirective(u, d) {
				t.Errorf("%s advertises the syscall filter and lacks %q", name, d)
			}
		}
	}
	for _, name := range []string{"carlos-instance@.service", "carlos-instance-gen@.service", "carlos-instance-seed@.service", "carlos-instance-sidecar@.service", "carlos-instance-cmd@.service", "carlos-instance-tty@.service",
		"carlos-instance-rootfs@.service", "carlos-instance-rootfs-gen@.service", "carlos-instance-rootfs-worker@.service", "carlos-instance-rootfs-cmd@.service", "carlos-instance-rootfs-tty@.service"} {
		if strings.Contains(readUnit(t, name), instancectl.ProbeSyscallFilterEnv) {
			t.Errorf("%s carries %s; only the probes advertise it", name, instancectl.ProbeSyscallFilterEnv)
		}
	}
}

// unitDirectives is a unit's directives in order: comments and blank lines
// dropped, each line trimmed.
func unitDirectives(t *testing.T, name string) []string {
	t.Helper()
	var out []string
	for _, line := range strings.Split(readUnit(t, name), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		out = append(out, line)
	}
	return out
}

// equalOutsideTheNamedLines holds unit got to unit base with swap applied:
// each named line of base becomes the listed lines, in order, and every
// other directive is base's, in order. A swap line base no longer has
// fails, so the table cannot go stale.
func equalOutsideTheNamedLines(t *testing.T, base, got string, swap map[string][]string) {
	t.Helper()
	var want []string
	used := map[string]bool{}
	for _, l := range unitDirectives(t, base) {
		if c, ok := swap[l]; ok {
			want, used[l] = append(want, c...), true
			continue
		}
		want = append(want, l)
	}
	for l := range swap {
		if !used[l] {
			t.Errorf("%s no longer has %q, which the table names as a difference", base, l)
		}
	}
	have := unitDirectives(t, got)
	for i := 0; i < len(want) || i < len(have); i++ {
		var w, g string
		if i < len(want) {
			w = want[i]
		}
		if i < len(have) {
			g = have[i]
		}
		if w != g {
			t.Fatalf("directive %d: %s has %q, want %q (%s's line with the named swaps)", i, got, g, w, base)
		}
	}
}

// The tty template is the cmd template outside its named lines (rootfs
// Plan 6, Task 5): the same uid, namespace, binds, slice and working
// directory, so a session has exactly a command's reach, which is the
// instance's. Its stdin is the agent's socket (PID 1 opens it as root,
// outside the namespace, on the nosymfollow logs mount, as for the cmd
// streams); stdout and stderr carry only the trampoline's own diagnostics,
// since the tenant's stdio is the pty; and it binds its own executable
// sources, tty-app and tty-live, which no other start writes.
func TestTTYTemplateEqualsCmdOutsideTheNamedLines(t *testing.T) {
	equalOutsideTheNamedLines(t, "carlos-instance-cmd@.service", "carlos-instance-tty@.service", map[string][]string{
		"Description=carlos exec-backed instance %I (cmd)":                                                                          {"Description=carlos exec-backed instance %I (tty)"},
		"ExecStart=/opt/carlos/carlos instance-exec cmd %I":                                                                         {"ExecStart=/opt/carlos/carlos instance-exec tty %I"},
		"ExecStopPost=/opt/carlos/carlos instance-exit cmd %I":                                                                      {"ExecStopPost=/opt/carlos/carlos instance-exit tty %I"},
		"StandardOutput=file:/run/carlos/logs/%I.cmd.sock":                                                                          {"StandardInput=file:/run/carlos/logs/%I.tty.sock", "StandardOutput=journal"},
		"StandardError=file:/run/carlos/logs/%I.cmd-err.sock":                                                                       {"StandardError=journal"},
		"BindReadOnlyPaths=/run/carlos-control/exe/%I/cmd-app:/opt/carlos/app /run/carlos-control/exe/%I/cmd-live:/opt/carlos/live": {"BindReadOnlyPaths=/run/carlos-control/exe/%I/tty-app:/opt/carlos/app /run/carlos-control/exe/%I/tty-live:/opt/carlos/live"},
	})
}

// The generation template's instance string is "<iid>:<n>" (zero-downtime
// spec §7.6, plan 2 D1). No specifier can take the instance ID out of it,
// so the template keys NOTHING by %i or %I but the trampoline's argument.
// The slice, the data and executable mounts and the log socket come from
// the control service's per-generation drop-in (instancectl.GenDropIn).
func TestGenerationTemplateKeysNothingByItsInstanceString(t *testing.T) {
	u := readUnit(t, "carlos-instance-gen@.service")
	for _, d := range directives(u) {
		for _, key := range []string{"Slice=", "BindPaths=", "ReadWritePaths=", "StandardOutput="} {
			if strings.HasPrefix(d, key) {
				t.Errorf("generation template carries %q; it belongs in the drop-in", d)
			}
		}
		if strings.HasPrefix(d, "BindReadOnlyPaths=") && strings.Contains(d, "/run/carlos-control/exe") {
			t.Errorf("generation template binds an executable itself: %q", d)
		}
		if strings.Contains(d, "/opt/carlos/versions") {
			t.Errorf("generation template names the version store: %q", d)
		}
		if strings.Contains(d, "%i") || (strings.Contains(d, "%I") && !strings.HasPrefix(d, "ExecStart=") && !strings.HasPrefix(d, "ExecStopPost=") && !strings.HasPrefix(d, "Description=")) {
			t.Errorf("generation template keys %q by its instance string", d)
		}
	}
}

// Litestream at INFO logs a line per database per sync and pushes everything
// else out of a capped journal (#802). LOG_LEVEL holds it to warnings; a
// LogLevelMax= would also drop its errors, since journald stamps every stdout
// line of the unit as info.
func TestLitestreamUnitLogsWarningsOnly(t *testing.T) {
	l := readUnit(t, "carlos-litestream.service")
	if !strings.Contains(l, "\nEnvironment=LOG_LEVEL=warn\n") {
		t.Error("carlos-litestream.service does not set LOG_LEVEL=warn")
	}
	if strings.Contains(l, "\nLogLevelMax=") {
		t.Error("carlos-litestream.service sets LogLevelMax=, which would drop litestream's errors")
	}
}

// The box-local mailer's socket and key directories (platform mail
// submission design §5, decision 3) are hidden from every unit that hides
// the root control channel: the set of units hiding /run/carlos-control on
// an active line is derived, never listed, so a new
// tenant template that hides one and forgets the other fails here. A
// mailer entry named on InaccessiblePaths= is "-"-prefixed: a box that has not yet run tmpfiles has neither
// directory, and a missing non-optional target fails the unit's start,
// which would fail every instance start on the fleet.
//
// Two renderings that are not unit files carry the control channel too:
// the claim-bound template (dormant with claims) and the demo boxes'
// drop-in, which resets InaccessiblePaths= on carlos-instance@ and
// carlos-instance-gen@ and so would otherwise drop the mailer entries.
//
// A unit may hide a path by naming it on InaccessiblePaths= or by emptying
// an ancestor (the gVisor units' TemporaryFileSystem=/run:ro, F4 round 2,
// or InaccessiblePaths= on an ancestor). Emptying a tree is only a hide
// while nothing binds the path back, so no Bind*Paths= of a unit that
// hides the control channel, and no bind the gVisor units' shared view
// contract (execsandbox.GVisorView) renders, may reach the control
// channel or the mailer's paths (TestGVisorViewBindsNoHiddenPath).
func TestMailerPathsHiddenFromEveryTenantTemplate(t *testing.T) {
	names, err := unitNames()
	if err != nil {
		t.Fatal(err)
	}
	bodies := map[string]string{"claimBoundTemplate": claimBoundTemplate, "demo_units/demo.conf": demoNetworkDropIn}
	for _, name := range names {
		bodies[name] = readUnit(t, name)
	}
	names = append(names, "claimBoundTemplate", "demo_units/demo.conf")
	var carrying []string
	for _, name := range names {
		carries, problems := mailerHideProblems(bodies[name])
		if carries {
			carrying = append(carrying, name)
		}
		for _, p := range problems {
			t.Errorf("%s: %s", name, p)
		}
	}
	// The nine templates the plan names, at least: a derivation that found
	// none would pass vacuously.
	for _, want := range []string{"carlos-instance@.service", "carlos-instance-cmd@.service", "carlos-instance-gen@.service",
		"carlos-instance-seed@.service", "carlos-instance-sidecar@.service", "carlos-instance-tty@.service",
		"carlos-instance-probe.service", "carlos-dbread@.service", "carlos-demo-build@.service",
		"claimBoundTemplate", "demo_units/demo.conf",
		"carlos-instance-gvisor@.service", "carlos-instance-gvisor-probe.service", "carlos-demo-build-gvisor@.service"} {
		if !slices.Contains(carrying, want) {
			t.Errorf("%s does not hide /run/carlos-control on an active line", want)
		}
	}
	// And no unit names the mailer's paths without the control channel's.
	for _, name := range names {
		for _, line := range strings.Split(bodies[name], "\n") {
			line = strings.TrimSpace(line)
			if strings.HasPrefix(line, "InaccessiblePaths=") && strings.Contains(line, "carlos-mailer") && !slices.Contains(carrying, name) {
				t.Errorf("%s hides the mailer's paths but not the control channel", name)
			}
		}
	}
}

// The paths a tenant unit must not see: root's control channel and the
// mailer's socket and key directories.
var (
	controlChannel = "/run/carlos-control"
	mailerPaths    = []string{"/run/carlos-mailer", "/etc/carlos-mailer"}
)

// Beneath the control channel, a tenant unit is handed only its own
// executables (exe/<host>/..., the native templates' and the drop-ins'
// binds) and its own OCI bundle (oci/<id>, execsandbox.BundleDir). Neither
// tree holds a socket.
var controlBindable = []string{"/run/carlos-control/exe/", "/run/carlos-control/oci/"}

func pathWithin(p, root string) bool {
	return root == "/" || p == root || strings.HasPrefix(p, root+"/")
}

// bindReaches says which hidden path a bind source or destination reaches:
// the path itself, anything beneath it, or an ancestor (which carries it
// along). "" if none.
func bindReaches(p string) string {
	p = filepath.Clean(p)
	for _, h := range mailerPaths {
		if pathWithin(p, h) || pathWithin(h, p) {
			return h
		}
	}
	if pathWithin(controlChannel, p) {
		return controlChannel
	}
	if pathWithin(p, controlChannel) {
		for _, ok := range controlBindable {
			if strings.HasPrefix(p, ok) && len(p) > len(ok) {
				return ""
			}
		}
		return controlChannel
	}
	return ""
}

// bindProblems reads one Bind*Paths= value ("[-]source[:destination[:options]]"
// fields) and names every bind that reaches a hidden path.
func bindProblems(key, value string) []string {
	var problems []string
	for _, f := range strings.Fields(value) {
		parts := strings.Split(strings.TrimPrefix(f, "-"), ":")
		for _, p := range parts[:min(2, len(parts))] {
			if h := bindReaches(p); h != "" {
				problems = append(problems, key+"="+f+" binds "+h+" back")
				break
			}
		}
	}
	return problems
}

// mailerHideProblems reads one unit body as systemd would (active lines
// only; list directives accumulate and an empty assignment resets them)
// and says whether it hides the control channel and what is wrong with how
// it hides the mailer's paths alongside. A path is hidden when an
// InaccessiblePaths= entry or a TemporaryFileSystem= mount is the path or
// an ancestor of it. A unit that hides the control channel must hide both
// mailer paths and bind back none of the three. Every InaccessiblePaths=
// entry naming the mailer is "-"-prefixed.
func mailerHideProblems(unit string) (carries bool, problems []string) {
	var inaccessible, tmpfs []string
	binds := map[string][]string{}
	for _, line := range strings.Split(unit, "\n") {
		line = strings.TrimSpace(line)
		key, value, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		fields := strings.Fields(value)
		switch key {
		case "InaccessiblePaths":
			if len(fields) == 0 {
				inaccessible = nil
			}
			for _, f := range fields {
				if strings.Contains(f, "carlos-mailer") && !strings.HasPrefix(f, "-") {
					problems = append(problems, f+" is not optional; a box before tmpfiles ran would fail every start")
				}
				inaccessible = append(inaccessible, strings.TrimPrefix(f, "-"))
			}
		case "TemporaryFileSystem":
			if len(fields) == 0 {
				tmpfs = nil
			}
			for _, f := range fields {
				path, _, _ := strings.Cut(f, ":")
				tmpfs = append(tmpfs, path)
			}
		case "BindPaths", "BindReadOnlyPaths":
			if len(fields) == 0 {
				binds[key] = nil
				continue
			}
			binds[key] = append(binds[key], value)
		}
	}
	hidden := func(p string) bool {
		for _, h := range append(slices.Clone(inaccessible), tmpfs...) {
			if pathWithin(p, filepath.Clean(h)) {
				return true
			}
		}
		return false
	}
	if !hidden(controlChannel) {
		return false, problems
	}
	for _, m := range mailerPaths {
		if !hidden(m) {
			problems = append(problems, "hides "+controlChannel+" but not "+m)
		}
	}
	for _, key := range []string{"BindPaths", "BindReadOnlyPaths"} {
		for _, v := range binds[key] {
			problems = append(problems, bindProblems(key, v)...)
		}
	}
	return true, problems
}

// The gVisor templates empty /run and bind back what each unit's drop-in
// lists (execsandbox.GVisorView). The view's own entries (runsc set, state,
// bundle, rootfs skeleton) and every source a run's or a build's bundle
// mounts are rendered by the real constructor for every pinned platform;
// none may reach the control channel or the mailer's paths.
func TestGVisorViewBindsNoHiddenPath(t *testing.T) {
	lock, err := execsandbox.LoadRunscLock()
	if err != nil || len(lock.Platforms) == 0 {
		t.Fatalf("runsc lock: %v", err)
	}
	host := "a.example"
	id, err := instancectl.GVisorID(host, instancectl.RoleRun, 0)
	if err != nil {
		t.Fatal(err)
	}
	run := []execsandbox.BindMount{
		{Destination: instancectl.SystemBinary, Source: instancectl.SystemBinary, File: true, ReadOnly: true},
		{Destination: "/opt/carlos/app", Source: "/opt/carlos/versions/v1/app", File: true, ReadOnly: true},
		{Destination: instancectl.LiveDir, Source: "/run/carlos-control/exe/" + host + "/live", ReadOnly: true},
		{Destination: "/data/instances/" + host, Source: "/data/instances/" + host},
		{Destination: "/run/carlos/instances/" + host, Source: "/run/carlos/instances/" + host},
	}
	for platform, pin := range lock.Platforms {
		if problems := viewDropInProblems(t, id, pin, run, []string{instancectl.SystemBinary}); len(problems) != 0 {
			t.Errorf("%s: %q", platform, problems)
		}
	}
}

func viewDropInProblems(t *testing.T, id string, pin execsandbox.RunscPin, binds []execsandbox.BindMount, hooks []string) []string {
	t.Helper()
	layout, err := execsandbox.NewMountLayout(binds)
	if err != nil {
		t.Fatal(err)
	}
	v, err := execsandbox.NewGVisorView(id, pin, layout, hooks)
	if err != nil {
		t.Fatal(err)
	}
	var problems []string
	for _, line := range strings.Split(v.DropIn(), "\n") {
		key, value, _ := strings.Cut(line, "=")
		if key == "BindPaths" || key == "BindReadOnlyPaths" {
			problems = append(problems, bindProblems(key, value)...)
		}
	}
	return problems
}

// The guard itself, on the gVisor template it was taught for: emptying /run
// hides the control channel only while nothing binds it, or the mailer's
// paths, back; and a view that hands a unit the control socket fails.
func TestMailerHideGuard(t *testing.T) {
	gvisor := readUnit(t, "carlos-instance-gvisor@.service")
	if carries, problems := mailerHideProblems(gvisor); !carries || len(problems) != 0 {
		t.Fatalf("gVisor template: carries %v, problems %q", carries, problems)
	}
	for _, tc := range []struct {
		name, unit string
		carries    bool
	}{
		{"own executable bound back", gvisor + "BindReadOnlyPaths=/run/carlos-control/exe/a.example/live:/opt/carlos/live\n", true},
		{"own bundle bound back", gvisor + "BindReadOnlyPaths=/run/carlos-control/oci/run-a.example\n", true},
		{"control socket bound back", gvisor + "BindReadOnlyPaths=/run/carlos-control/control.sock\n", true},
		{"control socket bound elsewhere", gvisor + "BindReadOnlyPaths=-/run/carlos-control/control.sock:/tmp/c.sock\n", true},
		{"control directory bound back", gvisor + "BindPaths=/run/carlos-control\n", true},
		{"exe tree itself bound back", gvisor + "BindReadOnlyPaths=/run/carlos-control/exe\n", true},
		{"run bound back", gvisor + "BindReadOnlyPaths=/run\n", true},
		{"mailer socket bound back", gvisor + "BindPaths=-/run/carlos-mailer/mailer.sock\n", true},
		{"mailer keys bound back", gvisor + "BindReadOnlyPaths=/etc/carlos-mailer:/opt/k\n", true},
		{"mailer keys left visible", strings.Replace(gvisor, " -/etc/carlos-mailer", "", 1), true},
		{"mailer keys made required", strings.Replace(gvisor, "-/etc/carlos-mailer", "/etc/carlos-mailer", 1), true},
		{"hides reset", gvisor + "InaccessiblePaths=\n", true},
		{"tmpfs reset", gvisor + "TemporaryFileSystem=\n", false},
		{"tmpfs commented out", strings.Replace(gvisor, "TemporaryFileSystem=", "#TemporaryFileSystem=", 1), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			carries, problems := mailerHideProblems(tc.unit)
			if carries != tc.carries {
				t.Fatalf("carries %v, want %v", carries, tc.carries)
			}
			ok := strings.HasPrefix(tc.name, "own ")
			if tc.carries && ok != (len(problems) == 0) {
				t.Fatalf("problems %q, want ok=%v", problems, ok)
			}
		})
	}
	pin, err := execsandbox.RunscFor("linux-arm64")
	if err != nil {
		t.Fatal(err)
	}
	for _, b := range []execsandbox.BindMount{
		{Destination: "/opt/carlos/c.sock", Source: "/run/carlos-control/control.sock", File: true, ReadOnly: true},
		{Destination: "/opt/carlos/m", Source: "/run/carlos-mailer"},
		{Destination: "/opt/carlos/k", Source: "/etc/carlos-mailer", ReadOnly: true},
	} {
		if len(viewDropInProblems(t, "run-a.example", pin, []execsandbox.BindMount{b}, nil)) == 0 {
			t.Errorf("a view binding %s passes", b.Source)
		}
	}
}

// The mailer's three units, directive for directive where it matters (test
// 8.9's unit-file half: the mailer cannot reach IMDS, runs as its own user,
// and writes nothing but its state directory).
func TestMailerUnitShape(t *testing.T) {
	svc := unitDirectives(t, "carlos-mailer.service")
	for _, want := range []string{
		"Requires=carlos-mailer.socket",
		"ConditionPathExists=/etc/carlos-mailer/keys",
		"EnvironmentFile=-/etc/carlos/host.env",
		"Environment=AWS_EC2_METADATA_DISABLED=true",
		"ExecStart=/opt/carlos/carlos mailer serve",
		"Restart=always",
		"RestartSec=5",
		"User=carlos-mailer",
		"Group=carlos-mailer",
		"StateDirectory=carlos-mailer",
		"StateDirectoryMode=0700",
		"IPAddressDeny=169.254.169.254/32 fd00:ec2::254/128",
		"NoNewPrivileges=yes",
		"ProtectSystem=strict",
		"ProtectHome=yes",
		"PrivateTmp=yes",
		"PrivateDevices=yes",
		"ProtectProc=invisible",
		"RestrictAddressFamilies=AF_INET AF_INET6 AF_UNIX",
		"RestrictNamespaces=yes",
		"RestrictSUIDSGID=yes",
		"MemoryDenyWriteExecute=yes",
		"SystemCallFilter=@system-service",
		"Environment=GOMEMLIMIT=288MiB",
		"MemoryHigh=320M",
		"MemoryMax=384M",
	} {
		if !slices.Contains(svc, want) {
			t.Errorf("carlos-mailer.service lacks %q", want)
		}
	}
	// Every credential a host.env may carry is unset before exec (review
	// round 1, Task 3 P3): the secrets key, the box's tokens, a webhook, and
	// any AWS key or profile, which the static-key clients must never see.
	unset := map[string]bool{}
	for _, d := range svc {
		if v, ok := strings.CutPrefix(d, "UnsetEnvironment="); ok {
			for _, n := range strings.Fields(v) {
				unset[n] = true
			}
		}
	}
	for _, n := range []string{"CARLOS_SECRETS_KEY", "CARLOS_RELEASE_KEY", "CARLOS_TUNNEL_TOKEN", "CARLOS_SERVICE_TOKEN", "CARLOS_SIDECAR_TOKEN",
		"CARLOS_DNSIMPLE_TOKEN", "CARLOS_ALERT_WEBHOOK", "CARLOS_ADMIN_TOKEN", "CARLOS_INSTANCE_KEY",
		"AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY", "AWS_ACCESS_KEY", "AWS_SECRET_KEY", "AWS_SESSION_TOKEN", "AWS_PROFILE", "AWS_DEFAULT_PROFILE"} {
		if !unset[n] {
			t.Errorf("carlos-mailer.service does not unset %s", n)
		}
	}
	for _, d := range svc {
		switch {
		case strings.HasPrefix(d, "ReadWritePaths="), strings.HasPrefix(d, "BindPaths="):
			t.Errorf("carlos-mailer.service writes outside its state directory: %q", d)
		case strings.HasPrefix(d, "User=") && d != "User=carlos-mailer":
			t.Errorf("carlos-mailer.service runs as %q", d)
		case strings.HasPrefix(d, "IPAddressAllow="):
			t.Errorf("carlos-mailer.service re-allows addresses: %q", d)
		case strings.HasPrefix(d, "AmbientCapabilities="), strings.HasPrefix(d, "CapabilityBoundingSet="):
			t.Errorf("carlos-mailer.service takes capabilities: %q", d)
		}
	}
	sock := unitDirectives(t, "carlos-mailer.socket")
	for _, want := range []string{
		"ConditionPathExists=/etc/carlos-mailer/keys",
		"ListenStream=/run/carlos-mailer/mailer.sock",
		"SocketUser=carlos",
		"SocketGroup=carlos",
		"SocketMode=0600",
		"Accept=no",
	} {
		if !slices.Contains(sock, want) {
			t.Errorf("carlos-mailer.socket lacks %q", want)
		}
	}
	if slices.ContainsFunc(sock, func(d string) bool { return strings.HasPrefix(d, "WantedBy=") }) {
		t.Error("carlos-mailer.socket is installed into a target; only carlos-mailer-arm.path starts it")
	}
	arm := unitDirectives(t, "carlos-mailer-arm.path")
	for _, want := range []string{"PathExists=/etc/carlos-mailer/keys", "Unit=carlos-mailer.socket", "WantedBy=multi-user.target"} {
		if !slices.Contains(arm, want) {
			t.Errorf("carlos-mailer-arm.path lacks %q", want)
		}
	}
	// The path unit is enabled and armed like every .path; the socket and
	// the service are installed and never enabled on their own.
	if !slices.Contains(enabledUnits, "carlos-mailer-arm.path") || !slices.Contains(armedUnits(enabledUnits), "carlos-mailer-arm.path") {
		t.Error("carlos-mailer-arm.path is not enabled and armed")
	}
	for _, never := range []string{"carlos-mailer.socket", "carlos-mailer.service"} {
		if slices.Contains(enabledUnits, never) {
			t.Errorf("%s is enabled; only the arming path may start it", never)
		}
	}
}

// The box-local pusher's socket and key directories (platform push
// submission design §5, decision 3) are hidden from every unit that hides
// the root control channel, as the mailer's are: the set is derived, never
// listed, so a new tenant template that hides /run/carlos-control and
// forgets either pusher path fails here. Both entries are "-"-prefixed, for
// the mailer's reason: a box that has not yet run tmpfiles has neither
// directory, and a missing non-optional target fails every instance start.
// The rootfs templates drop the whole line on purpose (their root is the
// image, where neither path exists; TestRootfsNamespaceRestatesTheBinaryBlock).
func TestPusherPathsHiddenFromEveryTenantTemplate(t *testing.T) {
	names, err := unitNames()
	if err != nil {
		t.Fatal(err)
	}
	bodies := map[string]string{"claimBoundTemplate": claimBoundTemplate, "demo_units/demo.conf": demoNetworkDropIn}
	for _, name := range names {
		bodies[name] = readUnit(t, name)
	}
	names = append(names, "claimBoundTemplate", "demo_units/demo.conf")
	var carrying []string
	for _, name := range names {
		for _, line := range strings.Split(bodies[name], "\n") {
			line = strings.TrimSpace(line)
			if !strings.HasPrefix(line, "InaccessiblePaths=") {
				continue
			}
			fields := strings.Fields(strings.TrimPrefix(line, "InaccessiblePaths="))
			if !slices.Contains(fields, "/run/carlos-control") && !slices.Contains(fields, "-/run/carlos-control") {
				continue
			}
			carrying = append(carrying, name)
			for _, want := range []string{"-/run/carlos-pusher", "-/etc/carlos-pusher"} {
				if !slices.Contains(fields, want) {
					t.Errorf("%s hides /run/carlos-control but not %s: %q", name, want, line)
				}
			}
			for _, f := range fields {
				if strings.Contains(f, "carlos-pusher") && !strings.HasPrefix(f, "-") {
					t.Errorf("%s: %s is not optional; a box before tmpfiles ran would fail every start", name, f)
				}
			}
		}
	}
	// The eleven the design names, at least: a derivation that found none
	// would pass vacuously.
	for _, want := range []string{"carlos-instance@.service", "carlos-instance-cmd@.service", "carlos-instance-gen@.service",
		"carlos-instance-seed@.service", "carlos-instance-sidecar@.service", "carlos-instance-tty@.service",
		"carlos-instance-probe.service", "carlos-dbread@.service", "carlos-demo-build@.service",
		"claimBoundTemplate", "demo_units/demo.conf"} {
		if !slices.Contains(carrying, want) {
			t.Errorf("%s does not hide /run/carlos-control on an active line", want)
		}
	}
	// And no unit names the pusher's paths without the control channel's.
	for _, name := range names {
		for _, line := range strings.Split(bodies[name], "\n") {
			line = strings.TrimSpace(line)
			if strings.HasPrefix(line, "InaccessiblePaths=") && strings.Contains(line, "carlos-pusher") && !slices.Contains(carrying, name) {
				t.Errorf("%s hides the pusher's paths but not the control channel", name)
			}
		}
	}
}

// The pusher's three units, directive for directive where it matters (test
// 8.11: IPAddressDeny=any and Apple's allow-list, its own user, the grant
// file as the condition, and the mailer's UnsetEnvironment list exactly).
func TestPusherUnitShape(t *testing.T) {
	svc := unitDirectives(t, "carlos-pusher.service")
	for _, want := range []string{
		"Requires=carlos-pusher.socket",
		"ConditionPathExists=/etc/carlos-pusher/apns.conf",
		"EnvironmentFile=-/etc/carlos/host.env",
		"ExecStart=/opt/carlos/carlos pusher serve",
		"Restart=always",
		"RestartSec=5",
		"User=carlos-pusher",
		"Group=carlos-pusher",
		"IPAddressDeny=any",
		"IPAddressAllow=localhost 17.0.0.0/8 2403:300::/32 2620:149::/32 2a01:b740::/32",
		"NoNewPrivileges=yes",
		"ProtectSystem=strict",
		"ProtectHome=yes",
		"PrivateTmp=yes",
		"PrivateDevices=yes",
		"ProtectProc=invisible",
		"RestrictAddressFamilies=AF_INET AF_INET6 AF_UNIX",
		"RestrictNamespaces=yes",
		"RestrictSUIDSGID=yes",
		"MemoryDenyWriteExecute=yes",
		"SystemCallFilter=@system-service",
		"Environment=GOMEMLIMIT=96MiB",
		"MemoryMax=128M",
	} {
		if !slices.Contains(svc, want) {
			t.Errorf("carlos-pusher.service lacks %q", want)
		}
	}
	// The UnsetEnvironment list is the mailer's, name for name: every
	// credential a host.env may carry is gone before exec.
	unsetOf := func(dirs []string) []string {
		var out []string
		for _, d := range dirs {
			if v, ok := strings.CutPrefix(d, "UnsetEnvironment="); ok {
				out = append(out, strings.Fields(v)...)
			}
		}
		slices.Sort(out)
		return out
	}
	if got, want := unsetOf(svc), unsetOf(unitDirectives(t, "carlos-mailer.service")); len(want) == 0 || !slices.Equal(got, want) {
		t.Errorf("carlos-pusher.service unsets %v, want the mailer's %v", got, want)
	}
	allows := 0
	for _, d := range svc {
		switch {
		case strings.HasPrefix(d, "ReadWritePaths="), strings.HasPrefix(d, "BindPaths="),
			strings.HasPrefix(d, "StateDirectory="), strings.HasPrefix(d, "CacheDirectory="),
			strings.HasPrefix(d, "RuntimeDirectory="), strings.HasPrefix(d, "LogsDirectory="):
			t.Errorf("carlos-pusher.service writes somewhere: %q (the pusher keeps no state)", d)
		case strings.HasPrefix(d, "User=") && d != "User=carlos-pusher":
			t.Errorf("carlos-pusher.service runs as %q", d)
		case strings.HasPrefix(d, "IPAddressDeny=") && d != "IPAddressDeny=any":
			t.Errorf("carlos-pusher.service has a second deny line: %q", d)
		case strings.HasPrefix(d, "IPAddressAllow="):
			allows++
		case strings.HasPrefix(d, "AmbientCapabilities="), strings.HasPrefix(d, "CapabilityBoundingSet="):
			t.Errorf("carlos-pusher.service takes capabilities: %q", d)
		case strings.HasPrefix(d, "Environment=AWS_"), strings.HasPrefix(d, "LoadCredential"), strings.HasPrefix(d, "SetCredential"):
			t.Errorf("carlos-pusher.service is handed something it has no use for: %q", d)
		}
	}
	if allows != 1 {
		t.Errorf("carlos-pusher.service has %d IPAddressAllow= lines, want exactly the one above", allows)
	}
	sock := unitDirectives(t, "carlos-pusher.socket")
	for _, want := range []string{
		"ConditionPathExists=/etc/carlos-pusher/apns.conf",
		"ListenStream=/run/carlos-pusher/pusher.sock",
		"SocketUser=carlos",
		"SocketGroup=carlos",
		"SocketMode=0600",
		"Accept=no",
	} {
		if !slices.Contains(sock, want) {
			t.Errorf("carlos-pusher.socket lacks %q", want)
		}
	}
	if slices.ContainsFunc(sock, func(d string) bool { return strings.HasPrefix(d, "WantedBy=") }) {
		t.Error("carlos-pusher.socket is installed into a target; only carlos-pusher-arm.path starts it")
	}
	arm := unitDirectives(t, "carlos-pusher-arm.path")
	for _, want := range []string{"PathExists=/etc/carlos-pusher/apns.conf", "Unit=carlos-pusher.socket", "WantedBy=multi-user.target"} {
		if !slices.Contains(arm, want) {
			t.Errorf("carlos-pusher-arm.path lacks %q", want)
		}
	}
}

// The arming path is enabled and armed like every .path; the socket and the
// service are installed and never enabled on their own.
func TestEnabledUnitsArmPusher(t *testing.T) {
	if !slices.Contains(enabledUnits, "carlos-pusher-arm.path") || !slices.Contains(armedUnits(enabledUnits), "carlos-pusher-arm.path") {
		t.Error("carlos-pusher-arm.path is not enabled and armed")
	}
	for _, never := range []string{"carlos-pusher.socket", "carlos-pusher.service"} {
		if slices.Contains(enabledUnits, never) {
			t.Errorf("%s is enabled; only the arming path may start it", never)
		}
	}
}

// carlos-app@ is for operator-trusted tenants only (Paul, 2026-11-16): it
// keeps loopback, the VPC and abstract sockets open, so it gets only the
// hardening that cannot break such a tenant. The syscall floor and private
// IPC come from the instance template; PrivatePIDs= (#528's stop race) and
// a loopback or RFC 1918 fence (the edge dials Addr tenants on loopback,
// and the box's DNS may sit in the VPC) do not. The IMDS pair stays exact:
// widening it to 169.254.0.0/16 would cut the VPC resolver at .253.
func TestAppUnitHardeningFloor(t *testing.T) {
	u := readUnit(t, "carlos-app@.service")
	for _, want := range append(slices.Clone(syscallBlock),
		"ProtectControlGroups=yes", "PrivateIPC=yes", "TemporaryFileSystem=/dev/mqueue:ro",
		"IPAddressDeny=169.254.169.254/32 fd00:ec2::254/128") {
		if !hasDirective(u, want) {
			t.Errorf("carlos-app@.service lacks %q", want)
		}
	}
	for _, d := range directives(u) {
		if strings.HasPrefix(d, "PrivatePIDs=") {
			t.Errorf("carlos-app@.service carries %q (#528)", d)
		}
		if strings.HasPrefix(d, "IPAddressDeny=") && d != "IPAddressDeny=169.254.169.254/32 fd00:ec2::254/128" {
			t.Errorf("carlos-app@.service carries %q; only the IMDS pair is fenced here", d)
		}
	}
	if !strings.Contains(u, "operator-trusted tenants only") {
		t.Error("carlos-app@.service does not state that unit backing is for operator-trusted tenants only")
	}
}
