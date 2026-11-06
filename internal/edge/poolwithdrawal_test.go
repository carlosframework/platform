package edge_test

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/edge"
	"github.com/carlosframework/platform/internal/hafresh"
	"github.com/carlosframework/platform/internal/lease/locktest"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
)

func TestPoolWithdrawalScopeAndIngress(t *testing.T) {
	fx := locktest.NewLockFixture(t)
	cfg := activator.Config{Bucket: fx.Bucket, Idle: time.Hour, Self: func() hafresh.Self { return hafresh.Self{Ref: "annie", IID: "i-a"} }}
	svc := activator.New(cfg, &activator.ExecBackend{ServedPools: (provision.ReconcileConfig{}).ServedPools, Cfg: cfg}, nil)
	t.Cleanup(func() { svc.Shutdown(context.Background()) })
	scene := edge.NewHAForwardScene(t, svc)
	scene.IngressPools(t, "absent")
	rt := registry.Route{Host: edge.HAForwardHost, Account: "bab", App: "shop", Pool: "ha", HA: true}
	scene.Ingress(t, func(host string) (registry.Route, bool) { return rt, host == rt.Host }, "withdrawn")
	w := scene.IngressRequest(t, http.MethodPost, rt.Host, "/", "once", false)
	if w.Code != 200 || !strings.HasPrefix(w.Body.String(), "betty|") {
		t.Fatalf("after withdrawal: %d %s", w.Code, w.Body.String())
	}
	local, peer := scene.IngressCounts()
	if local != 0 || peer != 1 {
		t.Fatalf("deliveries local=%d peer=%d", local, peer)
	}
	for _, request := range fx.Requests() {
		if strings.HasPrefix(request, "PUT ") || strings.HasPrefix(request, "DELETE ") {
			t.Fatalf("ingress acquired: %s", request)
		}
	}
}
