//go:build !unix

package host

import "io/fs"

// fileOwner has no answer off unix. Every caller treats !ok as "say nothing
// about ownership" rather than as a failure, so the CLI still builds and runs
// on Windows; the box side this serves is Linux-only anyway.
func fileOwner(fs.FileInfo) (uid, gid int, ok bool) { return 0, 0, false }
