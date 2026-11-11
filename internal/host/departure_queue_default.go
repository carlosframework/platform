//go:build !rootrunner

package host

import (
	"context"
	"os"

	"github.com/carlosframework/platform/internal/hadeparture"
)

// fixtureDepartureQueue is the termination queue a root-runner fixture
// supplies (departure_queue_rootrunner.go). A production build has none:
// the queue comes from CARLOS_TERMINATION_QUEUE_URL.
func fixtureDepartureQueue() func(context.Context) (hadeparture.Queue, error) { return nil }

// fixtureDepartureGetenv is the departure controller's environment. A
// production build reads the process environment as it is.
func fixtureDepartureGetenv() func(string) string { return os.Getenv }
