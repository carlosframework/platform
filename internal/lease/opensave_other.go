//go:build !linux

package lease

import "os"

// inodeOf knows no change time here, so a mark a start wrote always stays.
// Managed boxes run linux.
func inodeOf(os.FileInfo) (fileStat, bool) { return fileStat{}, false }
