//go:build !rootrunner

package host

import "context"

// A production file the gate's tags drop: counted all the same.
func queue() context.Context { return context.Background() }
