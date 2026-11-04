package activator

import (
	"errors"

	"github.com/carlosframework/platform/internal/cgroup"
	"github.com/carlosframework/platform/internal/instancectl"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/replicas"
)

// ReplicaRetirementEmpty proves both layouts empty without killing anything.
// The caller first removes the local route and waits for Service.Quiesced.
func (b *ExecBackend) ReplicaRetirementEmpty(rt registry.Route) error {
	if rt.Host == "" || rt.IsSidecar() || rt.Unit != "" || rt.Backing != "" {
		return replicas.ErrFenced
	}
	events := b.CgroupEvents
	if events == nil {
		events = cgroupEventsUnder(b.cgroupRoot())
	}
	_, populated, err := events(instancectl.SliceName(rt.Host), "")
	if err != nil {
		return err
	}
	if populated {
		return replicas.ErrFenced
	}
	c, err := b.openHostCgroup(rt.Host)
	if errors.Is(err, cgroup.ErrNoCgroup) {
		return nil
	}
	if err != nil {
		return err
	}
	populated, err = c.Populated()
	closeErr := c.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	if populated {
		return replicas.ErrFenced
	}
	return nil
}
