package activator

import (
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/runs"
)

// A wake that may take an HA lease may upload its database a second time
// before the write fence starts, so its ceiling has room for that. The
// row's own mark does not decide: the record or the lock can say HA too.
func TestWakeCeiling(t *testing.T) {
	instance := registry.Route{Kind: "instance", Provisioned: true}
	marked, rootfs, demo := instance, instance, instance
	marked.HA = true
	rootfs.Runtime = registry.RuntimeRootfsV1
	demo.DemoID = "demo"
	for _, c := range []struct {
		name string
		rt   registry.Route
		want time.Duration
	}{
		{"instance", instance, 7 * time.Minute},
		{"instance marked HA", marked, 7 * time.Minute},
		{"rootfs instance", rootfs, 7*time.Minute + runs.MaxTimeout},
		{"no record", registry.Route{Kind: "instance"}, 5 * time.Minute},
		{"rootfs, no record", registry.Route{Runtime: registry.RuntimeRootfsV1}, 5*time.Minute + runs.MaxTimeout},
		{"demo", demo, 5 * time.Minute},
	} {
		if got := wakeCeilingFor(c.rt); got != c.want {
			t.Errorf("%s: %s, want %s", c.name, got, c.want)
		}
	}
}
