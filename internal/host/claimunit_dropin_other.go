//go:build !linux

package host

import "os"

func openClaimUnitDropin(string) (*os.File, error) { return nil, os.ErrPermission }
