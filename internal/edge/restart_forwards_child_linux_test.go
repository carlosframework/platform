package edge_test

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/edge"
	"github.com/carlosframework/platform/internal/registry"
)

// Real startup latch and wake, with the parent providing the app and
// the backend standing in for storage, leases and the process manager.
type restartBackend struct{ activator.Backend }

func (b restartBackend) Acquire(context.Context, registry.Route) (activator.Lease, error) {
	return b, nil
}
func (restartBackend) Restore(context.Context, registry.Route) (bool, error) { return false, nil }
func (b restartBackend) Start(context.Context, registry.Route) (activator.Proc, string, error) {
	return b, "", nil
}
func (restartBackend) NextDue(context.Context, registry.Route) (int64, error) { return 0, nil }
func (restartBackend) HasSidecar(registry.Route) bool                         { return false }
func (b restartBackend) Replicate(context.Context, string, time.Duration) (activator.Rep, error) {
	return b, nil
}
func (restartBackend) Release(context.Context) error { return nil }
func (restartBackend) Close(context.Context) error   { return nil }
func (restartBackend) Err() error                    { return nil }
func (restartBackend) Stop(context.Context) error    { return nil }
func (restartBackend) Exited() bool                  { return false }

func TestRestartForwardsChild(t *testing.T) {
	if os.Getenv("CARLOS_RESTART_CHILD") != "1" {
		t.Skip("started by TestRestartForwardsProcesses")
	}
	if os.Getenv("TEST_BOX") != "home" {
		edge.RunRestartFixture(t, nil, nil)
		return
	}
	reg, err := registry.Open(t.TempDir() + "/due.db")
	if err != nil {
		t.Fatal(err)
	}
	defer reg.Close()
	a := activator.New(activator.Config{Idle: time.Hour}, restartBackend{}, reg)
	started := make(chan struct{})
	a.Startup = started
	defer a.Shutdown(t.Context())
	edge.RunRestartFixture(t, a, func() { a.Start(); close(started) })
}
