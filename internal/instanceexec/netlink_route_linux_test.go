//go:build linux

package instanceexec

import (
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"syscall"
	"testing"

	"golang.org/x/sys/unix"
)

// netlinkHelperEnv makes the test binary a helper: it scopes itself with
// ScopeNetlinkRoute (stage "scope") or only reports, inheriting the scope
// across an exec (stage "inherited"), and prints one line per socket.
const netlinkHelperEnv = "CARLOS_NETLINK_SCOPE_HELPER"

// TestNetlinkScopeHelper is not a test: it is the process the two tests
// below run (go test's re-exec pattern).
func TestNetlinkScopeHelper(t *testing.T) {
	stage := os.Getenv(netlinkHelperEnv)
	if stage == "" {
		t.Skip("helper process only")
	}
	if stage == "privileged-delete" {
		// In a new user and network namespace this process holds
		// CAP_NET_ADMIN over the namespace: the delete must reach the
		// device lookup and fail there, leaving the addresses alone.
		// The prerequisite is a working route dump; an environment that
		// refuses it (a sandbox's own filter) says so and nothing else.
		before, err := syscall.NetlinkRIB(syscall.RTM_GETADDR, syscall.AF_UNSPEC)
		if err != nil {
			fmt.Printf("unavailable=%s\n", strings.ReplaceAll(err.Error(), " ", "_"))
			os.Exit(0)
		}
		derr := netlinkDeleteRefused()
		after, err := syscall.NetlinkRIB(syscall.RTM_GETADDR, syscall.AF_UNSPEC)
		if err != nil {
			fmt.Printf("after-dump=%s\n", strings.ReplaceAll(err.Error(), " ", "_"))
			os.Exit(4)
		}
		fmt.Printf("delete=%v same=%v\n", strings.ReplaceAll(fmt.Sprint(derr), " ", "_"), string(before) == string(after))
		os.Exit(0)
	}
	// A second OS thread, started and parked before the scope, opens a
	// sock_diag socket after it: TSYNC must have reached it.
	ready, scoped, done := make(chan struct{}), make(chan struct{}), make(chan string)
	go func() {
		runtime.LockOSThread()
		close(ready)
		<-scoped
		fd, err := unix.Socket(unix.AF_NETLINK, unix.SOCK_RAW|unix.SOCK_CLOEXEC, unix.NETLINK_SOCK_DIAG)
		if err != nil {
			done <- strings.ReplaceAll(err.(syscall.Errno).Error(), " ", "_")
			return
		}
		unix.Close(fd)
		done <- "open"
	}()
	<-ready
	if stage == "scope" {
		if err := ScopeNetlinkRoute(); err != nil {
			fmt.Println("scope", err)
			os.Exit(3)
		}
	}
	close(scoped)
	fmt.Println(netlinkSocketReport() + " thread=" + <-done)
	if stage == "scope" {
		// Exec this binary again: the filter must survive execve.
		cmd := exec.Command(os.Args[0], "-test.run=^TestNetlinkScopeHelper$")
		cmd.Env = append(os.Environ(), netlinkHelperEnv+"=inherited")
		out, err := cmd.Output()
		fmt.Print("inherited ", string(out))
		if err != nil {
			fmt.Println("inherited exec", err)
		}
	}
	os.Exit(0)
}

// netlinkSocketReport opens one socket of each kind and names the result:
// route, then every other netlink protocol, then inet and unix.
func netlinkSocketReport() string {
	var b strings.Builder
	open := func(family, typ, proto int) string {
		fd, err := unix.Socket(family, typ|unix.SOCK_CLOEXEC, proto)
		if err != nil {
			return strings.ReplaceAll(err.(syscall.Errno).Error(), " ", "_")
		}
		unix.Close(fd)
		return "open"
	}
	fmt.Fprintf(&b, "route=%s", open(unix.AF_NETLINK, unix.SOCK_RAW, unix.NETLINK_ROUTE))
	fmt.Fprintf(&b, " route-dgram=%s", open(unix.AF_NETLINK, unix.SOCK_DGRAM, unix.NETLINK_ROUTE))
	for p := 1; p < 32; p++ {
		fmt.Fprintf(&b, " p%d=%s", p, open(unix.AF_NETLINK, unix.SOCK_RAW, p))
	}
	// A protocol with high bits set is the kernel's int: still not route.
	fmt.Fprintf(&b, " phigh=%s", open(unix.AF_NETLINK, unix.SOCK_RAW, 0x10004))
	pair := func(proto int) string {
		_, err := unix.Socketpair(unix.AF_NETLINK, unix.SOCK_RAW|unix.SOCK_CLOEXEC, proto)
		if err != nil {
			return strings.ReplaceAll(err.(syscall.Errno).Error(), " ", "_")
		}
		return "open"
	}
	fmt.Fprintf(&b, " pair0=%s pair4=%s", pair(0), pair(4))
	del := "nil"
	if err := netlinkDeleteRefused(); err != nil {
		del = err.Error()
	}
	fmt.Fprintf(&b, " delete=%s", strings.ReplaceAll(del, " ", "_"))
	fmt.Fprintf(&b, " inet=%s unix=%s", open(unix.AF_INET, unix.SOCK_DGRAM, 0), open(unix.AF_UNIX, unix.SOCK_STREAM, 0))
	return b.String()
}

func runNetlinkHelper(t *testing.T, stage string) string {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^TestNetlinkScopeHelper$")
	cmd.Env = append(os.Environ(), netlinkHelperEnv+"="+stage)
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("helper %s: %v\n%s", stage, err, out)
	}
	return string(out)
}

// fields parses a helper line into name -> result.
func netlinkFields(line string) map[string]string {
	f := map[string]string{}
	for _, kv := range strings.Fields(line) {
		k, v, _ := strings.Cut(kv, "=")
		f[k] = v
	}
	return f
}

// #1419: after ScopeNetlinkRoute a process opens NETLINK_ROUTE sockets
// and no other netlink protocol (EAFNOSUPPORT, what a unit without
// AF_NETLINK answers), socketpair is refused the same way, a change over
// route is refused (EPERM, this test runs without CAP_NET_ADMIN), inet
// and unix answer as they did before the scope, and an exec'd child keeps
// all of it.
func TestScopeNetlinkRouteNarrowsNetlinkToRoute(t *testing.T) {
	// As root the delete check would reach the kernel's address lookup:
	// only that expectation is skipped.
	root := os.Geteuid() == 0
	before := netlinkFields(strings.TrimSpace(runNetlinkHelper(t, "plain")))
	if before["route"] != "open" {
		t.Skipf("this environment refuses NETLINK_ROUTE already: %v", before)
	}
	out := runNetlinkHelper(t, "scope")
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if len(lines) != 2 || !strings.HasPrefix(lines[1], "inherited ") {
		t.Fatalf("helper output:\n%s", out)
	}
	eaf := strings.ReplaceAll(syscall.EAFNOSUPPORT.Error(), " ", "_")
	for i, line := range []string{lines[0], strings.TrimPrefix(lines[1], "inherited ")} {
		f := netlinkFields(line)
		wants := map[string]string{
			"route": "open", "route-dgram": "open", "phigh": eaf, "pair4": eaf, "pair0": eaf,
			"thread": eaf,
			"delete": strings.ReplaceAll(syscall.EPERM.Error(), " ", "_"),
			"inet":   before["inet"], "unix": before["unix"],
		}
		if root {
			delete(wants, "delete")
		}
		for k, want := range wants {
			if f[k] != want {
				t.Errorf("line %d: %s=%s, want %s", i, k, f[k], want)
			}
		}
		for p := 1; p < 32; p++ {
			if k := fmt.Sprintf("p%d", p); f[k] != eaf {
				t.Errorf("line %d: netlink protocol %d = %s, want %s", i, p, f[k], eaf)
			}
		}
	}
}

// runFilter is classic BPF as seccomp runs it, for the four instruction
// kinds netlinkRouteFilter uses, over a little-endian seccomp_data of nr,
// arch and the full 64-bit args 0 and 2 (low words at 16 and 32, high
// words at 20 and 36).
func runFilter(t *testing.T, prog []unix.SockFilter, nr, arch uint32, arg0, arg2 uint64) uint32 {
	t.Helper()
	data := map[uint32]uint32{0: nr, 4: arch, 16: uint32(arg0), 20: uint32(arg0 >> 32), 32: uint32(arg2), 36: uint32(arg2 >> 32)}
	var a uint32
	for pc := 0; pc < len(prog); pc++ {
		ins := prog[pc]
		switch ins.Code {
		case unix.BPF_LD | unix.BPF_W | unix.BPF_ABS:
			v, ok := data[ins.K]
			if !ok {
				t.Fatalf("load of offset %d", ins.K)
			}
			a = v
		case unix.BPF_JMP | unix.BPF_JEQ | unix.BPF_K:
			if a == ins.K {
				pc += int(ins.Jt)
			} else {
				pc += int(ins.Jf)
			}
		case unix.BPF_JMP | unix.BPF_JSET | unix.BPF_K:
			if a&ins.K != 0 {
				pc += int(ins.Jt)
			} else {
				pc += int(ins.Jf)
			}
		case unix.BPF_RET | unix.BPF_K:
			return ins.K
		default:
			t.Fatalf("instruction %d: code %#x", pc, ins.Code)
		}
	}
	t.Fatal("ran off the end")
	return 0
}

// The program, run for both architectures' syscall numbers (amd64 socket
// 41, socketpair 53; arm64 198, 199): only netlink sockets of another
// protocol are refused, a nonnative or x32 call is ENOSYS, never a kill,
// and every other call falls through to ALLOW (the unit's own filters
// still apply).
func TestNetlinkRouteFilterProgram(t *testing.T) {
	refuse := unix.SECCOMP_RET_ERRNO | uint32(unix.EAFNOSUPPORT)
	enosys := unix.SECCOMP_RET_ERRNO | uint32(unix.ENOSYS)
	allow := uint32(unix.SECCOMP_RET_ALLOW)
	for _, a := range []struct {
		name                 string
		arch, sock, pair, rd uint32
	}{
		{"amd64", unix.AUDIT_ARCH_X86_64, 41, 53, 0},
		{"arm64", unix.AUDIT_ARCH_AARCH64, 198, 199, 63},
	} {
		prog := netlinkRouteFilter(a.arch, a.sock, a.pair)
		for _, c := range []struct {
			name     string
			nr, arch uint32
			a0, a2   uint64
			want     uint32
		}{
			{"route socket", a.sock, a.arch, unix.AF_NETLINK, 0, allow},
			{"sock_diag socket", a.sock, a.arch, unix.AF_NETLINK, 4, refuse},
			{"uevent socket", a.sock, a.arch, unix.AF_NETLINK, 15, refuse},
			{"high-bit protocol", a.sock, a.arch, unix.AF_NETLINK, 0x10004, refuse},
			{"sock_diag socketpair", a.pair, a.arch, unix.AF_NETLINK, 4, refuse},
			{"route socketpair", a.pair, a.arch, unix.AF_NETLINK, 0, refuse},
			// The kernel reads int family and protocol, the low words.
			{"high word on the family", a.sock, a.arch, 1<<32 | unix.AF_NETLINK, 4, refuse},
			{"high word on sock_diag", a.sock, a.arch, unix.AF_NETLINK, 1<<32 | 4, refuse},
			{"high word only (the kernel's route)", a.sock, a.arch, unix.AF_NETLINK, 1 << 32, allow},
			{"high word on inet", a.sock, a.arch, 1<<32 | unix.AF_INET, 4, allow},
			{"inet socket", a.sock, a.arch, unix.AF_INET, 4, allow},
			{"unix socketpair", a.pair, a.arch, unix.AF_UNIX, 0, allow},
			{"another call", a.rd, a.arch, unix.AF_NETLINK, 4, allow},
			{"nonnative", a.sock, unix.AUDIT_ARCH_I386, unix.AF_NETLINK, 4, enosys},
			{"x32", a.sock | 0x40000000, a.arch, unix.AF_NETLINK, 4, enosys},
		} {
			if got := runFilter(t, prog, c.nr, c.arch, c.a0, c.a2); got != c.want {
				t.Errorf("%s %s: %#x, want %#x", a.name, c.name, got, c.want)
			}
		}
		for _, s := range prog {
			if s.Code == unix.BPF_RET|unix.BPF_K && s.K == unix.SECCOMP_RET_KILL_PROCESS {
				t.Errorf("%s: the filter kills", a.name)
			}
		}
	}
}

// Astra R2 P1: with CAP_NET_ADMIN (a new user and network namespace, so
// nothing real is at stake) the read-only witness still changes nothing:
// it names interface index 0, which no device has, so the kernel answers
// ENODEV and the namespace's addresses are as they were. ENODEV is the
// device lookup's answer, made before any address is looked at; naming
// lo (index 1) instead would answer EADDRNOTAVAIL here, so the test also
// catches a return to a real interface.
func TestNetlinkDeleteCannotChangeTheBox(t *testing.T) {
	if deleteTargetIndex != 0 {
		t.Fatalf("netlinkDeleteRefused names interface %d; it must name 0, which no device has", deleteTargetIndex)
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestNetlinkScopeHelper$")
	cmd.Env = append(os.Environ(), netlinkHelperEnv+"=privileged-delete")
	cmd.SysProcAttr = &syscall.SysProcAttr{
		Cloneflags:  syscall.CLONE_NEWUSER | syscall.CLONE_NEWNET,
		UidMappings: []syscall.SysProcIDMap{{ContainerID: 0, HostID: os.Getuid(), Size: 1}},
		GidMappings: []syscall.SysProcIDMap{{ContainerID: 0, HostID: os.Getgid(), Size: 1}},
	}
	var stdout, stderr strings.Builder
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	// Only a namespace that cannot be made is a skip; a helper that
	// started and then failed is a failure (Astra R3 P2).
	if err := cmd.Start(); err != nil {
		t.Skipf("no user and network namespace here: %v", err)
	}
	if err := cmd.Wait(); err != nil {
		t.Fatalf("privileged helper: %v\nstdout: %s\nstderr: %s", err, stdout.String(), stderr.String())
	}
	got := strings.TrimSpace(stdout.String())
	if strings.HasPrefix(got, "unavailable=") {
		t.Skipf("this environment refuses a route dump inside the namespace: %s", got)
	}
	enodev := strings.ReplaceAll(syscall.ENODEV.Error(), " ", "_")
	if got != "delete="+enodev+" same=true" {
		t.Errorf("privileged delete: %q, want delete=%s same=true", got, enodev)
	}
}
