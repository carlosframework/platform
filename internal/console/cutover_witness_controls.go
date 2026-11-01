//go:build carlos_cutover_witness

// The cutover witnesses' console controls (rootfs apps Plan 6 Task 16, rev
// 4): run_cutover_witness_test.go, in the root package, drives the real CLI
// against a fleet run queued across a lifetimes cutover, and reaches the
// console's gate clock, its watch and its run sweep only through these.
// Built only with the carlos_cutover_witness tag (the gate's cutover-witness
// job); no production build sets it. Each control forwards to the
// production function and adds no behaviour, and panics outside a test
// binary. TestCutoverWitnessControlsAreTagged holds all of that.
package console

import (
	"context"
	"testing"
	"time"
)

// UseLifetimesClockForTest sets the gate's clock (lifetimesNow) until
// restore runs. Call it before NewServer, which captures it.
func UseLifetimesClockForTest(now func() time.Time) (restore func()) {
	if !testing.Testing() {
		panic("console: UseLifetimesClockForTest outside a test binary")
	}
	old := lifetimesNow
	lifetimesNow = now
	return func() { lifetimesNow = old }
}

// LifetimesWatchOnceForTest is one cutover watch pass: one marker read and
// the activation check.
func (s *Server) LifetimesWatchOnceForTest(ctx context.Context) {
	if !testing.Testing() {
		panic("console: LifetimesWatchOnceForTest outside a test binary")
	}
	s.lifetimesWatchOnce(ctx)
}

// RunSweepPassForTest is one run sweep pass as StartRunSweep runs it, at
// now, and reports whether the gate admitted it.
func (s *Server) RunSweepPassForTest(ctx context.Context, now time.Time) bool {
	if !testing.Testing() {
		panic("console: RunSweepPassForTest outside a test binary")
	}
	return s.lifetimesIteration(ctx, "run sweep", true, false, func(ctx context.Context) { s.runSweepPass(ctx, now, false) })
}
