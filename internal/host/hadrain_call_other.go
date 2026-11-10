//go:build !linux

package host

import (
	"context"
	"fmt"
	"io"
	"os"
)

// execDrainCall: the drain verbs are Linux group members' only.
func execDrainCall(context.Context, string, string, []string) (drainCallResult, error) {
	return drainCallResult{}, errSystemUnsupported
}

// RunDrainCall: the drain verbs are Linux group members' only.
func RunDrainCall([]string, io.Writer) int {
	fmt.Fprintln(os.Stderr, "drain call: requires Linux")
	return 1
}
