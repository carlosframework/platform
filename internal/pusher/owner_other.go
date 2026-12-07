//go:build !unix

package pusher

import "os"

// fileOwner cannot say who owns a file here, so every key and grant file is refused.
func fileOwner(os.FileInfo) (uid, gid int, ok bool) { return 0, 0, false }
