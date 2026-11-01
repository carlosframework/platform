// Package launchd takes the listening sockets launchd opened for this
// process (a LaunchDaemon plist's Sockets entry), so a service can serve on a
// port it may not bind itself. On macOS only port 443 needs it: launchd
// binds as root, then starts the service as its own user (devbox mode on
// macOS, #488).
//
// There is no cgo. On darwin the package calls launch_activate_socket(3)
// and free(3) in libSystem the way golang.org/x/sys/unix calls libc: a
// //go:cgo_import_dynamic for each symbol, an assembly trampoline that jumps
// to it, and the syscall package's libc call path, reached by linkname.
package launchd

import "errors"

var (
	// ErrNotManaged: launchd did not start this process, so it holds no
	// sockets for it (ESRCH).
	ErrNotManaged = errors.New("launchd: this process was not started by launchd")
	// ErrNoSocket: the job has no socket of that name (ENOENT).
	ErrNoSocket = errors.New("launchd: no socket of that name for this job")
)
