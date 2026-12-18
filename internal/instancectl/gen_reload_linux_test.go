package instancectl

import (
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// Model the systemd runtime directory, even with a group-writable test umask.
func newGenReloadFixture(t *testing.T) *bjFix {
	t.Helper()
	f := newBJ(t, bjOwnerA)
	if err := os.Chmod(f.dropins, 0755); err != nil {
		t.Fatal(err)
	}
	return f
}

// Exercise the actual generation start and stop handlers. In particular,
// the ordinary generation drop-in must exist at retirement: an empty
// directory or an absent one misses the common wake path (#2009).
func TestBinaryGenerationWakeReloads(t *testing.T) {
	for _, tc := range []struct {
		name string
		cold bool
		jit  [4]bool
		want [4]int
	}{
		{name: "ordinary"},
		{name: "controller restart", cold: true, want: [4]int{1}},
		{name: "revoke", jit: [4]bool{true}, want: [4]int{1, 1}},
		{name: "grant then revoke", jit: [4]bool{false, true}, want: [4]int{0, 1, 1}},
		{name: "two JIT generations", jit: [4]bool{true, true}, want: [4]int{1, 1, 1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newGenReloadFixture(t)
			f.s.jitReloadedOnce = !tc.cold
			r := bjRoleNamed(f, "gen")
			reloads := func() int { return strings.Count(f.ctl.joined(), "daemon-reload") }
			for i, jit := range tc.jit {
				n := strconv.Itoa(i + 7)
				unit := GenUnitName(bjHost, uint64(i+7))
				x := f.stage(t, bjOwnerA, "v"+n, jit)
				f.link(t, x.Path)
				before := reloads()
				f.mustPost(t, withExe(strings.Replace(r.path, "gen=7", "gen="+n, 1), x))
				if got := f.loadedAtStart[unit]; got != mdweFor(jit) {
					t.Fatalf("%s MemoryDenyWriteExecute=%s, jit=%v", unit, got, jit)
				}
				dir := filepath.Join(f.dropins, unit+".d")
				if _, err := os.Stat(filepath.Join(dir, DropInName)); err != nil {
					t.Fatal(err)
				}
				if rec := f.post("/stop?host=" + bjHost + "&role=run&gen=" + n); rec.Code != http.StatusNoContent {
					t.Fatalf("stop %s: %d %s", unit, rec.Code, rec.Body.String())
				}
				if _, err := os.Lstat(dir); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("after stop: %s: %v", dir, err)
				}
				if got := reloads() - before; got != tc.want[i] {
					t.Errorf("generation %s: %d reloads, want %d", n, got, tc.want[i])
				}
			}
		})
	}
}

func TestBinaryGenerationCleanupWithoutSettings(t *testing.T) {
	for _, tc := range []struct {
		name       string
		dir, stamp bool
		wantHooks  int
	}{
		{name: "empty directory", dir: true, wantHooks: 1},
		{name: "absent directory", wantHooks: 1},
		{name: "concurrent JIT stamp only", dir: true, stamp: true, wantHooks: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newGenReloadFixture(t)
			unit := GenUnitName(bjHost, 7)
			dir := filepath.Join(f.dropins, unit+".d")
			if tc.dir {
				if err := os.Mkdir(dir, 0700); err != nil {
					t.Fatal(err)
				}
			}
			// The strict JIT removal always runs. Only a stamp planted
			// after it should require the guarded recursive removal here.
			hooks := 0
			f.s.jitRemovalHook = func(u string) {
				hooks++
				if hooks == 1 && tc.stamp {
					f.plant(t, u, JITDropInFor(bjOwnerA))
				}
			}
			removed, err := f.s.removeGenFiles(unit)
			if err != nil || removed != tc.dir {
				t.Fatalf("removed=%v, err=%v, want %v, nil", removed, err, tc.dir)
			}
			if _, err := os.Lstat(dir); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("after cleanup: %s: %v", dir, err)
			}
			if got := f.s.jitReloadOwed(); got != tc.stamp || hooks != tc.wantHooks {
				t.Fatalf("reload owed=%v, removal hooks=%d, want %v, %d", got, hooks, tc.stamp, tc.wantHooks)
			}
		})
	}
}

func TestPlainGenCleanupRefusesUntrustedEmptyDirectory(t *testing.T) {
	for _, kind := range []string{"dangling symlink", "foreign owner"} {
		t.Run(kind, func(t *testing.T) {
			base := newGenReloadFixture(t).dropins
			unit := GenUnitName(bjHost, 7)
			dir := filepath.Join(base, unit+".d")
			if kind == "dangling symlink" {
				if err := os.Symlink("missing", dir); err != nil {
					t.Fatal(err)
				}
			} else {
				if err := os.Mkdir(dir, 0755); err != nil {
					t.Fatal(err)
				}
				if err := os.Chown(dir, os.Geteuid()+1, -1); errors.Is(err, os.ErrPermission) {
					t.Skip("cannot create a foreign-owned directory")
				} else if err != nil {
					t.Fatal(err)
				}
			}
			if removed, gone := removePlainGenDropIn(base, unit); removed || gone {
				t.Fatal("accepted untrusted directory")
			}
			if _, err := os.Lstat(dir); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestPlainGenCleanupDoesNotFollowSymlinks(t *testing.T) {
	for _, where := range []string{"parent", "unit"} {
		t.Run(where, func(t *testing.T) {
			base := t.TempDir()
			if err := os.Chmod(base, 0755); err != nil {
				t.Fatal(err)
			}
			unit := GenUnitName(bjHost, 7)
			dir := filepath.Join(base, unit+".d")
			real := t.TempDir()
			if err := os.Chmod(real, 0700); err != nil {
				t.Fatal(err)
			}
			if where == "parent" {
				base = filepath.Join(base, "link")
				if err := os.Symlink(real, base); err != nil {
					t.Fatal(err)
				}
				real = filepath.Join(real, unit+".d")
				if err := os.Mkdir(real, 0700); err != nil {
					t.Fatal(err)
				}
			} else if err := os.Symlink(real, dir); err != nil {
				t.Fatal(err)
			}
			file := filepath.Join(real, DropInName)
			if err := os.WriteFile(file, []byte("keep"), 0600); err != nil {
				t.Fatal(err)
			}
			if fileGone, dirGone := removePlainGenDropIn(base, unit); fileGone || dirGone {
				t.Fatal("followed directory symlink")
			}
			if b, err := os.ReadFile(file); err != nil || string(b) != "keep" {
				t.Fatalf("target changed: %q, %v", b, err)
			}
		})
	}
}

func TestBinaryGenerationCleanupWithConcurrentJIT(t *testing.T) {
	f := newGenReloadFixture(t)
	x := f.stage(t, bjOwnerA, "v1", false)
	f.link(t, x.Path)
	r := bjRoleNamed(f, "gen")
	f.mustPost(t, withExe(r.path, x))
	if f.s.jitReloadOwed() {
		t.Fatal("unexpected initial reload debt")
	}
	hooks := 0
	f.s.jitRemovalHook = func(unit string) {
		if unit != r.unit {
			return
		}
		hooks++
		// A concurrent writer installs a JIT stamp after strict removal
		// while the ordinary generation file still exists.
		if hooks == 1 {
			f.plant(t, unit, JITDropInFor(bjOwnerA))
		}
	}
	if rec := f.post("/stop?host=" + bjHost + "&role=run&gen=7"); rec.Code != http.StatusNoContent {
		t.Fatal(rec.Code)
	}
	if hooks < 2 || !f.s.jitReloadOwed() {
		t.Fatal("concurrent stamp must trigger reload")
	}
	if _, err := os.Lstat(f.dropInPath(r.unit)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("JIT file survived", err)
	}
	f.mustPost(t, withExe(strings.Replace(r.path, "gen=7", "gen=8", 1), x))
	reload, start := bjCallIndex(f.ctl, "daemon-reload"), bjCallIndex(f.ctl, "start "+GenUnitName(bjHost, 8))
	if reload < 0 || start <= reload || f.loadedAtStart[GenUnitName(bjHost, 8)] != "yes" {
		t.Fatal("reload or protection missing")
	}
}

func TestPlainGenCleanupRequiresTrustedDirectories(t *testing.T) {
	for _, where := range []string{"parent", "unit"} {
		t.Run(where, func(t *testing.T) {
			f := newGenReloadFixture(t)
			unit := GenUnitName(bjHost, 7)
			dir := filepath.Join(f.dropins, unit+".d")
			if err := os.Mkdir(dir, 0700); err != nil {
				t.Fatal(err)
			}
			file := filepath.Join(dir, DropInName)
			if err := os.WriteFile(file, []byte("keep"), 0600); err != nil {
				t.Fatal(err)
			}
			target := dir
			if where == "parent" {
				target = f.dropins
			}
			if err := os.Chmod(target, 0770); err != nil {
				t.Fatal(err)
			}
			if fileGone, dirGone := removePlainGenDropIn(f.dropins, unit); fileGone || dirGone {
				t.Fatal("used untrusted directory")
			}
			if _, err := os.Stat(file); err != nil {
				t.Fatal(err)
			}
		})
	}
}

// The helper's own refusals: it takes only a binary generation's file,
// under a clean absolute base. Each refused case leaves a trusted
// <unit>.d holding the generation file, so a loosened check would
// remove it (#2009, Fable R1 P2-1).
func TestPlainGenCleanupRefuses(t *testing.T) {
	gen := GenUnitName(bjHost, 7)
	for _, tc := range []struct {
		name, unit string
		base       func(t *testing.T, abs string) string
	}{
		{name: "rootfs generation", unit: RootfsGenUnitName(bjHost, 7)},
		{name: "rootfs worker", unit: WorkerUnitName(bjHost, "jobs")},
		{name: "run", unit: UnitName(RoleRun, bjHost)},
		{name: "gVisor run", unit: GVisorUnitName(bjHost)},
		{name: "generation 0", unit: GenUnitNameOf("i-test", 0)},
		{name: "relative base", unit: gen, base: func(t *testing.T, abs string) string {
			t.Chdir(filepath.Dir(abs))
			return filepath.Base(abs)
		}},
		{name: "unclean base", unit: gen, base: func(_ *testing.T, abs string) string { return abs + "/." }},
		{name: "root base", unit: gen, base: func(*testing.T, string) string { return "/" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.unit == "" {
				t.Fatal("no unit name")
			}
			abs := t.TempDir()
			if err := os.Chmod(abs, 0755); err != nil {
				t.Fatal(err)
			}
			dir := filepath.Join(abs, tc.unit+".d")
			if err := os.Mkdir(dir, 0755); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(dir, 0755); err != nil {
				t.Fatal(err)
			}
			file := filepath.Join(dir, DropInName)
			if err := os.WriteFile(file, []byte("keep"), 0644); err != nil {
				t.Fatal(err)
			}
			base := abs
			if tc.base != nil {
				base = tc.base(t, abs)
			}
			if fileGone, dirGone := removePlainGenDropIn(base, tc.unit); fileGone || dirGone {
				t.Fatalf("removePlainGenDropIn(%q, %q) = %v, %v; want false, false", base, tc.unit, fileGone, dirGone)
			}
			if b, err := os.ReadFile(file); err != nil || string(b) != "keep" {
				t.Fatalf("generation file changed: %q, %v", b, err)
			}
		})
	}
}
