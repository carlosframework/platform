//go:build !linux

package assetcache

type statfsFS struct{}

// Statfs reports ErrUnsupported: free space is only measured on Linux.
var Statfs FS = statfsFS{}

func (statfsFS) Space(string) (total, free uint64, err error) {
	return 0, 0, ErrUnsupported
}
