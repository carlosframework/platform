package console

import (
	"context"
	"log"
	"time"

	"github.com/carlosframework/platform/internal/release"
)

// bumpSerial announces "the bucket has news" (carlos-deploy spec §3) after a
// write a box loop consumes. Log-only on failure and clamped to 2s: a lost
// bump costs latency (the hourly floor still converges), and no user-facing
// write may fail or stall because its announcement did.
//
// Every call site sits strictly AFTER the handler's own successful write, next
// to its audit row — never before a gate, and never in place of one. The
// serial carries no authority at all (it is the one unsigned object in the
// bucket); the worst a spurious bump can do is make a box run its ordinary
// signature-verified pass set a little early.
func (s *Server) bumpSerial(ctx context.Context) {
	if s.cfg.Releases == nil {
		return // no bucket on this console: nothing to announce into
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	if err := release.BumpSerial(ctx, s.cfg.Releases, time.Now()); err != nil {
		log.Printf("console: serial bump: %v (boxes fall back to the hourly pass)", err)
	}
}
