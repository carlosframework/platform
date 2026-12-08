//go:build !unix

package inferencebox

import "os"

// fileOwner cannot say who owns a file here, so every key file is refused.
func fileOwner(os.FileInfo) (uid, gid int, ok bool) { return 0, 0, false }
