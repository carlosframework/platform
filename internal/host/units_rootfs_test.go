package host

import (
	"strings"
	"testing"
)

var rootfsTemplates = []string{"carlos-instance-rootfs@.service", "carlos-instance-rootfs-gen@.service", "carlos-instance-rootfs-worker@.service", "carlos-instance-rootfs-cmd@.service", "carlos-instance-rootfs-tty@.service", "carlos-instance-rootfs-probe.service"}

const (
	rootfsBlockStart = "# --- the rootfs namespace"
	rootfsBlockEnd   = "# --- per-service resources"
)

func rootfsBlock(t *testing.T, name string) string {
	t.Helper()
	u := readUnit(t, name)
	start := strings.Index(u, rootfsBlockStart)
	end := strings.Index(u, rootfsBlockEnd)
	if start < 0 || end < 0 || end < start {
		t.Fatalf("%s: rootfs namespace block markers missing", name)
	}
	return u[start:end]
}

// rootfsOutsideBlock is the unit's text before and after the shared block:
// the per-template lines.
func rootfsOutsideBlock(t *testing.T, name string) string {
	t.Helper()
	u := readUnit(t, name)
	start := strings.Index(u, rootfsBlockStart)
	end := strings.Index(u, rootfsBlockEnd)
	if start < 0 || end < 0 || end < start {
		t.Fatalf("%s: rootfs namespace block markers missing", name)
	}
	return u[:start] + u[end:]
}

// The six rootfs units carry one restated namespace block, byte for byte,
// so a property the rootfs probe proves is the property a rootfs tenant
// gets (spec §5.3, §8; the binary templates' TestInstanceTemplatesShareOneNamespace).
func TestRootfsTemplatesShareOneNamespace(t *testing.T) {
	t.Parallel()
	ref := rootfsBlock(t, "carlos-instance-rootfs@.service")
	for _, name := range rootfsTemplates[1:] {
		if rootfsBlock(t, name) != ref {
			t.Errorf("%s rootfs namespace block differs from carlos-instance-rootfs@.service", name)
		}
	}
}

// The restatement, pinned as an exact diff against the binary block: every
// directive the binary block has is either kept or in the dropped set, and
// every directive the rootfs block adds is in the added set. Any other
// difference is a change nobody argued for.
func TestRootfsNamespaceRestatesTheBinaryBlock(t *testing.T) {
	t.Parallel()
	binary := readUnit(t, "carlos-instance@.service")
	bstart, bend := strings.Index(binary, "# --- the namespace"), strings.Index(binary, "# --- per-service resources")
	bin := map[string]bool{}
	for _, d := range directives(binary[bstart:bend]) {
		bin[d] = true
	}
	rfs := map[string]bool{}
	for _, d := range directives(rootfsBlock(t, "carlos-instance-rootfs@.service")) {
		rfs[d] = true
	}
	dropped := map[string]string{
		"TemporaryFileSystem=/var/cache:ro": "the host's /var is not in an image root (probe root-image, mounts-allowlisted)",
		"TemporaryFileSystem=/var/lib:ro":   "same",
		"InaccessiblePaths=/etc/carlos /run/carlos-control -/run/carlos-mailer -/etc/carlos-mailer -/run/carlos-pusher -/etc/carlos-pusher -/run/carlos-image -/etc/carlos-inference -/var/lib/carlos-inference -/run/carlos-inference": "none of these paths exists in an image root (probe etc-carlos, control-unreachable); the mailer's two, the pusher's two and the inference gateway's three are optional on the binary templates and absent here for the same reason",
		"PrivateTmp=yes":           "replaced by a tmpfs on /tmp (probe tmp-private)",
		"ProtectControlGroups=yes": "replaced by strict (probe cgroup-strict)",
		"BindReadOnlyPaths=-/run/systemd/resolve/resolv.conf:/etc/resolv.conf": "replaced by root's per-instance copy outside the block (probe dns)",
		"RestrictAddressFamilies=AF_INET AF_INET6 AF_UNIX":                     "AF_NETLINK added for getifaddrs (#1419); instance-exec --rootfs and the rootfs probe narrow it to NETLINK_ROUTE with seccomp (probe netlink-scope, netlink-route, netlink-others)",
	}
	added := map[string]bool{
		"RootImageOptions=ro,nosuid,nodev":                            true,
		"MountAPIVFS=yes":                                             true,
		"TemporaryFileSystem=/tmp:mode=1777,nosuid,nodev":             true,
		"ProtectControlGroups=strict":                                 true,
		"RestrictAddressFamilies=AF_INET AF_INET6 AF_UNIX AF_NETLINK": true,
	}
	for d := range bin {
		if rfs[d] {
			continue
		}
		if _, ok := dropped[d]; !ok {
			t.Errorf("binary block line %q is missing from the rootfs block and is not in the dropped table", d)
		}
	}
	for d := range dropped {
		if !bin[d] {
			t.Errorf("dropped table names %q, which the binary block no longer has; update the restatement", d)
		}
		if rfs[d] {
			t.Errorf("rootfs block still carries %q, which the table drops", d)
		}
	}
	for d := range rfs {
		if bin[d] || added[d] {
			continue
		}
		t.Errorf("rootfs block adds %q, which the restatement table does not name", d)
	}
	for d := range added {
		if !rfs[d] {
			t.Errorf("rootfs block lacks %q", d)
		}
	}
	// The egress fence is the binary block's, byte for byte.
	if !hasDirective(rootfsBlock(t, "carlos-instance-rootfs@.service"), instanceDeny) {
		t.Error("rootfs block's IPAddressDeny= differs from the binary block's")
	}
	// R11: the block itself keeps MemoryDenyWriteExecute=yes for every
	// template, the probe included. A jit release loses it only through
	// the per-start drop-in root writes (Task 5), never in a unit file.
	for _, name := range rootfsTemplates {
		if !hasDirective(rootfsBlock(t, name), "MemoryDenyWriteExecute=yes") {
			t.Errorf("%s block lacks MemoryDenyWriteExecute=yes", name)
		}
	}
}

// systemd takes the LAST assignment of a key, so a per-template line that
// reuses a key the block sets would undo the block: a tail
// MemoryDenyWriteExecute=no, an empty TemporaryFileSystem=. Outside the
// block no rootfs unit may set a key the block sets, except a non-empty
// BindReadOnlyPaths= (a list key, which appends; an empty one would reset
// the list and drop the platform binary).
func TestRootfsTemplatesNeverReassignABlockKey(t *testing.T) {
	t.Parallel()
	key := func(d string) string { k, _, _ := strings.Cut(d, "="); return k }
	blockKeys := map[string]bool{}
	for _, d := range directives(rootfsBlock(t, "carlos-instance-rootfs@.service")) {
		blockKeys[key(d)] = true
	}
	for _, name := range rootfsTemplates {
		for _, d := range directives(rootfsOutsideBlock(t, name)) {
			k := key(d)
			if !blockKeys[k] {
				continue
			}
			if k == "BindReadOnlyPaths" && strings.TrimSpace(strings.TrimPrefix(d, "BindReadOnlyPaths=")) != "" {
				continue
			}
			t.Errorf("%s sets %q outside the shared block; the last assignment wins, so this overrides the block", name, d)
		}
	}
}

// Nothing in a rootfs unit re-opens what the fence closes (the resolver
// allow lives on carlos-instances.slice, set per box at run time), hands
// the unit a cgroup subtree, or runs an Exec line with a prefix: "+", "!"
// and "!!" drop User= and the Private*/Protect* settings for that command
// (codex R3-2), and no other prefix is wanted either, so every Exec value
// is an absolute path.
func TestRootfsTemplatesCarryNoEscapeHatch(t *testing.T) {
	t.Parallel()
	for _, name := range rootfsTemplates {
		for _, d := range directives(readUnit(t, name)) {
			if strings.HasPrefix(d, "IPAddressAllow=") {
				t.Errorf("%s carries %q; the resolver allow belongs on carlos-instances.slice", name, d)
			}
			if strings.HasPrefix(d, "Delegate=") {
				t.Errorf("%s carries %q; a tenant never gets a cgroup subtree", name, d)
			}
			for _, exec := range []string{"ExecStart=", "ExecStartPre=", "ExecStartPost=", "ExecStop=", "ExecStopPost=", "ExecReload=", "ExecCondition="} {
				if v, ok := strings.CutPrefix(d, exec); ok && !strings.HasPrefix(v, "/") {
					t.Errorf("%s: %q carries an Exec prefix; the command must be a bare absolute path", name, d)
				}
			}
		}
	}
}

// C3 in the unit files: every mount source a rootfs unit names is the
// instance's own two directories, the platform binary, or root's exe
// layout for that unit. Nothing from the version store, the live links or
// another instance can be mounted, whatever the control service writes,
// through any of systemd's mount keys.
func TestRootfsTemplatesBindOnlyTheInstancesOwnAndRoots(t *testing.T) {
	t.Parallel()
	allowed := func(src, name string) bool {
		own := "%I"
		if name == "carlos-instance-rootfs-probe.service" {
			own = "_probe"
		}
		switch {
		case src == "/data/instances/"+own, src == "/run/carlos/instances/"+own, src == "/opt/carlos/carlos":
			return true
		case strings.HasPrefix(src, "/run/carlos-control/exe/"+own+"/rootfs/"):
			return true
		}
		return false
	}
	for _, name := range rootfsTemplates {
		for _, d := range directives(readUnit(t, name)) {
			for _, key := range []string{"BindPaths=", "BindReadOnlyPaths=", "RootImage=", "RootDirectory=", "MountImages=", "ExtensionImages=", "ExtensionDirectories="} {
				if !strings.HasPrefix(d, key) {
					continue
				}
				for _, spec := range strings.Fields(strings.TrimPrefix(d, key)) {
					src, _, _ := strings.Cut(strings.TrimPrefix(spec, "-"), ":")
					if !allowed(src, name) {
						t.Errorf("%s binds %q, outside the instance's own paths and root's exe layout", name, src)
					}
				}
			}
			if strings.Contains(d, "/opt/carlos/versions") || strings.Contains(d, "/opt/carlos/live") || strings.Contains(d, "/opt/carlos/app") {
				t.Errorf("%s names a build path: %q (the image is the app)", name, d)
			}
		}
	}
}

func TestRootfsTemplatesPerUnitLines(t *testing.T) {
	t.Parallel()
	// The coupling, stop budget and resource lines every tenant template
	// carries (the table's "same" cells).
	common := []string{"BindsTo=carlos-edge.service",
		"Requires=data-instances.mount run-carlos-instances.mount run-carlos-logs.mount",
		"After=carlos-edge.service data-instances.mount run-carlos-instances.mount run-carlos-logs.mount",
		"KillMode=mixed", "TimeoutStopSec=20", "TasksMax=256", "OOMScoreAdjust=500", "OOMPolicy=kill", "User=carlos", "Group=carlos"}
	for name, wants := range map[string][]string{
		"carlos-instance-rootfs@.service": append([]string{"Type=simple", "ExecStart=/opt/carlos/carlos instance-exec --rootfs --netlink-scope run %I", "ExecStopPost=/opt/carlos/carlos instance-exit --rootfs run %I",
			"RootImage=/run/carlos-control/exe/%I/rootfs/run/image",
			"BindReadOnlyPaths=/run/carlos-control/exe/%I/rootfs/run/launch.json:/opt/carlos/launch.json /run/carlos-control/exe/%I/rootfs/run/resolv.conf:/etc/resolv.conf",
			"BindPaths=/data/instances/%I /run/carlos/instances/%I", "ReadWritePaths=/data/instances/%I /run/carlos/instances/%I", "WorkingDirectory=/data/instances/%I", "StandardOutput=file:/run/carlos/logs/%I.run.sock",
			"Slice=carlos-instances-%i.slice", "Restart=no", "SuccessExitStatus=129 130 141 143"}, common...),
		"carlos-instance-rootfs-gen@.service":    append([]string{"Type=simple", "ExecStart=/opt/carlos/carlos instance-exec --rootfs --netlink-scope run %I", "ExecStopPost=/opt/carlos/carlos instance-exit --rootfs run %I", "WorkingDirectory=/data/instances", "SuccessExitStatus=129 130 141 143", "Restart=no"}, common...),
		"carlos-instance-rootfs-worker@.service": append([]string{"Type=simple", "ExecStart=/opt/carlos/carlos instance-exec --rootfs --netlink-scope worker %I", "ExecStopPost=/opt/carlos/carlos instance-exit --rootfs worker %I", "WorkingDirectory=/data/instances", "SuccessExitStatus=129 130 141 143", "Restart=no"}, common...),
		// The command has exactly the instance's reach (C5): the same
		// slice, whose parent carlos-instances.slice carries the only
		// box-address fence (#367), the same two directories and the
		// cmd pair of root's files.
		"carlos-instance-rootfs-cmd@.service": append([]string{"Type=oneshot", "RemainAfterExit=yes", "TimeoutStartSec=6h5m", "ExecStart=/opt/carlos/carlos instance-exec --rootfs --netlink-scope cmd %I", "ExecStopPost=/opt/carlos/carlos instance-exit --rootfs cmd %I",
			"RootImage=/run/carlos-control/exe/%I/rootfs/cmd/image",
			"BindReadOnlyPaths=/run/carlos-control/exe/%I/rootfs/cmd/launch.json:/opt/carlos/launch.json /run/carlos-control/exe/%I/rootfs/cmd/resolv.conf:/etc/resolv.conf",
			"BindPaths=/data/instances/%I /run/carlos/instances/%I", "ReadWritePaths=/data/instances/%I /run/carlos/instances/%I", "Slice=carlos-instances-%i.slice",
			"StandardOutput=file:/run/carlos/logs/%I.cmd.sock", "StandardError=file:/run/carlos/logs/%I.cmd-err.sock", "WorkingDirectory=/data/instances/%I"}, common...),
		// One interactive session (rootfs Plan 6): the rootfs cmd unit's
		// reach, stdin from the agent's socket, and the tty set of root's
		// files.
		"carlos-instance-rootfs-tty@.service": append([]string{"Type=oneshot", "RemainAfterExit=yes", "TimeoutStartSec=6h5m", "ExecStart=/opt/carlos/carlos instance-exec --rootfs --netlink-scope tty %I", "ExecStopPost=/opt/carlos/carlos instance-exit --rootfs tty %I",
			"RootImage=/run/carlos-control/exe/%I/rootfs/tty/image",
			"BindReadOnlyPaths=/run/carlos-control/exe/%I/rootfs/tty/launch.json:/opt/carlos/launch.json /run/carlos-control/exe/%I/rootfs/tty/resolv.conf:/etc/resolv.conf",
			"BindPaths=/data/instances/%I /run/carlos/instances/%I", "ReadWritePaths=/data/instances/%I /run/carlos/instances/%I", "Slice=carlos-instances-%i.slice",
			"StandardInput=file:/run/carlos/logs/%I.tty.sock", "StandardOutput=journal", "StandardError=journal", "WorkingDirectory=/data/instances/%I"}, common...),
		"carlos-instance-rootfs-probe.service": {"Type=oneshot", "ExecStart=/opt/carlos/carlos instance-probe --rootfs", "RootImage=/run/carlos-control/exe/_probe/rootfs/run/image",
			"BindPaths=/data/instances/_probe /run/carlos/instances/_probe", "ReadWritePaths=/data/instances/_probe /run/carlos/instances/_probe", "StandardOutput=truncate:/run/carlos-control/rootfs-probe.out", "Slice=carlos-instances.slice", "TasksMax=64", "MemoryMax=64M", "CPUQuota=50%", "CPUWeight=50", "IOWeight=50", "User=carlos", "Group=carlos",
			"BindReadOnlyPaths=/run/carlos-control/exe/_probe/rootfs/run/launch.json:/opt/carlos/launch.json /run/carlos-control/exe/_probe/rootfs/run/resolv.conf:/etc/resolv.conf /run/carlos-control/exe/_probe/rootfs/run/box-addrs:/opt/carlos/box-addrs"},
	} {
		u := readUnit(t, name)
		for _, w := range wants {
			if !hasDirective(u, w) {
				t.Errorf("%s lacks %q", name, w)
			}
		}
		if strings.Contains(u, "ExecStopPost=+") {
			t.Errorf("%s uses ExecStopPost=+ (codex R3-2)", name)
		}
		if (name == "carlos-instance-rootfs-cmd@.service" || name == "carlos-instance-rootfs-tty@.service") && strings.Contains(u, "\nSuccessExitStatus=") {
			t.Errorf("%s counts a signal's exit as success", name)
		}
		// Exactly one WorkingDirectory= per tenant template, and none in
		// the probe, whose directory is _probe and whose cwd does not
		// matter: a second line would silently win (#256 D).
		if n := strings.Count(u, "\nWorkingDirectory="); (name != "carlos-instance-rootfs-probe.service" && n != 1) || (name == "carlos-instance-rootfs-probe.service" && n != 0) {
			t.Errorf("%s has %d WorkingDirectory= lines", name, n)
		}
	}
	// The compound-instance templates key nothing by their instance string
	// inside the namespace or anywhere by %i (zero-downtime plan 2 D1).
	for _, name := range []string{"carlos-instance-rootfs-gen@.service", "carlos-instance-rootfs-worker@.service"} {
		for _, d := range directives(readUnit(t, name)) {
			for _, key := range []string{"Slice=", "BindPaths=", "ReadWritePaths=", "StandardOutput=", "RootImage="} {
				if strings.HasPrefix(d, key) {
					t.Errorf("%s carries %q; it belongs in the drop-in", name, d)
				}
			}
			if strings.HasPrefix(d, "BindReadOnlyPaths=") && strings.Contains(d, "/run/carlos-control/exe") {
				t.Errorf("%s binds a per-instance source itself: %q", name, d)
			}
			if strings.Contains(d, "%i") || (strings.Contains(d, "%I") && !strings.HasPrefix(d, "ExecStart=") && !strings.HasPrefix(d, "ExecStopPost=") && !strings.HasPrefix(d, "Description=")) {
				t.Errorf("%s keys %q by its instance string", name, d)
			}
		}
	}
}

// The rootfs cmd template is the rootfs instance template outside its
// named lines (run spec §5.4, codex 4, as TestCmdTemplateEqualsSeedOutsideTheNamedLines
// holds the binary pair): the same uid, namespace, image layout, binds,
// slice and working directory, so a command has exactly the instance's
// reach (C5). Comments and blank lines are free; every directive is
// compared, in order, after the named swaps and the lines only one of the
// two carries (a oneshot has RemainAfterExit= and a start timeout; a
// long-running instance has Restart= and the signal exit statuses).
func TestRootfsCmdTemplateEqualsRootfsOutsideTheNamedLines(t *testing.T) {
	t.Parallel()
	swap := map[string]string{
		"Description=carlos rootfs instance %I": "Description=carlos rootfs instance %I (cmd)",
		"Type=simple":                           "Type=oneshot",
		"ExecStart=/opt/carlos/carlos instance-exec --rootfs --netlink-scope run %I": "ExecStart=/opt/carlos/carlos instance-exec --rootfs --netlink-scope cmd %I",
		"ExecStopPost=/opt/carlos/carlos instance-exit --rootfs run %I":              "ExecStopPost=/opt/carlos/carlos instance-exit --rootfs cmd %I",
		"StandardOutput=file:/run/carlos/logs/%I.run.sock":                           "StandardOutput=file:/run/carlos/logs/%I.cmd.sock",
		"StandardError=inherit":                                 "StandardError=file:/run/carlos/logs/%I.cmd-err.sock",
		"RootImage=/run/carlos-control/exe/%I/rootfs/run/image": "RootImage=/run/carlos-control/exe/%I/rootfs/cmd/image",
		"BindReadOnlyPaths=/run/carlos-control/exe/%I/rootfs/run/launch.json:/opt/carlos/launch.json /run/carlos-control/exe/%I/rootfs/run/resolv.conf:/etc/resolv.conf": "BindReadOnlyPaths=/run/carlos-control/exe/%I/rootfs/cmd/launch.json:/opt/carlos/launch.json /run/carlos-control/exe/%I/rootfs/cmd/resolv.conf:/etc/resolv.conf",
	}
	onlyRun := map[string]bool{"Restart=no": true, "SuccessExitStatus=129 130 141 143": true}
	onlyCmd := map[string]bool{"RemainAfterExit=yes": true, "TimeoutStartSec=6h5m": true}
	lines := func(name string, drop map[string]bool) []string {
		var out []string
		seen := map[string]bool{}
		for _, line := range strings.Split(readUnit(t, name), "\n") {
			line = strings.TrimSpace(line)
			if line == "" || strings.HasPrefix(line, "#") {
				continue
			}
			if drop[line] {
				seen[line] = true
				continue
			}
			out = append(out, line)
		}
		for l := range drop {
			if !seen[l] {
				t.Errorf("%s no longer has %q, which this test names as its own", name, l)
			}
		}
		return out
	}
	run, cmd := lines("carlos-instance-rootfs@.service", onlyRun), lines("carlos-instance-rootfs-cmd@.service", onlyCmd)
	used := map[string]bool{}
	want := make([]string, len(run))
	for i, l := range run {
		if c, ok := swap[l]; ok {
			want[i], used[l] = c, true
			continue
		}
		want[i] = l
	}
	for l := range swap {
		if !used[l] {
			t.Errorf("the rootfs instance template no longer has %q; the table names it as a cmd difference", l)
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
			t.Fatalf("directive %d: rootfs cmd template has %q, want %q (the instance's line with the named swaps)", i, g, w)
		}
	}
}

// The rootfs tty template is the rootfs cmd template outside its named
// lines (rootfs Plan 6, Task 5), as TestTTYTemplateEqualsCmdOutsideTheNamedLines
// holds the binary pair: the same namespace block, binds, slice and working
// directory, stdin from the agent's socket, and root's tty set of files
// (rootfs/tty/ under the exe layout) where the command has its cmd set. The
// image is the app: no tty-app or tty-live is bound.
func TestRootfsTTYTemplateEqualsRootfsCmdOutsideTheNamedLines(t *testing.T) {
	t.Parallel()
	equalOutsideTheNamedLines(t, "carlos-instance-rootfs-cmd@.service", "carlos-instance-rootfs-tty@.service", map[string][]string{
		"Description=carlos rootfs instance %I (cmd)":                                {"Description=carlos rootfs instance %I (tty)"},
		"ExecStart=/opt/carlos/carlos instance-exec --rootfs --netlink-scope cmd %I": {"ExecStart=/opt/carlos/carlos instance-exec --rootfs --netlink-scope tty %I"},
		"ExecStopPost=/opt/carlos/carlos instance-exit --rootfs cmd %I":              {"ExecStopPost=/opt/carlos/carlos instance-exit --rootfs tty %I"},
		"StandardOutput=file:/run/carlos/logs/%I.cmd.sock":                           {"StandardInput=file:/run/carlos/logs/%I.tty.sock", "StandardOutput=journal"},
		"StandardError=file:/run/carlos/logs/%I.cmd-err.sock":                        {"StandardError=journal"},
		"RootImage=/run/carlos-control/exe/%I/rootfs/cmd/image":                      {"RootImage=/run/carlos-control/exe/%I/rootfs/tty/image"},
		"BindReadOnlyPaths=/run/carlos-control/exe/%I/rootfs/cmd/launch.json:/opt/carlos/launch.json /run/carlos-control/exe/%I/rootfs/cmd/resolv.conf:/etc/resolv.conf": {"BindReadOnlyPaths=/run/carlos-control/exe/%I/rootfs/tty/launch.json:/opt/carlos/launch.json /run/carlos-control/exe/%I/rootfs/tty/resolv.conf:/etc/resolv.conf"},
	})
	for _, d := range directives(readUnit(t, "carlos-instance-rootfs-tty@.service")) {
		if strings.Contains(d, "rootfs/cmd/") || strings.Contains(d, "tty-app") || strings.Contains(d, "tty-live") {
			t.Errorf("rootfs tty template names %q: its sources are rootfs/tty/ and the image is the app", d)
		}
	}
}

// Both probes are handed the box's own addresses as a root-owned file at
// /opt/carlos/box-addrs, and the instance templates are not (an instance
// has no business knowing them; the probe tests that they are closed).
func TestOnlyTheProbesBindTheBoxAddressList(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"carlos-instance-probe.service", "carlos-instance-rootfs-probe.service"} {
		if !strings.Contains(readUnit(t, name), ":/opt/carlos/box-addrs") {
			t.Errorf("%s does not bind /opt/carlos/box-addrs", name)
		}
	}
	for _, name := range []string{"carlos-instance@.service", "carlos-instance-gen@.service", "carlos-instance-sidecar@.service", "carlos-instance-cmd@.service", "carlos-instance-tty@.service", "carlos-instance-seed@.service", "carlos-instance-rootfs@.service", "carlos-instance-rootfs-gen@.service", "carlos-instance-rootfs-worker@.service", "carlos-instance-rootfs-cmd@.service", "carlos-instance-rootfs-tty@.service"} {
		if strings.Contains(readUnit(t, name), "box-addrs") {
			t.Errorf("%s binds the box address list", name)
		}
	}
}
