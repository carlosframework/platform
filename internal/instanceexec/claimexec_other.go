//go:build !linux

package instanceexec

import "errors"

func scopedClaimInit(string, []string, []string, string) error { return errors.ErrUnsupported }
