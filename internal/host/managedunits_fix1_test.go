//go:build linux

package host

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"

	"github.com/carlosframework/platform/internal/managedboot"
)

// managedApplyFixture is the system apply fixture on a managed fake root
// whose etc directory is <root>/etc, with a staged target build.
//
// It stubs managedIdentityAt only (the per-call seam the unit gate reads).
// Root's group-marker decision has its own cached seam,
// loadRootManagedIdentity, which stays at "/" (BYO in tests) and never
// sees this root; a test that also needs that decision points it here with
// rootManagedLoaderAt and lays out a real identity file.
func managedApplyFixture(t *testing.T, staged ...string) (*applyFixture, string, string) {
	t.Helper()
	f := newApplyFixture(t, "stable", "v1.0.0")
	root := t.TempDir()
	f.a.etcDir = filepath.Join(root, "etc")
	writeFileT(t, filepath.Join(f.a.etcDir, "systemd/system/.keep"), "")
	writeFileT(t, filepath.Join(root, "run/.keep"), "")
	stubManagedIdentity(t, root)
	stage := t.TempDir()
	writeFileT(t, filepath.Join(stage, "etc/tmpfiles.d/carlos.conf"), "d /run/carlos\n")
	writeFileT(t, filepath.Join(stage, "etc/sysusers.d/carlos.conf"), "g carlos-sockets -\n")
	for _, u := range staged {
		writeFileT(t, filepath.Join(stage, "etc/systemd/system", u), "[Service]\nExecStart=/opt/carlos/carlos x\n")
	}
	return f, root, stage
}

// TestManagedPublicationGated (Astra R1 P1-2, T3-Q3 reversed): every
// publication path installs the drop-ins of the unit set it publishes, and
// reloads, before any unit file of that set exists; any failure publishes
// nothing.
func TestManagedPublicationGated(t *testing.T) {
	newTemplate := "carlos-future-worker@.service"
	t.Run("apply gates a template the target adds before its file exists", func(t *testing.T) {
		f, root, stage := managedApplyFixture(t, newTemplate, "carlos-edge.service")
		unitDir := filepath.Join(root, "etc/systemd/system")
		ctl := f.a.ops.systemctl
		reloads := 0
		f.a.ops.systemctl = func(args ...string) (string, error) {
			if args[0] == "daemon-reload" && reloads == 0 {
				reloads++
				if _, err := os.Stat(filepath.Join(unitDir, newTemplate)); err == nil {
					t.Error("the new template's file existed at the gate's reload")
				}
				if b, err := os.ReadFile(filepath.Join(unitDir, newTemplate+".d", managedboot.AdmissionDropInName)); err != nil || string(b) != managedboot.AdmissionDropIn {
					t.Errorf("no drop-in for the new template at the gate's reload: %v", err)
				}
			}
			return ctl(args...)
		}
		if err := f.a.installUnits(t.Context(), stage, nil); err != nil {
			t.Fatal(err)
		}
		if reloads == 0 {
			t.Fatal("the gate never reloaded")
		}
		if _, err := os.Stat(filepath.Join(unitDir, newTemplate)); err != nil {
			t.Fatal("the target's template was not published")
		}
		if _, err := os.Lstat(filepath.Join(unitDir, "carlos-edge.service.d", managedboot.AdmissionDropInName)); err == nil {
			t.Fatal("a maintenance unit was gated")
		}
		tree := unitTree{root: root}
		if c := tree.list(t, "carlos-future-worker@x.service", "[Unit]", "ConditionPathExists"); !admissionLast(c) {
			t.Fatalf("instance of the new template: %v", c)
		}
	})
	failures := map[string]func(t *testing.T, f *applyFixture, root string){
		"reload fails": func(t *testing.T, f *applyFixture, root string) {
			ctl := f.a.ops.systemctl
			f.a.ops.systemctl = func(args ...string) (string, error) {
				if args[0] == "daemon-reload" {
					return "", errors.New("daemon-reload: connection timed out")
				}
				return ctl(args...)
			}
		},
		"drop-in cannot be written": func(t *testing.T, f *applyFixture, root string) {
			writeFileT(t, filepath.Join(root, "etc/systemd/system", newTemplate+".d"), "not a directory")
		},
		"declaration unreadable": func(t *testing.T, f *applyFixture, root string) {
			elsewhere := filepath.Join(t.TempDir(), "named-units.json")
			writeFileT(t, elsewhere, `{"schema":1,"units":[]}`)
			_ = os.MkdirAll(filepath.Join(root, "etc/carlos"), 0o755)
			if err := os.Symlink(elsewhere, filepath.Join(root, "etc/carlos/named-units.json")); err != nil {
				t.Fatal(err)
			}
		},
		"declaration names a prefix unit": func(t *testing.T, f *applyFixture, root string) {
			writeFileT(t, filepath.Join(root, "etc/carlos/named-units.json"), `{"schema":1,"units":[{"host":"x.shop.example.com","app":"shop","unit":"carlos-instance-.service"}]}`)
		},
	}
	for name, inject := range failures {
		t.Run("apply aborts: "+name, func(t *testing.T) {
			f, root, stage := managedApplyFixture(t, newTemplate)
			inject(t, f, root)
			if err := f.a.installUnits(t.Context(), stage, nil); err == nil {
				t.Fatal("apply published over a failed gate")
			}
			if _, err := os.Stat(filepath.Join(root, "etc/systemd/system", newTemplate)); err == nil {
				t.Fatal("a unit file was published over a failed gate")
			}
		})
	}
	t.Run("bootstrap aborts on a refused drop-in directory", func(t *testing.T) {
		root := t.TempDir()
		stubManagedIdentity(t, root)
		unitDir := filepath.Join(root, "etc/systemd/system")
		_ = os.MkdirAll(unitDir, 0o755)
		if err := os.Symlink(t.TempDir(), filepath.Join(unitDir, "carlos-instance@.service.d")); err != nil {
			t.Fatal(err)
		}
		if err := bootstrap(root, nil); err == nil {
			t.Fatal("bootstrap published over a refused drop-in directory")
		}
		if _, err := os.Stat(filepath.Join(unitDir, "carlos-instance@.service")); err == nil {
			t.Fatal("bootstrap wrote a workload unit over a failed gate")
		}
	})
	t.Run("root pass publishes nothing over a failed reload", func(t *testing.T) {
		tree, etc := managedTree(t)
		missing := filepath.Join(etc, "systemd/system", "carlos-system-update.path")
		_ = os.Remove(missing)
		_ = os.Remove(filepath.Join(etc, "systemd/system/carlos-instance@.service.d", managedboot.AdmissionDropInName))
		var calls []string
		ctl := func(args ...string) (string, error) {
			calls = append(calls, strings.Join(args, " "))
			if args[0] == "daemon-reload" {
				return "", errors.New("daemon-reload failed")
			}
			return "", nil
		}
		ensureSystemUnits(etc, filepath.Join(t.TempDir(), "lock"), ctl, func(...string) (string, error) { return "inactive", nil }, t.Logf)
		if _, err := os.Stat(missing); err == nil {
			t.Fatal("the root pass published a unit after its gate's reload failed")
		}
		if !slices.Equal(calls, []string{"daemon-reload"}) {
			t.Fatalf("calls after a failed gate: %v", calls)
		}
		_ = tree
	})
	t.Run("named-unit install aborts on a failed reload", func(t *testing.T) {
		tree, _ := managedTree(t)
		prev := namedUnitRoot
		namedUnitRoot = tree.root
		defer func() { namedUnitRoot = prev }()
		raw := []byte(`{"schema":1,"units":[{"host":"jobs.shop.example.com","app":"shop","unit":"shop-jobs.service"}]}`)
		if err := managedNamedUnitDropIns(raw, func() error { return errors.New("reload failed") }); err == nil {
			t.Fatal("a failed reload let the declaration go live")
		}
	})
	t.Run("an etc directory that is not <root>/etc is refused on a managed box", func(t *testing.T) {
		root := t.TempDir()
		stubManagedIdentity(t, filepath.Dir(filepath.Join(root, "notetc")))
		if _, err := managedGateEtc(filepath.Join(root, "notetc"), nil, nil); err == nil {
			t.Fatal("gated a directory the drop-ins do not live under")
		}
	})
}

// TestManagedUnitTrust (Astra R1 P1-3): root's declaration read and the
// drop-in path go through the trusted descriptor walk. Unprivileged cases:
// links, modes and writable directories; another owner is the root
// runner's (TestManagedUnitTrustRoot).
func TestManagedUnitTrust(t *testing.T) {
	gate := func(t *testing.T, root string) error {
		own, _ := unitNames()
		_, _, err := managedGateUnitsKnown(root, os.Getuid(), own, nil, nil)
		return err
	}
	t.Run("declaration symlinked into service-owned storage", func(t *testing.T) {
		tree, etc := managedTree(t)
		store := filepath.Join(t.TempDir(), "named-units.json")
		writeFileT(t, store, `{"schema":1,"units":[{"host":"x.shop.example.com","app":"shop","unit":"shop-x.service"}]}`)
		p := filepath.Join(etc, "carlos/named-units.json")
		_ = os.Remove(p)
		if err := os.Symlink(store, p); err != nil {
			t.Fatal(err)
		}
		if err := gate(t, tree.root); err == nil {
			t.Fatal("a symlinked declaration was read")
		}
		if _, err := os.Lstat(filepath.Join(etc, "systemd/system/shop-x.service.d")); err == nil {
			t.Fatal("a linked declaration influenced root's writes")
		}
	})
	t.Run("hard-linked declaration", func(t *testing.T) {
		tree, etc := managedTree(t)
		p := filepath.Join(etc, "carlos/named-units.json")
		if err := os.Link(p, filepath.Join(t.TempDir(), "second")); err != nil {
			t.Skip("cross-device temp dir: ", err)
		}
		if err := gate(t, tree.root); err == nil {
			t.Fatal("a hard-linked declaration was read")
		}
	})
	t.Run("group-writable declaration", func(t *testing.T) {
		tree, etc := managedTree(t)
		_ = os.Chmod(filepath.Join(etc, "carlos/named-units.json"), 0o664)
		if err := gate(t, tree.root); err == nil {
			t.Fatal("a group-writable declaration was read")
		}
	})
	t.Run("absent declaration declares none", func(t *testing.T) {
		tree, etc := managedTree(t)
		_ = os.Remove(filepath.Join(etc, "carlos/named-units.json"))
		if err := gate(t, tree.root); err != nil {
			t.Fatal(err)
		}
	})
	replaced := map[string]func(t *testing.T, p string){
		"hard-linked drop-in": func(t *testing.T, p string) {
			_ = os.Link(p, filepath.Join(filepath.Dir(p), "..", "linked-copy"))
		},
		"world-writable drop-in": func(t *testing.T, p string) { _ = os.Chmod(p, 0o666) },
		"symlinked drop-in": func(t *testing.T, p string) {
			other := filepath.Join(t.TempDir(), "same.conf")
			writeFileT(t, other, managedboot.AdmissionDropIn)
			_ = os.Remove(p)
			_ = os.Symlink(other, p)
		},
	}
	for name, spoil := range replaced {
		t.Run(name+" is replaced by a root-owned file", func(t *testing.T) {
			tree, etc := managedTree(t)
			p := filepath.Join(etc, "systemd/system/carlos-instance@.service.d", managedboot.AdmissionDropInName)
			spoil(t, p)
			if err := gate(t, tree.root); err != nil {
				t.Fatal(err)
			}
			st, err := os.Lstat(p)
			if err != nil || !st.Mode().IsRegular() || st.Mode().Perm() != 0o644 {
				t.Fatalf("drop-in after the gate: %v %v", st, err)
			}
			if nlink := st.Sys().(*syscall.Stat_t).Nlink; nlink != 1 {
				t.Fatalf("drop-in still has %d links", nlink)
			}
		})
	}
	refused := map[string]func(t *testing.T, etc string){
		"group-writable drop-in directory": func(t *testing.T, etc string) {
			_ = os.Chmod(filepath.Join(etc, "systemd/system/carlos-instance@.service.d"), 0o775)
		},
		"symlinked drop-in directory": func(t *testing.T, etc string) {
			d := filepath.Join(etc, "systemd/system/carlos-instance@.service.d")
			_ = os.RemoveAll(d)
			_ = os.Symlink(t.TempDir(), d)
		},
		"group-writable unit directory": func(t *testing.T, etc string) {
			_ = os.Chmod(filepath.Join(etc, "systemd/system"), 0o775)
		},
		"world-writable ancestor": func(t *testing.T, etc string) { _ = os.Chmod(filepath.Join(etc, "systemd"), 0o757) },
	}
	for name, spoil := range refused {
		t.Run(name+" is refused", func(t *testing.T) {
			tree, etc := managedTree(t)
			spoil(t, etc)
			if err := gate(t, tree.root); err == nil {
				t.Fatal("the gate wrote through an unsafe directory")
			}
		})
	}
}

// TestManagedDeclaredScope (Astra R1 P2-1): a declared name whose drop-in
// directory is in a maintenance unit's effective scope is refused; the
// scope is the systemd rule the unit-tree loader (and systemd-analyze in
// TestManagedUnitConditionTree) applies.
func TestManagedDeclaredScope(t *testing.T) {
	for _, u := range []string{"carlos-.service", "carlos-instance-.service", "carlos-instance-control.service", "carlos-edge.service", "shop-.socket", "carlos-dbread.socket"} {
		if _, err := managedboot.GatedUnits(nil, []string{u}); !errors.Is(err, managedboot.ErrUnitScope) {
			t.Errorf("declared %s accepted: %v", u, err)
		}
	}
	// The effective scope: each prefix name's directory reaches a
	// maintenance unit, by the same rule as the systemd-semantics loader.
	reaches := func(name string) []string {
		var hit []string
		for _, m := range managedboot.MaintenanceUnits {
			if slices.Contains(dropInDirs(m), name+".d") {
				hit = append(hit, m)
			}
		}
		return hit
	}
	if hit := reaches("carlos-instance-.service"); !slices.Contains(hit, "carlos-instance-control.service") {
		t.Fatalf("carlos-instance-.service scope %v lacks the control service", hit)
	}
	if hit := reaches("carlos-.service"); !slices.Contains(hit, "carlos-edge.service") {
		t.Fatalf("carlos-.service scope %v lacks the edge", hit)
	}
	// managedboot's scope rule is the loader's, for every embedded unit and
	// an instance of each template.
	own, _ := unitNames()
	for _, u := range own {
		for _, name := range []string{u, instanceOf(u)} {
			if managedboot.DropInScope(name) == nil {
				continue
			}
			if got, want := managedboot.DropInScope(name), dropInDirs(name); !slices.Equal(got, want) {
				t.Errorf("%s: managedboot scope %v, loader %v", name, got, want)
			}
		}
	}
	for _, ok := range []string{"shop-api.service", "shop-jobs.socket", "worker@.service"} {
		if _, err := managedboot.GatedUnits(nil, []string{ok}); err != nil {
			t.Errorf("%s refused: %v", ok, err)
		}
	}
}

// TestManagedControlRestartOwed (Astra R2 P2-1): a rewritten control
// drop-in owes the running control service a restart until a try-restart
// succeeds after a successful reload; a failed reload or a failed restart
// keeps it owed for the next pass.
func TestManagedControlRestartOwed(t *testing.T) {
	probe := func(...string) (string, error) { return "active", nil }
	run := func(t *testing.T, etc string, failReload, failRestart bool) []string {
		t.Helper()
		var calls []string
		ensureSystemUnits(etc, filepath.Join(t.TempDir(), "lock"), func(args ...string) (string, error) {
			calls = append(calls, strings.Join(args, " "))
			switch {
			case args[0] == "daemon-reload" && failReload:
				return "", errors.New("daemon-reload failed")
			case args[0] == "try-restart" && failRestart:
				return "", errors.New("try-restart failed")
			}
			return "", nil
		}, probe, t.Logf)
		return calls
	}
	restarted := func(calls []string) bool {
		return slices.Contains(calls, "try-restart "+managedboot.ControlUnit)
	}
	for name, first := range map[string][2]bool{"failed reload": {true, false}, "failed restart": {false, true}} {
		t.Run(name+" then success", func(t *testing.T) {
			tree, etc := managedTree(t)
			owed := filepath.Join(tree.root, managedControlRestartOwed)
			_ = os.Remove(filepath.Join(etc, "systemd/system", managedboot.ControlUnit+".d", managedboot.ControlDropInName))
			calls := run(t, etc, first[0], first[1])
			if first[0] && restarted(calls) {
				t.Fatal("restarted the control service after a failed reload")
			}
			if _, err := os.Stat(owed); err != nil {
				t.Fatalf("the owed restart was not kept after a %s: %v", name, err)
			}
			calls = run(t, etc, false, false)
			if !restarted(calls) {
				t.Fatalf("the owed control restart was lost: %v", calls)
			}
			if _, err := os.Stat(owed); err == nil {
				t.Fatal("the owed restart was not cleared after it succeeded")
			}
			if calls = run(t, etc, false, false); restarted(calls) {
				t.Fatalf("a settled control service was restarted again: %v", calls)
			}
		})
	}
	t.Run("owed before the drop-in is rewritten", func(t *testing.T) {
		tree, etc := managedTree(t)
		_ = os.Remove(filepath.Join(etc, "systemd/system", managedboot.ControlUnit+".d", managedboot.ControlDropInName))
		own, _ := unitNames()
		// The gate fails after recording: the reload never runs.
		if _, err := managedGateUnits(tree.root, own, nil, func() error { return errors.New("reload failed") }); err == nil {
			t.Fatal("no error")
		}
		if _, err := os.Stat(filepath.Join(tree.root, managedControlRestartOwed)); err != nil {
			t.Fatal("the control drop-in was rewritten without recording the owed restart")
		}
	})
}
