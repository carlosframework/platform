//go:build rootrunner

package host

import "context"

// Built only with the gate's tags: counted.
func queue() context.Context { return context.TODO() }
