package instancectl

import (
	"context"
	"errors"
	"fmt"
	"github.com/carlosframework/platform/internal/release"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/demo"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
)

func TestDemoLocalPurge(t *testing.T) {
	for _, fault := range []string{"", "live", "populated", "stop", "foreign", "ordinary", "symlink", "absent"} {
		t.Run(fault, func(t *testing.T) {
			host := "bright-otter-42.example.com"
			d := demo.Descriptor{ID: "AAAAAAAAAAAAAAAAAAAAAA", Host: host, Lifetime: "life-1", ExpiresAt: 1800000000}
			data, run := t.TempDir(), t.TempDir()
			id := provision.InstanceID(host)
			for _, base := range []string{data, run} {
				for _, name := range []string{id, "sibling"} {
					if err := os.Mkdir(filepath.Join(base, name), 0700); err != nil {
						t.Fatal(err)
					}
				}
			}
			for _, name := range []string{id + ".db", id + ".db-wal", id + ".db-shm", id + ".db.demo-init-pending", "assignment.json"} {
				if err := os.WriteFile(filepath.Join(data, id, name), []byte("private"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			outside := t.TempDir()
			os.WriteFile(filepath.Join(outside, "keep"), []byte("keep"), 0600)
			if fault == "symlink" {
				os.Symlink(outside, filepath.Join(data, id, "outside"))
			}
			cg := t.TempDir()
			slice := filepath.Join(cg, parentSlices, SliceName(host))
			os.MkdirAll(slice, 0700)
			populated := "populated 0\n"
			if fault == "populated" {
				populated = "populated 1\n"
			}
			os.WriteFile(filepath.Join(slice, "cgroup.events"), []byte(populated), 0600)
			stopped := false
			s := &Server{removeSandbox: func(string) error { return nil }, DemoConfig: demo.Config{Account: "shop", Fleet: "demo", Domain: "example.com"}, DemoBox: fault != "ordinary", DataRoot: data, DemoRunRoot: run, CgroupRoot: cg, cgroupWaitBudget: 5 * time.Millisecond,
				HostDemo: func(string) (*registry.Route, error) {
					if fault == "absent" {
						return nil, nil
					}
					rt := &registry.Route{Account: "shop", App: "tmp-demo-bright-otter-42", Host: host, DemoID: d.ID, DemoHost: host, DemoLifetime: d.Lifetime, DemoExpiresAt: d.ExpiresAt, Status: "releasing", HoldOp: "demo-retire/" + d.ID}
					if fault == "foreign" {
						rt.DemoID = "AQEBAQEBAQEBAQEBAQEBAQ"
						rt.Status = "ready"
						rt.HoldOp = ""
					}
					return rt, nil
				},
				Systemctl: func(ctx context.Context, args ...string) (string, error) {
					if args[0] == "stop" {
						stopped = true
						if fault == "stop" {
							return "", errors.New("stop failure")
						}
						return "", nil
					}
					if args[0] == "list-units" {
						return UnitName(RoleRun, host) + " loaded inactive dead -\n", nil
					}
					if args[0] == "show" {
						if fault == "live" {
							return "ActiveState=active\n", nil
						}
						if strings.Contains(strings.Join(args, " "), runProofProperties) {
							return systemd257Stopped(args[len(args)-1]), nil
						}
						return "ActiveState=inactive\n", nil
					}
					return "", nil
				}}
			err := s.purgeDemoLocal(t.Context(), d)
			success := fault == "" || fault == "symlink"
			if success && err != nil {
				t.Fatal(err)
			}
			if !success && err == nil {
				t.Fatal("unsafe purge accepted")
			}
			_, stat := os.Stat(filepath.Join(data, id, id+".db"))
			if success && (!stopped || !errors.Is(stat, os.ErrNotExist)) {
				t.Fatalf("stop before delete: %v %v", stopped, stat)
			}
			if !success && stat != nil {
				t.Fatalf("unproved deletion: %v", stat)
			}
			for _, p := range []string{filepath.Join(data, "sibling"), filepath.Join(run, "sibling"), filepath.Join(outside, "keep")} {
				if _, err := os.Stat(p); err != nil {
					t.Fatal(err)
				}
			}
			if strings.Contains(id, "/") {
				t.Fatal("bad derived ID")
			}
		})
	}
}

func TestDemoLocalPurgeVersions(t *testing.T) {
	for _, pin := range []bool{false, true} {
		t.Run(fmt.Sprint(pin), func(t *testing.T) {
			cfg := demo.Config{Account: "shop", Fleet: "demo", Domain: "example.com"}
			host := "bright-otter-42.example.com"
			app := "tmp-demo-bright-otter-42"
			version := "v0.0.0-demo.1"
			d := demo.Descriptor{ID: "AAAAAAAAAAAAAAAAAAAAAA", Host: host, Lifetime: "life", ExpiresAt: 1800000000}
			opt, data := t.TempDir(), t.TempDir()
			for _, name := range []string{app, "sibling"} {
				if err := release.StageArtifact(opt, "shop", version, name, []byte("binary")); err != nil {
					t.Fatal(err)
				}
				if err := release.StageManifest(opt, "shop", version, name, []byte("{}")); err != nil {
					t.Fatal(err)
				}
			}
			if err := release.PointLive(context.Background(), nil, opt, "sibling.example.com", "shop", version, "sibling"); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(filepath.Join(opt, "versions", version, "shop", "missing"), filepath.Join(opt, "live", "dangling.example.com")); err != nil {
				t.Fatal(err)
			}
			routes := []registry.Route{{Host: "sibling.example.com", Account: "shop", App: "sibling", Version: version}}
			s := &Server{OptDir: opt, DataRoot: filepath.Join(data, "instances"), DemoConfig: cfg, DemoRoutes: func() ([]registry.Route, error) { return routes, nil }}
			if pin {
				if err := release.WriteGenerations(release.GenerationsPath(data), release.Generations{Paths: map[string][]string{host: {release.VersionPath(opt, "shop", version, app)}}}); err != nil {
					t.Fatal(err)
				}
			}
			err := s.purgeDemoVersions(t.Context(), d)
			if pin && err == nil {
				t.Fatal("generation pin ignored")
			}
			if !pin && err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(release.VersionPath(opt, "shop", version, "sibling")); err != nil {
				t.Fatal("sibling removed")
			}
			if !pin {
				for _, suffix := range []string{"", ".manifest.json"} {
					if _, err := os.Stat(release.VersionPath(opt, "shop", version, app) + suffix); !os.IsNotExist(err) {
						t.Fatal("demo staged file remains")
					}
				}
			}
		})
	}
}
