//go:build !unix

package host

import "errors"

// ownRegistryFile is never reached off unix: chownRegistryFiles returns early
// unless it runs as root, and the box side is Linux-only.
func ownRegistryFile(string, int, int) (bool, error) {
	return false, errors.New("registry ownership is unix-only")
}
