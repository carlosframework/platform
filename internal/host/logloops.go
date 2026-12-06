package host

import (
	"context"
	"log"
	"os"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/apperr"
	"github.com/carlosframework/platform/internal/applog"
	"github.com/carlosframework/platform/internal/s3meter"
	"github.com/carlosframework/platform/internal/status"
)

// startLogLoops starts, once per agent process, the loops that write out
// what the box logs and counts: log and error shipping (logship.go,
// errship.go) where their sinks are armed, and the hourly S3 request line
// (spec 2026-11-27-s3-polling-3 §3.3), which ends with ctx. The line counts
// requests to any bucket but the deployment bucket as data.
func startLogLoops(ctx context.Context, logSink *applog.Sink, errSink *apperr.Sink) {
	if logSink != nil {
		go logshipLoop(logSink, status.Label(readMachineID()))
	}
	if errSink != nil {
		go errshipLoop(errSink, status.Label(readMachineID()))
	}
	s3meter.SetDeploymentBucket(strings.TrimSpace(os.Getenv("CARLOS_DEPLOYMENT_BUCKET")))
	go s3meter.LogEvery(ctx, time.Hour, log.Printf)
}
