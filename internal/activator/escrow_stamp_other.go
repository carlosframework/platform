//go:build !linux

package activator

import "os"

// stampOf is an escrowed file's stamp: size and mtime only here. The
// escrow's reads are Linux-only (instancefs), so nothing stamps a file on
// another system.
func stampOf(fi os.FileInfo) statStamp {
	return statStamp{size: fi.Size(), mtime: fi.ModTime().UnixNano()}
}
