package main

import (
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
)

// H2 flat-tier review round 2 (Astra P1-2): `carlos add --hibernate` on a
// box with no layout intent recorded is on the nested default, so a fresh
// row gets the nested paths. Before, with no nested row already on the box
// to point at, it minted a ready flat row. The explicit opt-out still
// mints flat.
func TestAddHibernateMintsNestedOnANestedDefaultBox(t *testing.T) {
	bin := buildCarlos(t)
	for _, c := range []struct {
		def    string
		nested bool
	}{{"", true}, {"flta", true}, {"flat", false}} {
		t.Run("default="+c.def, func(t *testing.T) {
			regPath := filepath.Join(t.TempDir(), "registry.db")
			dd := t.TempDir()
			cmd := exec.Command(bin, "add", "-registry", regPath, "-app", "blog", "-hibernate", "blog.example.com")
			cmd.Env = carlosTestEnv(t, "CARLOS_DATA_DIR="+dd, "CARLOS_LAYOUT_DEFAULT="+c.def)
			cmd.Dir = t.TempDir()
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("add: %v\n%s", err, out)
			}
			reg, err := registry.Open(regPath)
			if err != nil {
				t.Fatal(err)
			}
			defer reg.Close()
			rt, err := reg.Get("blog.example.com")
			if err != nil || rt == nil {
				t.Fatalf("row = %+v, %v", rt, err)
			}
			if got := provision.NestedPaths(dd, *rt); got != c.nested {
				t.Fatalf("CARLOS_LAYOUT_DEFAULT=%q: row %+v nested = %v, want %v", c.def, *rt, got, c.nested)
			}
		})
	}
}
