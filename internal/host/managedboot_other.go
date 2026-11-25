//go:build !linux

package host

import (
	"context"
	"errors"
	"log"
	"os"
)

// errManagedBootLinux: managed boxes are linux only.
var errManagedBootLinux = errors.New("managed boot: managed boxes run linux only")

// RunSystemManagedBoot refuses: a managed box is a linux box.
func RunSystemManagedBoot(_ context.Context, args []string) {
	log.Fatalf("system managed-boot: %v", errManagedBootLinux)
}

func mbEnsureDir(root, abs string, mode os.FileMode, uid int) error { return errManagedBootLinux }
func mbReadRootFile(root, abs string, uid int, limit int64, mode os.FileMode) ([]byte, error) {
	return nil, errManagedBootLinux
}
func mbWriteRootFile(root, abs string, body []byte, mode os.FileMode, uid, group int) error {
	return errManagedBootLinux
}
func mbMove(root, src, dst string) error                   { return errManagedBootLinux }
func mbSyncDir(path string) error                          { return errManagedBootLinux }
func mbShred(path string) error                            { return errManagedBootLinux }
func mbRemoveTree(root, abs string, uid int) error         { return errManagedBootLinux }
func mbHashExec(path string, uid, gid int) (string, error) { return "", errManagedBootLinux }

func mbOpenRegular(path string) (*os.File, error) { return nil, errManagedBootLinux }

var mbFsyncFile = func(path string) error { return errManagedBootLinux }
