// The doWake guard's control fixture (Astra W1 r3): a worker launched
// through the control-level primitive directly (RootfsControl's
// StartRootfsWorker), with no LaunchRootfsWorker on the path. The guard
// must refuse it.
package activator

import (
	"context"

	"github.com/carlosframework/platform/internal/instancectl"
)

func (a *Service) wakeGuardControlRoot(ctx context.Context, rc RootfsControl, host string) error {
	_, err := rc.StartRootfsWorker(ctx, host, "jobs", 0, instancectl.StagedImage{})
	return err
}
