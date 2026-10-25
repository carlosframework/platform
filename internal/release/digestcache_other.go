//go:build !linux

package release

import (
	"os"
	"time"
)

// fileIdentity has no portable inode and change time here: every call
// hashes (digestcache.go).
func fileIdentity(os.FileInfo) (string, time.Time, bool) { return "", time.Time{}, false }
