//go:build linux && arm64 && rootrunner

package host

import "context"

// Only linux/arm64 with the gate's tags builds this: counted.
func armProbe() context.Context { return context.TODO() }
