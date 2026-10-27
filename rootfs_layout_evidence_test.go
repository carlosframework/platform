package main

import (
	"context"
	"testing"

	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
)

// TestAddMintsNestedIgnoresRootfsEvidence (task 5 fix round 1): a rootfs
// row is minted nested on every box, so with no intent recorded neither a
// resident nor an unknown runtime at the nested paths makes `carlos add`
// mint a binary row nested. A binary managed nested row still does.
func TestAddMintsNestedIgnoresRootfsEvidence(t *testing.T) {
	ctx := context.Background()
	label := func() string { return "kass-1" }
	nested := func(host, runtime string, hib bool) registry.Route {
		return registry.Route{Host: host, Kind: "instance", Runtime: runtime, Hibernate: hib,
			Socket: provision.NestedSocket(host), DBPath: provision.NestedDBPath("/data", host)}
	}
	for name, c := range map[string]struct {
		rt   registry.Route
		want bool
	}{
		"resident rootfs":            {nested("shop.example.com", registry.RuntimeRootfsV1, false), false},
		"hibernating rootfs":         {nested("shop.example.com", registry.RuntimeRootfsV1, true), false},
		"unknown runtime":            {nested("later.example.com", "rootfs-v9", false), false},
		"binary hibernating, nested": {nested("a.example.com", "", true), true},
	} {
		got, err := addMintsNested(ctx, nil, label, []registry.Route{c.rt}, "/data")
		if err != nil || got != c.want {
			t.Errorf("addMintsNested(only %s) = %v, %v; want %v", name, got, err, c.want)
		}
	}
}
