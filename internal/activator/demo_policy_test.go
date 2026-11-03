package activator

import (
	"github.com/carlosframework/platform/internal/cgroup"
	"github.com/carlosframework/platform/internal/registry"
	"testing"
)

func TestDemoPolicySize(t *testing.T) {
	large, _ := cgroup.SizeByName("xlarge")
	small, _ := cgroup.SizeByName("small")
	if got := SizedLimit(registry.Route{DemoID: "demo", Size: "xlarge"}, large.Limit); got != small.Limit {
		t.Fatalf("demo size %v", got)
	}
	if got := SizedLimit(registry.Route{}, large.Limit); got != large.Limit {
		t.Fatalf("ordinary fallback changed: %v", got)
	}
}
