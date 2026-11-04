package host

import (
	"context"
	"log"
	"time"

	"github.com/carlosframework/platform/internal/replicas"
)

func serveReplicaHealthSocket(ctx context.Context, path string, read func() map[string]replicas.Snapshot) {
	retryReplicaHealth(ctx, func() error { return serveReplicaHealth(ctx, path, read) },
		func(err error) { log.Printf("agent: replica health socket %s: %v", path, err) },
		func(ctx context.Context, delay time.Duration) bool {
			timer := time.NewTimer(delay)
			defer timer.Stop()
			select {
			case <-timer.C:
				return true
			case <-ctx.Done():
				return false
			}
		})
}

// A missing runtime directory must not stop the agent or flood its journal.
// Report once and keep retrying with exponential backoff, capped at 30 seconds.
// An unsupported platform returns nil and exits without logging or retrying.
func retryReplicaHealth(ctx context.Context, serve func() error, report func(error), wait func(context.Context, time.Duration) bool) {
	delay := time.Second
	reported := false
	for ctx.Err() == nil {
		err := serve()
		if err == nil || ctx.Err() != nil {
			return
		}
		if !reported {
			report(err)
			reported = true
		}
		if !wait(ctx, delay) {
			return
		}
		delay = min(delay*2, 30*time.Second)
	}
}
