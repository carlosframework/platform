//go:build !linux

package instanceexec

import "errors"

func realMmapWX() error { return errors.ErrUnsupported }
