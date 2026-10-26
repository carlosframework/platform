//go:build linux

package host

// Final review F2 (#328): the wholly-nested rail decides from root's own
// evidence (railEvidence), which a flat tenant cannot rewrite, and the
// registry rows can only refuse further. The cgroup trees here are laid
// out as cgroupfs is; TestRootEgressFlatProcessFalsifiedRow is the real
// one.

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/cgroup"
	"github.com/carlosframework/platform/internal/instancectl"
	"github.com/carlosframework/platform/internal/registry"
)

// railEdgeCgroup is carlos-edge.service's ControlGroup in the fixtures.
const railEdgeCgroup = "/carlos.slice/carlos-edge.service"

// railBox is a box's evidence: a cgroup tree with the agent's delegated
// subtree (the agent in its leaf), the services systemd lists, and a data
// dir with a private registry.
type railBox struct {
	cgroup, data string
	units        *fakeUnitShow
}

func newRailBox(t *testing.T) *railBox {
	t.Helper()
	b := &railBox{cgroup: t.TempDir(), units: &fakeUnitShow{units: map[string]string{}}}
	b.dir(t, "", false)
	b.procs(t, "", "")
	b.dir(t, cgroup.SuperviseLeaf, true) // the agent
	b.procs(t, cgroup.SuperviseLeaf, "4242\n")
	reg, dd := egressRegistry(t)
	reg.Close()
	b.data = dd
	b.units.services = []string{
		railBlock(agentUnit, "active", "carlos", "no", railEdgeCgroup),
		railBlock("carlos-instance@shop-a.example.com.service", "active", "carlos", "no", "/carlos.slice/carlos-instances.slice/x"),
		railBlock("carlos-instance-gen@shop-a.example.com-1.service", "active", "carlos", "no", "/x"),
		railBlock("carlos-litestream.service", "active", "carlos", "no", "/x"),
		railBlock("carlos-app@app.example.com.service", "active", "", "yes", "/x"),
		railBlock("console.service", "active", "console", "no", "/x"),
		railBlock("sshd.service", "active", "", "no", "/x"),
		railBlock("old-worker.service", "inactive", "carlos", "no", ""),
	}
	return b
}

func railBlock(id, active, user, dynamic, cg string) string {
	return "Id=" + id + "\nActiveState=" + active + "\nUser=" + user + "\nDynamicUser=" + dynamic + "\nControlGroup=" + cg
}

// dir makes a cgroup under the agent's subtree ("" is its root), with
// cgroup.events saying whether something runs in or below it.
func (b *railBox) dir(t *testing.T, rel string, populated bool) {
	t.Helper()
	d := filepath.Join(b.cgroup, railEdgeCgroup, rel)
	if err := os.MkdirAll(d, 0o755); err != nil {
		t.Fatal(err)
	}
	ev := "populated 0\nfrozen 0\n"
	if populated {
		ev = "populated 1\nfrozen 0\n"
	}
	if err := os.WriteFile(filepath.Join(d, "cgroup.events"), []byte(ev), 0o644); err != nil {
		t.Fatal(err)
	}
}

func (b *railBox) procs(t *testing.T, rel, pids string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(b.cgroup, railEdgeCgroup, rel, "cgroup.procs"), []byte(pids), 0o644); err != nil {
		t.Fatal(err)
	}
}

func (b *railBox) check() (bool, string) {
	return railEvidence{cgroupRoot: b.cgroup, dataDir: b.data, systemctl: b.units.run, lookupUID: fakeUsers}.check(context.Background())
}

func TestEgressRailEvidence(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		change func(t *testing.T, b *railBox)
		reason string // "" is wholly nested
	}{
		{"the agent alone in its leaf, nested units, platform and other users' services", func(*testing.T, *railBox) {}, ""},
		{"an empty carlos-exec@ cgroup a stopped flat child left", func(t *testing.T, b *railBox) {
			b.dir(t, cgroup.ExecName("old.example.com"), false)
		}, ""},
		{"the agent's placement probe and systemd's control processes", func(t *testing.T, b *railBox) {
			b.dir(t, cgroup.PlacementCheckName, true)
			b.dir(t, ".control", true)
		}, ""},
		{"a running flat exec child", func(t *testing.T, b *railBox) {
			b.dir(t, cgroup.ExecName("flat.example.com"), true)
		}, "carlos-exec@flat.example.com runs in the agent's cgroup /carlos.slice/carlos-edge.service, outside its own leaf"},
		{"a cgroup under the agent's leaf", func(t *testing.T, b *railBox) {
			b.dir(t, filepath.Join(cgroup.SuperviseLeaf, "hide"), true)
		}, "supervise/hide runs under the agent's own leaf"},
		{"processes in the subtree's root (no delegated layout)", func(t *testing.T, b *railBox) {
			b.procs(t, "", "4242\n4243\n")
		}, "processes run in the agent's cgroup /carlos.slice/carlos-edge.service outside its own leaf"},
		{"the agent not running: no subtree to read", func(t *testing.T, b *railBox) {
			b.dir(t, cgroup.ExecName("flat.example.com"), true) // stale, never read
			b.units.services[0] = railBlock(agentUnit, "inactive", "carlos", "no", "")
		}, ""},
		{"the agent's subtree gone between systemd's answer and the read", func(t *testing.T, b *railBox) {
			b.units.services[0] = railBlock(agentUnit, "active", "carlos", "no", "/carlos.slice/gone.service")
		}, ""},
		{"an agent ControlGroup that leaves cgroupfs", func(t *testing.T, b *railBox) {
			b.units.services[0] = railBlock(agentUnit, "active", "carlos", "no", "/../etc")
		}, "the agent's cgroup could not be read"},
		{"a tenant service running as the agent's user", func(t *testing.T, b *railBox) {
			b.units.services = append(b.units.services, railBlock("shop-worker.service", "active", "carlos", "no", "/x"))
		}, "shop-worker.service is running as the agent's user"},
		{"one starting as the agent's uid", func(t *testing.T, b *railBox) {
			b.units.services = append(b.units.services, railBlock("shop-worker.service", "activating", "1001", "no", "/x"))
		}, "shop-worker.service is running as the agent's user"},
		{"one under DynamicUser naming the agent's user", func(t *testing.T, b *railBox) {
			b.units.services = append(b.units.services, railBlock("shop-worker.service", "reloading", "alias", "yes", "/x"))
		}, "shop-worker.service is running as the agent's user"},
		{"one in a state this check does not know", func(t *testing.T, b *railBox) {
			b.units.services = append(b.units.services, railBlock("shop-worker.service", "maintenance", "carlos", "no", "/x"))
		}, "shop-worker.service is running as the agent's user"},
		{"one stopped or failed", func(t *testing.T, b *railBox) {
			b.units.services = append(b.units.services, railBlock("a.service", "failed", "carlos", "no", ""))
		}, ""},
		{"a running service whose user cannot be read", func(t *testing.T, b *railBox) {
			b.units.services = append(b.units.services, railBlock("odd.service", "active", "broken", "no", "/x"))
		}, "odd.service is running, and its user could not be read"},
		{"a name that only looks like a platform unit", func(t *testing.T, b *railBox) {
			b.units.services = append(b.units.services, railBlock("carlos-edge-helper.service", "active", "carlos", "no", "/x"))
		}, "carlos-edge-helper.service is running as the agent's user"},
		{"the unit table cannot be read", func(t *testing.T, b *railBox) { b.units.failAll = true },
			"the box's running services could not be read"},
		{"a unit table answer missing a property", func(t *testing.T, b *railBox) {
			b.units.services = append(b.units.services, "Id=x.service\nActiveState=active")
		}, "the box's running services could not be read: systemctl show printed a unit without User"},
		{"a group-writable registry", func(t *testing.T, b *railBox) {
			railChmod(t, filepath.Join(b.data, "registry.db"), 0o660)
		}, "registry.db is writable by users other than the agent (mode 0660)"},
		{"a world-writable journal file", func(t *testing.T, b *railBox) {
			railWriteFile(t, filepath.Join(b.data, "registry.db-wal"), 0o666)
		}, "registry.db-wal is writable by users other than the agent (mode 0666)"},
		{"a group-writable data dir", func(t *testing.T, b *railBox) {
			railChmod(t, b.data, 0o770)
		}, "is writable by users other than the agent (mode 0770)"},
		{"no registry to read", func(t *testing.T, b *railBox) {
			if err := os.Remove(filepath.Join(b.data, "registry.db")); err != nil {
				t.Fatal(err)
			}
		}, "the registry's permissions could not be read"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			b := newRailBox(t)
			tc.change(t, b)
			ok, reason := b.check()
			if tc.reason == "" {
				if !ok {
					t.Fatalf("not wholly nested: %s", reason)
				}
				return
			}
			if ok || !strings.Contains(reason, tc.reason) {
				t.Fatalf("ok %v, reason %q; want refused with %q", ok, reason, tc.reason)
			}
		})
	}
}

func railChmod(t *testing.T, p string, mode os.FileMode) {
	t.Helper()
	if err := os.Chmod(p, mode); err != nil {
		t.Fatal(err)
	}
}

func railWriteFile(t *testing.T, p string, mode os.FileMode) {
	t.Helper()
	if err := os.WriteFile(p, nil, mode); err != nil {
		t.Fatal(err)
	}
	railChmod(t, p, mode)
}

func TestEgressPlatformService(t *testing.T) {
	t.Parallel()
	for name, want := range map[string]bool{
		"carlos-edge.service":                              true,
		"carlos-litestream.service":                        true,
		"carlos-instance@shop-a.example.com.service":       true,
		"carlos-instance-gen@shop-a.example.com-1.service": true,
		"carlos-instance-sidecar@x.service":                true,
		"carlos-instance-probe.service":                    true,
		"carlos-instance@.service":                         false, // the template itself never runs
		"carlos-edge-helper.service":                       false,
		"xcarlos-instance@a.service":                       false,
		"carlos-instance@a.socket":                         false,
		"shop-worker.service":                              false,
	} {
		if got := platformService(name); got != want {
			t.Errorf("platformService(%q) = %v, want %v", name, got, want)
		}
	}
}

// TestRegistryEgressSourceFlatProcessWithoutARow is the finding's case: the
// flat tenant removed its own row, so every row left is nested and the
// nested host carries an allow, but its process still runs in a
// carlos-exec@ cgroup under the agent. The allow is closed, and opens once
// the process is gone. Then a tenant unit running as the agent's user,
// with no row at all, closes it the same way.
func TestRegistryEgressSourceFlatProcessWithoutARow(t *testing.T) {
	t.Parallel()
	b := newRailBox(t)
	reg, err := registry.Open(filepath.Join(b.data, "registry.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { reg.Close() })
	clock := &testClock{now: time.Date(2026, 10, 25, 9, 0, 0, 0, time.UTC)}
	upsertRows(t, reg, nestedRow(b.data, "shop-a.example.com"), flatRow(b.data, "flat.example.com"))
	setAllow(t, reg, "shop-a.example.com", "10.0.5.20", unixText(clock.Now().Add(time.Hour)))
	if err := reg.Delete("flat.example.com"); err != nil {
		t.Fatal(err)
	}
	privateRegistryFiles(t, reg.Path())
	b.dir(t, cgroup.ExecName("flat.example.com"), true)
	rs := testRegistrySource(t, b.data, clock.Now, b.units)
	rs.cgroupRoot = b.cgroup
	src := rs.read

	got := readPolicy(t, src, "shop-a.example.com")
	if got.Closed != instancectl.EgressNotNested || len(got.Allow) != 0 || !strings.Contains(got.Detail, "carlos-exec@flat.example.com runs in the agent's cgroup") {
		t.Fatalf("a running flat process with no row: %+v, want closed %q naming its cgroup", got, instancectl.EgressNotNested)
	}

	b.dir(t, cgroup.ExecName("flat.example.com"), false) // it exited
	wantPolicy(t, readPolicy(t, src, "shop-a.example.com"), instancectl.EgressPolicy{Allow: []string{"10.0.5.20"}})

	b.units.mu.Lock()
	b.units.services = append(b.units.services, railBlock("shop-worker.service", "active", "carlos", "no", "/system.slice/shop-worker.service"))
	b.units.mu.Unlock()
	got = readPolicy(t, src, "shop-a.example.com")
	if got.Closed != instancectl.EgressNotNested || !strings.Contains(got.Detail, "shop-worker.service is running as the agent's user") {
		t.Fatalf("a tenant unit of the agent's user with no row: %+v", got)
	}
}

// TestRegistryWritableByOthersRefusesASymlink: the journal files may be
// absent, so the agent could create one as a link; the rail reads each
// path with Lstat and refuses a link outright rather than reporting the
// target's mode bits.
func TestRegistryWritableByOthersRefusesASymlink(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"registry.db", "registry.db-wal", "registry.db-shm", "registry.db-journal"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dd := filepath.Join(t.TempDir(), "data")
			if err := os.Mkdir(dd, 0o750); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(dd, 0o750); err != nil {
				t.Fatal(err)
			}
			if name != "registry.db" {
				if err := os.WriteFile(filepath.Join(dd, "registry.db"), nil, 0o640); err != nil {
					t.Fatal(err)
				}
				if err := os.Chmod(filepath.Join(dd, "registry.db"), 0o640); err != nil {
					t.Fatal(err)
				}
			}
			// A private target: following the link would pass.
			target := filepath.Join(t.TempDir(), "target")
			if err := os.WriteFile(target, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(target, filepath.Join(dd, name)); err != nil {
				t.Fatal(err)
			}
			reason, err := registryWritableByOthers(dd)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(reason, name+" is a symbolic link") {
				t.Fatalf("reason %q, want the link refused", reason)
			}
		})
	}
	t.Run("private files pass", func(t *testing.T) {
		t.Parallel()
		dd := filepath.Join(t.TempDir(), "data")
		if err := os.Mkdir(dd, 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(dd, 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dd, "registry.db"), nil, 0o640); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(filepath.Join(dd, "registry.db"), 0o640); err != nil {
			t.Fatal(err)
		}
		if reason, err := registryWritableByOthers(dd); err != nil || reason != "" {
			t.Fatalf("registryWritableByOthers = %q, %v; want a pass", reason, err)
		}
	})
}
