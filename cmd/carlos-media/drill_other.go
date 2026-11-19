//go:build !linux

package main

import (
	"context"
	"io"
)

// linuxDrill: hostile-timer, fill-scratch, many-files and bad-outputs
// need Linux (signals to every process, a child subreaper, the
// handler's collect); the engine image is Linux. Elsewhere each fails
// (preflight F23).
func linuxDrill(_ context.Context, name string, rest []string, r *report, _ io.Writer) (int, bool) {
	switch name {
	case "hostile-timer", "fill-scratch", "many-files", "bad-outputs":
		if len(rest) != 0 {
			return 0, false
		}
		// engine.drill.unsupported (approved, Luna pass 5).
		r.fail(name, "unsupported on this system")
		return r.exit(), true
	}
	return 0, false
}
