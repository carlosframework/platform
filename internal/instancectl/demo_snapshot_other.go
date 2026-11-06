//go:build !linux

package instancectl

import (
	"errors"
	"os"
)

func snapshotRootOwned(os.FileInfo) bool                 { return false }
func allocateSnapshotDisk(*os.File) error                { return errors.ErrUnsupported }
func verifySnapshotDisk(string) error                    { return errors.ErrUnsupported }
func snapshotDiskUnmounted(string) error                 { return errors.ErrUnsupported }
func (*demoSnapshotSupervisor) emptyCgroup(string) error { return errors.ErrUnsupported }
