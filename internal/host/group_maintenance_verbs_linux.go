//go:build linux

package host

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

// Open every ancestor by descriptor. Production starts at /; the test anchor
// avoids depending on permissions outside its own private fixture directory.
func openMaintenanceDirectory(root, path string, owner int, create bool) (*os.File, error) {
	rel, err := filepath.Rel(root, path)
	if err != nil || !filepath.IsLocal(rel) || rel == "." {
		return nil, errGroupMaintenance
	}
	fd, err := unix.Openat2(unix.AT_FDCWD, root, &unix.OpenHow{Flags: unix.O_RDONLY | unix.O_DIRECTORY | unix.O_CLOEXEC, Resolve: unix.RESOLVE_NO_SYMLINKS})
	if err != nil {
		return nil, err
	}
	defer func() {
		if fd >= 0 {
			unix.Close(fd)
		}
	}()
	parts := strings.Split(rel, string(filepath.Separator))
	for i, part := range parts {
		var st unix.Stat_t
		if unix.Fstat(fd, &st) != nil || (int(st.Uid) != owner && st.Uid != 0) || st.Mode&0022 != 0 {
			return nil, errGroupMaintenance
		}
		next, e := unix.Openat2(fd, part, &unix.OpenHow{Flags: unix.O_RDONLY | unix.O_DIRECTORY | unix.O_CLOEXEC, Resolve: unix.RESOLVE_NO_SYMLINKS | unix.RESOLVE_BENEATH})
		if errors.Is(e, unix.ENOENT) && create && i == len(parts)-1 {
			if e = unix.Mkdirat(fd, part, 0700); e != nil && !errors.Is(e, unix.EEXIST) {
				return nil, e
			}
			if e = unix.Fsync(fd); e != nil {
				return nil, e
			}
			next, e = unix.Openat2(fd, part, &unix.OpenHow{Flags: unix.O_RDONLY | unix.O_DIRECTORY | unix.O_CLOEXEC, Resolve: unix.RESOLVE_NO_SYMLINKS | unix.RESOLVE_BENEATH})
		}
		if e != nil {
			return nil, e
		}
		unix.Close(fd)
		fd = next
	}
	var st unix.Stat_t
	if unix.Fstat(fd, &st) != nil || int(st.Uid) != owner || (owner == 0 && st.Gid != 0) || st.Mode&07777 != 0700 {
		return nil, errGroupMaintenance
	}
	f := os.NewFile(uintptr(fd), path)
	fd = -1
	return f, nil
}
func openMaintenanceLock(path string, create bool) (*os.File, error) {
	how := &unix.OpenHow{Flags: unix.O_RDWR | unix.O_NONBLOCK | unix.O_CLOEXEC, Resolve: unix.RESOLVE_NO_SYMLINKS}
	if create {
		how.Flags |= unix.O_CREAT
		how.Mode = 0600
	}
	fd, err := unix.Openat2(unix.AT_FDCWD, path, how)
	if err != nil {
		return nil, err
	}
	f := os.NewFile(uintptr(fd), path)
	var st unix.Stat_t
	if unix.Fstat(fd, &st) != nil || st.Mode&unix.S_IFMT != unix.S_IFREG || st.Nlink != 1 || int(st.Uid) != os.Geteuid() || st.Mode&0022 != 0 {
		f.Close()
		return nil, errGroupMaintenance
	}
	return f, nil
}
func replaceMaintenancePermit(dir *os.File, b []byte, owner int, rename func(int, string, int, string) error) error {
	var nonce [16]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return err
	}
	name := ".permit-" + hex.EncodeToString(nonce[:])
	fd := int(dir.Fd())
	leaf, err := unix.Openat2(fd, name, &unix.OpenHow{Flags: unix.O_WRONLY | unix.O_CREAT | unix.O_EXCL | unix.O_CLOEXEC, Mode: 0600, Resolve: unix.RESOLVE_NO_SYMLINKS | unix.RESOLVE_BENEATH})
	if err != nil {
		return err
	}
	defer unix.Unlinkat(fd, name, 0)
	f := os.NewFile(uintptr(leaf), name)
	defer f.Close()
	if owner == 0 {
		if err = f.Chown(0, 0); err != nil {
			return err
		}
	}
	if err = f.Chmod(0600); err != nil {
		return err
	}
	if _, err = f.Write(b); err != nil {
		return err
	}
	if err = f.Sync(); err != nil {
		return err
	}
	if err = f.Close(); err != nil {
		return err
	}
	if rename == nil {
		rename = unix.Renameat
	}
	if err = rename(fd, name, fd, "permit.json"); err != nil {
		return err
	}
	return dir.Sync()
}
func revokeMaintenancePermit(dir *os.File) error {
	if err := unix.Unlinkat(int(dir.Fd()), "permit.json", 0); err != nil && !errors.Is(err, unix.ENOENT) {
		return err
	}
	return dir.Sync()
}
func maintenanceBinaryDigest(path string) (string, error) {
	fd, err := unix.Openat2(unix.AT_FDCWD, path, &unix.OpenHow{Flags: unix.O_RDONLY | unix.O_NONBLOCK | unix.O_CLOEXEC, Resolve: unix.RESOLVE_NO_SYMLINKS})
	if err != nil {
		return "", err
	}
	f := os.NewFile(uintptr(fd), path)
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return "", err
	}
	if !st.Mode().IsRegular() || st.Size() > systemArtifactLimit {
		return "", errGroupMaintenance
	}
	h := sha256.New()
	n, err := io.Copy(h, io.LimitReader(f, systemArtifactLimit+1))
	if err != nil {
		return "", err
	}
	if n > systemArtifactLimit {
		return "", errGroupMaintenance
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

type maintenanceBoundedOutput struct{ body []byte }

func (b *maintenanceBoundedOutput) Write(p []byte) (int, error) {
	if len(b.body)+len(p) > 4096 {
		return 0, errors.New("process output too large")
	}
	b.body = append(b.body, p...)
	return len(p), nil
}
func maintenanceEdgeProcess(ctx context.Context) (int, string, error) {
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "/usr/bin/systemctl", "show", "--property=MainPID", "--value", "carlos-edge.service")
	cmd.Env = []string{"PATH=/usr/sbin:/usr/bin:/sbin:/bin", "LANG=C"}
	cmd.Dir = "/"
	cmd.WaitDelay = time.Second
	var out maintenanceBoundedOutput
	cmd.Stdout = &out
	if err := cmd.Run(); err != nil {
		return 0, "", err
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(out.body)))
	if err != nil || pid <= 0 {
		return 0, "", errors.New("edge MainPID unavailable")
	}
	f, err := os.Open("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return 0, "", err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, 4097))
	if err != nil {
		return 0, "", err
	}
	start, err := maintenanceProcStart(b, pid)
	if err != nil {
		return 0, "", err
	}
	return pid, start, nil
}
func maintenanceProcStart(b []byte, pid int) (string, error) {
	// comm may itself contain spaces and parentheses. Fields after its final
	// close parenthesis start at field 3; starttime is field 22.
	s := string(b)
	end := strings.LastIndex(s, ") ")
	if len(b) > 4096 || !strings.HasPrefix(s, strconv.Itoa(pid)+" (") || end < 0 {
		return "", errors.New("edge stat invalid")
	}
	fields := strings.Fields(s[end+2:])
	if len(fields) < 20 || fields[0] == "Z" || fields[0] == "X" {
		return "", errors.New("edge stat unavailable")
	}
	ticks, err := strconv.ParseUint(fields[19], 10, 64)
	if err != nil || ticks == 0 {
		return "", errors.New("edge start time unavailable")
	}
	return strconv.FormatUint(ticks, 10), nil
}
