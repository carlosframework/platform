//go:build !linux

package hostenv

import "errors"

// writeHostEnv is Linux's: a box that writes host.env runs Linux, and only
// there are its directories opened and checked by descriptor.
func writeHostEnv(root string, body []byte) error {
	return errors.New("carlos system host-env write runs only on Linux")
}
