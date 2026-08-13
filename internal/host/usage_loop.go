package host

import (
	"context"
	"errors"
	"log"
	"os"
	"time"

	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/usage"
)

// usageFlush drains the edge meter and CAS-merges the deltas into the box's
// usage/edge day object. One flush; the loop below owns cadence.
func usageFlush(ctx context.Context, s release.Store, box string, drain func() map[string]usage.EdgeRow, now time.Time) error {
	return usage.UpsertEdgeDay(ctx, s, box, now, drain())
}

// usageLoop flushes edge usage every 5 minutes, forever — the metricsLoop
// conventions exactly: recover guard, disabled with a log line if the box
// has no status store (mirroring metricsLoop's errNoStatusStore vs. other-error
// distinction at metrics_loop.go:773-779, rather than the brief's single log
// line, so the two loops read the same way in the logs), errors logged and
// never fatal (the drained window is lost, the next one is not; modelling
// grade tolerates the gap).
func usageLoop(drain func() map[string]usage.EdgeRow) {
	defer func() {
		if r := recover(); r != nil {
			log.Printf("agent: usage loop panic, edge metering stopped for this process: %v", r)
		}
	}()
	ctx := context.Background()
	// Same selection rule statusLoop/metricsLoop use (agent.go's
	// openStatusStore): a status/deployment bucket wins and keeps direct S3;
	// a fleet box with neither set publishes through the edge's store door.
	raw, target, err := openStatusStore(ctx, os.Getenv)
	if err != nil {
		if errors.Is(err, errNoStatusStore) {
			log.Printf("agent: usage loop disabled: neither CARLOS_STATUS_BUCKET nor CARLOS_DEPLOYMENT_BUCKET is set")
		} else {
			log.Printf("agent: usage loop disabled: %v", err)
		}
		return
	}
	s := release.NewPrefixStore(raw, resolveStatusPrefix(os.Getenv))
	box := metricsBoxLabel(os.Getenv, readMachineID())
	log.Printf("agent: usage loop armed (5min flush), publishing to %s", target)
	for {
		time.Sleep(5 * time.Minute)
		if err := usageFlush(ctx, s, box, drain, time.Now()); err != nil {
			log.Printf("agent: usage flush: %v", err)
		}
	}
}
