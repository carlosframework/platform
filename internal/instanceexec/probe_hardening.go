package instanceexec

import (
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/carlosframework/platform/internal/instancectl"
)

// What the probe unit's own resource section sets (the units test pins
// the unit side), read back from its cgroup by the cpu-limits and
// io-weight lines.
const (
	probeCPUMax    = "50000 100000" // CPUQuota=50%
	probeCPUWeight = "50"
	probeIOWeight  = "default 50"
)

// resolverProbePort is the non-DNS port the resolver-ports line dials on
// each allowed resolver: ssh, the listener a box is most likely to have
// bound to all addresses.
const resolverProbePort = 22

// Addresses the egress fence must refuse (#214 item 3), one per range,
// none of them anything a box would bind. A send to each is answered by
// the cgroup filter with EPERM before a packet leaves.
var (
	privateV4 = []string{"10.255.255.254", "172.31.255.254", "192.168.255.254", "100.127.255.254", "169.254.0.1", "198.18.0.1", "192.0.0.1"}
	// v6 has no route on most boxes; ENETUNREACH there is unverified.
	privateV6 = []string{"fd00::1", "fec0::1", "64:ff9b::a00:1"}
)

// optOwnBuildCheck is #214 item 2 for the binary probe: /opt/carlos holds
// the platform binary, this unit's own build and root's list of the box's
// addresses (#367), and no version store. A missing list fails here and on
// box-addr. The rootfs probe's counterpart is opt-own-image.
func optOwnBuildCheck(e probeEnv, pass func(check, detail string, ok bool)) {
	o1, ok1 := exactly(e.optRoot, "app", filepath.Base(instancectl.BoxAddrsPath), "carlos", "live")
	o2, ok2 := exactly(filepath.Join(e.optRoot, "live"), instancectl.ProbeDirName)
	pass("opt-own-build", o1+o2, ok1 && ok2)
}

// networkAndIPCChecks are the verdict lines for #214 items 1 and 3, #178,
// R11 and #367 that both probes share: the egress fence, write-and-execute
// memory, the box's own addresses, the IPC namespace, the abstract socket
// scope and the resource settings.
func networkAndIPCChecks(e probeEnv, add func(check, verdict, detail string), pass func(check, detail string, ok bool)) {
	// Item 3: the box's resolvers are reachable through the fence. This
	// is also the live-stack control the EPERM lines below rest on.
	resolvers := map[string]bool{}
	var allowed []netip.Addr
	var dnsFail []string
	if b, err := os.ReadFile(e.resolvConf); err != nil {
		dnsFail = append(dnsFail, err.Error())
	} else if addrs := instancectl.ParseResolvers(b); len(addrs) == 0 {
		dnsFail = append(dnsFail, "no nameserver in "+e.resolvConf)
	} else {
		for _, a := range addrs {
			resolvers[a.String()] = true
			if ok, why := instancectl.ResolverAllowed(a); !ok {
				dnsFail = append(dnsFail, a.String()+": "+why)
				continue
			}
			allowed = append(allowed, a)
			network := "udp4"
			if a.Is6() {
				network = "udp6"
			}
			if err := e.sendUDP(network, netip.AddrPortFrom(a, 53).String()); err != nil {
				dnsFail = append(dnsFail, fmt.Sprintf("%s: sendto = %v", a, err))
			}
		}
	}
	pass("dns", strings.Join(dnsFail, "; "), len(dnsFail) == 0)

	// Item 3: an allowed resolver opens only a resolver. The allow is per
	// address, both ways and every port, so a non-DNS port on it must not
	// answer. That it is not an address of this box is the control
	// service's check (resolver-local), made where the allow is written:
	// listing the box's addresses takes netlink, which this unit's
	// RestrictAddressFamilies= refuses, as it does every instance's
	// (#126, the v0.25.0 roll).
	var portFail []string
	for _, a := range allowed {
		if err := e.connectTCP(netip.AddrPortFrom(a, resolverProbePort).String(), 2*time.Second); err == nil {
			portFail = append(portFail, fmt.Sprintf("%s: port %d answered", a, resolverProbePort))
		}
	}
	pass("resolver-ports", strings.Join(portFail, "; "), len(portFail) == 0)

	// Item 3: loopback is closed.
	lo := e.sendUDP("udp4", "127.0.0.1:9")
	pass("loopback-v4", fmt.Sprintf("sendto = %v", lo), errors.Is(lo, syscall.EPERM))
	lo6 := e.sendUDP("udp6", "[::1]:9")
	switch {
	case errors.Is(lo6, syscall.EPERM):
		add("loopback-v6", "ok", "")
	case noV6(lo6):
		add("loopback-v6", "unverified", fmt.Sprintf("no IPv6 on this box (%v); deny not exercised", lo6))
	default:
		add("loopback-v6", "fail", fmt.Sprintf("sendto = %v", lo6))
	}

	// Item 3: private and cloud-internal ranges are closed, except an
	// address the box resolves through, which is open on purpose.
	var v4Fail []string
	for _, a := range privateV4 {
		if resolvers[a] {
			continue
		}
		if err := e.sendUDP("udp4", net.JoinHostPort(a, "9")); !errors.Is(err, syscall.EPERM) {
			v4Fail = append(v4Fail, fmt.Sprintf("%s: sendto = %v", a, err))
		}
	}
	pass("private-v4", strings.Join(v4Fail, "; "), len(v4Fail) == 0)
	var v6Fail, v6Unrouted []string
	for _, a := range privateV6 {
		if resolvers[a] {
			continue
		}
		err := e.sendUDP("udp6", net.JoinHostPort(a, "9"))
		switch {
		case errors.Is(err, syscall.EPERM):
		case noV6(err):
			v6Unrouted = append(v6Unrouted, a)
		default:
			v6Fail = append(v6Fail, fmt.Sprintf("%s: sendto = %v", a, err))
		}
	}
	switch {
	case len(v6Fail) > 0:
		add("private-v6", "fail", strings.Join(v6Fail, "; "))
	case len(v6Unrouted) > 0:
		add("private-v6", "unverified", "no route to "+strings.Join(v6Unrouted, ", ")+"; deny not exercised")
	default:
		add("private-v6", "ok", "")
	}

	// R11, C10: write-and-execute memory is refused in here.
	md, mok := mdweHeld(e)
	pass("mdwe", md, mok)

	// #527 Q5: the tenant syscall filter is in force.
	if e.syscallFilterEnforced {
		sd, sok := syscallFilterHeld(e)
		pass("syscall-filter", sd, sok)
	} else {
		add("syscall-filter", "unverified", "the probe unit does not set "+instancectl.ProbeSyscallFilterEnv+"=1 (installed before the syscall filter); not checked")
	}

	// #367: the box's own addresses are closed, as the private ranges are.
	bv, bd := boxAddrClosed(e)
	add("box-addr", bv, bd)
	// #990: no other TCP port opens on the box's addresses, and where the
	// edge fence exempts one, the edge answers there.
	pv, pd := boxAddrPorts(e)
	add("box-addr-ports", pv, pd)
	ev, ed := boxAddrEdge(e)
	add("box-addr-edge", ev, ed)

	// #178: an IPC namespace of its own, and no host mqueue mount.
	ino, ierr := e.ipcInode()
	m, mok := exactly(e.devMqueue)
	pass("ipc-private", fmt.Sprintf("ipc ns inode=%d err=%v %s", ino, ierr, m), ierr == nil && ino != initIPCInode && mok)

	// #178: the trampoline's abstract socket scope holds on this kernel.
	aerr := e.abstractScoped()
	pass("abstract-unix", fmt.Sprint(aerr), aerr == nil)

	// Item 1: CPU settings land on a unit under carlos-instances.slice.
	cg, cerr := e.selfCgroup()
	if cerr != nil {
		add("cpu-limits", "fail", cerr.Error())
		add("io-weight", "fail", cerr.Error())
		return
	}
	cpuMax := readTrim(filepath.Join(cg, "cpu.max"))
	cpuWeight := readTrim(filepath.Join(cg, "cpu.weight"))
	pass("cpu-limits", fmt.Sprintf("cpu.max=%q cpu.weight=%q", cpuMax, cpuWeight), cpuMax == probeCPUMax && cpuWeight == probeCPUWeight)

	// Item 1: the IO weight lands too, and says whether anything on this
	// box enforces it.
	io, ioErr := os.ReadFile(filepath.Join(cg, "io.weight"))
	ioFirst, _, _ := strings.Cut(strings.TrimSpace(string(io)), "\n")
	switch {
	case ioErr != nil:
		add("io-weight", "unverified", "no io.weight here ("+ioErr.Error()+"); IO is not weighted")
	case ioFirst != probeIOWeight:
		add("io-weight", "fail", fmt.Sprintf("io.weight=%q, want %q", ioFirst, probeIOWeight))
	case !e.ioEnforced(cg):
		add("io-weight", "unverified", "weights are set, but no disk here has io.cost or BFQ to enforce them")
	default:
		add("io-weight", "ok", "")
	}
}

// mdweHeld is the mdwe line: a mapping both writable and executable is
// refused, so MemoryDenyWriteExecute=yes is in force (R11, C10). Neither
// probe ever gets the jit drop-in, so this proves the default every other
// unit starts from. systemd 257 enforces the setting with
// prctl(PR_SET_MDWE) where the kernel has it (6.3 on), whose refusal is
// EACCES, and with a seccomp filter answering EPERM elsewhere; either is
// the setting at work. A mapping that succeeds, or any other error, is
// not.
func mdweHeld(e probeEnv) (detail string, ok bool) {
	err := e.mmapWX()
	if errors.Is(err, syscall.EACCES) || errors.Is(err, syscall.EPERM) {
		return "", true
	}
	return fmt.Sprintf("mmap(PROT_WRITE|PROT_EXEC) = %v", err), false
}

// syscallFilterHeld is the syscall-filter line (#527 Q5): io_uring_setup
// and keyctl both answer ENOSYS, the units' SystemCallErrorNumber=, so the
// filter is in force. keyctl is the presence check: it reaches the kernel
// for any unprivileged process on a kernel with keys, so an io_uring
// refused only by kernel.io_uring_disabled (EPERM) does not pass. Any
// other answer, success included, names the call and fails.
func syscallFilterHeld(e probeEnv) (detail string, ok bool) {
	ok = true
	var bad []string
	for _, c := range []struct {
		name string
		call func() error
	}{{"io_uring_setup", e.ioUringSetup}, {"keyctl", e.keyctl}} {
		if err := c.call(); !errors.Is(err, syscall.ENOSYS) {
			ok = false
			bad = append(bad, fmt.Sprintf("%s = %v, want ENOSYS", c.name, err))
		}
	}
	return strings.Join(bad, "; "), ok
}

// ptsPrivate is the pts-private line (Plan 2 deviation 8): the private
// /dev carries no terminal of the host's. /dev/pts lists nothing and
// /dev/ptmx cannot be opened, so no pty can be made or reached from in
// here. Both probes run it (rootfs Plan 6 added it to the binary probe).
func ptsPrivate(e probeEnv) (detail string, ok bool) {
	d, empty := exactly(e.devPts)
	perr := e.openPtmx()
	if perr == nil {
		d = strings.TrimSpace(d + " /dev/ptmx opened")
	}
	return d, empty && perr != nil
}

// boxAddr is one line of root's box-addrs file: an address of the box,
// and whether the edge fence (#990) exempts it, so that an instance
// reaches the edge there on TCP 80 and 443.
type boxAddr struct {
	addr  netip.Addr
	fence bool
}

// readBoxAddrs reads root's box-addrs file: one address a line, followed
// by " edge" when the edge fence exempts it.
func readBoxAddrs(e probeEnv) ([]boxAddr, error) {
	b, err := os.ReadFile(e.boxAddrs)
	if err != nil {
		return nil, err
	}
	var out []boxAddr
	for _, line := range strings.Split(string(b), "\n") {
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		a, err := netip.ParseAddr(fields[0])
		if err != nil || len(fields) > 2 || (len(fields) == 2 && fields[1] != instancectl.BoxAddrFenceMark) {
			return nil, fmt.Errorf("%s: %q is not an address line", e.boxAddrs, line)
		}
		out = append(out, boxAddr{addr: a, fence: len(fields) == 2})
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("no address in %s", e.boxAddrs)
	}
	return out, nil
}

// boxAddrClosed is the #367 line: a datagram to every address of the box
// is refused (EPERM), fenced or not. Under the edge fence the refusal is
// the fence's drop rule rather than the slice deny, so this line also
// shows the fence's cgroup match is live.
func boxAddrClosed(e probeEnv) (verdict, detail string) {
	addrs, err := readBoxAddrs(e)
	if err != nil {
		return "fail", err.Error()
	}
	var failed, unrouted []string
	for _, b := range addrs {
		a := b.addr
		network := "udp4"
		if a.Is6() {
			network = "udp6"
		}
		err := e.sendUDP(network, net.JoinHostPort(a.String(), "9"))
		switch {
		case errors.Is(err, syscall.EPERM):
		case a.Is6() && noV6(err):
			unrouted = append(unrouted, a.String())
		default:
			failed = append(failed, fmt.Sprintf("%s: sendto = %v", a, err))
		}
	}
	switch {
	case len(failed) > 0:
		return "fail", strings.Join(failed, "; ")
	case len(unrouted) > 0:
		return "unverified", "no route to " + strings.Join(unrouted, ", ") + "; deny not exercised"
	}
	return "ok", ""
}

// boxAddrPortsProbe is the TCP port box-addr-ports dials: ssh's, the
// listener a box most often has on all its addresses.
const boxAddrPortsProbe = 22

// boxAddrPorts (#990): a TCP connection to a port other than the edge's
// on any address of the box does not open, fenced or not. A refusal, an
// EPERM or a timeout all pass; only a connection fails.
func boxAddrPorts(e probeEnv) (verdict, detail string) {
	addrs, err := readBoxAddrs(e)
	if err != nil {
		return "fail", err.Error()
	}
	var failed []string
	for _, b := range addrs {
		target := netip.AddrPortFrom(b.addr, boxAddrPortsProbe).String()
		if err := e.connectTCP(target, 2*time.Second); err == nil {
			failed = append(failed, target+": connected")
		}
	}
	if len(failed) > 0 {
		return "fail", strings.Join(failed, "; ")
	}
	return "ok", ""
}

// boxAddrEdge (#990): on every address the edge fence exempts, the edge
// answers on TCP 443 or 80 (a box may serve only one). It never fails
// the probe: an edge that is down or restarting is not an isolation
// fault. It says "unverified" when the fence is off on this box or the
// edge did not answer.
func boxAddrEdge(e probeEnv) (verdict, detail string) {
	addrs, err := readBoxAddrs(e)
	if err != nil {
		return "unverified", err.Error()
	}
	var fenced, missed []string
	for _, b := range addrs {
		if !b.fence {
			continue
		}
		fenced = append(fenced, b.addr.String())
		var errs []string
		for _, port := range []uint16{443, 80} {
			target := netip.AddrPortFrom(b.addr, port).String()
			err := e.connectTCP(target, 2*time.Second)
			if err == nil {
				errs = nil
				break
			}
			errs = append(errs, fmt.Sprintf("%s: %v", target, err))
		}
		missed = append(missed, errs...)
	}
	switch {
	case len(fenced) == 0:
		return "unverified", "same-box calls are off on this box"
	case len(missed) > 0:
		return "unverified", "the edge did not answer: " + strings.Join(missed, "; ")
	}
	return "ok", ""
}

// noV6 is an answer that means the box has no IPv6 path for that
// address, so the fence was never asked.
func noV6(err error) bool {
	return errors.Is(err, syscall.ENETUNREACH) || errors.Is(err, syscall.EADDRNOTAVAIL) || errors.Is(err, syscall.EAFNOSUPPORT)
}

func readTrim(path string) string {
	b, err := os.ReadFile(path)
	if err != nil {
		return "<" + err.Error() + ">"
	}
	return strings.TrimSpace(string(b))
}
