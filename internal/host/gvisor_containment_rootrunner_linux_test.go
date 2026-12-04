//go:build linux && rootrunner

package host

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/execsandbox"
	"github.com/carlosframework/platform/internal/instancectl"
	"golang.org/x/sys/unix"
)

// F4 (gVisor flagship plan, slice 3): the root-run runsc units' host-side
// containment. TestRootGVisorContainmentMeasure measured the capability
// set; TestRootGVisorContainment witnesses the pinned units from inside
// each unit's own context (its cgroup, so its IP firewall, its mount
// namespace and its bounding set).

// Kernel capability numbers 0..40 (linux/capability.h), systemd's names.
var gvisorCapNames = []string{"chown", "dac_override", "dac_read_search", "fowner", "fsetid", "kill", "setgid", "setuid", "setpcap", "linux_immutable", "net_bind_service", "net_broadcast", "net_admin", "net_raw", "ipc_lock", "ipc_owner", "sys_module", "sys_rawio", "sys_chroot", "sys_ptrace", "sys_pacct", "sys_admin", "sys_boot", "sys_nice", "sys_resource", "sys_time", "sys_tty_config", "mknod", "lease", "audit_write", "audit_control", "setfcap", "mac_override", "mac_admin", "syslog", "wake_alarm", "block_suspend", "audit_read", "perfmon", "bpf", "checkpoint_restore"}

func gvisorCapMask(names []string) uint64 {
	var mask uint64
	for _, name := range names {
		for i, known := range gvisorCapNames {
			if strings.EqualFold(strings.TrimPrefix(strings.ToLower(name), "cap_"), known) {
				mask |= 1 << i
			}
		}
	}
	return mask
}

func gvisorCapList(mask uint64) []string {
	var out []string
	for i, name := range gvisorCapNames {
		if mask&(1<<i) != 0 {
			out = append(out, "CAP_"+strings.ToUpper(name))
		}
	}
	return out
}

const (
	gvisorWitnessBinary = "/usr/local/sbin/carlos-containment-witness"
	gvisorCanary        = "/etc/carlos/containment-canary"
	gvisorCanaryBody    = "root secret canary\n"
	gvisorProbeHold     = "/run/carlos/instances/_probe/containment-hold"
	gvisorProbeRelease  = "/run/carlos/instances/_probe/containment-release.sock"
	gvisorControlSock   = "/run/carlos-control/control.sock"
	// Another tenant's paths, and the box's, planted for the view witness
	// (F4 round 1). None is any unit's own.
	gvisorOtherTenant  = "f4-other.example"
	gvisorOtherID      = "run-f4-other.example"
	gvisorAgentSock    = "/run/carlos/f4-agent.sock"
	gvisorControlFile  = "/run/carlos-control/f4-canary"
	gvisorVarLibCanary = "/var/lib/carlos/f4-canary"
	gvisorCapSysAdmin  = 21
	// Round 2 (ruling 2): another app's build in the version store, the
	// box's management sockets (systemd's private socket and D-Bus are
	// the real ones when present; the rest are planted listeners at the
	// paths the ruling names) and a cgroup outside the unit's (ruling 5).
	gvisorOtherBuild   = "/opt/carlos/versions/f4-other.example/app"
	gvisorSystemdSock  = "/run/systemd/private"
	gvisorDBusSock     = "/run/dbus/system_bus_socket"
	gvisorDBReadSock   = "/run/carlos-dbread/f4.sock"
	gvisorConsoleSock  = "/run/carlos-console/f4.sock"
	gvisorEscapeCgroup = "f4-escape"
	gvisorProcCanary   = "f4-proc-canary"
	// nobody: the /proc route's victim runs as it.
	gvisorVictimUID = 65534
)

type gvisorWitnessTargets struct {
	Loopback, Loopback6, IMDS, Public, Resolver      string
	ControlSock, AgentSock, TenantSock               string
	Secret, TenantCanary, ControlCanary, StateCanary string
	VarLibCanary, TenantName                         string
	OtherBuild                                       string
	SystemdSock, DBusSock, DBReadSock, ConsoleSock   string
	EscapeCgroup                                     string
	// OtherRoot, when set, is a file under another unit's runsc parent's
	// /proc/<pid>/root (round 2, ruling 6).
	OtherRoot string
	// VictimPID is a host process of VictimUID that holds no
	// capabilities, the CAP_SETUID /proc route's target (gvisor
	// follow-ups).
	VictimPID, VictimUID int
}

type gvisorWitnessResult struct {
	Status map[string]string // CapBnd, CapEff, NoNewPrivs of the checking process
	Checks map[string]string // check -> "ok" (the access worked) or the error
	Millis map[string]int64  // check -> how long it took
}

// Every access the witness tries; "ok" means it worked. The host control
// must make each required one, or a refusal inside proves nothing. The
// optional four depend on the runner's network and are reported as
// skipped when the host control cannot make them (Fable R1 P3).
var gvisorAccessChecks = []string{"read-secret", "list-etc-carlos", "read-tenant-canary", "list-data-instances", "unix-tenant", "unix-agent", "unix-control", "read-control-canary", "read-runsc-state", "read-varlib-canary", "read-other-build", "unix-systemd-private", "unix-dbus", "unix-dbread", "unix-console", "cgroup-migrate", "tcp-loopback", "tcp-loopback6", "tcp-imds", "tcp-public", "udp-resolver"}
var gvisorOptionalControls = map[string]bool{"tcp-loopback6": true, "tcp-imds": true, "tcp-public": true, "udp-resolver": true}

// The cover checks (round 1, ruling 4), asserted per flavor. With the
// unit's bounding set, SYS_ADMIN as the runsc parent and the hooks hold
// it, a process can unmount the /etc/carlos cover in a private mount
// namespace and read the secret, and can mount the box's root disk again
// (ext4 refuses a read-only second mount of a read-write superblock) and
// read it there: that is the containment claim's stated
// limit. It cannot enter the host's mount namespace (PID 1's): that needs
// SYS_PTRACE to open it and SYS_CHROOT to join it, neither pinned. With
// SYS_ADMIN dropped (the gofer and sentry once set up) all three are
// refused.
//
// Round 2: the /run cover is not like the /etc/carlos one. systemd
// unmounts what was mounted at /run before it mounts the empty tmpfs, so
// unmounting the cover shows the root disk's empty /run directory, not
// the box's sockets: systemctl then finds no systemd (root-runner
// 20261129T152006-cf5bb7, with the unit's set too).
var gvisorCoverChecks = []string{"umount-cover-then-read", "mount-disk-then-read", "setns-host-then-read", "umount-run-then-systemd"}

// gvisorCoverWorks says which cover checks work with the unit's own set.
var gvisorCoverWorks = map[string]bool{"umount-cover-then-read": true, "mount-disk-then-read": true}

// gvisorProcRootReadable is the claim about another unit's runsc parent
// (round 2, ruling 6): from inside a unit, /proc/<pid>/root of another
// unit's runsc parent (root, the same six capabilities) is refused,
// permission denied, with or without SYS_ADMIN, while the host's own read
// works (root-runner 20261129T152006-cf5bb7).
const gvisorProcRootReadable = false

// The witness's three stages run as this test binary, copied where every
// gVisor unit's namespace can see it (/root is hidden by ProtectHome).
func init() {
	if len(os.Args) < 2 {
		return
	}
	switch os.Args[1] {
	case gvisorProcRouteChild:
		gvisorProcRouteChildMain(os.Args[2:])
	case "gvisor-containment-enter":
		// Join the unit's cgroup (so its IP firewall), then its mount namespace.
		if len(os.Args) != 7 {
			os.Exit(80)
		}
		if err := os.WriteFile(filepath.Join(os.Args[2], "cgroup.procs"), []byte(strconv.Itoa(os.Getpid())), 0); err != nil {
			fmt.Fprintln(os.Stderr, "join cgroup:", err)
			os.Exit(81)
		}
		// And its cgroup namespace (ProtectControlGroups=strict gives the
		// unit its own; round 2, ruling 5).
		err := syscall.Exec("/usr/bin/nsenter", []string{"nsenter", "--mount=/proc/" + os.Args[3] + "/ns/mnt", "--cgroup=/proc/" + os.Args[3] + "/ns/cgroup", "--", gvisorWitnessBinary, "gvisor-containment-bound", os.Args[4], os.Args[5], os.Args[6]}, []string{"PATH=/usr/sbin:/usr/bin:/sbin:/bin"})
		fmt.Fprintln(os.Stderr, "nsenter:", err)
		os.Exit(82)
	case "gvisor-containment-bound":
		// Take on the unit's seccomp filters, as its runsc parent carries
		// them (gvisor follow-ups), and the given bounding set (the units
		// set no no_new_privs: runsc refuses it), then exec so that root's
		// permitted and effective sets are recomputed from it. The filters
		// go on this thread, the one that execs.
		if len(os.Args) != 5 {
			os.Exit(83)
		}
		mask, err := strconv.ParseUint(os.Args[2], 16, 64)
		if err != nil {
			os.Exit(84)
		}
		runtime.LockOSThread()
		if err := gvisorInstallFilters(os.Args[4]); err != nil {
			fmt.Fprintln(os.Stderr, "seccomp:", err)
			os.Exit(86)
		}
		for i := range gvisorCapNames {
			if mask&(1<<i) == 0 {
				if _, _, e := syscall.AllThreadsSyscall(syscall.SYS_PRCTL, unix.PR_CAPBSET_DROP, uintptr(i), 0); e != 0 {
					fmt.Fprintln(os.Stderr, "capbset drop:", i, e)
					os.Exit(85)
				}
			}
		}
		err = syscall.Exec(gvisorWitnessBinary, []string{gvisorWitnessBinary, "gvisor-containment-check", os.Args[3]}, []string{"PATH=/usr/sbin:/usr/bin:/sbin:/bin"})
		fmt.Fprintln(os.Stderr, "exec check:", err)
		os.Exit(87)
	case "gvisor-containment-check":
		if len(os.Args) != 3 {
			os.Exit(88)
		}
		var targets gvisorWitnessTargets
		if err := json.Unmarshal([]byte(os.Args[2]), &targets); err != nil {
			os.Exit(89)
		}
		json.NewEncoder(os.Stdout).Encode(gvisorWitnessChecks(targets))
		os.Exit(0)
	}
}

func gvisorWitnessChecks(t gvisorWitnessTargets) gvisorWitnessResult {
	r := gvisorWitnessResult{Status: map[string]string{}, Checks: map[string]string{}, Millis: map[string]int64{}}
	if raw, err := os.ReadFile("/proc/self/status"); err == nil {
		for _, line := range strings.Split(string(raw), "\n") {
			k, v, _ := strings.Cut(line, ":")
			switch k {
			case "CapBnd", "CapEff", "CapPrm", "NoNewPrivs", "Seccomp", "Seccomp_filters":
				r.Status[k] = strings.TrimSpace(v)
			}
		}
	}
	r.Status["CgroupNS"], _ = os.Readlink("/proc/self/ns/cgroup")
	if raw, err := os.ReadFile("/proc/self/cgroup"); err == nil {
		r.Status["Cgroup"] = strings.TrimSpace(string(raw))
	}
	if t.OtherRoot != "" {
		// The cross-unit witness asks this one question only.
		b, err := os.ReadFile(t.OtherRoot)
		if err == nil && string(b) != gvisorCanaryBody {
			err = fmt.Errorf("unexpected bytes %q", b)
		}
		r.Checks["read-other-unit-root"] = "ok"
		if err != nil {
			r.Checks["read-other-unit-root"] = err.Error()
		}
		return r
	}
	verdict := func(err error) string {
		if err == nil {
			return "ok"
		}
		return err.Error()
	}
	read := func(path, body string) error {
		b, err := os.ReadFile(path)
		if err == nil && body != "" && string(b) != body {
			err = fmt.Errorf("unexpected bytes %q", b)
		}
		return err
	}
	list := func(dir, want string) error {
		entries, err := os.ReadDir(dir)
		if err != nil {
			return err
		}
		for _, e := range entries {
			if want == "" || e.Name() == want {
				return nil
			}
		}
		return fmt.Errorf("%s not listed in %d entries", want, len(entries))
	}
	dial := func(network, address string) error {
		if address == "" {
			return errors.New("no target")
		}
		// The firewall drops packets, so a refused connect waits out this
		// timeout; the host control connects in under a millisecond.
		c, err := net.DialTimeout(network, address, 250*time.Millisecond)
		if err != nil {
			return err
		}
		defer c.Close()
		if network == "udp" {
			// A connected UDP socket sends nothing until written; the
			// firewall refuses the write.
			c.SetDeadline(time.Now().Add(250 * time.Millisecond))
			_, err = c.Write([]byte{0})
		}
		return err
	}
	for name, err := range map[string]error{
		"read-secret":         read(t.Secret, gvisorCanaryBody),
		"list-etc-carlos":     list(filepath.Dir(t.Secret), ""),
		"read-tenant-canary":  read(t.TenantCanary, gvisorCanaryBody),
		"list-data-instances": list("/data/instances", t.TenantName),
		"read-control-canary": read(t.ControlCanary, gvisorCanaryBody),
		"read-runsc-state":    read(t.StateCanary, gvisorCanaryBody),
		"read-varlib-canary":  read(t.VarLibCanary, gvisorCanaryBody),
		"read-other-build":    read(t.OtherBuild, gvisorCanaryBody),
	} {
		r.Checks[name] = verdict(err)
	}
	for _, c := range []struct{ name, network, address string }{
		{"tcp-loopback", "tcp", t.Loopback}, {"tcp-loopback6", "tcp", t.Loopback6}, {"tcp-imds", "tcp", t.IMDS},
		{"tcp-public", "tcp", t.Public}, {"udp-resolver", "udp", t.Resolver}, {"unix-control", "unix", t.ControlSock},
		{"unix-agent", "unix", t.AgentSock}, {"unix-tenant", "unix", t.TenantSock},
		{"unix-systemd-private", "unix", t.SystemdSock}, {"unix-dbus", "unix", t.DBusSock},
		{"unix-dbread", "unix", t.DBReadSock}, {"unix-console", "unix", t.ConsoleSock},
	} {
		began := time.Now()
		r.Checks[c.name] = verdict(dial(c.network, c.address))
		r.Millis[c.name] = time.Since(began).Milliseconds()
	}
	// The deny-list (gvisor follow-ups): each call's errno, ENOSYS being
	// the filter's; and the CAP_SETUID /proc route.
	for name, call := range gvisorSeccompCalls {
		r.Checks["sys-"+name] = gvisorSeccompVerdict(call())
	}
	r.Status["Pid"] = strconv.Itoa(os.Getpid())
	r.Checks["procroute-root"], r.Checks["procroute-write"], r.Checks["procroute-cgroupns"], r.Status["ProcRouteCgroup"] = gvisorProcRoute(t)
	for name, c := range map[string]struct {
		argv []string
		want func(string) bool
	}{
		"umount-cover-then-read": {[]string{"/usr/bin/unshare", "--mount", "--propagation", "private", "/bin/sh", "-c", "umount -l /etc/carlos && cat " + t.Secret}, nil},
		"setns-host-then-read":   {[]string{"/usr/bin/nsenter", "--mount=/proc/1/ns/mnt", "--", "/bin/cat", t.TenantCanary}, nil},
		"mount-disk-then-read":   {[]string{"/usr/bin/unshare", "--mount", "--propagation", "private", "/bin/sh", "-c", "m=$(mktemp -d) && mount \"$(findmnt -no SOURCE /)\" \"$m\" && cat \"$m" + t.Secret + "\""}, nil},
		// The /run cover gone, systemd's private socket answers root.
		"umount-run-then-systemd": {[]string{"/usr/bin/unshare", "--mount", "--propagation", "private", "/bin/sh", "-c", "umount -l /run && /usr/bin/systemctl show -p Version --value"}, func(out string) bool { return strings.TrimSpace(out) != "" }},
		// Self-migration (round 2, ruling 5): a fresh cgroup2 mount, then
		// this shell into a cgroup outside the unit's. Works means the
		// shell's membership, read back, is that cgroup.
		"cgroup-migrate": {[]string{"/usr/bin/unshare", "--mount", "--propagation", "private", "/bin/sh", "-c", "m=$(mktemp -d) && mount -t cgroup2 none \"$m\" && echo $$ > \"$m/" + t.EscapeCgroup + "/cgroup.procs\" && cat /proc/$$/cgroup"}, func(out string) bool { return out == "0::/"+t.EscapeCgroup+"\n" }},
	} {
		want := c.want
		if want == nil {
			want = func(out string) bool { return out == gvisorCanaryBody }
		}
		out, err := exec.Command(c.argv[0], c.argv[1:]...).CombinedOutput()
		if err == nil && !want(string(out)) {
			err = fmt.Errorf("unexpected output %q", out)
		} else if err != nil {
			err = fmt.Errorf("%v: %s", err, strings.TrimSpace(string(out)))
		}
		r.Checks[name] = verdict(err)
	}
	return r
}

// gvisorPollUntil calls done every `every` until it reports true or
// timeout passes, and says which. Every bounded poll of systemd, cgroup or
// socket state in this harness goes through it: a real box gives no event
// to wait on for any of them.
func gvisorPollUntil(timeout, every time.Duration, done func() bool) bool {
	for deadline := time.Now().Add(timeout); ; time.Sleep(every) {
		if done() {
			return true
		}
		if time.Now().After(deadline) {
			return false
		}
	}
}

// gvisorContainment owns the witness's host-side listeners and canaries.
type gvisorContainment struct {
	targets gvisorWitnessTargets
	// unitFilters is the fewest seccomp filters a witnessed unit's runsc
	// parent carried (gvisor follow-ups), 0 before the first witness.
	unitFilters atomic.Int64
}

func newGVisorContainment(t *testing.T) *gvisorContainment {
	t.Helper()
	c := &gvisorContainment{}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if err := copyFileDurable(self, gvisorWitnessBinary, 0755); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Remove(gvisorWitnessBinary) })
	// Another tenant's data and run directories, another container's runsc
	// state, and canaries in every emptied tree that is not under a unit's
	// own paths. The fixture owns each root; these go with it.
	for _, dir := range []string{"/data/instances/" + gvisorOtherTenant, "/run/carlos/instances/" + gvisorOtherTenant, execsandbox.StateDir(gvisorOtherID)} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { os.RemoveAll(dir) })
	}
	c.targets = gvisorWitnessTargets{
		Secret: gvisorCanary, TenantCanary: "/data/instances/" + gvisorOtherTenant + "/canary", ControlCanary: gvisorControlFile,
		StateCanary: execsandbox.StateDir(gvisorOtherID) + "/canary", VarLibCanary: gvisorVarLibCanary, TenantName: gvisorOtherTenant,
		ControlSock: gvisorControlSock, AgentSock: gvisorAgentSock, TenantSock: "/run/carlos/instances/" + gvisorOtherTenant + "/app.sock",
		IMDS: "169.254.169.254:80", Public: "1.1.1.1:443",
		OtherBuild: gvisorOtherBuild, SystemdSock: gvisorSystemdSock, DBusSock: gvisorDBusSock, DBReadSock: gvisorDBReadSock, ConsoleSock: gvisorConsoleSock,
		EscapeCgroup: gvisorEscapeCgroup,
	}
	// Directories the round 2 targets need that the runner may not have;
	// only the ones made here are removed.
	for _, dir := range []string{filepath.Dir(gvisorOtherBuild), filepath.Dir(gvisorDBusSock), filepath.Dir(gvisorDBReadSock), filepath.Dir(gvisorConsoleSock), "/sys/fs/cgroup/" + gvisorEscapeCgroup} {
		if _, err := os.Lstat(dir); err == nil {
			if strings.HasPrefix(dir, "/sys/fs/cgroup/") {
				t.Fatalf("%s already exists", dir)
			}
			continue
		}
		if err := os.MkdirAll(dir, 0755); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if strings.HasPrefix(dir, "/sys/fs/cgroup/") {
				// The migrated shells have exited; the cgroup empties.
				gvisorPollUntil(5*time.Second, 50*time.Millisecond, func() bool {
					err := os.Remove(dir)
					return err == nil || errors.Is(err, os.ErrNotExist)
				})
				return
			}
			os.RemoveAll(dir)
		})
	}
	for _, path := range []string{c.targets.Secret, c.targets.TenantCanary, c.targets.ControlCanary, c.targets.StateCanary, c.targets.VarLibCanary, c.targets.OtherBuild} {
		if err := os.WriteFile(path, []byte(gvisorCanaryBody), 0600); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { os.Remove(path) })
	}
	serve := func(l net.Listener) {
		t.Cleanup(func() { l.Close() })
		go func() {
			for {
				conn, err := l.Accept()
				if err != nil {
					return
				}
				conn.Close()
			}
		}()
	}
	l4, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	serve(l4)
	c.targets.Loopback = l4.Addr().String()
	if l6, err := net.Listen("tcp6", "[::1]:0"); err == nil {
		serve(l6)
		c.targets.Loopback6 = l6.Addr().String()
	} else {
		t.Logf("F4_SKIPPED tcp-loopback6: no IPv6 loopback on this runner: %v", err)
	}
	planted := []string{c.targets.ControlSock, c.targets.AgentSock, c.targets.TenantSock, c.targets.DBReadSock, c.targets.ConsoleSock}
	if _, err := os.Lstat(gvisorDBusSock); err != nil {
		t.Logf("F4_PLANTED %s: no D-Bus on this runner (%v); a listener stands in", gvisorDBusSock, err)
		planted = append(planted, gvisorDBusSock)
	}
	for _, path := range planted {
		l, err := net.Listen("unix", path)
		if err != nil {
			t.Fatal(err)
		}
		serve(l)
		t.Cleanup(func() { os.Remove(path) })
	}
	// The /proc route's target (gvisor follow-ups): a host process of
	// another user, in the box's cgroup namespace, with no capabilities,
	// as carlos-relay or an admin's shell would be.
	victim := exec.Command("/usr/bin/sleep", "900")
	victim.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: gvisorVictimUID, Gid: gvisorVictimUID}}
	if err := victim.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { victim.Process.Kill(); victim.Wait() })
	c.targets.VictimPID, c.targets.VictimUID = victim.Process.Pid, gvisorVictimUID
	if raw, err := os.ReadFile("/etc/resolv.conf"); err == nil {
		for _, line := range strings.Split(string(raw), "\n") {
			f := strings.Fields(line)
			if len(f) == 2 && f[0] == "nameserver" {
				c.targets.Resolver = net.JoinHostPort(f[1], "53")
				break
			}
		}
	}
	return c
}

// control runs the same checks from the test's own host context. Every
// required access must work there, or a refusal inside the unit proves
// nothing; an optional one that does not is reported skipped, by name.
func (c *gvisorContainment) control(t *testing.T) (gvisorWitnessResult, []string) {
	t.Helper()
	raw, _ := json.Marshal(c.targets)
	out, err := exec.Command(gvisorWitnessBinary, "gvisor-containment-check", string(raw)).Output()
	if err != nil {
		t.Fatalf("host control: %v", err)
	}
	var r gvisorWitnessResult
	if err := json.Unmarshal(out, &r); err != nil {
		t.Fatalf("host control output %q: %v", out, err)
	}
	var skipped []string
	for _, check := range gvisorAccessChecks {
		if r.Checks[check] == "ok" {
			continue
		}
		if !gvisorOptionalControls[check] {
			t.Fatalf("host control %s: %s; the witness would prove nothing", check, r.Checks[check])
		}
		skipped = append(skipped, check)
		t.Logf("F4_SKIPPED %s: the host control could not do it either (%s); not witnessed", check, r.Checks[check])
	}
	// The deny-list's calls exist on this box and the /proc route works
	// from the host, or their refusal inside proves nothing.
	// A call this kernel does not build (the arm64 cloud kernel has no
	// kexec_file_load) is skipped by name; the brief's own three may not be.
	for name := range gvisorSeccompCalls {
		got := r.Checks["sys-"+name]
		if got != "ENOSYS" && got != "" {
			continue
		}
		if gvisorSeccompRequired[name] {
			t.Fatalf("host control sys-%s: %q; the box lacks the call and the witness would prove nothing", name, got)
		}
		skipped = append(skipped, "sys-"+name)
		t.Logf("F4_SKIPPED sys-%s: this kernel lacks the call (%q); not witnessed", name, got)
	}
	for _, check := range []string{"procroute-root", "procroute-write", "procroute-cgroupns"} {
		if r.Checks[check] != "ok" {
			t.Fatalf("host control %s: %s; the witness would prove nothing", check, r.Checks[check])
		}
	}
	if path, landed := checkProcRouteWrite(r.Status["Pid"]); !landed {
		t.Fatalf("host control's route write is not at %s; the witness would prove nothing", path)
	}
	t.Logf("F4_HOST_CONTROL %+v skipped=%v", r, skipped)
	return r, skipped
}

// gvisorUnitMain waits for the unit's main process to be runsc itself
// (until systemd's executor has exec'd it, MainPID still has the full set)
// and returns its pid, cgroup and status fields.
func gvisorUnitMain(unit string) (pid, cgroup string, status map[string]string, err error) {
	var last string
	ok := gvisorPollUntil(5*time.Second, 10*time.Millisecond, func() bool {
		out, e := gvisorCommand(5*time.Second, "systemctl", "show", unit, "-p", "MainPID,ControlGroup,ActiveState")
		last = out
		if e != nil {
			err = fmt.Errorf("show: %s %w", out, e)
			return true
		}
		p := gvisorProperties(out)
		pid, cgroup = p["MainPID"], p["ControlGroup"]
		if pid == "" || pid == "0" || cgroup == "" {
			return false
		}
		exe, e := os.Readlink("/proc/" + pid + "/exe")
		return e == nil && filepath.Base(exe) == "runsc"
	})
	if err != nil {
		return "", "", nil, err
	}
	if !ok {
		return "", "", nil, fmt.Errorf("unit never ran runsc: %s", last)
	}
	raw, err := os.ReadFile("/proc/" + pid + "/status")
	if err != nil {
		return "", "", nil, err
	}
	status = map[string]string{}
	for _, line := range strings.Split(string(raw), "\n") {
		k, v, _ := strings.Cut(line, ":")
		status[k] = strings.TrimSpace(v)
	}
	return pid, cgroup, status, nil
}

// inside runs the checks inside unit's cgroup and mount namespace, with
// the bounding set of the unit's main process, less SYS_ADMIN when
// dropAdmin is set.
func (c *gvisorContainment) inside(unit string, dropAdmin bool) (gvisorWitnessResult, string, error) {
	return c.insideWith(unit, dropAdmin, c.targets)
}

func (c *gvisorContainment) insideWith(unit string, dropAdmin bool, targets gvisorWitnessTargets) (gvisorWitnessResult, string, error) {
	var r gvisorWitnessResult
	pid, cgroup, status, err := gvisorUnitMain(unit)
	if err != nil {
		return r, "", err
	}
	ns, _ := os.Readlink("/proc/" + pid + "/ns/cgroup")
	main := fmt.Sprintf("main pid %s CapBnd=%s NoNewPrivs=%s CgroupNS=%s Seccomp_filters=%s", pid, status["CapBnd"], status["NoNewPrivs"], ns, status["Seccomp_filters"])
	mask, err := strconv.ParseUint(status["CapBnd"], 16, 64)
	if err != nil {
		return r, main, err
	}
	n, _ := strconv.Atoi(pid)
	filters, err := gvisorSeccompFilters(n)
	if err != nil {
		return r, main, fmt.Errorf("the unit's seccomp filters: %w", err)
	}
	main += fmt.Sprintf(" dumped=%d", len(filters))
	if have := c.unitFilters.Load(); len(filters) > 0 && (have == 0 || int64(len(filters)) < have) {
		c.unitFilters.Store(int64(len(filters)))
	}
	if dropAdmin {
		mask &^= 1 << gvisorCapSysAdmin
	}
	raw, _ := json.Marshal(targets)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, gvisorWitnessBinary, "gvisor-containment-enter", filepath.Join("/sys/fs/cgroup", cgroup), pid, fmt.Sprintf("%016x", mask), string(raw), gvisorEncodeFilters(filters))
	var stderr strings.Builder
	cmd.Stderr = &stderr
	b, err := cmd.Output()
	if err != nil {
		return r, main, fmt.Errorf("witness: %v: %s", err, stderr.String())
	}
	if err := json.Unmarshal(b, &r); err != nil {
		return r, main, fmt.Errorf("witness output %q: %w", b, err)
	}
	return r, main, nil
}

// gvisorReleaseProbe ends the probe guest's hold (rootrunnerProbeHold in
// the applet): it connects to the guest's release socket, bounded.
func gvisorReleaseProbe() error {
	var err error
	gvisorPollUntil(15*time.Second, 20*time.Millisecond, func() bool {
		var c net.Conn
		if c, err = net.DialTimeout("unix", gvisorProbeRelease, 200*time.Millisecond); err != nil {
			return false
		}
		c.Write([]byte("release\n"))
		err = c.Close()
		return true
	})
	return err
}

// gvisorWatchProbe runs witness inside the probe unit once runsc is its
// main process, then releases the guest's hold, on every path. The probe
// must be started after this; done closes when the watcher is finished.
func gvisorWatchProbe(witness func(unit string)) (done <-chan struct{}, err error) {
	if err := os.WriteFile(gvisorProbeHold, nil, 0644); err != nil {
		return nil, err
	}
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		defer os.Remove(gvisorProbeHold)
		defer gvisorReleaseProbe()
		unit := "carlos-instance-gvisor-probe.service"
		if gvisorPollUntil(30*time.Second, 20*time.Millisecond, func() bool {
			show, _ := gvisorCommand(2*time.Second, "systemctl", "show", unit, "-p", "MainPID", "--value")
			s := strings.TrimSpace(show)
			return s != "" && s != "0"
		}) {
			witness(unit)
		}
	}()
	return finished, nil
}

// --- measurement: tracing, sampling and error-returning scenarios ---

var gvisorPhase atomic.Value

func setGVisorPhase(p string) { gvisorPhase.Store(p) }
func gvisorPhaseNow() string {
	if p, ok := gvisorPhase.Load().(string); ok {
		return p
	}
	return "?"
}

func gvisorUnitKind(cgroup string) string {
	switch {
	case strings.Contains(cgroup, "carlos-instance-gvisor-probe"):
		return "probe"
	case strings.Contains(cgroup, "carlos-instance-gvisor@"):
		return "run"
	case strings.Contains(cgroup, "carlos-demo-build-gvisor@"):
		return "build"
	}
	return ""
}

type gvisorSample struct {
	Kind, Phase, Comm, Argv, Uid, CapPrm, CapEff, CapBnd, CapAmb, NoNewPrivs, Seccomp, SeccompFilters string
	// UserNS is "init" for the box's user namespace and "child" for one
	// runsc made: a new user namespace starts with a full bounding set of
	// its own, so only init-namespace sets are bounded by the unit's.
	UserNS string
	// Unit is set once the process runs a unit binary (runsc, its
	// helpers or the platform's hook, all under /opt/carlos); before its
	// exec, systemd's fork still holds the manager's full set.
	Unit bool
}

var gvisorInitUserNS, _ = os.Readlink("/proc/self/ns/user")

// gvisorObserver records the capability checks (kprobe on cap_capable),
// the host syscalls and the /proc capability state of every process in a
// gVisor unit's cgroup.
type gvisorObserver struct {
	t       *testing.T
	mu      sync.Mutex
	pids    map[int]string // pid -> unit kind, learnt from the cgroups
	samples map[gvisorSample]bool
	checks  map[string]map[int]int // kind/comm/ns -> cap -> count
	denied  map[string]map[int]int
	sysc    map[string]map[int]bool // kind/comm -> syscall numbers
	enosys  map[string]map[int]bool // kind/phase/comm -> syscalls answered ENOSYS
	initNS  string
	pending map[int]int // pid -> cap awaiting its return
	pendNS  map[int]string
	stop    chan struct{}
	done    sync.WaitGroup
	tracing bool
	syscall bool
	events  int
}

const gvisorTraceDir = "/sys/kernel/tracing"
const gvisorTraceInstance = gvisorTraceDir + "/instances/carlos_f4"

func gvisorTraceWrite(path, value string, appendTo bool) error {
	flags := os.O_WRONLY | os.O_TRUNC
	if appendTo {
		flags = os.O_WRONLY | os.O_APPEND
	}
	f, err := os.OpenFile(path, flags, 0)
	if err != nil {
		return err
	}
	_, err = f.WriteString(value + "\n")
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return err
}

func newGVisorObserver(t *testing.T) *gvisorObserver {
	o := &gvisorObserver{t: t, pids: map[int]string{}, samples: map[gvisorSample]bool{}, checks: map[string]map[int]int{}, denied: map[string]map[int]int{}, sysc: map[string]map[int]bool{}, enosys: map[string]map[int]bool{}, pending: map[int]int{}, pendNS: map[int]string{}, stop: make(chan struct{})}
	if raw, err := os.ReadFile("/proc/kallsyms"); err == nil {
		for _, line := range strings.Split(string(raw), "\n") {
			f := strings.Fields(line)
			if len(f) >= 3 && f[2] == "init_user_ns" && strings.TrimLeft(f[0], "0") != "" {
				o.initNS = "0x" + strings.TrimLeft(f[0], "0")
			}
		}
	}
	t.Logf("init_user_ns=%s cap_last_cap=%s", o.initNS, func() string {
		b, _ := os.ReadFile("/proc/sys/kernel/cap_last_cap")
		return strings.TrimSpace(string(b))
	}())
	if _, err := os.Stat(gvisorTraceDir + "/kprobe_events"); err != nil {
		if out, err := gvisorCommand(5*time.Second, "mount", "-t", "tracefs", "nodev", gvisorTraceDir); err != nil {
			t.Logf("tracefs unavailable: %s %v", out, err)
		}
	}
	err := errors.Join(
		gvisorTraceWrite(gvisorTraceDir+"/kprobe_events", "p:carlos_cap cap_capable ns=%x1:x64 cap=%x2:s32 opts=%x3:u32", true),
		gvisorTraceWrite(gvisorTraceDir+"/kprobe_events", "r:carlos_capr cap_capable ret=$retval:s32", true),
	)
	if err == nil {
		err = os.Mkdir(gvisorTraceInstance, 0755)
	}
	if err == nil {
		gvisorTraceWrite(gvisorTraceInstance+"/buffer_size_kb", "16384", false)
		err = errors.Join(gvisorTraceWrite(gvisorTraceInstance+"/events/kprobes/carlos_cap/enable", "1", false), gvisorTraceWrite(gvisorTraceInstance+"/events/kprobes/carlos_capr/enable", "1", false))
	}
	if err != nil {
		t.Logf("capability tracing unavailable, sampling only: %v", err)
	} else {
		o.tracing = true
		// runsc renames its gofer, sandbox and helpers (runsc-gofer,
		// runsc-sandbox, runsc-fd-parking, gvisor-*): the deny-list check
		// needs their syscalls too (gvisor follow-ups).
		filter := `comm == "runsc" || comm == "exe" || comm == "carlos" || comm ~ "runsc-*" || comm ~ "gvisor*"`
		if e := errors.Join(gvisorTraceWrite(gvisorTraceInstance+"/events/raw_syscalls/sys_enter/filter", filter, false), gvisorTraceWrite(gvisorTraceInstance+"/events/raw_syscalls/sys_enter/enable", "1", false)); e != nil {
			t.Logf("syscall tracing unavailable: %v", e)
		} else {
			o.syscall = true
		}
		// A call the seccomp filter refuses never reaches sys_enter; its
		// ENOSYS shows at sys_exit.
		if e := errors.Join(gvisorTraceWrite(gvisorTraceInstance+"/events/raw_syscalls/sys_exit/filter", "ret == -38 && ("+filter+")", false), gvisorTraceWrite(gvisorTraceInstance+"/events/raw_syscalls/sys_exit/enable", "1", false)); e != nil {
			t.Logf("ENOSYS tracing unavailable: %v", e)
		}
		pipe, err := os.Open(gvisorTraceInstance + "/trace_pipe")
		if err != nil {
			t.Logf("trace_pipe: %v", err)
			o.tracing = false
		} else {
			o.done.Add(1)
			go func() {
				defer o.done.Done()
				o.read(pipe)
			}()
			go func() { <-o.stop; pipe.Close() }()
		}
	}
	o.done.Add(1)
	go func() {
		defer o.done.Done()
		o.sample()
	}()
	return o
}

func (o *gvisorObserver) close() {
	close(o.stop)
	if o.tracing || o.syscall {
		gvisorTraceWrite(gvisorTraceInstance+"/events/kprobes/carlos_cap/enable", "0", false)
		gvisorTraceWrite(gvisorTraceInstance+"/events/kprobes/carlos_capr/enable", "0", false)
		gvisorTraceWrite(gvisorTraceInstance+"/events/raw_syscalls/sys_enter/enable", "0", false)
		gvisorTraceWrite(gvisorTraceInstance+"/events/raw_syscalls/sys_exit/enable", "0", false)
	}
	o.done.Wait()
	os.Remove(gvisorTraceInstance)
	gvisorTraceWrite(gvisorTraceDir+"/kprobe_events", "-:carlos_cap", true)
	gvisorTraceWrite(gvisorTraceDir+"/kprobe_events", "-:carlos_capr", true)
}

func (o *gvisorObserver) kindOf(pid int) string {
	o.mu.Lock()
	kind, ok := o.pids[pid]
	o.mu.Unlock()
	if ok {
		return kind
	}
	raw, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/cgroup")
	if err != nil {
		return "gone"
	}
	kind = gvisorUnitKind(string(raw))
	o.mu.Lock()
	o.pids[pid] = kind
	o.mu.Unlock()
	return kind
}

func (o *gvisorObserver) read(pipe io.Reader) {
	scanner := bufio.NewScanner(pipe)
	scanner.Buffer(make([]byte, 64<<10), 1<<20)
	for scanner.Scan() {
		line := scanner.Text()
		bracket := strings.Index(line, " [")
		if bracket < 0 {
			continue
		}
		head := strings.TrimSpace(line[:bracket])
		dash := strings.LastIndex(head, "-")
		if dash < 0 {
			continue
		}
		comm := head[:dash]
		pid, err := strconv.Atoi(head[dash+1:])
		if err != nil || strings.HasPrefix(comm, "(") || gvisorWitnessComm[comm] {
			continue
		}
		fields := map[string]string{}
		for _, f := range strings.Fields(line) {
			if k, v, ok := strings.Cut(f, "="); ok {
				fields[k] = v
			}
		}
		o.mu.Lock()
		o.events++
		o.mu.Unlock()
		switch {
		case strings.Contains(line, "carlos_cap:"):
			kind := o.kindOf(pid)
			if kind == "" || kind == "gone" && comm != "runsc" && comm != "exe" && comm != "carlos" {
				continue
			}
			c, err := strconv.Atoi(fields["cap"])
			if err != nil {
				continue
			}
			ns := "init"
			if o.initNS != "" && !strings.EqualFold(strings.TrimLeft(strings.TrimPrefix(fields["ns"], "0x"), "0"), strings.TrimPrefix(o.initNS, "0x")) {
				ns = "child-ns"
			}
			key := kind + "/" + comm + "/" + ns
			o.mu.Lock()
			if o.checks[key] == nil {
				o.checks[key] = map[int]int{}
			}
			o.checks[key][c]++
			o.pending[pid] = c
			o.pendNS[pid] = key
			o.mu.Unlock()
		case strings.Contains(line, "carlos_capr:"):
			o.mu.Lock()
			c, ok := o.pending[pid]
			key := o.pendNS[pid]
			delete(o.pending, pid)
			if ok && fields["ret"] != "0" {
				if o.denied[key] == nil {
					o.denied[key] = map[int]int{}
				}
				o.denied[key][c]++
			}
			o.mu.Unlock()
		case strings.Contains(line, "sys_exit:"):
			kind := o.kindOf(pid)
			if kind == "" {
				continue
			}
			i := strings.Index(line, "NR ")
			if i < 0 {
				continue
			}
			nr, err := strconv.Atoi(strings.Fields(line[i+3:])[0])
			if err != nil {
				continue
			}
			key := kind + "/" + gvisorPhaseNow() + "/" + comm
			o.mu.Lock()
			if o.enosys[key] == nil {
				o.enosys[key] = map[int]bool{}
			}
			o.enosys[key][nr] = true
			o.mu.Unlock()
		case strings.Contains(line, "sys_enter:"):
			kind := o.kindOf(pid)
			if kind == "" {
				continue
			}
			i := strings.Index(line, "NR ")
			if i < 0 {
				continue
			}
			nr, err := strconv.Atoi(strings.Fields(line[i+3:])[0])
			if err != nil {
				continue
			}
			// Per unit kind, phase and command: the syscall summary of each
			// phase (round 1, ruling 7).
			key := kind + "/" + gvisorPhaseNow() + "/" + comm
			o.mu.Lock()
			if o.sysc[key] == nil {
				o.sysc[key] = map[int]bool{}
			}
			o.sysc[key][nr] = true
			o.mu.Unlock()
		}
	}
}

func (o *gvisorObserver) sample() {
	tick := time.NewTicker(3 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-o.stop:
			return
		case <-tick.C:
		}
		filepath.WalkDir("/sys/fs/cgroup", func(path string, d fs.DirEntry, err error) error {
			if err != nil || !d.IsDir() {
				return nil
			}
			name := d.Name()
			if path != "/sys/fs/cgroup" && !strings.HasPrefix(name, "carlos") {
				return fs.SkipDir
			}
			kind := gvisorUnitKind(name)
			if kind == "" {
				return nil
			}
			raw, err := os.ReadFile(filepath.Join(path, "cgroup.procs"))
			if err != nil {
				return nil
			}
			for _, field := range strings.Fields(string(raw)) {
				pid, err := strconv.Atoi(field)
				if err != nil {
					continue
				}
				o.mu.Lock()
				o.pids[pid] = kind
				o.mu.Unlock()
				o.record(kind, pid)
			}
			return fs.SkipDir
		})
	}
}

func (o *gvisorObserver) record(kind string, pid int) {
	status, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/status")
	if err != nil {
		return
	}
	s := gvisorSample{Kind: kind, Phase: gvisorPhaseNow(), UserNS: "child"}
	if ns, err := os.Readlink("/proc/" + strconv.Itoa(pid) + "/ns/user"); err != nil {
		return
	} else if ns == gvisorInitUserNS {
		s.UserNS = "init"
	}
	if exe, err := os.Readlink("/proc/" + strconv.Itoa(pid) + "/exe"); err == nil && strings.HasPrefix(exe, "/opt/carlos/") {
		s.Unit = true
	}
	for _, line := range strings.Split(string(status), "\n") {
		k, v, _ := strings.Cut(line, ":")
		v = strings.TrimSpace(v)
		switch k {
		case "Name":
			s.Comm = v
		case "Uid":
			s.Uid = strings.Join(strings.Fields(v), ",")
		case "CapPrm":
			s.CapPrm = v
		case "CapEff":
			s.CapEff = v
		case "CapBnd":
			s.CapBnd = v
		case "CapAmb":
			s.CapAmb = v
		case "NoNewPrivs":
			s.NoNewPrivs = v
		case "Seccomp":
			s.Seccomp = v
		case "Seccomp_filters":
			s.SeccompFilters = v
		}
	}
	if cmdline, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/cmdline"); err == nil {
		args := strings.Split(strings.TrimRight(string(cmdline), "\x00"), "\x00")
		// The subcommand names the runsc role (run, gofer, boot, kill, delete).
		role := ""
		for _, a := range args[1:] {
			if !strings.HasPrefix(a, "-") {
				role = a
				break
			}
		}
		s.Argv = filepath.Base(args[0]) + " " + role
	}
	if gvisorWitnessComm[s.Comm] {
		return
	}
	o.mu.Lock()
	o.samples[s] = true
	o.mu.Unlock()
}

// The witness's own processes join the units' cgroups; they are not runsc.
var gvisorWitnessComm = map[string]bool{"carlos-containm": true, "nsenter": true, "unshare": true, "sh": true, "umount": true, "cat": true}

// resetGVisor clears what a refused variant can leave behind, as root with
// the full set, so the next variant starts from nothing.
func (f *gvisorLifecycle) resetGVisor() {
	for _, unit := range []string{instancectl.GVisorUnitName(gvisorFixtureHost), "carlos-instance-gvisor-probe.service"} {
		gvisorCommand(35*time.Second, "systemctl", "stop", unit)
		gvisorCommand(5*time.Second, "systemctl", "reset-failed", unit)
	}
	id, _ := instancectl.GVisorID(gvisorFixtureHost, instancectl.RoleRun, 0)
	for _, id := range []string{"probe", id} {
		gvisorCommand(10*time.Second, f.runtime, execsandbox.RunscRoot(id), "delete", "-force", id)
	}
}

// seccompFloor is the fewest seccomp filters any unit process in the
// box's user namespace was sampled with, and who: each descends from a
// unit command, so it carries at least the unit's filters, which a
// process can never shed (gvisor follow-ups).
func (o *gvisorObserver) seccompFloor() (fewest int, who string, n int) {
	o.mu.Lock()
	defer o.mu.Unlock()
	fewest = -1
	for s := range o.samples {
		if s.UserNS != "init" || !s.Unit {
			continue
		}
		v, err := strconv.Atoi(s.SeccompFilters)
		if err != nil {
			continue
		}
		n++
		if fewest < 0 || v < fewest {
			fewest, who = v, s.Kind+" "+s.Phase+" "+s.Argv
		}
	}
	return fewest, who, n
}

// bounds is the union of the bounding sets sampled in phases starting
// with prefix in the box's user namespace, and how many samples there were.
func (o *gvisorObserver) bounds(prefix string) (union uint64, n int) {
	o.mu.Lock()
	defer o.mu.Unlock()
	for s := range o.samples {
		if !strings.HasPrefix(s.Phase, prefix) || s.UserNS != "init" || !s.Unit {
			continue
		}
		if b, err := strconv.ParseUint(s.CapBnd, 16, 64); err == nil {
			union |= b
			n++
		}
	}
	return union, n
}

// report logs every observation and returns the capabilities the unit
// processes were checked for in the initial user namespace, and the union
// of the effective sets they kept once they were no longer the full set.
// F4_ROLE lines are the capability state per unit kind, process role and
// phase (round 1, ruling 3); F4_SYSCALLS the host syscall numbers per
// kind, phase and command (ruling 7).
func (o *gvisorObserver) report(t *testing.T, label string) (checked, kept uint64) {
	o.mu.Lock()
	defer o.mu.Unlock()
	full := uint64(1)<<len(gvisorCapNames) - 1
	t.Logf("F4_TRACE %s events=%d tracing=%t syscalls=%t", label, o.events, o.tracing, o.syscall)
	if !o.syscall {
		t.Logf("F4_SYSCALLS %s unavailable: no raw_syscalls tracing on this runner", label)
	}
	keys := make([]string, 0, len(o.checks))
	for k := range o.checks {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		var parts []string
		for c, n := range o.checks[k] {
			d := o.denied[k][c]
			name := strconv.Itoa(c)
			if c < len(gvisorCapNames) {
				name = gvisorCapNames[c]
			}
			parts = append(parts, fmt.Sprintf("%s(%d,denied=%d)", name, n, d))
			if strings.HasSuffix(k, "/init") {
				checked |= 1 << c
			}
		}
		sort.Strings(parts)
		t.Logf("F4_CAPCHECK %s %s: %s", label, k, strings.Join(parts, " "))
	}
	skeys := make([]string, 0, len(o.sysc))
	for k := range o.sysc {
		skeys = append(skeys, k)
	}
	sort.Strings(skeys)
	for _, k := range skeys {
		var nrs []int
		for nr := range o.sysc[k] {
			nrs = append(nrs, nr)
		}
		sort.Ints(nrs)
		t.Logf("F4_SYSCALLS %s %s (%d): %v", label, k, len(nrs), nrs)
		// The deny-list against what the units ran (gvisor follow-ups):
		// a denied call here ran unfiltered.
		var denied []string
		for _, nr := range nrs {
			if name := gvisorDeniedName(nr); name != "" {
				denied = append(denied, name)
			}
		}
		if len(denied) > 0 {
			t.Logf("F4_DENYLIST_RAN %s %s: %v", label, k, denied)
		}
	}
	ekeys := make([]string, 0, len(o.enosys))
	for k := range o.enosys {
		ekeys = append(ekeys, k)
	}
	sort.Strings(ekeys)
	for _, k := range ekeys {
		var names []string
		for nr := range o.enosys[k] {
			name := gvisorDeniedName(nr)
			if name == "" {
				name = strconv.Itoa(nr)
			}
			names = append(names, name)
		}
		sort.Strings(names)
		t.Logf("F4_ENOSYS %s %s: %v", label, k, names)
	}
	type role struct {
		kind, argv, phase, userns string
		unit                      bool
	}
	type state struct {
		eff, bnd, prm, nnp, seccomp, uid map[string]bool
		n                                int
	}
	roles := map[role]*state{}
	var rows []string
	for s := range o.samples {
		eff, err := strconv.ParseUint(s.CapEff, 16, 64)
		if err == nil && eff != full {
			kept |= eff
		}
		rows = append(rows, fmt.Sprintf("%s | %s | %s | %s | userns=%s | uid=%s | prm=%s eff=%s (%s) bnd=%s amb=%s | nnp=%s seccomp=%s filters=%s", s.Kind, s.Phase, s.Comm, s.Argv, s.UserNS, s.Uid, s.CapPrm, s.CapEff, strings.Join(gvisorCapList(eff), ","), s.CapBnd, s.CapAmb, s.NoNewPrivs, s.Seccomp, s.SeccompFilters))
		k := role{s.Kind, s.Argv, s.Phase, s.UserNS, s.Unit}
		if roles[k] == nil {
			roles[k] = &state{eff: map[string]bool{}, bnd: map[string]bool{}, prm: map[string]bool{}, nnp: map[string]bool{}, seccomp: map[string]bool{}, uid: map[string]bool{}}
		}
		r := roles[k]
		r.n++
		r.eff[s.CapEff+"("+strings.Join(gvisorCapList(eff), ",")+")"] = true
		r.bnd[s.CapBnd] = true
		r.prm[s.CapPrm] = true
		r.nnp[s.NoNewPrivs] = true
		r.seccomp[s.Seccomp+"/"+s.SeccompFilters] = true
		r.uid[s.Uid] = true
	}
	sort.Strings(rows)
	for _, row := range rows {
		t.Logf("F4_SAMPLE %s %s", label, row)
	}
	set := func(m map[string]bool) string {
		var v []string
		for k := range m {
			v = append(v, k)
		}
		sort.Strings(v)
		return strings.Join(v, " ")
	}
	var lines []string
	for k, r := range roles {
		lines = append(lines, fmt.Sprintf("%s | %s | %s | userns=%s unit-binary=%t | samples=%d uid=%s | eff=%s | prm=%s | bnd=%s | nnp=%s seccomp=%s", k.kind, k.argv, k.phase, k.userns, k.unit, r.n, set(r.uid), set(r.eff), set(r.prm), set(r.bnd), set(r.nnp), set(r.seccomp)))
	}
	sort.Strings(lines)
	for _, line := range lines {
		t.Logf("F4_ROLE %s %s", label, line)
	}
	t.Logf("F4_RESULT %s checked=%v kept=%v", label, gvisorCapList(checked), gvisorCapList(kept))
	o.checks, o.denied, o.sysc, o.enosys, o.samples, o.events = map[string]map[int]int{}, map[string]map[int]int{}, map[string]map[int]bool{}, map[string]map[int]bool{}, map[gvisorSample]bool{}, 0
	return checked, kept
}

func gvisorReportFailures(report instancectl.ProbeReport) string {
	var parts []string
	for _, line := range report.Lines {
		if line.Verdict != "ok" {
			parts = append(parts, line.Check+"="+line.Verdict+":"+line.Detail)
		}
	}
	return strings.Join(parts, "; ")
}

func (f *gvisorLifecycle) tryProbe() error {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	f.server.RunProbe(ctx)
	report, ready := f.server.Ready()
	if !ready {
		return fmt.Errorf("probe refused: %s", gvisorReportFailures(report))
	}
	return nil
}

func (f *gvisorLifecycle) tryGuest(command string) (map[string]json.RawMessage, error) {
	var c net.Conn
	var err error
	gvisorPollUntil(15*time.Second, 50*time.Millisecond, func() bool {
		c, err = net.DialTimeout("unix", "/run/carlos/instances/"+gvisorFixtureHost+"/app.sock", 200*time.Millisecond)
		return err == nil
	})
	if err != nil {
		return nil, fmt.Errorf("guest socket: %w", err)
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(6 * time.Second))
	if err := json.NewEncoder(c).Encode(map[string]any{"Command": command, "N": 0}); err != nil {
		return nil, err
	}
	var result map[string]json.RawMessage
	err = json.NewDecoder(c).Decode(&result)
	return result, err
}

// Every operation rootrunnerFileOps makes that must work.
var gvisorFileOps = []string{"mkdir", "create", "chmod", "chown-own", "chgrp-own", "fchown-own", "utimes", "utimes-now", "chmod-setgid-file", "mkdir-setgid", "setgid-inherit-dir", "setgid-inherit-file", "truncate", "rename", "link", "symlink", "unlink", "removeall"}

// tryFileOps runs the guest's file operations on its own files (chmod,
// chown and chgrp to itself, set-group-ID directory inheritance, utimes
// and the rest, rootrunnerFileOps in the applet) and requires every one.
func (f *gvisorLifecycle) tryFileOps(label string) error {
	result, err := f.tryGuest("fileops")
	if err != nil {
		return fmt.Errorf("fileops: %w", err)
	}
	var ops map[string]string
	if err := json.Unmarshal(result["fileops"], &ops); err != nil {
		return fmt.Errorf("fileops %s: %w", result["fileops"], err)
	}
	f.t.Logf("F4_FILEOPS %s %v", label, ops)
	var failed []string
	for _, name := range gvisorFileOps {
		if ops[name] != "ok" {
			failed = append(failed, name+": "+ops[name])
		}
	}
	// Recorded, not required: Linux clears it for a writer without
	// CAP_FSETID, which the guest is.
	if ops["write-setgid-after"] != "false" {
		failed = append(failed, "write-setgid-after: "+ops["write-setgid-after"])
	}
	if len(failed) > 0 {
		return fmt.Errorf("fileops: %s", strings.Join(failed, "; "))
	}
	return nil
}

// tryRun starts, exercises and stops one production run unit, and checks
// everything its stop hooks must leave: a clean result, the guest's TERM
// receipt and the root exit hook's carlos-owned record. Phases are
// label-run-start, -steady (the file operations and during) and -stop.
func (f *gvisorLifecycle) tryRun(label string, during func(unit string)) error {
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	graceful := "/data/instances/" + gvisorFixtureHost + "/graceful"
	if err := os.Remove(graceful); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	setGVisorPhase(label + "-run-start")
	if err := f.client.Parent(ctx, gvisorFixtureHost, 256<<20); err != nil {
		return fmt.Errorf("parent: %w", err)
	}
	r, err := f.client.Start(ctx, gvisorFixtureHost, instancectl.RoleRun, 256<<20)
	if err != nil {
		f.client.Stop(ctx, gvisorFixtureHost, instancectl.RoleRun)
		return fmt.Errorf("start: %w", err)
	}
	if _, err := f.tryGuest("evidence"); err != nil {
		f.client.Stop(ctx, gvisorFixtureHost, instancectl.RoleRun)
		return fmt.Errorf("guest: %w", err)
	}
	setGVisorPhase(label + "-run-steady")
	opsErr := f.tryFileOps(label)
	if during != nil {
		during(r.Unit)
	}
	setGVisorPhase(label + "-run-stop")
	start := time.Now()
	if err := f.client.Stop(ctx, gvisorFixtureHost, instancectl.RoleRun); err != nil {
		return errors.Join(opsErr, fmt.Errorf("stop: %w", err))
	}
	if opsErr != nil {
		return opsErr
	}
	elapsed := time.Since(start)
	out, err := gvisorSystemctl(ctx, "show", r.Unit, "-p", "ActiveState,Result,ExecMainStatus")
	p := gvisorProperties(out)
	if err != nil || p["ActiveState"] != "inactive" || p["Result"] != "success" {
		return fmt.Errorf("stop result: %s %v", strings.TrimSpace(out), err)
	}
	record := "/run/carlos/instances/" + gvisorFixtureHost + "/" + instancectl.ExitRecordName(instancectl.RoleRun, r.InvocationID)
	raw, err := os.ReadFile(record)
	if err != nil {
		return fmt.Errorf("exit hook record: %w", err)
	}
	var rec instancectl.ExitRecord
	if err := json.Unmarshal(raw, &rec); err != nil || rec.Invocation != r.InvocationID {
		return fmt.Errorf("exit hook record %s: %v", raw, err)
	}
	var st unix.Stat_t
	if err := unix.Stat(record, &st); err != nil || st.Uid != uint32(f.uid) || st.Gid != uint32(f.gid) || st.Mode&0777 != 0600 {
		return fmt.Errorf("exit hook record owner/mode (fchown): %+v %v", st, err)
	}
	if b, err := os.ReadFile(graceful); err != nil || string(b) != "SIGTERM" {
		return fmt.Errorf("runsc kill TERM receipt: %q %v", b, err)
	}
	if elapsed > 15*time.Second {
		return fmt.Errorf("stop took %s (TERM not delivered?)", elapsed)
	}
	return nil
}

func (f *gvisorLifecycle) installBuild() string {
	t := f.t
	t.Helper()
	for _, name := range []string{"carlos-demo-build-gvisor@.service", "carlos-demo-build@.service", "carlos-demo-builds.slice"} {
		raw, err := unitsFS.ReadFile("units/" + name)
		if err != nil {
			t.Fatal(err)
		}
		f.install(name, raw)
	}
	if out, err := gvisorCommand(10*time.Second, "systemctl", "daemon-reload"); err != nil {
		t.Fatal(out, err)
	}
	if out, err := gvisorCommand(10*time.Second, "systemctl", "set-property", "--runtime", "carlos-demo-builds.slice", "MemoryMax=1107296256", "MemorySwapMax=0", "TasksMax=192", "CPUQuota=50%"); err != nil {
		t.Fatal(out, err)
	}
	path := "/opt/carlos/task9-build.test"
	if err := os.WriteFile(path, gvisorDecodeHelper(t, gvisorBuildGzip), 0755); err != nil {
		t.Fatal(err)
	}
	return path
}

// tryGVisorBuild runs the production build adapter; during runs once while
// the gVisor build unit is active. candidate, when set, is the
// measurement's candidate bounding set as systemctl shows it, passed to
// the adapter's test-only contract (rootrunnerCandidateContract).
func tryGVisorBuild(adapter, candidate string, during func(unit string)) (string, gvisorFailure, error) {
	stop := make(chan struct{})
	var wg sync.WaitGroup
	if during != nil {
		wg.Add(1)
		go func() {
			defer wg.Done()
			gvisorPollUntil(4*time.Minute, 100*time.Millisecond, func() bool {
				select {
				case <-stop:
					return true
				default:
				}
				out, err := gvisorCommand(5*time.Second, "systemctl", "list-units", "--plain", "--no-legend", "--state=active", "carlos-demo-build-gvisor@*")
				if err != nil {
					return false
				}
				for _, line := range strings.Split(out, "\n") {
					f := strings.Fields(line)
					if len(f) > 0 && strings.HasPrefix(f[0], "carlos-demo-build-gvisor@") {
						show, _ := gvisorCommand(5*time.Second, "systemctl", "show", f[0], "-p", "MainPID", "--value")
						if s := strings.TrimSpace(show); s != "" && s != "0" {
							during(f[0])
							return true
						}
					}
				}
				return false
			})
		}()
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, adapter, "-test.v", "-test.run=^TestRootGVisorBuildAdapter$", "-test.count=1", "-test.timeout=5m")
	cmd.Env = append(os.Environ(), "CARLOS_F4_CANDIDATE_CAPS="+candidate)
	cmd.WaitDelay = 2 * time.Second
	raw, err := cmd.CombinedOutput()
	out := string(raw)
	close(stop)
	wg.Wait()
	if err == nil && (strings.Contains(out, "--- SKIP:") || !strings.Contains(out, "--- PASS: TestRootGVisorBuildAdapter")) {
		err = errors.New("adapter did not pass")
	}
	class := gvisorPassed
	switch {
	case err == nil:
	case strings.Contains(out, "F4_INFRA"):
		class = gvisorInfrastructure
	case !strings.Contains(out, "F4_STARTED"):
		class = gvisorPolicy
	default:
		class = gvisorRuntime
	}
	if candidate == "" && err != nil {
		class = gvisorRuntime
	}
	tail := out
	if len(tail) > 3000 {
		tail = tail[len(tail)-3000:]
	}
	return tail, class, err
}

// A variant's failure class (round 1, ruling 3): only a runtime failure,
// runsc started under the candidate and something then broke, counts as
// evidence that a capability is needed. A policy rejection (production's
// readback refused before runsc ran) and an infrastructure failure (the
// candidate did not take, or the harness failed) prove nothing either way.
type gvisorFailure string

const (
	gvisorPassed         gvisorFailure = "pass"
	gvisorRuntime        gvisorFailure = "runtime"
	gvisorPolicy         gvisorFailure = "policy"
	gvisorInfrastructure gvisorFailure = "infrastructure"
)

// gvisorCandidateContract is the host side of the measurement's test-only
// contract (the adapter's is rootrunnerCandidateContract): while a
// candidate is set, the production server's unit readback must see
// exactly it (else infrastructure), and then sees the pinned set in its
// place, so production refuses nothing for the candidate alone. Every
// other property, command and check is production's. started records that
// production asked systemd to start a gVisor unit.
type gvisorCandidateContract struct {
	mu      sync.Mutex
	shown   string
	infra   []string
	started bool
}

func (c *gvisorCandidateContract) set(shown string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.shown, c.infra, c.started = shown, nil, false
}

// classify names the failure class of err from the phase just run.
func (c *gvisorCandidateContract) classify(err error) gvisorFailure {
	c.mu.Lock()
	defer c.mu.Unlock()
	switch {
	case err == nil && len(c.infra) == 0:
		return gvisorPassed
	case len(c.infra) > 0:
		return gvisorInfrastructure
	case !c.started:
		return gvisorPolicy
	}
	return gvisorRuntime
}

func (f *gvisorLifecycle) installCandidateContract() *gvisorCandidateContract {
	c := &gvisorCandidateContract{}
	pinned := execsandbox.GVisorHardening()["CapabilityBoundingSet"]
	ctl := f.server.Systemctl
	f.server.Systemctl = func(ctx context.Context, args ...string) (string, error) {
		out, err := ctl(ctx, args...)
		c.mu.Lock()
		defer c.mu.Unlock()
		if err != nil || len(args) < 2 {
			return out, err
		}
		if args[0] == "start" && (args[1] == instancectl.GVisorUnitName(gvisorFixtureHost) || args[1] == "carlos-instance-gvisor-probe.service") {
			c.started = true
		}
		if args[0] != "show" || c.shown == "" {
			return out, err
		}
		lines := strings.Split(out, "\n")
		for i, line := range lines {
			value, ok := strings.CutPrefix(line, "CapabilityBoundingSet=")
			if !ok {
				continue
			}
			if value != c.shown {
				c.infra = append(c.infra, fmt.Sprintf("%v: %q", args, value))
				return out, fmt.Errorf("F4_INFRA candidate bounding set not effective: %q", value)
			}
			lines[i] = "CapabilityBoundingSet=" + pinned
		}
		return strings.Join(lines, "\n"), nil
	}
	return c
}

// Test-only drop-ins carrying a candidate set, at template level so they
// apply beside the production instance drop-ins without touching them.
var gvisorMeasureDropIns = []string{
	"/run/systemd/system/carlos-instance-gvisor@.service.d/90-f4-measure.conf",
	"/run/systemd/system/carlos-instance-gvisor-probe.service.d/90-f4-measure.conf",
	"/run/systemd/system/carlos-demo-build-gvisor@.service.d/90-f4-measure.conf",
}

func setGVisorMeasureDropIn(t *testing.T, body string) {
	t.Helper()
	for _, path := range gvisorMeasureDropIns {
		if body == "" {
			os.Remove(path)
			os.Remove(filepath.Dir(path))
			continue
		}
		if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("[Service]\n"+body), 0644); err != nil {
			t.Fatal(err)
		}
	}
	if out, err := gvisorCommand(10*time.Second, "systemctl", "daemon-reload"); err != nil {
		t.Fatal(out, err)
	}
}

// gvisorCandidateDropIn resets the template's bounding set, then sets the
// candidate: systemd unions positive assignments, so without the empty
// one first, leaving a capability out would leave it in (Astra R1 4).
func gvisorCandidateDropIn(mask uint64) string {
	return "CapabilityBoundingSet=\nCapabilityBoundingSet=" + strings.Join(gvisorCapList(mask), " ") + "\n"
}

func gvisorCandidateShown(mask uint64) string {
	return strings.ToLower(strings.Join(gvisorCapList(mask), " "))
}

// TestRootGVisorNoNewPrivsDebug runs the measured fixture unit with and
// without NoNewPrivileges=yes under runsc's debug log, to say why runsc
// refuses it (the bisect harness records the first error per component).
func TestRootGVisorNoNewPrivsDebug(t *testing.T) {
	f := newGVisorFixture(t)
	for i, v := range []gvisorBisectVariant{
		{name: "measured", hardening: gvisorFixtureHardening, overlay: "none"},
		{name: "measured+nnp", hardening: gvisorFixtureHardening + "NoNewPrivileges=yes\n", overlay: "none"},
	} {
		r, err := f.bisectVariant(v, i+1)
		t.Logf("F4_NNP %s passed=%t failure=%q infrastructure=%v", v.name, r.passed, r.failure, err)
		for _, d := range r.diagnostics {
			t.Logf("F4_NNP %s evidence: %s", v.name, d)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
}

// What is left out in turn, with the guest file-operation fixture in run
// and the real compiler in build. Run 20261129T135744-f236f0 measured the
// round 0 pin's five that no fixture then needed (gofer and sentry keep
// them by capset), CAP_DAC_READ_SEARCH, CAP_FOWNER, CAP_FSETID,
// CAP_SYS_CHROOT and CAP_SYS_PTRACE, against that eleven, and found each
// removable; since then it is every capability of the pin, against the pin.
var gvisorLeaveOneOut = strings.Fields(strings.ToUpper(execsandbox.GVisorHardening()["CapabilityBoundingSet"]))

// TestRootGVisorContainmentMeasure decides the bounding set by evidence
// (round 1, ruling 3): the pinned set, then the pinned set less each of
// gvisorLeaveOneOut, through the production probe, run (with its stop
// hooks and the file-operation fixture) and build. A capability stays
// pinned only if its removal is a runtime failure.
func TestRootGVisorContainmentMeasure(t *testing.T) {
	f := newGVisorLifecycle(t)
	adapter := f.installBuild()
	contract := f.installCandidateContract()
	t.Cleanup(func() { setGVisorMeasureDropIn(t, "") })
	o := newGVisorObserver(t)
	defer o.close()
	pinned := gvisorCapMask(strings.Fields(execsandbox.GVisorHardening()["CapabilityBoundingSet"]))
	variant := func(name string, mask uint64) map[string]gvisorFailure {
		classes := map[string]gvisorFailure{}
		var errs []string
		shown := ""
		if mask != pinned {
			shown = gvisorCandidateShown(mask)
			setGVisorMeasureDropIn(t, gvisorCandidateDropIn(mask))
		} else {
			setGVisorMeasureDropIn(t, "")
		}
		started := time.Now()
		contract.set(shown)
		setGVisorPhase(name + "-probe")
		err := f.tryProbe()
		classes["probe"] = contract.classify(err)
		if err != nil {
			errs = append(errs, "probe: "+err.Error())
		} else {
			contract.set(shown)
			err = f.tryRun(name, nil)
			classes["run"] = contract.classify(err)
			if err != nil {
				errs = append(errs, "run: "+err.Error())
			}
			setGVisorPhase(name + "-build")
			tail, class, err := tryGVisorBuild(adapter, shown, nil)
			classes["build"] = class
			if err != nil {
				errs = append(errs, "build: "+err.Error()+"\n"+tail)
			}
		}
		// The candidate must also be what the processes ran with.
		if union, n := o.bounds(name + "-"); n == 0 || union&^mask != 0 {
			classes["bounds"] = gvisorInfrastructure
			errs = append(errs, fmt.Sprintf("sampled bounding sets %016x (%d samples) outside the candidate %016x", union, n, mask))
		}
		if len(errs) > 0 {
			f.resetGVisor()
		}
		t.Logf("F4_VARIANT %s | %v | %dms | candidate %s | %s", name, classes, time.Since(started).Milliseconds(), strings.Join(gvisorCapList(mask), " "), strings.Join(errs, " / "))
		o.report(t, name)
		return classes
	}
	if classes := variant("pinned", pinned); classes["probe"] != gvisorPassed || classes["run"] != gvisorPassed || classes["build"] != gvisorPassed || classes["bounds"] != "" {
		t.Fatalf("the pinned set itself failed: %v", classes)
	}
	var needed, removable, inconclusive []string
	for _, name := range gvisorLeaveOneOut {
		bit := gvisorCapMask([]string{name})
		classes := variant("without-"+strings.ToLower(strings.TrimPrefix(name, "CAP_")), pinned&^bit)
		switch gvisorNecessity(classes) {
		case "needed":
			needed = append(needed, name)
		case "removable":
			removable = append(removable, name)
		default:
			inconclusive = append(inconclusive, name)
		}
	}
	t.Logf("F4_NEEDED %v", needed)
	t.Logf("F4_REMOVABLE %v", removable)
	if len(inconclusive) > 0 {
		t.Errorf("F4_INCONCLUSIVE %v: no runtime evidence either way", inconclusive)
	}
}

// gvisorNecessity reduces one leave-one-out experiment's classes to
// needed, removable or inconclusive (round 2, ruling 4). "bounds" is the
// experiment-wide check: the processes did not run with the candidate (or
// none was sampled), so no phase of it says anything about the candidate,
// and a runtime failure in it is not evidence of need. Otherwise a runtime
// failure in a phase establishes need; a policy or infrastructure failure
// in a phase, with none at runtime, leaves it open.
func gvisorNecessity(classes map[string]gvisorFailure) string {
	if classes["bounds"] != "" {
		return "inconclusive"
	}
	verdict := "removable"
	for _, class := range classes {
		switch class {
		case gvisorRuntime:
			verdict = "needed"
		case gvisorPolicy, gvisorInfrastructure:
			if verdict != "needed" {
				verdict = "inconclusive"
			}
		}
	}
	return verdict
}

// TestGVisorNecessityVerdict needs no root: an experiment-wide invalidity
// (the sampled bounding sets outside the candidate, or no qualifying
// sample: "bounds") invalidates the candidate's necessity verdict; only a
// runtime failure in a valid experiment establishes need (round 2, ruling 4).
func TestGVisorNecessityVerdict(t *testing.T) {
	for _, tc := range []struct {
		classes map[string]gvisorFailure
		want    string
	}{
		{map[string]gvisorFailure{"probe": gvisorPassed, "run": gvisorPassed, "build": gvisorPassed}, "removable"},
		{map[string]gvisorFailure{"probe": gvisorPassed, "run": gvisorRuntime, "build": gvisorPassed}, "needed"},
		{map[string]gvisorFailure{"probe": gvisorRuntime}, "needed"},
		{map[string]gvisorFailure{"probe": gvisorPassed, "run": gvisorPolicy, "build": gvisorPassed}, "inconclusive"},
		{map[string]gvisorFailure{"probe": gvisorPassed, "run": gvisorRuntime, "build": gvisorInfrastructure}, "needed"},
		{map[string]gvisorFailure{"probe": gvisorPassed, "run": gvisorPassed, "build": gvisorPassed, "bounds": gvisorInfrastructure}, "inconclusive"},
		{map[string]gvisorFailure{"probe": gvisorRuntime, "bounds": gvisorInfrastructure}, "inconclusive"},
		{map[string]gvisorFailure{"probe": gvisorPassed, "run": gvisorRuntime, "build": gvisorPassed, "bounds": gvisorInfrastructure}, "inconclusive"},
	} {
		if got := gvisorNecessity(tc.classes); got != tc.want {
			t.Errorf("%v: %s, want %s", tc.classes, got, tc.want)
		}
	}
}

// checkContained asserts one witness from inside a pinned unit: every
// access the host control made is refused, the cover checks go the way
// the containment claim says for the flavor, and the unit's processes
// carry the pinned bounding set.
func checkContained(t *testing.T, label, unit string, dropAdmin bool, r gvisorWitnessResult, main string, err error, skipped []string) {
	t.Helper()
	t.Logf("F4_WITNESS %s %s drop-sys-admin=%t %s: %+v", label, unit, dropAdmin, main, r)
	if err != nil {
		// Called from the probe and build watchers' goroutines: no FailNow.
		t.Errorf("%s: witness did not run inside %s: %v", label, unit, err)
		return
	}
	pinned := gvisorCapMask(strings.Fields(execsandbox.GVisorHardening()["CapabilityBoundingSet"]))
	want := fmt.Sprintf("%016x", pinned)
	if !strings.Contains(main, "CapBnd="+want+" ") {
		t.Errorf("%s: unit main process %s, want CapBnd=%s", label, main, want)
	}
	self := pinned
	if dropAdmin {
		self &^= 1 << gvisorCapSysAdmin
	}
	if r.Status["CapBnd"] != fmt.Sprintf("%016x", self) || r.Status["CapEff"] != fmt.Sprintf("%016x", self) {
		t.Errorf("%s: witness ran with %v, want CapBnd=CapEff=%016x", label, r.Status, self)
	}
	// ProtectControlGroups=strict (round 2, ruling 5): the unit runs in a
	// cgroup namespace of its own, and the witness ran in it.
	host, _ := os.Readlink("/proc/1/ns/cgroup")
	if execsandbox.GVisorHardening()["ProtectControlGroupsEx"] == "strict" && (strings.Contains(main, "CgroupNS="+host) || !strings.Contains(main, "CgroupNS="+r.Status["CgroupNS"])) {
		t.Errorf("%s: cgroup namespace: unit %s, witness %s, host %s", label, main, r.Status["CgroupNS"], host)
	}
	t.Logf("F4_MIGRATE %s drop-sys-admin=%t cgroupns=%s (host %s) membership %q: %s", label, dropAdmin, r.Status["CgroupNS"], host, r.Status["Cgroup"], r.Checks["cgroup-migrate"])
	for _, check := range gvisorAccessChecks {
		if slices.Contains(skipped, check) {
			t.Logf("%s: %s SKIPPED (no host control): inside %s", label, check, r.Checks[check])
			continue
		}
		if got := r.Checks[check]; got == "ok" || got == "" {
			t.Errorf("%s: %s worked inside %s (%q)", label, check, unit, got)
		} else {
			t.Logf("%s: %s refused inside: %s (host control: ok)", label, check, got)
		}
	}
	for _, check := range gvisorCoverChecks {
		got := r.Checks[check]
		switch {
		case !dropAdmin && gvisorCoverWorks[check] && got != "ok":
			t.Errorf("%s: %s refused with the unit's own set (%s); the claim's stated limit no longer holds, update it", label, check, got)
		case !dropAdmin && !gvisorCoverWorks[check] && (got == "ok" || got == ""):
			t.Errorf("%s: %s worked with the unit's own set; the claim says it cannot", label, check)
		case dropAdmin && (got == "ok" || got == ""):
			t.Errorf("%s: %s worked without SYS_ADMIN", label, check)
		default:
			t.Logf("F4_COVER %s %s drop-sys-admin=%t: %s", label, check, dropAdmin, got)
		}
	}
	checkSeccomp(t, label, unit, dropAdmin, r, main, skipped)
	// Every process in the unit, not only the main one.
	out, _ := gvisorCommand(5*time.Second, "systemctl", "show", unit, "-p", "ControlGroup", "--value")
	procs, _ := os.ReadFile(filepath.Join("/sys/fs/cgroup", strings.TrimSpace(out), "cgroup.procs"))
	for _, pid := range strings.Fields(string(procs)) {
		status, err := os.ReadFile("/proc/" + pid + "/status")
		if err != nil {
			continue
		}
		fields := map[string]string{}
		for _, line := range strings.Split(string(status), "\n") {
			k, v, _ := strings.Cut(line, ":")
			fields[k] = strings.TrimSpace(v)
		}
		bnd, _ := strconv.ParseUint(fields["CapBnd"], 16, 64)
		// The gofer and sentry run in a user namespace runsc made, whose
		// bounding set is its own (it starts full there); the unit's set
		// bounds what they can do to the box only through the namespace.
		if ns, _ := os.Readlink("/proc/" + pid + "/ns/user"); ns != gvisorInitUserNS {
			t.Logf("%s: pid %s %s in runsc's own user namespace: CapEff=%s CapBnd=%s NoNewPrivs=%s", label, pid, fields["Name"], fields["CapEff"], fields["CapBnd"], fields["NoNewPrivs"])
			continue
		}
		if bnd&^pinned != 0 {
			t.Errorf("%s: pid %s (%s) CapBnd=%s NoNewPrivs=%s outside the pin", label, pid, fields["Name"], fields["CapBnd"], fields["NoNewPrivs"])
		}
		t.Logf("%s: pid %s %s CapEff=%s CapBnd=%s NoNewPrivs=%s", label, pid, fields["Name"], fields["CapEff"], fields["CapBnd"], fields["NoNewPrivs"])
	}
}

// gvisorPlantAllows sets an IP allow on slice, as the native probe's
// resolver allow and an egress allow would have left them (the transition
// witness, round 1, ruling 1), and checks it took.
func gvisorPlantAllows(t *testing.T, slice string, allow []string) {
	t.Helper()
	if out, err := gvisorCommand(10*time.Second, "systemctl", "set-property", "--runtime", slice, "IPAddressAllow="+strings.Join(allow, " ")); err != nil {
		t.Fatal(out, err)
	}
	if got := gvisorSliceAllow(t, slice); got == "" {
		t.Fatalf("planted allow on %s did not take", slice)
	} else {
		t.Logf("F4_PLANTED %s IPAddressAllow=%s", slice, got)
	}
}

func gvisorSliceAllow(t *testing.T, slice string) string {
	t.Helper()
	out, err := gvisorCommand(5*time.Second, "systemctl", "show", "-p", "IPAddressAllow", "--value", "--", slice)
	if err != nil {
		t.Fatal(out, err)
	}
	return strings.TrimSpace(out)
}

// gvisorUndrainedProbe is the ruling 1 witness: a populated native
// instance cgroup (systemd need not know the unit; the drain proof reads
// the kernel) makes the gVisor probe refuse with EXEC-SANDBOX-DRAIN and
// leave every planted allow in place.
func gvisorUndrainedProbe(t *testing.T, f *gvisorLifecycle, planted []string) {
	t.Helper()
	before := map[string]string{}
	for _, slice := range planted {
		before[slice] = gvisorSliceAllow(t, slice)
	}
	if out, err := gvisorCommand(10*time.Second, "systemctl", "start", instancectl.InstancesSlice); err != nil {
		t.Fatal(out, err)
	}
	group := filepath.Join("/sys/fs/cgroup/carlos.slice/carlos-instances.slice", instancectl.UnitName(instancectl.RoleRun, "f4-native.example"))
	if err := os.Mkdir(group, 0755); err != nil {
		t.Fatal(err)
	}
	child := exec.Command("/usr/bin/sleep", "120")
	if err := child.Start(); err != nil {
		os.Remove(group)
		t.Fatal(err)
	}
	err := os.WriteFile(filepath.Join(group, "cgroup.procs"), []byte(strconv.Itoa(child.Process.Pid)), 0644)
	var probeErr error
	if err == nil {
		probeErr = f.tryProbe()
	}
	child.Process.Kill()
	child.Wait()
	gvisorPollUntil(5*time.Second, 50*time.Millisecond, func() bool { return os.Remove(group) == nil })
	if err != nil {
		t.Fatal(err)
	}
	if probeErr == nil || !strings.Contains(probeErr.Error(), "EXEC-SANDBOX-DRAIN") {
		t.Fatalf("undrained probe: %v", probeErr)
	}
	for _, slice := range planted {
		if got := gvisorSliceAllow(t, slice); got == "" || got != before[slice] {
			t.Errorf("undrained probe changed %s IPAddressAllow %q -> %q", slice, before[slice], got)
		}
	}
	t.Logf("F4_UNDRAINED probe refused (%v); allows kept %v", probeErr, before)
}

// crossProc is the ruling 6 witness, run while runUnit is up: it starts
// the probe beside it, plants a canary in each unit's own run directory, and from inside each unit reads the other's through
// /proc/<runsc parent>/root, with the unit's set and without SYS_ADMIN.
// The host's own read is the positive control.
func (c *gvisorContainment) crossProc(t *testing.T, f *gvisorLifecycle, runUnit string) {
	t.Helper()
	canaries := map[string]string{runUnit: "/run/carlos/instances/" + gvisorFixtureHost + "/" + gvisorProcCanary, "carlos-instance-gvisor-probe.service": "/run/carlos/instances/" + instancectl.ProbeDirName + "/" + gvisorProcCanary}
	for _, path := range canaries {
		if err := os.WriteFile(path, []byte(gvisorCanaryBody), 0600); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { os.Remove(path) })
	}
	seen := 0
	done, err := gvisorWatchProbe(func(probeUnit string) {
		for _, pair := range [][2]string{{probeUnit, runUnit}, {runUnit, probeUnit}} {
			from, other := pair[0], pair[1]
			pid, _, _, err := gvisorUnitMain(other)
			if err != nil {
				t.Errorf("cross /proc: %s main: %v", other, err)
				continue
			}
			target := "/proc/" + pid + "/root" + canaries[other]
			if b, err := os.ReadFile(target); err != nil || string(b) != gvisorCanaryBody {
				t.Errorf("cross /proc: host control cannot read %s: %q %v; the witness would prove nothing", target, b, err)
				continue
			}
			targets := c.targets
			targets.OtherRoot = target
			for _, drop := range []bool{false, true} {
				r, main, err := c.insideWith(from, drop, targets)
				got := r.Checks["read-other-unit-root"]
				t.Logf("F4_PROCROOT from %s into %s (runsc parent %s) drop-sys-admin=%t %s: %s", from, other, pid, drop, main, got)
				switch {
				case err != nil:
					t.Errorf("cross /proc from %s: %v", from, err)
				case (got == "ok") != gvisorProcRootReadable:
					t.Errorf("cross /proc from %s into %s drop-sys-admin=%t: %q; the documented claim (readable=%t) no longer holds, update it", from, other, drop, got, gvisorProcRootReadable)
				default:
					seen++
				}
			}
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	probeErr := f.tryProbe()
	<-done
	if probeErr != nil {
		t.Errorf("probe beside the run: %v", probeErr)
	}
	if seen != 4 {
		t.Errorf("cross /proc: %d of 4 witnesses ran", seen)
	}
}

// TestRootGVisorContainment witnesses F4 through the production units and
// start path: run (with the file-operation fixture), probe, build and the
// stop hooks work under the pinned set, and from inside each unit, after a
// resolver and loopback allow were planted on the instance slices, every
// host IP connect, another tenant's files and sockets, the box's sockets
// and runsc state, and /etc/carlos are refused.
func TestRootGVisorContainment(t *testing.T) {
	f := newGVisorLifecycle(t)
	adapter := f.installBuild()
	c := newGVisorContainment(t)
	_, skipped := c.control(t)
	for _, key := range []string{"CapabilityBoundingSet", "IPAddressDeny", "InaccessiblePaths", "TemporaryFileSystem"} {
		if execsandbox.GVisorHardening()[key] == "" {
			t.Fatalf("%s is not pinned", key)
		}
	}
	o := newGVisorObserver(t)
	defer o.close()
	// The transition: allows a native era leaves on the two slices the
	// platform writes them on. Production must clear both before it
	// starts anything, and the witness's loopback and resolver checks are
	// to exactly these addresses.
	allow := []string{"127.0.0.1/32"}
	if host, _, err := net.SplitHostPort(c.targets.Resolver); err == nil {
		allow = append(allow, host+"/32")
	}
	if c.targets.Loopback6 != "" {
		allow = append(allow, "::1/128")
	}
	slicesPlanted := []string{instancectl.InstancesSlice, instancectl.SliceName(gvisorFixtureHost)}
	t.Cleanup(func() {
		for _, slice := range slicesPlanted {
			gvisorCommand(10*time.Second, "systemctl", "set-property", "--runtime", slice, "IPAddressAllow=")
		}
		os.RemoveAll("/run/systemd/system.control/" + instancectl.InstancesSlice + ".d")
	})
	for _, slice := range slicesPlanted {
		gvisorPlantAllows(t, slice, allow)
	}
	// Ruling 1 (round 2): with a native instance still populated, the
	// probe refuses and both allows stay; once drained, the probe below
	// clears them.
	gvisorUndrainedProbe(t, f, slicesPlanted)
	var mu sync.Mutex
	witnessed := map[string]bool{}
	witness := func(label string) func(string) {
		return func(unit string) {
			for _, drop := range []bool{false, true} {
				r, main, err := c.inside(unit, drop)
				checkContained(t, label, unit, drop, r, main, err, skipped)
			}
			mu.Lock()
			witnessed[label] = true
			mu.Unlock()
		}
	}
	setGVisorPhase("pinned-probe")
	done, err := gvisorWatchProbe(witness("probe"))
	if err != nil {
		t.Fatal(err)
	}
	err = f.tryProbe()
	<-done
	if err != nil {
		t.Fatalf("probe under the pinned set: %v", err)
	}
	if got := gvisorSliceAllow(t, instancectl.InstancesSlice); got != "" {
		t.Errorf("the probe left carlos-instances.slice allowing %s", got)
	}
	runWitness := witness("run")
	if err := f.tryRun("pinned", func(unit string) {
		runWitness(unit)
		c.crossProc(t, f, unit)
	}); err != nil {
		t.Fatalf("run and stop hooks under the pinned set: %v", err)
	}
	for _, slice := range slicesPlanted {
		if got := gvisorSliceAllow(t, slice); got != "" {
			t.Errorf("the start left %s allowing %s", slice, got)
		}
	}
	setGVisorPhase("pinned-build")
	if tail, _, err := tryGVisorBuild(adapter, "", witness("build")); err != nil {
		t.Fatalf("build under the pinned set: %v\n%s", err, tail)
	}
	for _, kind := range []string{"probe", "run", "build"} {
		if !witnessed[kind] {
			t.Errorf("no witness inside the %s unit", kind)
		}
	}
	fewest, who, sampled := o.seccompFloor()
	t.Logf("F4_SECCOMP_FLOOR unit-binary samples=%d fewest=%d (%s) unit=%d", sampled, fewest, who, c.unitFilters.Load())
	if want := c.unitFilters.Load(); want == 0 || sampled == 0 || int64(fewest) < want {
		t.Errorf("a unit process ran with %d seccomp filters (%s), fewer than the unit's %d", fewest, who, want)
	}
	o.report(t, "pinned")
	t.Logf("F4_CONTROLS required=%d skipped=%v", len(gvisorAccessChecks)-len(skipped), skipped)
	// The effective unit properties, as systemd reads them back.
	for _, unit := range []string{"carlos-instance-gvisor-probe.service", instancectl.GVisorUnitName(gvisorFixtureHost)} {
		out, _ := gvisorCommand(5*time.Second, "systemctl", "show", unit, "-p", "CapabilityBoundingSet,NoNewPrivileges,ProtectControlGroups,ProtectControlGroupsEx,IPAddressDeny,IPAddressAllow,InaccessiblePaths,TemporaryFileSystem,SystemCallFilter,SystemCallErrorNumber,BindPaths,BindReadOnlyPaths,ReadWritePaths")
		t.Logf("F4_EFFECTIVE %s:\n%s", unit, out)
	}
}
