//go:build !unix

package host

import "errors"

// dirOwner: the console fleet socket is a Linux box's.
func dirOwner(string) (int, bool, error) {
	return 0, false, errors.New("no console fleet socket on this platform")
}
