package activator

import (
	"errors"
	"testing"

	"github.com/carlosframework/platform/internal/cgroup"
	"github.com/carlosframework/platform/internal/registry"
)

func TestReplicaRetirementRequiresBothLayoutsEmpty(t *testing.T) {
	for _, runtime := range []string{"", "rootfs-v1"} {
		for _, tc := range []struct {
			name         string
			nested, flat bool
			readErr      error
			ok           bool
		}{
			{name: "empty", ok: true}, {name: "nested-process", nested: true}, {name: "flat-process", flat: true}, {name: "unreadable", readErr: errors.New("unreadable")},
		} {
			t.Run(runtime+"/"+tc.name, func(t *testing.T) {
				b := &ExecBackend{ServedPools: eligibleSharedPools, CgroupEvents: func(string, string) (bool, bool, error) { return true, tc.nested, tc.readErr }}
				b.openHostCleanup = func(string) (hostCleanup, error) { return &goldenHostCgroup{populated: tc.flat}, nil }
				err := b.ReplicaRetirementEmpty(registry.Route{Host: "shop.example.com", Kind: "instance", Runtime: runtime})
				if (err == nil) != tc.ok {
					t.Fatalf("proof: %v", err)
				}
			})
		}
	}
	b := &ExecBackend{ServedPools: eligibleSharedPools, CgroupEvents: func(string, string) (bool, bool, error) { return false, false, nil }}
	b.openHostCleanup = func(string) (hostCleanup, error) { return nil, cgroup.ErrNoDelegation }
	if b.ReplicaRetirementEmpty(registry.Route{Host: "shop.example.com"}) == nil {
		t.Fatal("no delegation proves nothing")
	}
}
