package host

import (
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/layout"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/status"
)

// listenAt binds a real unix socket at path for the test's life.
func listenAt(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	l, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
}

// aliasRepairBox is a registry with the stale shape #392 found on a box:
// the source instance nested, and its apex alias still naming the flat
// socket, which does not exist. Only a write of the source carries its
// aliases, so writing the alias after the source leaves exactly the row a
// pre-#338 nesting left behind. The source's socket is not bound yet.
func aliasRepairBox(t *testing.T) (*registry.Registry, string, string) {
	t.Helper()
	dir, err := os.MkdirTemp("", "as")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	src := "shop-a.abc.example.com"
	flat := filepath.Join(dir, src+".sock")
	nested := registry.LayoutSibling(src, flat)
	reg, err := registry.Open(filepath.Join(t.TempDir(), "registry.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { reg.Close() })
	for _, rt := range []registry.Route{
		{Host: src, Kind: "instance", App: "shop", Account: "abc", Hibernate: true, Socket: nested, Status: "ready"},
		{Host: "shop.abc.example.com", Kind: "instance", App: "shop", Account: "abc", Platform: true, Socket: flat, Status: "ready"},
	} {
		if err := reg.Upsert(rt); err != nil {
			t.Fatal(err)
		}
	}
	return reg, flat, nested
}

func socketAt(t *testing.T, reg *registry.Registry, host string) string {
	t.Helper()
	rt, err := reg.Get(host)
	if err != nil || rt == nil {
		t.Fatal(rt, err)
	}
	return rt.Socket
}

func TestRepairPlatformAliasesFixesAStaleRowOnce(t *testing.T) {
	reg, flat, nested := aliasRepairBox(t)
	// Asleep: the source has no live socket, so the alias waits.
	if n := repairPlatformAliases(reg, liveSocket); n != 0 {
		t.Fatalf("repaired %d with the source asleep", n)
	}
	if got := socketAt(t, reg, "shop.abc.example.com"); got != flat {
		t.Fatalf("alias moved to %q with the source asleep", got)
	}
	listenAt(t, nested)
	if n := repairPlatformAliases(reg, liveSocket); n != 1 {
		t.Fatalf("repaired %d, want 1", n)
	}
	if got := socketAt(t, reg, "shop.abc.example.com"); got != nested {
		t.Errorf("alias = %q, want %q", got, nested)
	}
	// Idempotent.
	if n := repairPlatformAliases(reg, liveSocket); n != 0 {
		t.Errorf("second pass repaired %d", n)
	}
}

// The repair never points an alias across tenants: another account's
// alias naming the flat socket of this account's instance stays put, and
// so does an alias naming the flat socket of another account's live
// instance.
func TestRepairPlatformAliasesNeverCrossesTenants(t *testing.T) {
	reg, flat, nested := aliasRepairBox(t)
	listenAt(t, nested)
	// xyz's alias names abc's flat socket.
	if err := reg.Upsert(registry.Route{Host: "shop-2.xyz.example.com", Kind: "instance", App: "shop", Account: "xyz", Platform: true, Socket: flat, Status: "ready"}); err != nil {
		t.Fatal(err)
	}
	// abc's alias names the flat socket of xyz's live nested instance.
	other := "shop-b.xyz.example.com"
	otherFlat := filepath.Join(filepath.Dir(flat), other+".sock")
	otherNested := registry.LayoutSibling(other, otherFlat)
	for _, rt := range []registry.Route{
		{Host: other, Kind: "instance", App: "shop", Account: "xyz", Hibernate: true, Socket: otherNested, Status: "ready"},
		{Host: "shop-old.abc.example.com", Kind: "instance", App: "shop", Account: "abc", Platform: true, Socket: otherFlat, Status: "ready"},
		{Host: "shop.xyz.example.com", Kind: "instance", App: "shop", Account: "xyz", Platform: true, Socket: otherFlat, Status: "ready"},
	} {
		if err := reg.Upsert(rt); err != nil {
			t.Fatal(err)
		}
	}
	listenAt(t, otherNested)

	repairPlatformAliases(reg, liveSocket)
	if got := socketAt(t, reg, "shop-2.xyz.example.com"); got != flat {
		t.Errorf("xyz's alias was pointed at %q", got)
	}
	if got := socketAt(t, reg, "shop-old.abc.example.com"); got != otherFlat {
		t.Errorf("abc's alias was pointed at %q, xyz's socket", got)
	}
	// The repair still did its own tenant's work.
	if got := socketAt(t, reg, "shop.abc.example.com"); got != nested {
		t.Errorf("abc's alias = %q, want %q", got, nested)
	}
	// xyz's own alias at xyz's flat path is xyz's, and is repaired.
	if got := socketAt(t, reg, "shop.xyz.example.com"); got != otherNested {
		t.Errorf("xyz's alias = %q", got)
	}
}

// `carlos status --layout` names a platform alias "alias", not "external"
// (which also made a nested box read as mixed), and says when the socket
// it names does not exist (#338). Both with a layout pass armed and without.
func TestLayoutReportFlagsAnAliasWithNoSocket(t *testing.T) {
	dir, err := os.MkdirTemp("", "as")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	live := filepath.Join(dir, "live.sock")
	listenAt(t, live)
	dead := filepath.Join(dir, "dead.sock")
	routes := []registry.Route{
		{Host: "ok.abc.example.com", Kind: "instance", App: "shop", Account: "abc", Platform: true, Socket: live},
		{Host: "stale.abc.example.com", Kind: "instance", App: "shop", Account: "abc", Platform: true, Socket: dead},
		{Host: "external.example.com", Kind: "instance", Socket: dead},
	}
	check := func(t *testing.T, got map[string]string, reasons map[string]string) {
		t.Helper()
		want := map[string]string{"ok.abc.example.com": "alias", "stale.abc.example.com": "alias", "external.example.com": "external"}
		for h, w := range want {
			if got[h] != w {
				t.Errorf("%s = %q, want %q", h, got[h], w)
			}
		}
		if reasons["ok.abc.example.com"] != "" {
			t.Errorf("a live alias has a reason: %q", reasons["ok.abc.example.com"])
		}
		if r := reasons["stale.abc.example.com"]; !strings.Contains(r, dead) || !strings.Contains(r, "does not exist") {
			t.Errorf("stale alias reason = %q", r)
		}
	}
	split := func(rep *status.LayoutReport) (map[string]string, map[string]string) {
		words, reasons := map[string]string{}, map[string]string{}
		for h, r := range rep.Rows {
			words[h], reasons[h] = r.Layout, r.Reason
		}
		return words, reasons
	}
	t.Run("unmanaged", func(t *testing.T) {
		resetLayoutGlobals(t)
		t.Setenv("CARLOS_DATA_DIR", t.TempDir())
		w, r := split(layoutStatusReport(routes))
		check(t, w, r)
	})
	t.Run("armed", func(t *testing.T) {
		resetLayoutGlobals(t)
		armedLayoutPass.Store(&layout.Pass{DataDir: t.TempDir(), SocketDir: t.TempDir()})
		w, r := split(layoutStatusReport(routes))
		check(t, w, r)
	})
}

// Astra r1 P2: the host "app", whose nested socket's base name is also
// its flat one, is repaired like any other.
func TestRepairPlatformAliasesHostNamedApp(t *testing.T) {
	dir, err := os.MkdirTemp("", "as")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	flat := filepath.Join(dir, "app.sock")
	nested := filepath.Join(dir, "instances", "app", "app.sock")
	reg, err := registry.Open(filepath.Join(t.TempDir(), "registry.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { reg.Close() })
	for _, rt := range []registry.Route{
		{Host: "app", Kind: "instance", App: "shop", Account: "abc", Hibernate: true, Socket: nested, Status: "ready"},
		{Host: "shop.abc.example.com", Kind: "instance", App: "shop", Account: "abc", Platform: true, Socket: flat, Status: "ready"},
	} {
		if err := reg.Upsert(rt); err != nil {
			t.Fatal(err)
		}
	}
	listenAt(t, nested)
	if n := repairPlatformAliases(reg, liveSocket); n != 1 {
		t.Fatalf("repaired %d, want 1", n)
	}
	if got := socketAt(t, reg, "shop.abc.example.com"); got != nested {
		t.Errorf("alias = %q, want %q", got, nested)
	}
}
