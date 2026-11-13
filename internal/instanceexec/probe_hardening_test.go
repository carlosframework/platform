//go:build linux

package instanceexec

import (
	"errors"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/instancectl"
)

// The probe refuses readiness for each property the hardening adds (#214
// items 1-3, #178), naming the line.
func TestProbeFailsOnEachMissingHardening(t *testing.T) {
	cases := map[string]func(t *testing.T, e *probeEnv){
		"opt-own-build": func(t *testing.T, e *probeEnv) {
			if err := os.MkdirAll(filepath.Join(e.optRoot, "versions"), 0o755); err != nil {
				t.Fatal(err)
			}
		},
		"dns": func(t *testing.T, e *probeEnv) {
			e.sendUDP = func(string, string) error { return syscall.EPERM }
		},
		"loopback-v4": func(t *testing.T, e *probeEnv) {
			e.sendUDP = func(_, addr string) error {
				if addr == "127.0.0.1:9" || addr == "10.0.0.2:53" {
					return nil
				}
				return syscall.EPERM
			}
		},
		"private-v4": func(t *testing.T, e *probeEnv) {
			e.sendUDP = func(_, addr string) error {
				if addr == "172.31.255.254:9" || addr == "10.0.0.2:53" {
					return nil
				}
				return syscall.EPERM
			}
		},
		"private-v6": func(t *testing.T, e *probeEnv) {
			e.sendUDP = func(_, addr string) error {
				if addr == "[fd00::1]:9" || addr == "10.0.0.2:53" {
					return nil
				}
				return syscall.EPERM
			}
		},
		"ipc-private": func(t *testing.T, e *probeEnv) {
			e.ipcInode = func() (uint64, error) { return initIPCInode, nil }
		},
		"abstract-unix": func(t *testing.T, e *probeEnv) {
			e.abstractScoped = func() error { return errAbstractReached }
		},
		"cpu-limits": func(t *testing.T, e *probeEnv) {
			cg, _ := e.selfCgroup()
			if err := os.WriteFile(filepath.Join(cg, "cpu.max"), []byte("max 100000\n"), 0o644); err != nil {
				t.Fatal(err)
			}
		},
		"io-weight": func(t *testing.T, e *probeEnv) {
			cg, _ := e.selfCgroup()
			if err := os.WriteFile(filepath.Join(cg, "io.weight"), []byte("default 100\n"), 0o644); err != nil {
				t.Fatal(err)
			}
		},
	}
	for check, breakIt := range cases {
		t.Run(check, func(t *testing.T) {
			e := goodEnv(t)
			breakIt(t, &e)
			r := runChecks(e)
			if r.Ready || verdict(r, check) != "fail" {
				t.Errorf("%s broken yet ready=%v verdict=%s", check, r.Ready, verdict(r, check))
			}
		})
	}
}

// A host mqueue visible in the namespace fails ipc-private even with a
// private namespace inode.
func TestProbeFailsOnAVisibleHostMqueue(t *testing.T) {
	e := goodEnv(t)
	if err := os.WriteFile(filepath.Join(e.devMqueue, "q"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if r := runChecks(e); r.Ready || verdict(r, "ipc-private") != "fail" {
		t.Errorf("host mqueue visible yet ready=%v", r.Ready)
	}
}

// A loopback resolver other than resolved's stub is refused by policy,
// and the probe names it rather than passing on a reachable address.
func TestProbeRefusesALoopbackResolver(t *testing.T) {
	e := goodEnv(t)
	if err := os.WriteFile(e.resolvConf, []byte("nameserver 127.0.0.1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	e.sendUDP = func(string, string) error { return syscall.EPERM }
	if r := runChecks(e); r.Ready || verdict(r, "dns") != "fail" {
		t.Errorf("loopback resolver yet ready=%v", r.Ready)
	}
}

// Unverified, not failed: no IPv6 on the box, and IO weights with no
// controller to enforce them.
func TestProbeUnverifiedLinesDoNotBlock(t *testing.T) {
	e := goodEnv(t)
	e.sendUDP = func(network, addr string) error {
		if addr == "10.0.0.2:53" {
			return nil
		}
		if network == "udp6" {
			return syscall.ENETUNREACH
		}
		return syscall.EPERM
	}
	e.ioEnforced = func(string) bool { return false }
	r := runChecks(e)
	if !r.Ready {
		t.Fatalf("not ready: %+v", r.Lines)
	}
	for _, c := range []string{"loopback-v6", "private-v6", "io-weight"} {
		if v := verdict(r, c); v != "unverified" {
			t.Errorf("%s = %s, want unverified", c, v)
		}
	}
}

// The real Landlock scope on this kernel (#178): a scoped thread cannot
// connect to an abstract name bound outside its domain, while the
// unscoped process still can. Skipped where the kernel lacks ABI 6.
func TestScopeAbstractUnixRefusesAnOutsideName(t *testing.T) {
	name := "@carlos-scope-test-" + randomName()
	ln, err := net.Listen("unix", name)
	if err != nil {
		t.Skipf("abstract listen: %v", err)
	}
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			c.Close()
		}
	}()
	res := make(chan error, 1)
	go func() {
		runtime.LockOSThread() // never unlocked: the thread dies scoped
		if err := ScopeAbstractUnix(); err != nil {
			res <- err
			return
		}
		c, err := net.Dial("unix", name)
		if err == nil {
			c.Close()
			res <- errAbstractReached
			return
		}
		res <- unwrapErrno(err)
	}()
	err = <-res
	if err != nil && !errors.Is(err, syscall.EPERM) && !errors.Is(err, errAbstractReached) {
		t.Skipf("no Landlock scope here: %v", err)
	}
	if !errors.Is(err, syscall.EPERM) {
		t.Fatalf("scoped connect = %v, want EPERM", err)
	}
	c, err := net.Dial("unix", name)
	if err != nil {
		t.Fatalf("unscoped connect after the scoped thread: %v", err)
	}
	c.Close()
	if err := realAbstractCheck(); err != nil {
		t.Errorf("realAbstractCheck = %v", err)
	}
}

// An allowed resolver must open only a resolver (#214 item 3, review F1):
// one that answers on a non-DNS port fails resolver-ports. One that is an
// address of this box is the control service's refusal (resolver-local).
func TestProbeResolverPortsLine(t *testing.T) {
	e := goodEnv(t)
	if r := runChecks(e); verdict(r, "resolver-ports") != "ok" {
		t.Fatalf("good fixture: resolver-ports = %s", verdict(r, "resolver-ports"))
	}
	e.connectTCP = func(addr string, _ time.Duration) error {
		if addr == "10.0.0.2:22" {
			return nil
		}
		return syscall.ETIMEDOUT
	}
	if r := runChecks(e); r.Ready || verdict(r, "resolver-ports") != "fail" {
		t.Errorf("resolver answering on 22 yet ready=%v", r.Ready)
	}
}

// resolved's stub is never a resolver an instance may use: the namespace
// should have replaced it with the upstream list, and if it did not, dns
// fails with the reason.
func TestProbeRefusesTheResolvedStub(t *testing.T) {
	e := goodEnv(t)
	if err := os.WriteFile(e.resolvConf, []byte("nameserver 127.0.0.53\noptions edns0 trust-ad\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	e.sendUDP = func(string, string) error { return nil }
	if r := runChecks(e); r.Ready || verdict(r, "dns") != "fail" {
		t.Errorf("stub resolver yet ready=%v", r.Ready)
	}
}

// #367, binary probe half: the same rule as TestRootfsBoxAddrClosed (Task 7),
// now in the binary probe's report through networkAndIPCChecks.
func TestBinaryProbeBoxAddrClosed(t *testing.T) {
	e := goodEnv(t) // lists 10.0.3.17 and 2001:db8::7; sendUDP answers EPERM
	if r := runChecks(e); verdict(r, "box-addr") != "ok" {
		t.Fatalf("box-addr = %s: %s", verdict(r, "box-addr"), detail(r, "box-addr"))
	}
	e = goodEnv(t)
	inner := e.sendUDP
	e.sendUDP = func(network, addr string) error {
		if strings.HasPrefix(addr, "[2001:db8::7]") {
			return nil // reachable
		}
		return inner(network, addr)
	}
	if r := runChecks(e); r.Ready || verdict(r, "box-addr") != "fail" || !strings.Contains(detail(r, "box-addr"), "2001:db8::7") {
		t.Errorf("a reachable box address passed: %s %s", verdict(r, "box-addr"), detail(r, "box-addr"))
	}
	e = goodEnv(t)
	os.Remove(e.boxAddrs)
	if r := runChecks(e); r.Ready || verdict(r, "box-addr") != "fail" {
		t.Error("a missing box-addrs list passed")
	}
	// Both probes report it once: the rootfs probe no longer calls it itself.
	if n := countLines(runChecks(goodEnv(t)), "box-addr"); n != 1 {
		t.Errorf("the binary report has %d box-addr lines, want 1", n)
	}
	if n := countLines(runRootfsChecks(goodRootfsEnv(t)), "box-addr"); n != 1 {
		t.Errorf("the rootfs report has %d box-addr lines, want 1", n)
	}
}

// The binary probe's /opt/carlos holds root's box-addrs beside the binary
// and the unit's own build, and nothing else.
func TestBinaryProbeOptListsTheBoxAddrs(t *testing.T) {
	if r := runChecks(goodEnv(t)); verdict(r, "opt-own-build") != "ok" {
		t.Fatalf("opt-own-build = %s: %s", verdict(r, "opt-own-build"), detail(r, "opt-own-build"))
	}
	e := goodEnv(t)
	if err := os.WriteFile(filepath.Join(e.optRoot, "versions"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if r := runChecks(e); r.Ready || verdict(r, "opt-own-build") != "fail" {
		t.Errorf("a stray entry beside box-addrs passed: %s", verdict(r, "opt-own-build"))
	}
}

// countLines is how many lines of r name check.
func countLines(r instancectl.ProbeReport, check string) int {
	n := 0
	for _, l := range r.Lines {
		if l.Check == check {
			n++
		}
	}
	return n
}

// #990: box-addr-ports fails only when a non-edge TCP port connects on a
// box address; box-addr-edge reads the " edge" mark root writes beside an
// address the edge fence exempts, and never fails the probe.
func TestProbeEdgeFenceLines(t *testing.T) {
	fenced := func(t *testing.T) probeEnv {
		e := goodEnv(t)
		if err := os.WriteFile(e.boxAddrs, []byte("10.0.3.17\n203.0.113.7 edge\n2001:db8::7 edge\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		return e
	}
	refused := errors.New("connect: connection refused")

	// Fence on, edge answering on 443, every other port refused.
	e := fenced(t)
	var dialled []string
	e.connectTCP = func(addr string, _ time.Duration) error {
		dialled = append(dialled, addr)
		if strings.HasSuffix(addr, ":443") {
			return nil
		}
		return refused
	}
	r := runChecks(e)
	for _, line := range []string{"box-addr", "box-addr-ports", "box-addr-edge"} {
		if verdict(r, line) != "ok" {
			t.Errorf("%s = %s: %s", line, verdict(r, line), detail(r, line))
		}
	}
	for _, want := range []string{"10.0.3.17:22", "203.0.113.7:22", "[2001:db8::7]:22", "203.0.113.7:443", "[2001:db8::7]:443"} {
		if !slices.Contains(dialled, want) {
			t.Errorf("did not dial %s: %v", want, dialled)
		}
	}
	if slices.Contains(dialled, "10.0.3.17:443") || slices.Contains(dialled, "203.0.113.7:80") {
		t.Error("dialled the edge on an address the fence does not exempt")
	}

	// Port 22 connects on a fenced address: the fence is not holding.
	e = fenced(t)
	e.connectTCP = func(addr string, _ time.Duration) error {
		if strings.HasPrefix(addr, "203.0.113.7:") {
			return nil
		}
		return refused
	}
	if r := runChecks(e); r.Ready || verdict(r, "box-addr-ports") != "fail" || !strings.Contains(detail(r, "box-addr-ports"), "203.0.113.7:22") {
		t.Errorf("a connected port 22 passed: %s %s", verdict(r, "box-addr-ports"), detail(r, "box-addr-ports"))
	}

	// An edge serving only plain HTTP answers on 80: ok.
	e = fenced(t)
	e.connectTCP = func(addr string, _ time.Duration) error {
		if strings.HasSuffix(addr, ":80") {
			return nil
		}
		return refused
	}
	if r := runChecks(e); verdict(r, "box-addr-edge") != "ok" {
		t.Errorf("edge on 80 only: %s %s", verdict(r, "box-addr-edge"), detail(r, "box-addr-edge"))
	}

	// The edge is down: unverified, and the box stays ready.
	e = fenced(t)
	e.connectTCP = func(string, time.Duration) error { return refused }
	if r := runChecks(e); !r.Ready || verdict(r, "box-addr-edge") != "unverified" {
		t.Errorf("edge down: ready=%v box-addr-edge=%s %s", r.Ready, verdict(r, "box-addr-edge"), detail(r, "box-addr-edge"))
	}

	// The fence is off: no edge dial, unverified, ready.
	e = goodEnv(t)
	dialled = nil
	e.connectTCP = func(addr string, _ time.Duration) error { dialled = append(dialled, addr); return refused }
	if r := runChecks(e); !r.Ready || verdict(r, "box-addr-edge") != "unverified" || !strings.Contains(detail(r, "box-addr-edge"), "off") {
		t.Errorf("fence off: ready=%v box-addr-edge=%s %s", r.Ready, verdict(r, "box-addr-edge"), detail(r, "box-addr-edge"))
	}
	for _, d := range dialled {
		box := strings.HasPrefix(d, "10.0.3.17:") || strings.HasPrefix(d, "[2001:db8::7]:")
		if box && (strings.HasSuffix(d, ":443") || strings.HasSuffix(d, ":80")) {
			t.Errorf("dialled the edge with the fence off: %s", d)
		}
	}

	// A mark root never writes is refused, failing box-addr.
	e = goodEnv(t)
	if err := os.WriteFile(e.boxAddrs, []byte("203.0.113.7 open\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if r := runChecks(e); r.Ready || verdict(r, "box-addr") != "fail" {
		t.Errorf("an unknown mark passed: %s %s", verdict(r, "box-addr"), detail(r, "box-addr"))
	}
}
