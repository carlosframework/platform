//go:build darwin

package launchd

import (
	"errors"
	"fmt"
	"net"
	"os"
	"syscall"
	"unsafe"
)

// Listeners returns the listening sockets launchd opened for the plist's
// Sockets entry called name. It may be called once per name: launchd
// answers a second call with EALREADY. Each listener is a dup of launchd's
// descriptor, which is closed, as is the array launchd allocated for them.
func Listeners(name string) ([]net.Listener, error) {
	cname, err := syscall.BytePtrFromString(name)
	if err != nil {
		return nil, fmt.Errorf("launchd: socket name %q: %w", name, err)
	}
	// int launch_activate_socket(const char *name, int **fds, size_t *cnt);
	// It returns 0 or an errno value; it does not set errno.
	var fds *int32
	var cnt uintptr
	r1, _, _ := syscall_syscall(libc_launch_activate_socket_trampoline_addr,
		uintptr(unsafe.Pointer(cname)), uintptr(unsafe.Pointer(&fds)), uintptr(unsafe.Pointer(&cnt)))
	if code := syscall.Errno(int32(r1)); code != 0 {
		switch code {
		case syscall.ESRCH:
			return nil, fmt.Errorf("%w (%w)", ErrNotManaged, code)
		case syscall.ENOENT:
			return nil, fmt.Errorf("%w: %q (%w)", ErrNoSocket, name, code)
		}
		return nil, fmt.Errorf("launchd: launch_activate_socket %q: %w", name, code)
	}
	if fds == nil {
		return nil, nil
	}
	raw := make([]int32, cnt)
	copy(raw, unsafe.Slice(fds, cnt))
	syscall_syscall(libc_free_trampoline_addr, uintptr(unsafe.Pointer(fds)), 0, 0)

	var out []net.Listener
	var errs []error
	for _, fd := range raw {
		f := os.NewFile(uintptr(fd), "launchd:"+name)
		ln, err := net.FileListener(f) // dups the descriptor
		f.Close()
		if err != nil {
			errs = append(errs, err)
			continue
		}
		out = append(out, ln)
	}
	if len(errs) > 0 {
		for _, ln := range out {
			ln.Close()
		}
		return nil, fmt.Errorf("launchd: socket %q: %w", name, errors.Join(errs...))
	}
	return out, nil
}

// syscall_syscall is the syscall package's libc call (syscall.syscall),
// which enters and leaves the scheduler's syscall state around fn. The
// syscall package marks it for linkname use by x/sys/unix, which reaches it
// exactly this way (unix/syscall_darwin_libSystem.go).
func syscall_syscall(fn, a1, a2, a3 uintptr) (r1, r2 uintptr, err syscall.Errno)

//go:linkname syscall_syscall syscall.syscall

// The trampolines are in activate_darwin_$GOARCH.s; each jumps to the libc
// symbol its directive below imports.
var (
	libc_launch_activate_socket_trampoline_addr uintptr
	libc_free_trampoline_addr                   uintptr
)

//go:cgo_import_dynamic launchd_libc_launch_activate_socket launch_activate_socket "/usr/lib/libSystem.B.dylib"
//go:cgo_import_dynamic launchd_libc_free free "/usr/lib/libSystem.B.dylib"
