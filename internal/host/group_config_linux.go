//go:build linux

package host

import (
	"encoding/json"
	"errors"
	"github.com/carlosframework/platform/internal/hostenv"
	"golang.org/x/sys/unix"
	"os"
	"path/filepath"
	"time"
)

// Root only creates the initial journal. It never opens or interprets an agent
// receipt, including during maintenance. Existing state requires the operator.
func initializeGroupLaunch(c hostenv.GroupConfig) error {
	if c.BootID != readBootID(bootIDPath) || !time.Now().Before(time.Unix(c.Deadline, 0)) {
		return errGroupLaunch
	}
	if c, err := groupHairpinSnapshot(); err != nil || c == nil {
		return errors.Join(err, errGroupLaunch)
	}
	uid, gid, err := bootstrapOwner(serviceUser, serviceUser)
	if err != nil {
		return err
	}
	parent := filepath.Dir(groupReceiptDir)
	if err = bootstrapMakeDir(parent, 0755); err != nil {
		return err
	}
	if err = ownDir(parent, uid, gid); err != nil {
		return err
	}
	fd, err := bootstrapOpenDir(parent)
	if err != nil {
		return err
	}
	defer unix.Close(fd)
	if err = unix.Mkdirat(fd, "group-admission", 0700); err != nil {
		return err
	}
	dir, err := unix.Openat(fd, "group-admission", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return err
	}
	defer unix.Close(dir)
	leaf, err := unix.Openat(dir, "attempt.json", unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0600)
	if err != nil {
		return err
	}
	f := os.NewFile(uintptr(leaf), "attempt.json")
	defer f.Close()
	j := groupLaunchJournal{V: 1, Binding: groupReceiptBinding{Account: c.Account, Region: c.AWSRegion, Instance: c.InstanceID, Group: c.Group, Hook: c.Hook, Digest: c.ConfigDigest}, BootID: c.BootID, Deadline: c.Deadline}
	b, err := json.Marshal(j)
	if err != nil {
		return err
	}
	if _, err = f.Write(b); err != nil {
		return err
	}
	if err = f.Chown(uid, gid); err != nil {
		return err
	}
	if err = f.Sync(); err != nil {
		return err
	}
	if err = unix.Fchown(dir, uid, gid); err != nil {
		return err
	}
	if err = unix.Fsync(dir); err != nil {
		return err
	}
	return unix.Fsync(fd)
}
