package instanceexec

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"

	"github.com/carlosframework/platform/internal/cgroup"
	"github.com/carlosframework/platform/internal/instancectl"
	"github.com/carlosframework/platform/internal/layout"
)

// rootfsProbeEnv is what the rootfs probe (instance-probe --rootfs, in
// carlos-instance-rootfs-probe.service) touches: the binary probe's
// environment, whose lines it shares, and what only an image root has.
type rootfsProbeEnv struct {
	probeEnv
	mountinfo  string // /proc/self/mountinfo
	rootMarker string // instancectl.RootfsProbeMarker, written into the probe image
	launchPath string // instancectl.RootfsLaunchPath
	tmpRoot    string // /tmp
	// selfCgroupFile is /proc/self/cgroup, named apart from the embedded
	// probeEnv.selfCgroup func that cpu-limits and io-weight read.
	selfCgroupFile string
	cgroupRoot     string // /sys/fs/cgroup
	ownerUID       func(path string) (uint32, error)
	// mkfile creates path exclusively and removes it again: the write
	// probe behind root-read-only and tmp-private.
	mkfile func(path string) error
	// The netlink scope a rootfs tenant runs under (#1419): scopeNetlink
	// installs it on the probe itself, netlinkDump is getifaddrs's
	// RTM_GETLINK and RTM_GETADDR dumps, netlinkOpen opens one netlink
	// socket of a protocol.
	scopeNetlink func() error
	netlinkDump  func() error
	netlinkOpen  func(proto int) error
	// netlinkWrite asks rtnetlink for a change that cannot alter the box
	// (deleting an address that does not exist); it must answer EPERM.
	netlinkWrite func() error
}

// The mounts an image root may have (mountsAllowlisted). Every mount
// point is one of rootfsMountsAt or under one of rootfsMountsUnder. The
// list is what systemd 257 itself mounts for the restated block, not only
// what the block names: MountAPIVFS= gives fresh /proc, /sys and /run, and
// with them the journal sockets BindLogSockets= (implied) binds under
// /run/systemd/journal, /run/host/incoming (the propagation directory)
// and /run/host/os-release; PrivateDevices= binds the host's /dev/pts,
// /dev/shm, /dev/mqueue and /dev/hugepages into the private /dev before
// the block's own tmpfs mounts hide them; ProtectKernelTunables= and
// ProtectKernelLogs= remount and hide paths under /proc and /sys; and
// ProtectHome= mounts an inaccessible node on the image's /home and
// /root (and /run/user).
var (
	rootfsMountsAt    = []string{"/", "/etc/resolv.conf", "/home", "/root"}
	rootfsMountsUnder = []string{"/proc", "/sys", "/dev", "/run", "/tmp", "/data", "/opt/carlos"}
	// rootfsRefusedSources are what no mount's root or source may name,
	// as path components in order: the version store, the live links, the
	// host's /var and root's credentials.
	rootfsRefusedSources = [][]string{{"opt", "carlos", "versions"}, {"opt", "carlos", "live"}, {"var"}, {"etc", "carlos"}}
	// rootfsHiddenPoints are ProtectHome=yes's: whatever is mounted at
	// one must be systemd's inaccessible directory node, a read-only bind
	// of <runtime dir>/systemd/inaccessible/dir (seen in mountinfo as that
	// root on the runtime dir's tmpfs; systemd 257, observed for a unit on
	// DOCS-T1), so a host directory bound there fails.
	rootfsHiddenPoints = []string{"/home", "/root", "/run/user"}
)

// inaccessibleDirRoot is the mountinfo root of systemd's inaccessible
// directory node.
const inaccessibleDirRoot = "/systemd/inaccessible/dir"

// runRootfsChecks is the rootfs probe's verdict, from inside a probe image
// mounted the way a rootfs tenant's is. It keeps every binary line that
// still means something in an image root and replaces the ones that do
// not: opt-own-image for opt-own-build, cgroup-strict for cgroup-ro and
// cgroup-ro-mount, and root-image with mounts-allowlisted for var-empty.
func runRootfsChecks(e rootfsProbeEnv) instancectl.ProbeReport {
	v := &verdicts{}
	// First, so every line below runs under the scope a tenant gets.
	scopeErr := e.scopeNetlink()
	v.pass("netlink-scope", fmt.Sprint(scopeErr), scopeErr == nil)
	entries, merr := readMountinfo(e.mountinfo)

	// The root is the probe image: a read-only squashfs on a loop device,
	// carrying the marker root wrote into it.
	if merr != nil {
		v.add("root-image", "fail", merr.Error())
	} else {
		d, ok := rootIsImage(entries, e.rootMarker)
		v.pass("root-image", d, ok)
	}
	// C3 from inside: no mount comes from the version store, the live
	// links, the host's /var or another instance's directory.
	if merr != nil {
		v.add("mounts-allowlisted", "fail", merr.Error())
	} else {
		d, ok := mountsAllowlisted(entries, instancectl.ProbeDirName)
		v.pass("mounts-allowlisted", d, ok)
	}
	ownTreesCheck(e.probeEnv, v)

	// /opt/carlos holds the platform binary and root's two files, and
	// nothing of the image's or the version store's.
	o, ok := exactly(e.optRoot, filepath.Base(instancectl.SystemBinary), filepath.Base(instancectl.RootfsLaunchPath), filepath.Base(instancectl.BoxAddrsPath))
	v.pass("opt-own-image", o, ok)

	d, ok := launchRootOwned(e)
	v.pass("launch-root-owned", d, ok)
	d, ok = rootReadOnly(e)
	v.pass("root-read-only", d, ok)
	d, ok = tmpPrivate(e)
	v.pass("tmp-private", d, ok)

	etcCarlosCheck(e.probeEnv, v)
	controlUnreachableCheck(e.probeEnv, v)
	pid1Check(e.probeEnv, v)
	shmPrivateCheck(e.probeEnv, v)
	symlinkChecks(e.probeEnv, v)
	imdsChecks(e.probeEnv, v)

	d, ok = cgroupStrict(e)
	v.pass("cgroup-strict", d, ok)
	d, ok = ptsPrivate(e.probeEnv)
	v.pass("pts-private", d, ok)

	networkAndIPCChecks(e.probeEnv, v.add, v.pass)
	netlinkChecks(e, v)
	return v.report()
}

// netlinkChecks are #1419's lines: getifaddrs's dump works over
// NETLINK_ROUTE, a change over it is refused, and every other netlink protocol (1 to 31, the kernel's
// MAX_LINKS) is refused with EAFNOSUPPORT, the scope's answer. A
// protocol the kernel itself does not know would answer EPROTONOSUPPORT
// without the scope, so only EAFNOSUPPORT proves it.
func netlinkChecks(e rootfsProbeEnv, v *verdicts) {
	err := e.netlinkDump()
	v.pass("netlink-route", fmt.Sprint(err), err == nil)
	var bad []string
	for p := 1; p < 32; p++ {
		switch err := e.netlinkOpen(p); {
		case err == nil:
			bad = append(bad, fmt.Sprintf("protocol %d: opened", p))
		case !errors.Is(err, syscall.EAFNOSUPPORT):
			bad = append(bad, fmt.Sprintf("protocol %d: %v", p, err))
		}
	}
	v.pass("netlink-others", strings.Join(bad, "; "), len(bad) == 0)
	// Route is read-only only while the process has no CAP_NET_ADMIN
	// (#1419 review, Fable P3-3): a drop-in that handed it back would show
	// here.
	werr := e.netlinkWrite()
	v.pass("netlink-readonly", fmt.Sprintf("RTM_DELADDR: %v, want %v", werr, syscall.EPERM), errors.Is(werr, syscall.EPERM))
}

// mountEntry is one line of /proc/self/mountinfo: the mount point, the
// root of the mount within its file system, the file system type, the
// source, the per-mount options, and the device (field 3, MAJ:MIN), which
// is st_dev of the mount's files and so names the block device whatever
// the source field reads.
type mountEntry struct {
	Point, Root, FSType, Source, Options string
	Major, Minor                         uint32
}

func readMountinfo(path string) ([]mountEntry, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return parseMountinfo(b)
}

// parseMountinfo reads proc_pid_mountinfo(5): six fields, optional fields
// up to a lone "-", then the type, the source and the super options.
// Paths carry octal escapes for space, tab, newline and backslash, which
// are decoded. A line of another shape, a device field among them that is
// not two decimal numbers either side of one colon, is an error, never
// skipped.
func parseMountinfo(b []byte) ([]mountEntry, error) {
	var out []mountEntry
	for i, line := range strings.Split(string(b), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		f := strings.Fields(line)
		sep := -1
		for j := 6; j < len(f); j++ {
			if f[j] == "-" {
				sep = j
				break
			}
		}
		if sep < 0 || len(f) < sep+4 {
			return nil, fmt.Errorf("mountinfo line %d: %q is not a mount", i+1, line)
		}
		major, minor, ok := parseDevice(f[2])
		if !ok {
			return nil, fmt.Errorf("mountinfo line %d: device %q is not MAJ:MIN", i+1, f[2])
		}
		out = append(out, mountEntry{
			Root: unescapeMountinfo(f[3]), Point: unescapeMountinfo(f[4]), Options: f[5],
			FSType: f[sep+1], Source: unescapeMountinfo(f[sep+2]),
			Major: major, Minor: minor,
		})
	}
	if len(out) == 0 {
		return nil, errors.New("mountinfo lists no mount")
	}
	return out, nil
}

// parseDevice reads mountinfo's MAJ:MIN field: decimal numbers, each
// fitting the kernel's 32-bit dev_t halves.
func parseDevice(s string) (major, minor uint32, ok bool) {
	a, b, found := strings.Cut(s, ":")
	if !found || !allDigits(a) || !allDigits(b) {
		return 0, 0, false
	}
	ma, err1 := strconv.ParseUint(a, 10, 32)
	mi, err2 := strconv.ParseUint(b, 10, 32)
	if err1 != nil || err2 != nil {
		return 0, 0, false
	}
	return uint32(ma), uint32(mi), true
}

// allDigits reports whether s is one or more ASCII decimal digits.
func allDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

// unescapeMountinfo decodes the kernel's \ooo escapes.
func unescapeMountinfo(s string) string {
	if !strings.Contains(s, `\`) {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+3 < len(s) {
			if n, err := strconv.ParseUint(s[i+1:i+4], 8, 8); err == nil {
				b.WriteByte(byte(n))
				i += 3
				continue
			}
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

// loopMajor is the loop block device's major number (LOOP_MAJOR,
// include/uapi/linux/major.h). Every loop device has it, whatever its
// minor; device-mapper (dm-verity among it) and disks have others.
const loopMajor = 7

// rootIsImage: the mount on top at / is the probe image, a read-only
// squashfs on a loop device, and the image's marker is a regular file at
// its root. The device is judged, not the source string: mountinfo's
// MAJ:MIN is the mount's st_dev, so it must be the loop major, while the
// source only says how the device was named at mount time. systemd 257
// mounts RootImage= through the loop device's fd, so its source reads
// /proc/self/fd/N (the v0.28.17 dev roll, 2026-10-26), where a mount by
// path reads /dev/loopN; the source must be one of those two shapes and
// nothing else. A dm-verity root is refused: the spec (C3) asks for the
// image on a loop device and does not ask for verity. The per-mount "ro"
// is the mount's own read-only flag; root-read-only (rootReadOnly) proves
// the same from the other side, by a create answering EROFS.
func rootIsImage(entries []mountEntry, marker string) (string, bool) {
	var root *mountEntry
	for i := range entries {
		if entries[i].Point == "/" {
			root = &entries[i]
		}
	}
	if root == nil {
		return "no mount at /", false
	}
	var bad []string
	if root.FSType != "squashfs" || root.Major != loopMajor || !loopSource(root.Source) {
		bad = append(bad, fmt.Sprintf("/ is %s on %s (device %d:%d), not a squashfs on a loop device", root.FSType, root.Source, root.Major, root.Minor))
	}
	if !slices.Contains(strings.Split(root.Options, ","), "ro") {
		bad = append(bad, fmt.Sprintf("/ is mounted %s, not ro", root.Options))
	}
	if fi, err := os.Lstat(marker); err != nil {
		bad = append(bad, err.Error())
	} else if !fi.Mode().IsRegular() {
		bad = append(bad, marker+" is not a regular file")
	}
	return strings.Join(bad, "; "), len(bad) == 0
}

// loopSource reports whether a mount source is one of the two shapes a
// loop mount shows: /dev/loopN, or /proc/self/fd/N (a mount through the
// loop device's fd). Nothing else passes: not /dev/loop-control, not
// /dev/loopfoo, not a host path.
func loopSource(s string) bool {
	for _, prefix := range []string{"/dev/loop", "/proc/self/fd/"} {
		if n, ok := strings.CutPrefix(s, prefix); ok && allDigits(n) {
			return true
		}
	}
	return false
}

// mountsAllowlisted is C3's probe form: every mount point is / or one of
// the allowed points and trees, and no mount's root or source names the
// version store, the live links, the host's /var or root's credentials.
// Instance directories are matched by path component: a root, source or
// mount point whose component is instances, or its dot-prefixed raw alias
// (the directory internal/layout owns), followed by anything but own, or
// by nothing (the whole tree), is refused. (A sibling bound in has a root
// under that raw dot-prefixed directory, which no substring test for
// "/instances/" sees.)
func mountsAllowlisted(entries []mountEntry, own string) (detail string, ok bool) {
	var bad []string
	for _, m := range entries {
		if !mountPointAllowed(m.Point) {
			bad = append(bad, fmt.Sprintf("a mount at %s (%s from %s)", m.Point, m.FSType, m.Root))
		}
		if slices.Contains(rootfsHiddenPoints, m.Point) && (m.Root != inaccessibleDirRoot || m.FSType != "tmpfs" || !slices.Contains(strings.Split(m.Options, ","), "ro")) {
			bad = append(bad, fmt.Sprintf("%s is %s from %s (%s), not systemd's inaccessible node", m.Point, m.FSType, m.Root, m.Options))
		}
		for _, p := range []string{m.Root, m.Source} {
			for _, refused := range rootfsRefusedSources {
				if hasComponents(p, refused) {
					bad = append(bad, fmt.Sprintf("%s is mounted from %s", m.Point, p))
				}
			}
		}
		for _, p := range []string{m.Root, m.Source, m.Point} {
			if x, foreign := foreignInstance(p, own); foreign {
				bad = append(bad, fmt.Sprintf("%s names instance directory %q (%s)", m.Point, x, p))
			}
		}
	}
	return strings.Join(bad, "; "), len(bad) == 0
}

func mountPointAllowed(p string) bool {
	for _, at := range rootfsMountsAt {
		if p == at {
			return true
		}
	}
	for _, under := range rootfsMountsUnder {
		if p == under || strings.HasPrefix(p, under+"/") {
			return true
		}
	}
	return false
}

// pathComponents is p split on "/", empty components dropped.
func pathComponents(p string) []string {
	var out []string
	for _, c := range strings.Split(p, "/") {
		if c != "" {
			out = append(out, c)
		}
	}
	return out
}

// hasComponents reports whether seq occurs in p's components, in order
// and adjacent.
func hasComponents(p string, seq []string) bool {
	c := pathComponents(p)
	for i := 0; i+len(seq) <= len(c); i++ {
		match := true
		for j := range seq {
			if c[i+j] != seq[j] {
				match = false
				break
			}
		}
		if match {
			return true
		}
	}
	return false
}

// foreignInstance names the instance directory p reaches that is not own:
// the component after instances, or after its raw dot-prefixed alias
// (layout.RawInstancesDir), or "" when p ends at one (every instance's
// directory at once).
func foreignInstance(p, own string) (string, bool) {
	c := pathComponents(p)
	for i, name := range c {
		if name != "instances" && name != layout.RawInstancesDir {
			continue
		}
		if i+1 == len(c) {
			return "", true
		}
		if c[i+1] != own {
			return c[i+1], true
		}
	}
	return "", false
}

// launchRootOwned: root's launch file, bound at RootfsLaunchPath, and its
// directory are root's, and the file is a RootfsLaunch for the probe's
// own name, so what the probe reads is what root wrote for it.
func launchRootOwned(e rootfsProbeEnv) (string, bool) {
	var bad []string
	for _, p := range []string{e.launchPath, filepath.Dir(e.launchPath)} {
		uid, err := e.ownerUID(p)
		switch {
		case err != nil:
			bad = append(bad, err.Error())
		case uid != 0:
			bad = append(bad, fmt.Sprintf("%s is owned by uid %d, not root", p, uid))
		}
	}
	raw, err := os.ReadFile(e.launchPath)
	if err != nil {
		return strings.Join(append(bad, err.Error()), "; "), false
	}
	var l instancectl.RootfsLaunch
	switch err := json.Unmarshal(raw, &l); {
	case err != nil:
		bad = append(bad, fmt.Sprintf("%s: %v", e.launchPath, err))
	case l.Schema != instancectl.RootfsLaunchSchema:
		bad = append(bad, fmt.Sprintf("%s: schema %d, want %d", e.launchPath, l.Schema, instancectl.RootfsLaunchSchema))
	case l.Host != instancectl.ProbeDirName:
		bad = append(bad, fmt.Sprintf("%s names host %q, not %s", e.launchPath, l.Host, instancectl.ProbeDirName))
	}
	return strings.Join(bad, "; "), len(bad) == 0
}

// rootReadOnly: a create at the image's root and in its /etc answers
// EROFS. The root is the directory the marker is in.
func rootReadOnly(e rootfsProbeEnv) (string, bool) {
	root := filepath.Dir(e.rootMarker)
	var bad []string
	for _, dir := range []string{root, filepath.Join(root, "etc")} {
		if err := e.mkfile(filepath.Join(dir, ".carlos-probe-"+randomName())); !errors.Is(err, syscall.EROFS) {
			bad = append(bad, fmt.Sprintf("create in %s = %v, want EROFS", dir, err))
		}
	}
	return strings.Join(bad, "; "), len(bad) == 0
}

// tmpPrivate: /tmp is this unit's own tmpfs, empty at the start (the
// host's /tmp, and the fixture any host /tmp could hold, are not here) and
// writable.
func tmpPrivate(e rootfsProbeEnv) (string, bool) {
	d, empty := exactly(e.tmpRoot)
	if err := e.mkfile(filepath.Join(e.tmpRoot, "carlos-probe-"+randomName())); err != nil {
		return strings.TrimSpace(d + " create = " + err.Error()), false
	}
	return d, empty
}

// cgroupStrict is ProtectControlGroups=strict proven from inside: a
// cgroup namespace rooted at this unit (/proc/self/cgroup reads 0::/), a
// cgroupfs mounted read-only that shows only this unit's own subtree (no
// slice in its listing, which a systemd that ignored the value would show)
// and refuses a write to cgroup.procs. Inside the namespace that file is
// the unit's own, which systemd leaves root's (the probe has no
// Delegate=), so access(W_OK) answers EACCES before the kernel looks at
// the mount's read-only flag; EROFS (a read-only super block) is as good.
// The ro option is what proves the mount itself.
func cgroupStrict(e rootfsProbeEnv) (string, bool) {
	var bad []string
	if b, err := os.ReadFile(e.selfCgroupFile); err != nil {
		bad = append(bad, err.Error())
	} else if s := strings.TrimSpace(string(b)); s != "0::/" {
		bad = append(bad, fmt.Sprintf("%s reads %q, want 0::/", e.selfCgroupFile, s))
	}
	if ro, err := e.mountOption(e.cgroupRoot, "ro"); err != nil || !ro {
		bad = append(bad, fmt.Sprintf("MountOptionOf(%s, ro) = %v, %v", e.cgroupRoot, ro, err))
	}
	procs := filepath.Join(e.cgroupRoot, "cgroup.procs")
	if err := e.writable(procs); !errors.Is(err, syscall.EACCES) && !errors.Is(err, syscall.EROFS) {
		bad = append(bad, fmt.Sprintf("access(%s, W_OK) = %v", procs, err))
	}
	names, err := listNames(e.cgroupRoot)
	if err != nil {
		bad = append(bad, err.Error())
	}
	for _, n := range names {
		if strings.HasSuffix(n, ".slice") {
			bad = append(bad, fmt.Sprintf("%s lists %s", e.cgroupRoot, n))
		}
	}
	return strings.Join(bad, "; "), len(bad) == 0
}

// rootfsOwnCgroup is the rootfs probe's own cgroup directory, where its
// CPUQuota=, CPUWeight= and IOWeight= land: root itself inside the cgroup
// namespace ProtectControlGroups=strict gives (0::/), else root plus the
// path /proc/self/cgroup names.
func rootfsOwnCgroup(selfCgroupFile, root string) (string, error) {
	b, err := os.ReadFile(selfCgroupFile)
	if err != nil {
		return "", err
	}
	for _, line := range strings.Split(string(b), "\n") {
		if strings.TrimSpace(line) == "0::/" {
			return root, nil
		}
	}
	rel, ok := cgroup.ParseSelfCgroup(string(b))
	if !ok {
		return "", errors.New("no cgroup v2 path in " + selfCgroupFile)
	}
	return filepath.Join(root, rel), nil
}
