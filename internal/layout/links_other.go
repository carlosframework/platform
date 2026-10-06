//go:build !linux

package layout

import "os"

// linkCount is 1 off Linux: the pass never runs there, and the CLI it is
// linked into only needs to build.
func linkCount(fi os.FileInfo) (nlink, inode uint64) { return 1, 0 }
