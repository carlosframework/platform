//go:build linux && rootrunner

package host

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/carlosframework/platform/internal/hostbox"
	"github.com/carlosframework/platform/internal/hostclaim"
)

func TestPlan14FirstInstallWithVendorUnitsRootRunner(t *testing.T) {
	servingRootRunner(t)
	uid, _ := generationRunnerRegistryUser(t)
	units, err := os.MkdirTemp("/var/lib", "plan14-vendor-census-")
	lifecycleCheck(t, "units", err)
	defer os.RemoveAll(units)
	lifecycleCheck(t, "public units ancestry", os.Chmod(units, 0755))
	f, root, q := plan14InstallRegistration(t, hostclaim.KindServing, "")
	root.Roots["units"] = units
	selected := hostbox.RecordSelection{Host: q.Target.Host, Key: q.RecordKey, ETag: q.RecordETag, Incarnation: q.Target.Incarnation, Family: "instance"}
	check := func() error { return root.Reconcile.Census.CheckLocal(t.Context(), f.read(), selected) }
	lifecycleCheck(t, "empty census", check())
	target := "/lib/systemd/system/systemd-journald.service"
	_, err = os.Stat(target)
	lifecycleCheck(t, "vendor unit", err)
	wants := filepath.Join(units, "multi-user.target.wants")
	lifecycleCheck(t, "wants", os.Mkdir(wants, 0755))
	link := filepath.Join(wants, "systemd-journald.service")
	lifecycleCheck(t, "vendor link", os.Symlink(target, link))
	lifecycleCheck(t, "template wants", os.Mkdir(filepath.Join(units, "sshd@.service.wants"), 0755))
	lifecycleCheck(t, "template wants link", os.Symlink(target, filepath.Join(units, "sshd@.service.wants", "sshd-keygen.service")))
	lifecycleCheck(t, "template link", os.Symlink("/lib/systemd/system/getty@.service", filepath.Join(wants, "getty@tty1.service")))
	lifecycleCheck(t, "first installation with OS unit", check())
	lifecycleCheck(t, "migration with OS unit", hostbox.CheckMigrationRoots(t.Context(), root.Roots, root.Reconcile.Census.SharedPaths, nil))
	for _, attack := range []string{"service owner", "foreign target", "host alias", "carlos alias", "regular file", "writable ancestor"} {
		t.Run(attack, func(t *testing.T) {
			bad := filepath.Join(wants, "unexpected.service")
			switch attack {
			case "service owner":
				lifecycleCheck(t, "owner", os.Lchown(link, uid, -1))
				defer os.Lchown(link, 0, 0)
			case "writable ancestor":
				lifecycleCheck(t, "mode", os.Chmod(wants, 0777))
				defer os.Chmod(wants, 0755)
			case "foreign target":
				lifecycleCheck(t, "link", os.Symlink("/etc/passwd", bad))
				defer os.Remove(bad)
			case "host alias":
				bad = filepath.Join(wants, q.Target.Host+".service")
				lifecycleCheck(t, "link", os.Symlink(target, bad))
				defer os.Remove(bad)
			case "carlos alias":
				bad = filepath.Join(wants, "carlos-instance@other.service")
				lifecycleCheck(t, "link", os.Symlink(target, bad))
				defer os.Remove(bad)
			case "regular file":
				lifecycleCheck(t, "file", os.WriteFile(bad, []byte("[Service]\nExecStart=/bin/true\n"), 0644))
				defer os.Remove(bad)
			}
			if err := check(); err == nil {
				t.Fatal("unsafe unit inventory accepted")
			}
		})
	}
	_, err = root.commitRootInventory(t.Context(), q)
	lifecycleCheck(t, "first production registration", err)
}
