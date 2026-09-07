package host

import (
	"context"
	"testing"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/telemetry"
)

func TestTelemetrySwitchesResolvePerRoute(t *testing.T) {
	ctx := context.Background()
	s := release.NewDirStore(t.TempDir())
	reg := edgesTestRegistry(t)
	for _, rt := range []registry.Route{
		{Host: "a.example", Kind: "instance", Account: "bab", App: "web", Status: "ready"},
		{Host: "b.example", Kind: "service", Account: "bab", App: "api", Status: "ready"},
		{Host: "c.example", Kind: "static", Account: "zzz", App: "site", Status: "ready"},
		{Host: "status.example", Kind: "status", Status: "ready"},
	} {
		if err := reg.Upsert(rt); err != nil {
			t.Fatal(err)
		}
	}
	telemetry.Update(ctx, s, telemetry.AccountKey("bab"), func(st *telemetry.Settings) { st.Analytics = &telemetry.Analytics{Count: telemetry.CountEdge} })
	telemetry.Update(ctx, s, telemetry.AppKey("bab", "api"), func(st *telemetry.Settings) { st.Analytics = &telemetry.Analytics{Count: telemetry.CountOff} })
	on, err := telemetrySwitches(ctx, s, reg)
	if err != nil {
		t.Fatal(err)
	}
	if !on["bab/web"] || on["bab/api"] || on["zzz/site"] {
		t.Fatalf("switches = %v", on)
	}
	if _, ok := on["/"]; ok {
		t.Fatal("status routes have no app and must not appear")
	}
}
