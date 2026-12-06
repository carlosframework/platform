//go:build linux

package host

import (
	"os"
	"path/filepath"

	"github.com/carlosframework/platform/internal/managedboot"
)

// Every fake root a test lays out is owned by the test's own uid, which
// the real loader (expecting root) would read as an unsafe /etc: a managed
// box with an error, refused (ruling T3-Q2). For the package's tests a fake
// root is a root-owned tree: identity is loaded with the test's uid as the
// expected owner, from the fake root down, so a fake root without the
// identity file is BYO, as a real root-owned BYO box is.
//
// The host's own "/" is never a test's box. Production paths that publish
// under the real root (InstallNamedUnits via namedUnitRoot, the root pass
// gate) would otherwise read the machine running the tests, and on the CI
// runner, a bubblewrap sandbox with an unprivileged uid, "/etc" is owned by
// the overflow uid: the strict loader rightly calls that a managed box with
// an error and refuses to publish. Tests therefore see "/" as BYO; a test
// of a managed box stubs managedIdentityAt with its own fake root. The
// production loader and its strictness are unchanged (managedboot tests).
func init() {
	uid := os.Getuid()
	managedIdentityAt = func(root string) (managedboot.Identity, bool, error) {
		if root == "" || filepath.Clean(root) == "/" {
			return managedboot.Identity{}, false, nil
		}
		return managedboot.LoadIdentityAs(root, managedboot.RootOwner{UID: uid})
	}
	// Root's own read (rootManagedBox) sees "/" as BYO for the same reason;
	// a test of a managed box points it at a fake root.
	loadRootManagedIdentity = func() (managedboot.Identity, bool, error) { return managedboot.Identity{}, false, nil }
}
