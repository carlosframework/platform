//go:build !unix

package rootfsimage

import "io/fs"

// DirSourceError refuses a directory source on a system that does not keep
// Unix file modes (RFS-1-C56).
type DirSourceError struct{}

func (DirSourceError) Error() string {
	return "a directory can be shipped as a rootfs only from Linux or macOS, which keep file modes. ship an OCI image instead"
}

func dirSourceSupported() error { return DirSourceError{} }

func fileID(fs.FileInfo) (dev, ino, links uint64, ok bool) { return 0, 0, 0, false }
