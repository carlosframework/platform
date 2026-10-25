//go:build !linux

package instanceexec

import "errors"

func realRootLaunchOwned(string) error { return errors.ErrUnsupported }
