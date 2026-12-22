//go:build !unix

package caps

import "io/fs"

// No box runs here; the CLI that links this package never makes the folder.
func ownedByUs(fs.FileInfo) bool { return false }
