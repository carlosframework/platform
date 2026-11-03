package host

import (
	"bytes"
	"context"
	_ "embed"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"time"

	"github.com/carlosframework/platform/internal/cgroup"
	"github.com/carlosframework/platform/internal/demo"
	"github.com/carlosframework/platform/internal/hostwrite"
	"github.com/carlosframework/platform/internal/registry"
)

//go:embed demo_units/demo.conf
var demoNetworkDropIn string

// installDemoUnits is bootstrap's demo-only template installation. The root
// service verifies these effective properties before every permitted start.
func installDemoUnits(root string, cfg demo.Config) error {
	_, err := installDemoUnitsIn(filepath.Join(root, "etc/systemd/system"), cfg)
	return err
}

func installDemoUnitsIn(unitDir string, cfg demo.Config) (bool, error) {
	small, _ := cgroup.SizeByName("small")
	content := []byte(demoNetworkDropIn + fmt.Sprintf("MemoryMax=%d\nMemoryHigh=%d\nMemorySwapMax=%d\nCPUWeight=%d\nCPUQuota=%d%%\nIOWeight=%d\n", small.Limit.MemoryMax, cgroup.HighOf(small.Limit.MemoryMax), small.Limit.MemoryMax, small.Shares.CPUWeight, small.Shares.CPUQuotaPercent, small.Shares.IOWeight))
	changed := false
	for _, unit := range []string{"carlos-instance@.service", "carlos-instance-gen@.service"} {
		dir := filepath.Join(unitDir, unit+".d")
		path := filepath.Join(dir, "90-carlos-demo.conf")
		if !cfg.BoxMode() {
			if err := os.Remove(path); err == nil {
				changed = true
			} else if !os.IsNotExist(err) {
				log.Printf("demo unit cleanup: remove %s: %v; will retry next pass", path, err)
			}
			continue
		}
		before, err := os.ReadFile(path)
		if err == nil && bytes.Equal(before, content) {
			continue
		}
		if err != nil && !os.IsNotExist(err) {
			return changed, err
		}
		if err := os.MkdirAll(dir, 0755); err != nil {
			return changed, err
		}
		if err := writeFileDurable(path, content, 0644); err != nil {
			return changed, err
		}
		changed = true
	}
	return changed, nil
}

// demoPolicyHook shares the changed-app cache. It never fetches an object or
// starts a watcher; an unverified or not-yet-cached demo waits for reconcile.
func demoPolicyHook(getenv func(string) string, reg *registry.Registry, control any, next func(context.Context, string, string) error) func(context.Context, string, string) error {
	cfg, configErr := demo.BoxConfig(getenv)
	if configErr == nil && !cfg.BoxMode() {
		return next
	}
	claims := hostwrite.Enabled(getenv)
	return func(ctx context.Context, host, build string) error {
		if configErr != nil {
			return configErr
		}
		rt, err := reg.Get(host)
		if err != nil {
			return err
		}
		if rt == nil {
			return demo.ErrPolicy
		}
		root, ok := control.(interface{ ReadyDemo(context.Context) error })
		if !ok {
			return demo.ErrPolicy
		}
		if err := root.ReadyDemo(ctx); err != nil {
			return err
		}
		if err := armedPolicyCache.Load().AssertDemoRoute(cfg, *rt, claims, time.Now()); err != nil {
			return err
		}
		if next != nil {
			return next(ctx, host, build)
		}
		return nil
	}
}

// demoDisabledFor checks the route already held by the activator. Ordinary
// spawns need no registry read; marked routes on an ordinary box are refused.
func demoDisabledFor(getenv func(string) string, next func(registry.Route) bool) func(registry.Route) bool {
	cfg, err := demo.BoxConfig(getenv)
	return func(rt registry.Route) bool {
		return err != nil || (!cfg.BoxMode() && rt.IsDemo()) || (next != nil && next(rt))
	}
}

// demoRouteGate also covers probes and direct backend preparation, which can
// bypass the disabled-route wake gate. It uses the caller's existing route.
func demoRouteGate(getenv func(string) string, next func(context.Context, registry.Route) error) func(context.Context, registry.Route) error {
	cfg, err := demo.BoxConfig(getenv)
	claims := hostwrite.Enabled(getenv)
	return func(ctx context.Context, rt registry.Route) error {
		if err != nil {
			return err
		}
		if err := armedPolicyCache.Load().AssertDemoRoute(cfg, rt, claims, time.Now()); err != nil {
			return err
		}
		if next != nil {
			return next(ctx, rt)
		}
		return nil
	}
}
