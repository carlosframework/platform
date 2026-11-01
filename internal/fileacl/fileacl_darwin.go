//go:build darwin

package fileacl

import (
	"fmt"
	"os"
	"syscall"
	"unsafe"
)

// From <sys/acl.h>.
const aclFirstEntry = 0 // ACL_FIRST_ENTRY

// Extended reports whether f carries an extended ACL with one or more
// entries. It reads the open descriptor, never the path again. A file
// system without ACLs has none. Any other failure is an error, so a caller
// that refuses on error fails closed.
func Extended(f *os.File) (bool, error) {
	raw, err := f.SyscallConn()
	if err != nil {
		return false, err
	}
	var has bool
	var cerr error
	if err := raw.Control(func(fd uintptr) { has, cerr = extended(int(fd)) }); err != nil {
		return false, err
	}
	return has, cerr
}

func extended(fd int) (bool, error) {
	// acl_t acl_get_fd(int fd): NULL and errno when there is none.
	acl, _, e := syscall_syscallPtr(libc_acl_get_fd_trampoline_addr, uintptr(fd), 0, 0)
	if acl == 0 {
		switch e {
		case syscall.ENOENT, syscall.ENOTSUP, syscall.EOPNOTSUPP:
			return false, nil // no extended ACL, or none possible here
		}
		return false, fmt.Errorf("fileacl: acl_get_fd: %w", e)
	}
	// int acl_get_entry(acl_t acl, int entry_id, acl_entry_t *entry_p):
	// 0 when there is a first entry. The entry points into acl and is
	// not freed on its own.
	var entry uintptr
	r, _, e := syscall_syscall(libc_acl_get_entry_trampoline_addr, acl, aclFirstEntry, uintptr(unsafe.Pointer(&entry)))
	// int acl_free(void *obj_p)
	syscall_syscall(libc_acl_free_trampoline_addr, acl, 0, 0)
	switch {
	case int32(r) == 0:
		return true, nil
	case e == syscall.EINVAL:
		return false, nil // an ACL with no entries
	}
	return false, fmt.Errorf("fileacl: acl_get_entry: %w", e)
}

// The syscall package's libc calls, marked for linkname use by x/sys/unix
// (unix/syscall_darwin_libSystem.go). syscallPtr reports errno when r1 is 0
// (a NULL pointer); syscall when r1 is -1.
func syscall_syscall(fn, a1, a2, a3 uintptr) (r1, r2 uintptr, err syscall.Errno)
func syscall_syscallPtr(fn, a1, a2, a3 uintptr) (r1, r2 uintptr, err syscall.Errno)

//go:linkname syscall_syscall syscall.syscall
//go:linkname syscall_syscallPtr syscall.syscallPtr

// The trampolines are in fileacl_darwin_$GOARCH.s.
var (
	libc_acl_get_fd_trampoline_addr    uintptr
	libc_acl_get_entry_trampoline_addr uintptr
	libc_acl_free_trampoline_addr      uintptr
)

//go:cgo_import_dynamic fileacl_libc_acl_get_fd acl_get_fd "/usr/lib/libSystem.B.dylib"
//go:cgo_import_dynamic fileacl_libc_acl_get_entry acl_get_entry "/usr/lib/libSystem.B.dylib"
//go:cgo_import_dynamic fileacl_libc_acl_free acl_free "/usr/lib/libSystem.B.dylib"
