package console

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/carlosframework/platform/internal/registry"
)

// TestNavSnapshots writes the HTML of the navigation screens to
// $CONSOLE_SNAPSHOT_DIR so a headless browser can screenshot them. It skips
// unless the variable is set; it asserts nothing about the pages.
func TestNavSnapshots(t *testing.T) {
	dir := os.Getenv("CONSOLE_SNAPSHOT_DIR")
	if dir == "" {
		t.Skip("CONSOLE_SNAPSHOT_DIR is not set")
	}
	fx := newConsoleFixture(t)
	c := signInPaul(t, fx)
	fx.addRoute(t, registry.Route{Host: "web-1.example.com", App: "kass", Account: fx.sqid, Kind: "instance", Status: "ready"})
	for name, path := range map[string]string{
		"overview": "/apps/kass", "running": "/apps/kass/instances", "releases": "/apps/kass/releases",
		"logs": "/apps/kass/logs", "errors": "/apps/kass/errors", "availability": "/apps/kass/availability",
		"analytics": "/apps/kass/analytics", "activity": "/apps/kass/activity",
		"settings": "/apps/kass/settings", "placement": "/apps/kass/settings/placement",
		"errors-analytics": "/apps/kass/settings/errors-analytics",
		"apps":             "/", "trash": "/trash", "account-settings": "/settings",
	} {
		_, _, body := get(t, c, fx.u(path))
		if err := os.WriteFile(filepath.Join(dir, name+".html"), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// The Releases page in full: a candidate, a Roll back and a tag.
	full := releasesPageFixture(t)
	_, _, body := get(t, signInPaul(t, full), full.u("/apps/kass/releases"))
	if err := os.WriteFile(filepath.Join(dir, "releases-full.html"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	// Releases past 20 versions: page 1 links older ones, page 2 holds the rest.
	many := newConsoleFixture(t)
	for i := 10; i <= 30; i++ {
		shipVersion(t, many, "kass", fmt.Sprintf("v%d", i))
	}
	mc := signInPaul(t, many)
	for name, path := range map[string]string{"releases-p1": "/apps/kass/releases", "releases-p2": "/apps/kass/releases?page=2"} {
		_, _, pg := get(t, mc, many.u(path))
		if err := os.WriteFile(filepath.Join(dir, name+".html"), []byte(pg), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}
