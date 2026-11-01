//go:build !unix

package main

import "os"

// openDevboxEnvFile is a plain open here: there are no FIFOs to wait on.
func openDevboxEnvFile(path string) (*os.File, error) { return os.Open(path) }

// fileOwner has no uid to report here, so no environment file passes the
// owner check: devbox serve runs only on Linux and macOS.
func fileOwner(fi os.FileInfo) (int, bool) { return 0, false }
