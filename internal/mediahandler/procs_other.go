//go:build !linux

package mediahandler

import (
	"context"
	"io"

	"github.com/carlosframework/platform/internal/media"
)

// runChild needs Linux (a child subreaper, Pdeathsig, /proc): the
// handler runs only in the engine's Linux image. Elsewhere it starts
// nothing and answers engine_failed.
func runChild(ctx context.Context, cfg Config, name string, args []string, dir string) (stderrTail []byte, err error) {
	return runChildTo(ctx, cfg, name, args, dir, io.Discard)
}

// runChildTo is runChild with the child's stdout; see runChild.
func runChildTo(_ context.Context, cfg Config, _ string, _ []string, _ string, _ io.Writer) ([]byte, error) {
	// engine.child.unsupported (approved, Luna pass 5).
	cfg.Logf("codec: child processes need Linux")
	return nil, jobError{media.CodeEngineFailed}
}

// childrenDead has nothing to check where no child can be started.
func childrenDead(Config) error { return nil }
