//go:build !unix

package archive

import "io/fs"

// openNonblock: no FIFO opens block here.
const openNonblock = 0

// openDirNoFollow: no FIFO opens block here, and the platform's boxes are
// Linux; this keeps the build whole.
const openDirNoFollow = 0

// linkCount: Windows' FileInfo carries no link count. The platform's boxes
// are Linux; this keeps the build whole.
func linkCount(fs.FileInfo) uint64 { return 1 }
