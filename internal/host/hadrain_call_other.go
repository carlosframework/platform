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

// execIngressDrain: the ingress drain is a Linux fixed box's only.
func execIngressDrain(context.Context) (drainCallResult, error) {
	return drainCallResult{}, errSystemUnsupported
}

// RunIngressDrain: the ingress drain is a Linux fixed box's only. It
// still exits 0, as the unit's stop expects.
func RunIngressDrain(_ []string, out io.Writer) int {
	fmt.Fprintln(out, "ingress drain: requires Linux; nothing asked")
	return 0
}
