package instancectl

import (
	"context"
	"errors"
	"github.com/carlosframework/platform/internal/demo"
	"github.com/carlosframework/platform/internal/instancefs"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"log"
	"os"
	"path/filepath"
	"strings"
)

// Only this app's staged files are eligible. Version directories can contain
// several apps, so deleting a whole version would remove a sibling's build.
func (s *Server) purgeDemoVersions(ctx context.Context, d demo.Descriptor) error {
	if s.OptDir == "" {
		return nil
	} // Tests of the local data boundary need no staged tree.
	if s.DemoRoutes == nil || !s.DemoConfig.BoxMode() {
		return demo.ErrPolicy
	}
	name, _, ok := strings.Cut(d.Host, ".")
	if !ok {
		return demo.ErrPolicy
	}
	account, app := s.DemoConfig.Account, demo.AppPrefix+name
	if s.DemoConfig.ValidateBinding(d, account, app, d.Host, d.Lifetime, s.DemoConfig.Fleet) != nil {
		return demo.ErrPolicy
	}

	// Drop this retired host's link before checking pins from other routes.
	err := instancefs.RemoveBeneath(filepath.Join(s.OptDir, "live"), d.Host)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	routes, err := s.DemoRoutes()
	if err != nil {
		return err
	}
	others := make([]registry.Route, 0, len(routes))
	for _, rt := range routes {
		if rt.Host != d.Host {
			others = append(others, rt)
		}
	}
	// An incomplete publication or a generation still in memory delays the
	// acknowledgment. The normal activator retires its held route on reload.
	pins, err := release.GenerationPins(release.GenerationsPath(filepath.Dir(s.DataRoot)), func() ([]registry.Route, error) { return routes, nil }).StagedPins(ctx, s.OptDir)
	if err != nil {
		return err
	}
	live, err := release.LivePins(s.OptDir)
	if err != nil {
		return err
	}
	versions, err := os.ReadDir(filepath.Join(s.OptDir, "versions"))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, v := range versions {
		if !v.IsDir() || !release.ValidVersion(v.Name()) {
			continue
		}
		path := release.VersionPath(s.OptDir, account, v.Name(), app)
		if pins[path] {
			return demo.ErrPolicy
		}
		// A live link to this app or any route naming this app protects its files.
		if live[v.Name()] {
			entries, err := os.ReadDir(filepath.Join(s.OptDir, "live"))
			if err != nil {
				return err
			}
			for _, e := range entries {
				dst, err := filepath.EvalSymlinks(filepath.Join(s.OptDir, "live", e.Name()))
				if errors.Is(err, os.ErrNotExist) {
					// DRAFT: Task 8 expiry surface is pending copy review.
					log.Printf("instance-control: demo purge: skipping dangling live link %s", e.Name())
					continue
				}
				if err != nil {
					return err
				}
				if dst == path {
					return demo.ErrPolicy
				}
			}
		}
		for _, rt := range others {
			if rt.Account == account && rt.App == app {
				return demo.ErrPolicy
			}
		}
		for _, name := range []string{app, app + ".manifest.json"} {
			if err = instancefs.RemoveAllBeneath(filepath.Dir(path), name); err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
		}
	}
	return nil
}
