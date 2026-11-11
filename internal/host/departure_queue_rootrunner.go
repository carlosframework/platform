//go:build rootrunner

package host

import (
	"context"
	"os"

	"github.com/carlosframework/platform/internal/hadeparture"
)

// rootrunnerDepartureQueue stands in for the termination queue (SQS) in a
// root-runner fixture's agent, which has no AWS events: set by the fixture
// in the agent process before RunAgent. Only builds with the rootrunner tag
// have it.
var rootrunnerDepartureQueue func(context.Context) (hadeparture.Queue, error)

// rootrunnerDepartureBucket, when set, is the deployment bucket name the
// departure controller sees. A fixture agent that runs on a deployment
// directory (CARLOS_DEPLOYMENT_BUCKET empty) needs one: the controller
// refuses without it, and uses it only as a label in departure IDs. The
// controller's store still comes from openDeployStore, so the agent keeps
// its directory store. Nothing else in the agent sees this name.
var rootrunnerDepartureBucket string

func fixtureDepartureQueue() func(context.Context) (hadeparture.Queue, error) {
	return rootrunnerDepartureQueue
}

func fixtureDepartureGetenv() func(string) string {
	bucket := rootrunnerDepartureBucket
	if bucket == "" {
		return os.Getenv
	}
	return func(k string) string {
		if k == "CARLOS_DEPLOYMENT_BUCKET" {
			if v := os.Getenv(k); v != "" {
				return v
			}
			return bucket
		}
		return os.Getenv(k)
	}
}
