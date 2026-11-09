//go:build !linux

package execsandbox

import "os"

func OpenRootFile(string) (*os.File, error)                  { return nil, ErrUnsupported }
func CheckRootDir(string) error                              { return ErrUnsupported }
func openCheckedFile(string, uint32, bool) (*os.File, error) { return nil, ErrUnsupported }
func fileIdentity(os.FileInfo) identity                      { return identity{} }

func checkRunscDir(string) error { return ErrUnsupported }
