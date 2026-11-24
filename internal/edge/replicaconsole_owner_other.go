//go:build !unix

package edge

import "io/fs"

// fileOwner: no uid to check here, so the socket is never used.
func fileOwner(fs.FileInfo) (int, bool) { return -1, false }
