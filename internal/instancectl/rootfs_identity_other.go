//go:build !linux

package instancectl

import (
	"errors"
	"os"
)

// fileIdentityOf is linux-only: the control service runs there, and a
// rootfs image is never vouched for anywhere else.
func fileIdentityOf(*os.File) (fileIdentity, error) { return fileIdentity{}, errors.ErrUnsupported }
