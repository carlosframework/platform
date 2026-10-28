// The doWake guard's interface fixture (Astra W1 r3): a worker launch
// behind an interface. The root names only the interface's method; its one
// implementation in the package launches the worker. The guard must follow
// the call into the implementation and refuse it.
package activator

import (
	"context"

	"github.com/carlosframework/platform/internal/registry"
)

type wakeGuardSeam interface {
	wakeGuardPrepare(ctx context.Context, rt registry.Route) error
}

type wakeGuardLauncher struct{ b *ExecBackend }

func (l *wakeGuardLauncher) wakeGuardPrepare(ctx context.Context, rt registry.Route) error {
	_, err := l.b.LaunchRootfsWorker(ctx, rt, "jobs", Gen{}, nil)
	return err
}

func (a *Service) wakeGuardInterfaceRoot(ctx context.Context, s wakeGuardSeam, rt registry.Route) error {
	return s.wakeGuardPrepare(ctx, rt)
}
