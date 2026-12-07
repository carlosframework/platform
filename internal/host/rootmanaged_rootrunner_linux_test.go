//go:build linux && rootrunner

package host

import (
	"os"
	"testing"

	"github.com/carlosframework/platform/internal/managedboot"
	"github.com/carlosframework/platform/internal/managedboot/roottest"
)

// TestRootManagedBoxOwnershipRootRunner (Task 9): under real uid 0, root's
// managed decision uses production's LoadIdentity (expected owner uid 0)
// on a root-owned fake root. Valid says managed; a component owned by
// another uid, or an identity file with a second hard link, says not
// managed, so the stray group marker keeps requiring a permit. Root runner
// only: it fails, never skips, without uid 0.
func TestRootManagedBoxOwnershipRootRunner(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Fatal("this witness must run as uid 0")
	}
	decide := func(t *testing.T, m *roottest.ManagedRoot) bool {
		t.Helper()
		prev := loadRootManagedIdentity
		loadRootManagedIdentity = func() (managedboot.Identity, bool, error) { return managedboot.LoadIdentity(m.Root) }
		resetRootManagedBoxForTest()
		t.Cleanup(func() {
			loadRootManagedIdentity = prev
			resetRootManagedBoxForTest()
		})
		return rootManagedBox()
	}
	t.Run("root-owned identity", func(t *testing.T) {
		if !decide(t, roottest.NewManagedRoot(t)) {
			t.Fatal("a root-owned valid identity read as not managed")
		}
	})
	for _, rel := range []string{"etc", "etc/carlos", managedboot.IdentityPath} {
		t.Run("chowned "+rel, func(t *testing.T) {
			m := roottest.NewManagedRoot(t)
			if err := os.Lchown(m.Path(rel), managedServiceUID, managedServiceUID); err != nil {
				t.Fatal(err)
			}
			if decide(t, m) {
				t.Fatalf("%s owned by uid %d read as managed", rel, managedServiceUID)
			}
		})
	}
	t.Run("hard-linked identity", func(t *testing.T) {
		m := roottest.NewManagedRoot(t)
		if err := os.Link(m.Path(managedboot.IdentityPath), m.Path("var/lib/managed-box.json")); err != nil {
			t.Fatal(err)
		}
		if decide(t, m) {
			t.Fatal("a hard-linked identity read as managed")
		}
	})
}
