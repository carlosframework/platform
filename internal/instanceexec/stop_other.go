//go:build !linux

package instanceexec

import (
	"fmt"
	"os"
)

// RunStop is Linux only: no instance unit runs elsewhere.
func RunStop([]string) {
	fmt.Fprintln(os.Stderr, "instance-stop: linux only")
	os.Exit(2)
}
