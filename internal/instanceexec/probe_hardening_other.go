//go:build !linux

package instanceexec

import "errors"

func realMmapWX() error { return errors.ErrUnsupported }

func realIOUringSetup() error { return errors.ErrUnsupported }

func realKeyctl() error { return errors.ErrUnsupported }
