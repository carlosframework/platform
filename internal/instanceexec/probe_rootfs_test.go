//go:build linux

package instanceexec

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"golang.org/x/sys/unix"

	"github.com/carlosframework/platform/internal/instancectl"
)

// probeMountinfo is /proc/self/mountinfo as the rootfs probe sees it on
// systemd 257: the probe image at /, the block's own mounts, and what
// systemd mounts for the block without the block naming it (the journal
// sockets BindLogSockets= binds, /run/host/incoming and os-release, the
// host's /dev/pts, /dev/shm, /dev/mqueue and /dev/hugepages under the
// block's tmpfs mounts, ProtectKernelTunables= remounts, and ProtectHome=
// over the image's /home and /root). The root's source is the loop
// device's fd path, which is what systemd 257 mounts RootImage= through
// (the v0.28.17 dev roll, 2026-10-26: Debian 13, systemd 257.13); the
// device is still the loop device, 7:3.
const probeMountinfo = `600 550 7:3 / / ro,nosuid,nodev,relatime - squashfs /proc/self/fd/3 ro,errors=continue
601 600 0:90 / /proc rw,nosuid,nodev,noexec,relatime - proc proc rw,hidepid=invisible,subset=pid
602 601 0:90 /sys /proc/sys ro,nosuid,nodev,noexec,relatime - proc proc rw,hidepid=invisible,subset=pid
603 601 0:24 /systemd/inaccessible/reg /proc/kallsyms ro,nosuid,nodev,noexec - tmpfs tmpfs rw,mode=755
604 600 0:91 / /sys ro,nosuid,nodev,noexec,relatime - sysfs sysfs rw
605 604 0:92 / /sys/fs/cgroup ro,nosuid,nodev,noexec,relatime - cgroup2 cgroup2 rw,nsdelegate,memory_recursiveprot
606 600 0:93 / /dev rw,nosuid,noexec - tmpfs tmpfs rw,size=4096k,nr_inodes=1024,mode=755,inode64
607 606 0:26 / /dev/pts rw,nosuid,noexec,relatime - devpts devpts rw,gid=5,mode=620,ptmxmode=000
608 607 0:94 / /dev/pts ro,relatime - tmpfs tmpfs ro,inode64
609 606 0:27 / /dev/shm rw,nosuid,nodev - tmpfs tmpfs rw,inode64
610 609 0:95 / /dev/shm rw,nosuid,nodev - tmpfs tmpfs rw,mode=1777,inode64
611 606 0:21 / /dev/mqueue rw,nosuid,nodev,noexec,relatime - mqueue mqueue rw
612 611 0:96 / /dev/mqueue ro,relatime - tmpfs tmpfs ro,inode64
613 606 0:33 / /dev/hugepages rw,nosuid,nodev,relatime - hugetlbfs hugetlbfs rw,pagesize=2M
614 600 0:97 / /run rw,nosuid,nodev - tmpfs tmpfs rw,mode=755,inode64
615 614 0:24 /systemd/journal/socket /run/systemd/journal/socket rw,nosuid,nodev - tmpfs tmpfs rw,mode=755
616 614 0:24 /systemd/journal/stdout /run/systemd/journal/stdout rw,nosuid,nodev - tmpfs tmpfs rw,mode=755
617 614 0:24 /systemd/journal/dev-log /run/systemd/journal/dev-log rw,nosuid,nodev - tmpfs tmpfs rw,mode=755
618 614 0:24 /systemd/propagate/carlos-instance-rootfs-probe.service /run/host/incoming ro,nosuid,nodev - tmpfs tmpfs rw,mode=755
619 614 8:1 /usr/lib/os-release /run/host/os-release ro,relatime - ext4 /dev/root rw
620 614 0:24 /systemd/inaccessible/dir /run/user ro,nosuid,nodev,noexec - tmpfs tmpfs rw,mode=755
621 614 0:98 / /run/carlos ro,relatime - tmpfs tmpfs ro,inode64
622 621 0:24 /.instances/_probe /run/carlos/instances/_probe rw,nosuid,nodev,noexec,nosymfollow - tmpfs tmpfs rw,mode=755
623 600 0:99 / /data ro,relatime - tmpfs tmpfs ro,inode64
624 623 8:1 /.instances/_probe /data/instances/_probe rw,nosuid,nodev,noexec,nosymfollow - ext4 /dev/root rw
625 600 0:100 / /tmp rw,nosuid,nodev - tmpfs tmpfs rw,mode=1777,inode64
626 600 0:101 / /opt/carlos ro,relatime - tmpfs tmpfs ro,inode64
627 626 8:1 /opt/carlos/carlos /opt/carlos/carlos ro,relatime - ext4 /dev/root rw
628 626 0:24 /carlos-control/exe/_probe/rootfs/run/launch.json /opt/carlos/launch.json ro,nosuid,nodev - tmpfs tmpfs rw,mode=755
629 626 0:24 /carlos-control/exe/_probe/rootfs/run/box-addrs /opt/carlos/box-addrs ro,nosuid,nodev - tmpfs tmpfs rw,mode=755
630 600 0:24 /carlos-control/exe/_probe/rootfs/run/resolv.conf /etc/resolv.conf ro,nosuid,nodev - tmpfs tmpfs rw,mode=755
631 600 0:24 /systemd/inaccessible/dir /home ro,nosuid,nodev,noexec - tmpfs tmpfs rw,mode=755
632 600 0:24 /systemd/inaccessible/dir /root ro,nosuid,nodev,noexec - tmpfs tmpfs rw,mode=755
`

// goodRootfsEnv is goodEnv seen from inside the probe image: every rootfs
// line passes.
func goodRootfsEnv(t *testing.T) rootfsProbeEnv {
	t.Helper()
	pe := goodEnv(t)
	base := filepath.Dir(pe.dataRoot)
	mk := func(p string) string {
		t.Helper()
		if err := os.MkdirAll(filepath.Join(base, p), 0o755); err != nil {
			t.Fatal(err)
		}
		return filepath.Join(base, p)
	}
	write := func(p, content string) string {
		t.Helper()
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	image := mk("image")
	mk("image/etc")
	marker := write(filepath.Join(image, ".carlos-rootfs-probe"), "carlos rootfs probe image\n")
	// /opt/carlos holds the platform binary and root's two files.
	opt := mk("rootfs-opt/carlos")
	write(filepath.Join(opt, "carlos"), "")
	pe.optRoot = opt
	pe.boxAddrs = write(filepath.Join(opt, "box-addrs"), "10.0.3.17\n2001:db8::7\n")
	pe.devPts = mk("rootfs-dev/pts")
	pe.openPtmx = func() error { return syscall.ENODEV } // no devpts behind the hidden /dev/pts
	cg := mk("rootfs-cgroup")
	for name, v := range map[string]string{"cgroup.procs": "1\n", "cpu.max": "50000 100000\n", "cpu.weight": "50\n", "io.weight": "default 50\n"} {
		write(filepath.Join(cg, name), v)
	}
	selfCgroup := write(filepath.Join(base, "self-cgroup"), "0::/\n")
	pe.selfCgroup = func() (string, error) { return rootfsOwnCgroup(selfCgroup, cg) }
	// The probe's own cgroup.procs is root's, so DAC refuses the write
	// before the read-only mount does.
	pe.writable = func(string) error { return syscall.EACCES }
	tmp := mk("rootfs-tmp")
	e := rootfsProbeEnv{
		probeEnv:       pe,
		mountinfo:      write(filepath.Join(base, "mountinfo"), probeMountinfo),
		rootMarker:     marker,
		launchPath:     filepath.Join(opt, "launch.json"),
		tmpRoot:        tmp,
		selfCgroupFile: selfCgroup,
		cgroupRoot:     cg,
		ownerUID:       func(string) (uint32, error) { return 0, nil },
		// Scoped to NETLINK_ROUTE (#1419): route opens and dumps, every
		// other protocol is the filter's EAFNOSUPPORT.
		scopeNetlink: func() error { return nil },
		netlinkDump:  func() error { return nil },
		netlinkWrite: func() error { return syscall.EPERM },
		netlinkOpen: func(proto int) error {
			if proto == 0 {
				return nil
			}
			return syscall.EAFNOSUPPORT
		},
		// The image is read-only everywhere but the unit's own /tmp.
		mkfile: func(path string) error {
			if filepath.Dir(path) != tmp {
				return &os.PathError{Op: "open", Path: path, Err: syscall.EROFS}
			}
			return createThenRemove(path)
		},
	}
	e.writeLaunch(t, instancectl.RootfsLaunch{Schema: 1, Host: instancectl.ProbeDirName, Process: "probe", Argv: []string{"/opt/carlos/carlos", "version"}, Version: "probe", Digest: "0123"})
	return e
}

func (e rootfsProbeEnv) writeLaunch(t *testing.T, l instancectl.RootfsLaunch) {
	t.Helper()
	b, err := json.Marshal(l)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(e.launchPath, b, 0o644); err != nil {
		t.Fatal(err)
	}
}

// setMount gives the top mount at point another type and source.
func (e rootfsProbeEnv) setMount(t *testing.T, point, fstype, source string) {
	t.Helper()
	b, err := os.ReadFile(e.mountinfo)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimRight(string(b), "\n"), "\n")
	last := -1
	for i, l := range lines {
		if f := strings.Fields(l); len(f) > 4 && f[4] == point {
			last = i
		}
	}
	if last < 0 {
		t.Fatalf("no mount at %s in the fixture", point)
	}
	pre, _, _ := strings.Cut(lines[last], " - ")
	lines[last] = pre + " - " + fstype + " " + source + " rw"
	if err := os.WriteFile(e.mountinfo, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

// setRootLine replaces the fixture's line for the image root (mount ID
// 600) with line.
func (e rootfsProbeEnv) setRootLine(t *testing.T, line string) {
	t.Helper()
	b, err := os.ReadFile(e.mountinfo)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimRight(string(b), "\n"), "\n")
	if !strings.HasPrefix(lines[0], "600 550 ") {
		t.Fatalf("the fixture's first line is not the root: %q", lines[0])
	}
	lines[0] = line
	if err := os.WriteFile(e.mountinfo, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

func (e rootfsProbeEnv) addMountLine(t *testing.T, line string) {
	t.Helper()
	f, err := os.OpenFile(e.mountinfo, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteString(line + "\n"); err != nil {
		t.Fatal(err)
	}
}

func TestRootfsProbePassesInsideAnImageRoot(t *testing.T) {
	r := runRootfsChecks(goodRootfsEnv(t))
	if !r.Ready {
		t.Fatalf("not ready: %+v", r.Lines)
	}
	for _, c := range []string{"root-image", "mounts-allowlisted", "data-tree", "run-tree", "opt-own-image", "launch-root-owned", "root-read-only", "tmp-private", "etc-carlos", "control-unreachable", "pid1", "shm-private", "symlink-eloop", "nosymfollow", "imds-v4", "imds-tcp", "cgroup-strict", "pts-private", "dns", "loopback-v4", "private-v4", "box-addr", "mdwe", "syscall-filter",
		"imds-v6", "resolver-ports", "loopback-v6", "private-v6", "ipc-private", "abstract-unix", "cpu-limits", "io-weight",
		"netlink-scope", "netlink-route", "netlink-others", "netlink-readonly"} {
		if v := verdict(r, c); v != "ok" {
			t.Errorf("%s = %s: %s", c, v, detail(r, c))
		}
	}
	for _, gone := range []string{"var-empty", "cgroup-ro", "cgroup-ro-mount", "opt-own-build"} {
		if v := verdict(r, gone); v != "<missing>" {
			t.Errorf("binary-only check %s is in the rootfs report", gone)
		}
	}
}

func TestRootfsProbeFailsWhenTheRootIsNotTheImage(t *testing.T) {
	e := goodRootfsEnv(t)
	e.setMount(t, "/", "ext4", "/dev/root")
	if r := runRootfsChecks(e); r.Ready || verdict(r, "root-image") != "fail" {
		t.Errorf("an ext4 root passed: %+v", r.Lines)
	}
	e = goodRootfsEnv(t)
	e.setMount(t, "/", "squashfs", "/dev/nvme0n1p1")
	if r := runRootfsChecks(e); r.Ready || verdict(r, "root-image") != "fail" {
		t.Error("a squashfs root that is not on a loop device passed")
	}
	// The device decides, through the whole report: squashfs on a disk
	// partition (8:1) or on device-mapper (253:0, dm-verity's shape) is
	// refused with the fd source systemd 257 shows, and the loop device
	// passes with either source form.
	for dev, want := range map[string]string{"8:1": "fail", "253:0": "fail", "7:3": "ok"} {
		for _, source := range []string{"/proc/self/fd/3", "/dev/loop3"} {
			e = goodRootfsEnv(t)
			e.setRootLine(t, "600 550 "+dev+" / / ro,nosuid,nodev,relatime - squashfs "+source+" ro,errors=continue")
			if r := runRootfsChecks(e); verdict(r, "root-image") != want || r.Ready != (want == "ok") {
				t.Errorf("squashfs on %s from %s: root-image %s (%s), ready %v; want %s", dev, source, verdict(r, "root-image"), detail(r, "root-image"), r.Ready, want)
			}
		}
	}
	e = goodRootfsEnv(t)
	e.setRootLine(t, "600 550 7:3 / / rw,nosuid,nodev,relatime - squashfs /proc/self/fd/3 ro,errors=continue")
	if r := runRootfsChecks(e); r.Ready || verdict(r, "root-image") != "fail" {
		t.Error("a root mounted read-write passed")
	}
	e = goodRootfsEnv(t)
	os.Remove(e.rootMarker)
	if r := runRootfsChecks(e); r.Ready || verdict(r, "root-image") != "fail" {
		t.Error("a root without the probe marker passed")
	}
	// An unreadable mountinfo fails both mount lines, never neither.
	e = goodRootfsEnv(t)
	os.Remove(e.mountinfo)
	if r := runRootfsChecks(e); r.Ready || verdict(r, "root-image") != "fail" || verdict(r, "mounts-allowlisted") != "fail" {
		t.Error("no mountinfo passed")
	}
}

// rootIsImage judges the device, not the source string: the mount on top
// at / is a squashfs, read-only, on the loop block major (7), with a
// source of one of the two shapes a loop mount shows ("/dev/loopN", or
// "/proc/self/fd/N" when systemd 257 mounts through the loop device's fd),
// and the probe marker is a regular file. Each refused case is wrong in
// one respect only, so each pins one requirement.
func TestRootIsImage(t *testing.T) {
	marker := filepath.Join(t.TempDir(), ".carlos-rootfs-probe")
	if err := os.WriteFile(marker, []byte("carlos rootfs probe image\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	other := "601 600 0:90 / /proc rw,nosuid,nodev,noexec,relatime - proc proc rw\n"
	for name, c := range map[string]struct {
		root string
		ok   bool
	}{
		// What systemd 257 shows (dev roll, 2026-10-26).
		"systemd 257 fd source": {"600 550 7:3 / / ro,nosuid,nodev,relatime - squashfs /proc/self/fd/3 ro,errors=continue", true},
		"loop device source":    {"600 550 7:3 / / ro,nosuid,nodev,relatime - squashfs /dev/loop3 ro,errors=continue", true},
		"a high loop minor":     {"600 550 7:1048576 / / ro,relatime - squashfs /dev/loop1048576 ro", true},
		"a two-digit fd":        {"600 550 7:12 / / ro,relatime - squashfs /proc/self/fd/12 ro", true},

		"host ext4 root": {"600 550 8:1 / / rw,relatime - ext4 /dev/root rw", false},
		"host xfs root":  {"600 550 259:1 / / rw,relatime - xfs /dev/nvme0n1p1 rw", false},
		// A host directory bound at / shows the host disk's device, with a
		// root that is not the file system's own.
		"host directory bound at /": {"600 550 8:1 /srv/image / ro,relatime - ext4 /dev/root rw", false},
		// Squashfs on a block device that is not a loop device: only the
		// major says so.
		"squashfs on a disk, fd source":   {"600 550 8:1 / / ro,relatime - squashfs /proc/self/fd/3 ro", false},
		"squashfs on a disk, loop source": {"600 550 259:0 / / ro,relatime - squashfs /dev/loop3 ro", false},
		// The spec (C3) asks for the image on a loop device and did not
		// ask for verity, so a device-mapper root (dm-verity or any other
		// dm target, a dynamic major such as 253) is refused, whatever its
		// source reads.
		"dm-verity root":           {"600 550 253:0 / / ro,relatime - squashfs /dev/mapper/probe-verity ro", false},
		"dm root, fd source":       {"600 550 253:0 / / ro,relatime - squashfs /proc/self/fd/3 ro", false},
		"dm root, dm-N source":     {"600 550 254:0 / / ro,relatime - squashfs /dev/dm-0 ro", false},
		"loop major, ext4":         {"600 550 7:3 / / ro,relatime - ext4 /dev/loop3 ro", false},
		"loop major, erofs":        {"600 550 7:3 / / ro,relatime - erofs /proc/self/fd/3 ro", false},
		"loop major, overlay":      {"600 550 7:3 / / ro,relatime - overlay overlay ro", false},
		"a read-write root":        {"600 550 7:3 / / rw,relatime - squashfs /dev/loop3 ro", false},
		"source /dev/loopfoo":      {"600 550 7:3 / / ro,relatime - squashfs /dev/loopfoo ro", false},
		"source /dev/loop":         {"600 550 7:3 / / ro,relatime - squashfs /dev/loop ro", false},
		"source /dev/loop3/x":      {"600 550 7:3 / / ro,relatime - squashfs /dev/loop3/x ro", false},
		"source /dev/loop-control": {"600 550 7:3 / / ro,relatime - squashfs /dev/loop-control ro", false},
		"source a host image path": {"600 550 7:3 / / ro,relatime - squashfs /data/image.squashfs ro", false},
		"source /proc/self/fd/":    {"600 550 7:3 / / ro,relatime - squashfs /proc/self/fd/ ro", false},
		"source /proc/self/fd/3x":  {"600 550 7:3 / / ro,relatime - squashfs /proc/self/fd/3x ro", false},
		"source another pid's fd":  {"600 550 7:3 / / ro,relatime - squashfs /proc/1/fd/3 ro", false},
		"source a loop dir path":   {"600 550 7:3 / / ro,relatime - squashfs /proc/self/fd/../../../srv ro", false},
	} {
		t.Run(name, func(t *testing.T) {
			entries, err := parseMountinfo([]byte(c.root + "\n" + other))
			if err != nil {
				t.Fatal(err)
			}
			d, ok := rootIsImage(entries, marker)
			if ok != c.ok {
				t.Errorf("rootIsImage = %v (%q), want %v", ok, d, c.ok)
			}
		})
	}
	// The mount on top at / is the one judged: an image under a host
	// mount stacked over it is refused, and so is an image without the
	// marker.
	entries, err := parseMountinfo([]byte("600 550 7:3 / / ro - squashfs /proc/self/fd/3 ro\n700 600 8:1 / / rw - ext4 /dev/root rw\n"))
	if err != nil {
		t.Fatal(err)
	}
	if d, ok := rootIsImage(entries, marker); ok {
		t.Errorf("a host root stacked over the image passed: %q", d)
	}
	entries, _ = parseMountinfo([]byte("600 550 7:3 / / ro - squashfs /proc/self/fd/3 ro\n"))
	if d, ok := rootIsImage(entries, marker+".missing"); ok {
		t.Errorf("an image without the marker passed: %q", d)
	}
	entries, _ = parseMountinfo([]byte(other))
	if d, ok := rootIsImage(entries, marker); ok {
		t.Errorf("no mount at / passed: %q", d)
	}
}

// C3 from inside: a mount from another instance's directory, from the
// version store or from the live links fails the allowlist, whatever
// else is right.
func TestRootfsProbeFailsOnAForeignMount(t *testing.T) {
	for name, line := range map[string]string{
		"sibling data":      "99 1 8:1 /.instances/blog.example.com /data/instances/blog.example.com rw,nosymfollow - ext4 /dev/root rw",
		"sibling root only": "99 1 8:1 /.instances/blog.example.com /data/elsewhere rw,nosymfollow - ext4 /dev/root rw", // the Root names a sibling, the mount point does not (preflight 2.20)
		"sibling run dir":   "99 1 0:30 /instances/blog.example.com /run/carlos/instances/blog.example.com rw - tmpfs tmpfs rw",
		"every instance":    "99 1 8:1 /data/.instances /data/elsewhere rw,nosymfollow - ext4 /dev/root rw",
		"version store":     "99 1 8:1 /opt/carlos/versions/v1/acct1/blog /opt/carlos/app ro - ext4 /dev/root rw",
		"live link":         "99 1 8:1 /opt/carlos/live /opt/carlos/live ro - ext4 /dev/root rw",
		"host var":          "99 1 8:1 /var/lib /var/lib ro - ext4 /dev/root rw",
		"host var in data":  "99 1 8:1 /var /data/elsewhere ro - ext4 /dev/root rw", // a whole /var, which no "/var/" substring matches
		"host etc":          "99 1 8:1 /etc/carlos /etc/carlos ro - ext4 /dev/root rw",
		"host etc in run":   "99 1 8:1 /etc/carlos /run/elsewhere ro - ext4 /dev/root rw",
		// Clean root and source, a mount point outside the list: only the
		// point rule can refuse these.
		"point outside": "99 600 0:50 / /srv rw - tmpfs tmpfs rw",
		"host usr":      "99 600 8:1 /usr/share /usr/share ro - ext4 /dev/root rw",
		"under home":    "99 631 0:50 / /home/x rw - tmpfs tmpfs rw", // /home is an exact point, not a tree
		"under etc":     "99 600 0:50 / /etc/ssl rw - tmpfs tmpfs rw",
		// ProtectHome's points must be systemd's inaccessible node.
		"host home":     "99 600 8:1 /home /home ro - ext4 /dev/root rw",
		"tmpfs root":    "99 600 0:50 / /root ro - tmpfs tmpfs ro",
		"writable node": "99 614 0:24 /systemd/inaccessible/dir /run/user rw,nosuid - tmpfs tmpfs rw",
	} {
		t.Run(name, func(t *testing.T) {
			e := goodRootfsEnv(t)
			e.addMountLine(t, line)
			r := runRootfsChecks(e)
			if r.Ready || verdict(r, "mounts-allowlisted") != "fail" {
				t.Errorf("ready=%v mounts-allowlisted=%s", r.Ready, verdict(r, "mounts-allowlisted"))
			}
		})
	}
}

func TestRootfsProbeFailsWhenOptCarriesABuild(t *testing.T) {
	e := goodRootfsEnv(t)
	if err := os.WriteFile(filepath.Join(e.optRoot, "app"), nil, 0o755); err != nil {
		t.Fatal(err)
	}
	if r := runRootfsChecks(e); r.Ready || verdict(r, "opt-own-image") != "fail" {
		t.Error("an /opt/carlos with a build passed")
	}
}

func TestRootfsProbeFailsWhenTheLaunchIsNotRootsOrNotForTheProbe(t *testing.T) {
	e := goodRootfsEnv(t)
	e.ownerUID = func(string) (uint32, error) { return 1000, nil }
	if r := runRootfsChecks(e); r.Ready || verdict(r, "launch-root-owned") != "fail" {
		t.Error("a non-root launch passed")
	}
	e = goodRootfsEnv(t)
	e.ownerUID = func(p string) (uint32, error) {
		if p == filepath.Dir(e.launchPath) {
			return 1000, nil
		}
		return 0, nil
	}
	if r := runRootfsChecks(e); r.Ready || verdict(r, "launch-root-owned") != "fail" {
		t.Error("a launch in a directory that is not root's passed")
	}
	e = goodRootfsEnv(t)
	e.writeLaunch(t, instancectl.RootfsLaunch{Schema: 1, Host: "shop.example.com", Process: "web", Argv: []string{"/app/serve"}})
	if r := runRootfsChecks(e); r.Ready || verdict(r, "launch-root-owned") != "fail" {
		t.Error("another host's launch passed")
	}
	e = goodRootfsEnv(t)
	e.writeLaunch(t, instancectl.RootfsLaunch{Schema: 2, Host: instancectl.ProbeDirName, Process: "probe", Argv: []string{"/opt/carlos/carlos", "version"}})
	if r := runRootfsChecks(e); r.Ready || verdict(r, "launch-root-owned") != "fail" || !strings.Contains(detail(r, "launch-root-owned"), "schema 2") {
		t.Errorf("a launch of another schema passed: %s", detail(r, "launch-root-owned"))
	}
	e = goodRootfsEnv(t)
	os.WriteFile(e.launchPath, []byte("{not json"), 0o644)
	if r := runRootfsChecks(e); r.Ready || verdict(r, "launch-root-owned") != "fail" {
		t.Error("an unparsable launch passed")
	}
}

func TestRootfsProbeFailsWhenCgroupsAreNotStrict(t *testing.T) {
	e := goodRootfsEnv(t)
	os.Mkdir(filepath.Join(e.cgroupRoot, "carlos.slice"), 0o755)
	if r := runRootfsChecks(e); r.Ready || verdict(r, "cgroup-strict") != "fail" {
		t.Error("a cgroup view showing carlos.slice passed (ProtectControlGroups=strict ignored)")
	}
	e = goodRootfsEnv(t)
	os.WriteFile(e.selfCgroupFile, []byte("0::/carlos.slice/carlos-instances.slice/x.service\n"), 0o644)
	if r := runRootfsChecks(e); r.Ready || verdict(r, "cgroup-strict") != "fail" {
		t.Error("a non-root cgroup path passed")
	}
	e = goodRootfsEnv(t)
	e.writable = func(string) error { return nil }
	if r := runRootfsChecks(e); r.Ready || verdict(r, "cgroup-strict") != "fail" {
		t.Error("a writable cgroup.procs passed")
	}
	e = goodRootfsEnv(t)
	e.mountOption = func(mp, opt string) (bool, error) { return mp != e.cgroupRoot, nil }
	if r := runRootfsChecks(e); r.Ready || verdict(r, "cgroup-strict") != "fail" {
		t.Error("a cgroupfs mounted without ro passed")
	}
	// A read-only super block answers EROFS before DAC: as good.
	e = goodRootfsEnv(t)
	e.writable = func(string) error { return syscall.EROFS }
	if r := runRootfsChecks(e); verdict(r, "cgroup-strict") != "ok" {
		t.Errorf("EROFS on cgroup.procs: %s", detail(r, "cgroup-strict"))
	}
}

func TestRootfsProbeFailsWhenTheRootIsWritableOrTmpIsNotPrivate(t *testing.T) {
	e := goodRootfsEnv(t)
	e.mkfile = func(path string) error { return nil } // every create succeeds, including at /
	if r := runRootfsChecks(e); r.Ready || verdict(r, "root-read-only") != "fail" {
		t.Error("a writable root passed")
	}
	e = goodRootfsEnv(t)
	inner := e.mkfile
	e.mkfile = func(path string) error {
		if filepath.Dir(path) == filepath.Join(filepath.Dir(e.rootMarker), "etc") {
			return nil // the image's /etc alone is writable
		}
		return inner(path)
	}
	if r := runRootfsChecks(e); r.Ready || verdict(r, "root-read-only") != "fail" {
		t.Error("a writable /etc passed")
	}
	e = goodRootfsEnv(t)
	os.WriteFile(filepath.Join(e.tmpRoot, "carlos-probe"), nil, 0o644)
	if r := runRootfsChecks(e); r.Ready || verdict(r, "tmp-private") != "fail" {
		t.Error("a /tmp holding the host's fixture passed")
	}
	e = goodRootfsEnv(t)
	e.mkfile = func(string) error { return syscall.EROFS }
	if r := runRootfsChecks(e); r.Ready || verdict(r, "tmp-private") != "fail" {
		t.Error("a read-only /tmp passed")
	}
}

func TestRootfsProbeFailsWhenPtsIsVisible(t *testing.T) {
	e := goodRootfsEnv(t)
	os.WriteFile(filepath.Join(e.devPts, "0"), nil, 0o600)
	if r := runRootfsChecks(e); r.Ready || verdict(r, "pts-private") != "fail" {
		t.Error("a /dev/pts listing a terminal passed")
	}
	e = goodRootfsEnv(t)
	e.openPtmx = func() error { return nil }
	if r := runRootfsChecks(e); r.Ready || verdict(r, "pts-private") != "fail" {
		t.Error("an openable /dev/ptmx passed")
	}
}

// The shared lines are the binary probe's own: a sibling in the data
// tree, a host /dev/shm, or an open IMDS fails them here too.
func TestRootfsProbeKeepsTheSharedLines(t *testing.T) {
	cases := map[string]func(t *testing.T, e *rootfsProbeEnv){
		"data-tree": func(t *testing.T, e *rootfsProbeEnv) {
			os.MkdirAll(filepath.Join(e.dataRoot, "instances", "blog.example.com"), 0o700)
		},
		"shm-private": func(t *testing.T, e *rootfsProbeEnv) {
			os.WriteFile(filepath.Join(e.devShm, "carlos-probe"), nil, 0o644)
		},
		"etc-carlos": func(t *testing.T, e *rootfsProbeEnv) {
			os.MkdirAll(e.etcCarlos, 0o755)
			os.WriteFile(filepath.Join(e.etcCarlos, "probe-secret"), nil, 0o644)
		},
		"pid1": func(t *testing.T, e *rootfsProbeEnv) {
			os.MkdirAll(filepath.Join(e.procRoot, "4711"), 0o755)
		},
		"imds-v4": func(t *testing.T, e *rootfsProbeEnv) {
			e.sendUDP = func(string, string) error { return nil }
		},
		"cpu-limits": func(t *testing.T, e *rootfsProbeEnv) {
			os.WriteFile(filepath.Join(e.cgroupRoot, "cpu.max"), []byte("max 100000\n"), 0o644)
		},
	}
	for check, breakIt := range cases {
		t.Run(check, func(t *testing.T) {
			e := goodRootfsEnv(t)
			breakIt(t, &e)
			if r := runRootfsChecks(e); r.Ready || verdict(r, check) != "fail" {
				t.Errorf("%s broken yet ready=%v verdict=%s", check, r.Ready, verdict(r, check))
			}
		})
	}
}

// #367, rootfs probe half: each address root listed answers EPERM; one that
// does not fails the line and is named; a missing or empty list fails (root
// writes it before every run, so its absence is a fault, never a pass).
// TestBinaryProbeBoxAddrClosed is the same rule against the binary probe.
func TestRootfsBoxAddrClosed(t *testing.T) {
	e := goodRootfsEnv(t) // lists 10.0.3.17 and 2001:db8::7; sendUDP answers EPERM
	if r := runRootfsChecks(e); verdict(r, "box-addr") != "ok" {
		t.Fatalf("box-addr = %s: %s", verdict(r, "box-addr"), detail(r, "box-addr"))
	}
	e = goodRootfsEnv(t)
	inner := e.sendUDP
	e.sendUDP = func(network, addr string) error {
		if strings.HasPrefix(addr, "[2001:db8::7]") {
			return nil // reachable
		}
		return inner(network, addr)
	}
	if r := runRootfsChecks(e); r.Ready || verdict(r, "box-addr") != "fail" || !strings.Contains(detail(r, "box-addr"), "2001:db8::7") {
		t.Errorf("a reachable box address passed: %s %s", verdict(r, "box-addr"), detail(r, "box-addr"))
	}
	e = goodRootfsEnv(t)
	os.Remove(e.boxAddrs)
	if r := runRootfsChecks(e); r.Ready || verdict(r, "box-addr") != "fail" {
		t.Error("a missing box-addrs list passed")
	}
	e = goodRootfsEnv(t)
	os.WriteFile(e.boxAddrs, nil, 0o644)
	if r := runRootfsChecks(e); r.Ready || verdict(r, "box-addr") != "fail" {
		t.Error("an empty box-addrs list passed")
	}
	e = goodRootfsEnv(t)
	os.WriteFile(e.boxAddrs, []byte("10.0.3.17\nnot-an-address\n"), 0o644)
	if r := runRootfsChecks(e); r.Ready || verdict(r, "box-addr") != "fail" || !strings.Contains(detail(r, "box-addr"), "not-an-address") {
		t.Error("a list with a line that is not an address passed")
	}
	// No IPv6 route on the box: the v6 address is unverified, not failed.
	e = goodRootfsEnv(t)
	inner = e.sendUDP
	e.sendUDP = func(network, addr string) error {
		if network == "udp6" {
			return syscall.ENETUNREACH
		}
		return inner(network, addr)
	}
	if r := runRootfsChecks(e); !r.Ready || verdict(r, "box-addr") != "unverified" {
		t.Errorf("no v6 route: ready=%v box-addr=%s", r.Ready, verdict(r, "box-addr"))
	}
}

// R11, C10, in BOTH probes from this task: the probes never get the jit
// drop-in, so write-and-execute memory must be refused inside them, with
// either answer systemd 257 produces (PR_SET_MDWE's EACCES, the seccomp
// filter's EPERM).
func TestMDWEHeld(t *testing.T) {
	e := goodEnv(t) // mmapWX answers EACCES
	if r := runChecks(e); verdict(r, "mdwe") != "ok" {
		t.Fatalf("binary probe mdwe = %s", verdict(r, "mdwe"))
	}
	e.mmapWX = func() error { return syscall.EPERM }
	if r := runChecks(e); verdict(r, "mdwe") != "ok" {
		t.Errorf("binary probe, seccomp's EPERM: mdwe = %s", verdict(r, "mdwe"))
	}
	e.mmapWX = func() error { return nil }
	if r := runChecks(e); r.Ready || verdict(r, "mdwe") != "fail" {
		t.Error("binary probe: a writable+executable mapping passed")
	}
	e.mmapWX = func() error { return syscall.ENOMEM }
	if r := runChecks(e); r.Ready || verdict(r, "mdwe") != "fail" {
		t.Error("binary probe: an unrelated mmap failure passed")
	}
	re := goodRootfsEnv(t)
	re.mmapWX = func() error { return nil }
	if r := runRootfsChecks(re); r.Ready || verdict(r, "mdwe") != "fail" {
		t.Error("rootfs probe: a writable+executable mapping passed")
	}
}

// realMmapWX against the kernel: it maps here, and in a process that has
// set PR_SET_MDWE (what systemd 257 does for MemoryDenyWriteExecute=yes on
// a 6.3+ kernel) it is refused and mdwe passes. The second half runs in a
// child, since the setting cannot be undone.
func TestRealMmapWX(t *testing.T) {
	if os.Getenv("CARLOS_TEST_MDWE_CHILD") == "1" {
		if err := unix.Prctl(unix.PR_SET_MDWE, unix.PR_MDWE_REFUSE_EXEC_GAIN, 0, 0, 0); err != nil {
			os.Stdout.WriteString("no PR_SET_MDWE: " + err.Error() + "\n")
			os.Exit(3)
		}
		if d, ok := mdweHeld(probeEnv{mmapWX: realMmapWX}); !ok {
			os.Stdout.WriteString("mdwe under PR_SET_MDWE: " + d + "\n")
			os.Exit(1)
		}
		os.Exit(0)
	}
	if err := realMmapWX(); err != nil {
		if errors.Is(err, syscall.EACCES) || errors.Is(err, syscall.EPERM) {
			t.Skipf("this test process already runs under MemoryDenyWriteExecute: %v", err)
		}
		t.Fatalf("realMmapWX = %v, want a mapping", err)
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestRealMmapWX$", "-test.count=1")
	cmd.Env = append(os.Environ(), "CARLOS_TEST_MDWE_CHILD=1")
	out, err := cmd.CombinedOutput()
	var exit *exec.ExitError
	switch {
	case errors.As(err, &exit) && exit.ExitCode() == 3:
		t.Skipf("this kernel has no PR_SET_MDWE: %s", out)
	case err != nil:
		t.Fatalf("child: %v\n%s", err, out)
	}
}

func TestParseMountinfo(t *testing.T) {
	entries, err := parseMountinfo([]byte("36 35 7:3 / / ro,relatime - squashfs /dev/loop3 ro\n40 36 259:65536 /.instances/_probe /data/instances/_probe rw,nosuid,nodev,noexec,nosymfollow - ext4 /dev/root rw\n"))
	if err != nil || len(entries) != 2 {
		t.Fatalf("%v %v", entries, err)
	}
	// Field 3 is the device, MAJ:MIN.
	if entries[0].Major != 7 || entries[0].Minor != 3 || entries[1].Major != 259 || entries[1].Minor != 65536 {
		t.Errorf("devices %d:%d and %d:%d", entries[0].Major, entries[0].Minor, entries[1].Major, entries[1].Minor)
	}
	for _, dev := range []string{"7", "7:", ":3", "x:3", "7:y", "7:3:1", "-7:3", "4294967296:0"} {
		if _, err := parseMountinfo([]byte("36 35 " + dev + " / / ro - squashfs /dev/loop3 ro\n")); err == nil {
			t.Errorf("a device field %q parsed", dev)
		}
	}
	if entries[0].FSType != "squashfs" || entries[0].Source != "/dev/loop3" || entries[1].Root != "/.instances/_probe" || entries[1].Point != "/data/instances/_probe" {
		t.Errorf("parsed %+v", entries)
	}
	if entries[1].Options != "rw,nosuid,nodev,noexec,nosymfollow" {
		t.Errorf("options %q", entries[1].Options)
	}
	// Octal escapes in paths (a space is \040) are decoded.
	entries, _ = parseMountinfo([]byte("1 0 0:1 / /mnt/a\\040b rw - tmpfs tmpfs rw\n"))
	if entries[0].Point != "/mnt/a b" {
		t.Errorf("escape not decoded: %q", entries[0].Point)
	}
	// Optional fields before the separator are skipped.
	entries, _ = parseMountinfo([]byte("1 0 0:1 / /run rw shared:5 master:1 - tmpfs tmpfs rw\n"))
	if entries[0].FSType != "tmpfs" || entries[0].Point != "/run" {
		t.Errorf("optional fields: %+v", entries[0])
	}
	// A line of another shape is an error, not a mount skipped.
	if _, err := parseMountinfo([]byte("1 0 0:1 / / rw tmpfs tmpfs rw\n")); err == nil {
		t.Error("a line with no separator parsed")
	}
	// After the separator come three fields: the type, the source and the
	// super options. A line that stops short of the super options is not a
	// mount either, and fails closed.
	for _, line := range []string{"1 0 0:1 / / rw - tmpfs tmpfs", "1 0 0:1 / / rw - tmpfs", "1 0 0:1 / / rw -"} {
		if _, err := parseMountinfo([]byte(line + "\n")); err == nil {
			t.Errorf("a line short of the super options parsed: %q", line)
		}
	}
}

// Outside a cgroup namespace (strict ignored), the probe's own cgroup is
// the path /proc/self/cgroup names under the root, as ownCgroupDir reads
// it; a file with no v2 line is an error.
func TestRootfsOwnCgroup(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "cgroup")
	for content, want := range map[string]string{
		"0::/\n": "/sys/fs/cgroup",
		"0::/carlos.slice/carlos-instances.slice/carlos-instance-rootfs-probe.service\n": "/sys/fs/cgroup/carlos.slice/carlos-instances.slice/carlos-instance-rootfs-probe.service",
	} {
		os.WriteFile(file, []byte(content), 0o644)
		if got, err := rootfsOwnCgroup(file, "/sys/fs/cgroup"); err != nil || got != want {
			t.Errorf("%q: %q, %v; want %q", content, got, err, want)
		}
	}
	os.WriteFile(file, []byte("1:name=systemd:/\n"), 0o644)
	if got, err := rootfsOwnCgroup(file, "/sys/fs/cgroup"); err == nil {
		t.Errorf("no v2 line: %q, want an error", got)
	}
	if _, err := rootfsOwnCgroup(filepath.Join(dir, "missing"), "/sys/fs/cgroup"); err == nil {
		t.Error("a missing file: no error")
	}
}

// #1419: the rootfs probe scopes itself the way instance-exec scopes a
// tenant, then proves route works and every other netlink protocol is
// refused by the scope (EAFNOSUPPORT), not merely unknown to the kernel.
func TestRootfsProbeNetlinkLines(t *testing.T) {
	cases := []struct {
		name  string
		edit  func(*rootfsProbeEnv)
		check string
		want  string
	}{
		{"scope not installed", func(e *rootfsProbeEnv) { e.scopeNetlink = func() error { return errors.New("seccomp: EINVAL") } }, "netlink-scope", "seccomp: EINVAL"},
		{"route dump fails", func(e *rootfsProbeEnv) {
			e.netlinkDump = func() error { return fmt.Errorf("RTM_GETLINK dump: %w", syscall.EAFNOSUPPORT) }
		}, "netlink-route", "RTM_GETLINK dump: address family not supported"},
		{"sock_diag opens", func(e *rootfsProbeEnv) {
			e.netlinkOpen = func(p int) error {
				if p == 0 || p == unix.NETLINK_SOCK_DIAG {
					return nil
				}
				return syscall.EAFNOSUPPORT
			}
		}, "netlink-others", "protocol 4: opened"},
		{"refused by the kernel, not the scope", func(e *rootfsProbeEnv) {
			e.netlinkOpen = func(p int) error {
				if p == 0 {
					return nil
				}
				if p == 30 {
					return syscall.EPROTONOSUPPORT
				}
				return syscall.EAFNOSUPPORT
			}
		}, "netlink-others", "protocol 30: protocol not supported"},
		{"a change is not refused", func(e *rootfsProbeEnv) { e.netlinkWrite = func() error { return syscall.EADDRNOTAVAIL } }, "netlink-readonly", "cannot assign requested address"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			e := goodRootfsEnv(t)
			c.edit(&e)
			r := runRootfsChecks(e)
			if r.Ready || verdict(r, c.check) != "fail" || !strings.Contains(detail(r, c.check), c.want) {
				t.Errorf("ready=%v %s=%s %q, want a fail naming %q", r.Ready, c.check, verdict(r, c.check), detail(r, c.check), c.want)
			}
		})
	}
}
