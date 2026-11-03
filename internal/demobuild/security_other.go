//go:build !linux

package demobuild

import "os"

func immutableRootFile(os.FileInfo) bool  { return false }
func lockWorker(string) (*os.File, error) { return nil, ErrBuild }
func verifyWorkMount(string, int64) error { return ErrBuild }
func mountedAt(string) bool               { return true }
