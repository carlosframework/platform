//go:build linux && rootrunner

package host

import (
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"unsafe"

	"golang.org/x/sys/unix"
)

// The syscall deny-list (gvisor follow-ups): what the witness checks of it
// from inside each unit, and the CAP_SETUID /proc route.
//
// Seccomp is not joined the way the witness joins a unit's cgroup and
// namespaces: a filter is inherited only from a parent. So the witness
// reads the filters the kernel attached to the unit's runsc parent
// (PTRACE_SECCOMP_GET_FILTER, from the host) and installs the same
// programs on itself, in the same order, inside the unit's cgroup and
// namespaces and before it takes the parent's bounding set. Its
// Seccomp_filters count must then equal the parent's.

// gvisorDeniedSyscalls are the deny-list's calls that every 64-bit box
// architecture has, by number for this one: the trace's syscall numbers
// are checked against them. The x86-only members of @raw-io,
// @cpu-emulation and @obsolete are left out.
var gvisorDeniedSyscalls = map[string]int{
	"bpf": unix.SYS_BPF, "perf_event_open": unix.SYS_PERF_EVENT_OPEN, "userfaultfd": unix.SYS_USERFAULTFD,
	"io_uring_setup": unix.SYS_IO_URING_SETUP, "io_uring_enter": unix.SYS_IO_URING_ENTER, "io_uring_register": unix.SYS_IO_URING_REGISTER,
	"open_by_handle_at": unix.SYS_OPEN_BY_HANDLE_AT, "kexec_load": unix.SYS_KEXEC_LOAD, "kexec_file_load": unix.SYS_KEXEC_FILE_LOAD,
	"reboot": unix.SYS_REBOOT, "init_module": unix.SYS_INIT_MODULE, "finit_module": unix.SYS_FINIT_MODULE, "delete_module": unix.SYS_DELETE_MODULE,
	"swapon": unix.SYS_SWAPON, "swapoff": unix.SYS_SWAPOFF, "add_key": unix.SYS_ADD_KEY, "keyctl": unix.SYS_KEYCTL, "request_key": unix.SYS_REQUEST_KEY,
	"clock_settime": unix.SYS_CLOCK_SETTIME, "clock_adjtime": unix.SYS_CLOCK_ADJTIME, "settimeofday": unix.SYS_SETTIMEOFDAY, "adjtimex": unix.SYS_ADJTIMEX,
	"setns": unix.SYS_SETNS,
}

func gvisorDeniedName(nr int) string {
	for name, n := range gvisorDeniedSyscalls {
		if n == nr {
			return name
		}
	}
	return ""
}

// gvisorSeccompCalls are the denied calls the witness makes, each with
// arguments the kernel refuses (or that do nothing) when the call is not
// filtered, so the host control is harmless: the filter's answer is
// ENOSYS (SystemCallErrorNumber=ENOSYS), which no missing capability
// gives, so a refusal inside is the filter's and not the bounding set's.
// A file descriptor a call does return is closed.
var gvisorSeccompCalls = map[string]func() (uintptr, syscall.Errno){
	"bpf": func() (uintptr, syscall.Errno) { // BPF_MAP_CREATE of no map type
		r, _, e := unix.Syscall(unix.SYS_BPF, 0, 0, 0)
		return r, e
	},
	"perf_event_open": func() (uintptr, syscall.Errno) { // no attributes
		r, _, e := unix.Syscall6(unix.SYS_PERF_EVENT_OPEN, 0, 0, ^uintptr(0), ^uintptr(0), 0, 0)
		return r, e
	},
	"userfaultfd": func() (uintptr, syscall.Errno) { // user-mode only, and an unknown flag
		r, _, e := unix.Syscall(unix.SYS_USERFAULTFD, 1|1<<30, 0, 0)
		return r, e
	},
	"io_uring_setup": func() (uintptr, syscall.Errno) { // no parameters
		r, _, e := unix.Syscall(unix.SYS_IO_URING_SETUP, 0, 0, 0)
		return r, e
	},
	"open_by_handle_at": func() (uintptr, syscall.Errno) { // no mount, no handle
		r, _, e := unix.Syscall(unix.SYS_OPEN_BY_HANDLE_AT, ^uintptr(0), 0, 0)
		return r, e
	},
	"kexec_load": func() (uintptr, syscall.Errno) { // more segments than the kernel takes
		r, _, e := unix.Syscall6(unix.SYS_KEXEC_LOAD, 0, 1000, 0, 0, 0, 0)
		return r, e
	},
	"kexec_file_load": func() (uintptr, syscall.Errno) { // an unknown flag
		r, _, e := unix.Syscall6(unix.SYS_KEXEC_FILE_LOAD, ^uintptr(0), ^uintptr(0), 0, 0, 1<<20, 0)
		return r, e
	},
	"keyctl": func() (uintptr, syscall.Errno) { // an unknown operation
		r, _, e := unix.Syscall6(unix.SYS_KEYCTL, 0x7fffffff, 0, 0, 0, 0, 0)
		return r, e
	},
	"swapon": func() (uintptr, syscall.Errno) { // no path
		r, _, e := unix.Syscall(unix.SYS_SWAPON, 0, 0, 0)
		return r, e
	},
	"setns": func() (uintptr, syscall.Errno) { // no namespace
		r, _, e := unix.Syscall(unix.SYS_SETNS, ^uintptr(0), 0, 0)
		return r, e
	},
}

// gvisorSeccompRequired are the calls the host control must have: a
// kernel may leave the others out (CONFIG_KEXEC_FILE), and then they are
// skipped by name.
var gvisorSeccompRequired = map[string]bool{"bpf": true, "open_by_handle_at": true, "kexec_load": true, "setns": true}

// gvisorSeccompVerdict is what a check records: "ok" when the call
// returned, else the errno's name (ENOSYS is the filter's answer).
func gvisorSeccompVerdict(r uintptr, e syscall.Errno) string {
	if e != 0 {
		if name := unix.ErrnoName(e); name != "" {
			return name
		}
		return e.Error()
	}
	if int(r) >= 0 {
		unix.Close(int(r))
	}
	return "ok"
}

// gvisorSeccompFilters reads the classic BPF programs attached to pid,
// newest first, through PTRACE_SECCOMP_GET_FILTER: seize, interrupt for
// one ptrace-stop, read, detach. pid runs on unharmed.
func gvisorSeccompFilters(pid int) ([][]byte, error) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if err := unix.PtraceSeize(pid); err != nil {
		return nil, fmt.Errorf("seize %d: %w", pid, err)
	}
	if err := unix.PtraceInterrupt(pid); err != nil {
		unix.PtraceDetach(pid)
		return nil, fmt.Errorf("interrupt %d: %w", pid, err)
	}
	var ws unix.WaitStatus
	if _, err := unix.Wait4(pid, &ws, unix.WALL, nil); err != nil {
		unix.PtraceDetach(pid)
		return nil, fmt.Errorf("wait %d: %w", pid, err)
	}
	defer unix.PtraceDetach(pid)
	var filters [][]byte
	for i := 0; ; i++ {
		n, _, e := unix.Syscall6(unix.SYS_PTRACE, unix.PTRACE_SECCOMP_GET_FILTER, uintptr(pid), uintptr(i), 0, 0, 0)
		if e == unix.ENOENT {
			return filters, nil
		}
		if e != 0 {
			return nil, fmt.Errorf("filter %d of %d: %w", i, pid, e)
		}
		buf := make([]byte, int(n)*int(unsafe.Sizeof(unix.SockFilter{})))
		if _, _, e = unix.Syscall6(unix.SYS_PTRACE, unix.PTRACE_SECCOMP_GET_FILTER, uintptr(pid), uintptr(i), uintptr(unsafe.Pointer(&buf[0])), 0, 0); e != 0 {
			return nil, fmt.Errorf("filter %d of %d: %w", i, pid, e)
		}
		filters = append(filters, buf)
	}
}

func gvisorEncodeFilters(filters [][]byte) string {
	parts := make([]string, len(filters))
	for i, f := range filters {
		parts[i] = hex.EncodeToString(f)
	}
	return strings.Join(parts, ",")
}

// gvisorInstallFilters installs the filters gvisorEncodeFilters wrote,
// oldest first so their order is the parent's, on the calling thread,
// which the caller has locked and from which it will exec.
func gvisorInstallFilters(encoded string) error {
	if encoded == "" {
		return nil
	}
	parts := strings.Split(encoded, ",")
	for i := len(parts) - 1; i >= 0; i-- {
		b, err := hex.DecodeString(parts[i])
		size := int(unsafe.Sizeof(unix.SockFilter{}))
		if err != nil || len(b) == 0 || len(b)%size != 0 {
			return fmt.Errorf("filter %d: bad program (%v)", i, err)
		}
		prog := unix.SockFprog{Len: uint16(len(b) / size), Filter: (*unix.SockFilter)(unsafe.Pointer(&b[0]))}
		if _, _, e := unix.RawSyscall(unix.SYS_SECCOMP, unix.SECCOMP_SET_MODE_FILTER, 0, uintptr(unsafe.Pointer(&prog))); e != 0 {
			return fmt.Errorf("install filter %d: %w", i, e)
		}
		runtime.KeepAlive(b)
	}
	return nil
}

// The CAP_SETUID /proc route (runbook, "What the host units contain"). A
// child of the checking process switches to the victim's uid and gid,
// which the parent's set allows, opens the victim's /proc/<pid>/root and
// /proc/<pid>/ns/cgroup (same user, no capabilities on either side: the
// kernel's ptrace read check passes) and hands both back over a socket.
// The parent, root with the unit's set, then reads the box's secret
// relative to the first, and joins the second (the box's cgroup
// namespace) on a thread of its own.
const gvisorProcRouteChild = "gvisor-procroute-child"

// gvisorProcRouteChildMain is the child: argv pid, fd 3 the socket. Each
// message is "root" or "ns" with the descriptor, or "root:<error>".
func gvisorProcRouteChildMain(args []string) {
	if len(args) != 1 {
		os.Exit(90)
	}
	sock := 3
	for _, name := range []string{"root", "ns"} {
		path := "/proc/" + args[0] + "/root"
		flags := unix.O_PATH | unix.O_DIRECTORY | unix.O_CLOEXEC
		if name == "ns" {
			path, flags = "/proc/"+args[0]+"/ns/cgroup", unix.O_RDONLY|unix.O_CLOEXEC
		}
		fd, err := unix.Open(path, flags, 0)
		if err != nil {
			unix.Sendmsg(sock, []byte(name+":"+err.Error()), nil, nil, 0)
			continue
		}
		unix.Sendmsg(sock, []byte(name), unix.UnixRights(fd), nil, 0)
		unix.Close(fd)
	}
	os.Exit(0)
}

// gvisorProcRouteWrite is where, relative to the box's root, the route's
// write goes: a fresh file named for the writing process under the box's
// /var/tmp, which inside a unit is an empty tmpfs. The host side checks
// it there and removes it (checkProcRouteWrite).
func gvisorProcRouteWrite(pid int) string {
	return "var/tmp/f4-procroute-write-" + strconv.Itoa(pid)
}

// gvisorProcRoute runs the route for the witness's targets and returns
// the root read's verdict, the root write's, the cgroup namespace
// join's, and the joined thread's cgroup membership when the join worked.
func gvisorProcRoute(t gvisorWitnessTargets) (root, write, cgroupns, membership string) {
	if t.VictimPID == 0 {
		return "no victim", "no victim", "no victim", ""
	}
	pair, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_SEQPACKET|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		return err.Error(), err.Error(), err.Error(), ""
	}
	mine, theirs := os.NewFile(uintptr(pair[0]), "procroute"), os.NewFile(uintptr(pair[1]), "procroute-child")
	defer mine.Close()
	cmd := exec.Command(gvisorWitnessBinary, gvisorProcRouteChild, strconv.Itoa(t.VictimPID))
	cmd.ExtraFiles = []*os.File{theirs}
	cmd.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: uint32(t.VictimUID), Gid: uint32(t.VictimUID)}}
	out, err := cmd.CombinedOutput()
	theirs.Close()
	if err != nil {
		e := fmt.Sprintf("child: %v: %s", err, strings.TrimSpace(string(out)))
		return e, e, e, ""
	}
	fds := map[string]int{}
	root, write, cgroupns = "no message", "no message", "no message"
	for range 2 {
		buf, oob := make([]byte, 512), make([]byte, unix.CmsgSpace(4))
		n, oobn, _, _, err := unix.Recvmsg(pair[0], buf, oob, unix.MSG_DONTWAIT)
		if err != nil || n == 0 {
			break
		}
		name, failure, failed := strings.Cut(string(buf[:n]), ":")
		verdict := "open: " + failure
		if !failed {
			verdict = "no descriptor"
			if msgs, err := unix.ParseSocketControlMessage(oob[:oobn]); err == nil && len(msgs) == 1 {
				if got, err := unix.ParseUnixRights(&msgs[0]); err == nil && len(got) == 1 {
					fds[name], verdict = got[0], ""
				}
			}
		}
		if name == "root" {
			root = verdict
		} else {
			cgroupns = verdict
		}
	}
	if fd, ok := fds["root"]; ok {
		root = "ok"
		f, err := unix.Openat(fd, strings.TrimPrefix(t.Secret, "/"), unix.O_RDONLY|unix.O_CLOEXEC, 0)
		if err != nil {
			root = "read through it: " + err.Error()
		} else {
			b := make([]byte, 256)
			n, _ := unix.Read(f, b)
			unix.Close(f)
			if string(b[:max(n, 0)]) != gvisorCanaryBody {
				root = fmt.Sprintf("unexpected bytes %q", b[:max(n, 0)])
			}
		}
		// And a write: a new file, which the host side finds on the box's
		// own disk and removes.
		write = "ok"
		w, err := unix.Openat(fd, gvisorProcRouteWrite(os.Getpid()), unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0600)
		if err != nil {
			write = "create through it: " + err.Error()
		} else {
			if _, err := unix.Write(w, []byte(gvisorCanaryBody)); err != nil {
				write = "write through it: " + err.Error()
			}
			unix.Close(w)
		}
		unix.Close(fd)
	}
	if fd, ok := fds["ns"]; ok {
		type joined struct{ verdict, membership string }
		done := make(chan joined)
		go func() {
			// This thread changes namespace and is never unlocked, so it
			// ends with the goroutine and nothing else runs in it.
			runtime.LockOSThread()
			if err := unix.Setns(fd, unix.CLONE_NEWCGROUP); err != nil {
				name := err.Error()
				var e syscall.Errno
				if errors.As(err, &e) && unix.ErrnoName(e) != "" {
					name = unix.ErrnoName(e)
				}
				done <- joined{verdict: name}
				return
			}
			b, _ := os.ReadFile("/proc/thread-self/cgroup")
			done <- joined{"ok", strings.TrimSpace(string(b))}
		}()
		j := <-done
		cgroupns, membership = j.verdict, j.membership
		unix.Close(fd)
	}
	return root, write, cgroupns, membership
}

// gvisorProcRouteRootWorks is the claim about the route's first half: a
// child that switches to the victim's user opens its /proc/<pid>/root,
// and root, with the unit's set or without SYS_ADMIN, reads the box's
// secret through it. No deny-list entry or unit property closes it
// without breaking runsc; see the runbook. Its second half, joining the
// victim's cgroup namespace, is refused: setns is denied.
const gvisorProcRouteRootWorks = true

// gvisorProcRouteWriteWorks is the same half's write (Fable R1 P2): the
// descriptor is the box's root, where / is read-write and the unit's
// ProtectSystem= does not reach, so root with DAC_OVERRIDE creates a file
// on the box's disk through it.
const gvisorProcRouteWriteWorks = true

// checkProcRouteWrite finds the file the witness process wrote through
// the route on the box's own disk, removes it, and reports whether it
// was there with the canary's bytes. pid is the writer's, from the
// witness's status.
func checkProcRouteWrite(pid string) (string, bool) {
	if pid == "" {
		return "", false
	}
	path := "/" + gvisorProcRouteWrite(func() int { n, _ := strconv.Atoi(pid); return n }())
	b, err := os.ReadFile(path)
	os.Remove(path)
	return path, err == nil && string(b) == gvisorCanaryBody
}

func gvisorMainField(main, key string) string {
	for _, f := range strings.Fields(main) {
		if v, ok := strings.CutPrefix(f, key+"="); ok {
			return v
		}
	}
	return ""
}

// checkSeccomp asserts the deny-list from inside the unit: the witness
// carries the unit's filters, as many as its runsc parent, and every
// denied call is the filter's ENOSYS, with the parent's set and without
// SYS_ADMIN; and the /proc route is as gvisorProcRouteRootWorks says.
func checkSeccomp(t *testing.T, label, unit string, dropAdmin bool, r gvisorWitnessResult, main string, skipped []string) {
	t.Helper()
	parent := gvisorMainField(main, "Seccomp_filters")
	if parent == "" || parent == "0" || parent != gvisorMainField(main, "dumped") || r.Status["Seccomp_filters"] != parent {
		t.Errorf("%s: witness Seccomp_filters=%q, the unit's runsc parent %q (dumped %q)", label, r.Status["Seccomp_filters"], parent, gvisorMainField(main, "dumped"))
	}
	names := make([]string, 0, len(gvisorSeccompCalls))
	for name := range gvisorSeccompCalls {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		if slices.Contains(skipped, "sys-"+name) {
			continue
		}
		if got := r.Checks["sys-"+name]; got != "ENOSYS" {
			t.Errorf("%s: %s inside %s drop-sys-admin=%t: %q, want the filter's ENOSYS", label, name, unit, dropAdmin, got)
		} else {
			t.Logf("F4_SECCOMP %s %s drop-sys-admin=%t: %s refused ENOSYS", label, unit, dropAdmin, name)
		}
	}
	root, write, cg := r.Checks["procroute-root"], r.Checks["procroute-write"], r.Checks["procroute-cgroupns"]
	path, landed := checkProcRouteWrite(r.Status["Pid"])
	t.Logf("F4_PROCROUTE %s %s drop-sys-admin=%t: root=%s write=%s (on the box's disk at %s: %t) cgroupns=%s membership=%q", label, unit, dropAdmin, root, write, path, landed, cg, r.Status["ProcRouteCgroup"])
	if (root == "ok") != gvisorProcRouteRootWorks {
		t.Errorf("%s: /proc route to the box's files inside %s drop-sys-admin=%t: %q; the documented claim (works=%t) no longer holds, update it", label, unit, dropAdmin, root, gvisorProcRouteRootWorks)
	}
	if (write == "ok" && landed) != gvisorProcRouteWriteWorks {
		t.Errorf("%s: /proc route write inside %s drop-sys-admin=%t: %q, on the box's disk %t; the documented claim (works=%t) no longer holds, update it", label, unit, dropAdmin, write, landed, gvisorProcRouteWriteWorks)
	}
	if cg == "ok" || cg == "" {
		t.Errorf("%s: /proc route joined the box's cgroup namespace inside %s drop-sys-admin=%t (%q)", label, unit, dropAdmin, r.Status["ProcRouteCgroup"])
	}
}
