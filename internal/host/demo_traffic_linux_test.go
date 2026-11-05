//go:build linux

package host

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"unsafe"

	"github.com/carlosframework/platform/internal/demo"
	"golang.org/x/sys/unix"
)

// Inject EIO at the kernel sync boundary in an isolated test subprocess.
// The filter only removes permission, needs no root, and dies with the child.
func TestDemoTrafficFsyncFailure(t *testing.T) {
	path := os.Getenv("CARLOS_TEST_TRAFFIC_SYNC_DB")
	if path == "" {
		path = filepath.Join(t.TempDir(), "demo-traffic.db")
		cmd := exec.Command(os.Args[0], "-test.run=^TestDemoTrafficFsyncFailure$")
		cmd.Dir = t.TempDir()
		cmd.Env = append(os.Environ(), "CARLOS_TEST_TRAFFIC_SYNC_DB="+path)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("sync failure child: %v\n%s", err, out)
		}
		s, err := openDemoTraffic(path)
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		// WAL can retain a commit frame after reporting a sync failure. No
		// caller received success or emitted output; spending that attempted
		// debit is conservative. Successful debits must still survive crashes.
		var requests, bytes int64
		if err = s.db.QueryRow(`SELECT requests,body_bytes FROM demo_traffic`).Scan(&requests, &bytes); err != nil || requests < 0 || requests > 1 || bytes < 0 || bytes > 17 {
			t.Fatalf("failed sync changed allowance outside attempted debit: %d %d %v", requests, bytes, err)
		}
		return
	}
	s, err := openDemoTraffic(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	id := demo.TrafficIdentity{ID: "shop", Lifetime: "life", Host: "shop.example.com"}
	if err = s.Initialize(t.Context(), id, demo.TrafficCaps{Requests: 2000, BodyBytes: 200000000}); err != nil {
		t.Fatal(err)
	}
	filter := []unix.SockFilter{
		{Code: unix.BPF_LD | unix.BPF_W | unix.BPF_ABS, K: 0},
		{Code: unix.BPF_JMP | unix.BPF_JEQ | unix.BPF_K, K: uint32(unix.SYS_FSYNC), Jt: 1},
		{Code: unix.BPF_JMP | unix.BPF_JEQ | unix.BPF_K, K: uint32(unix.SYS_FDATASYNC), Jf: 1},
		{Code: unix.BPF_RET | unix.BPF_K, K: unix.SECCOMP_RET_ERRNO | uint32(unix.EIO)},
		{Code: unix.BPF_RET | unix.BPF_K, K: unix.SECCOMP_RET_ALLOW},
	}
	if err = unix.Prctl(unix.PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0); err != nil {
		t.Fatal(err)
	}
	program := unix.SockFprog{Len: uint16(len(filter)), Filter: &filter[0]}
	unsynced, _, errno := unix.Syscall(unix.SYS_SECCOMP, unix.SECCOMP_SET_MODE_FILTER, unix.SECCOMP_FILTER_FLAG_TSYNC, uintptr(unsafe.Pointer(&program)))
	if errno != 0 || unsynced != 0 {
		t.Fatalf("install sync fault: %d %v", unsynced, errno)
	}
	if err = s.Admit(t.Context(), id); err == nil || errors.Is(err, demo.ErrTrafficLimit) {
		t.Fatalf("request escaped sync failure: %v", err)
	}
	if n, err := s.DebitBytes(t.Context(), id, 17); n != 0 || err == nil || errors.Is(err, demo.ErrTrafficLimit) {
		t.Fatalf("bytes escaped sync failure: %d %v", n, err)
	}
}
