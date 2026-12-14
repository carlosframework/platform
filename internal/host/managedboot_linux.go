//go:build linux

package host

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/carlosframework/platform/internal/managedboot"
	"github.com/carlosframework/platform/internal/systemd"
	"golang.org/x/sys/unix"
)

// RunSystemManagedBoot is `carlos system managed-boot --input <path>`,
// carlos-managed-boot.service's second ExecStart, after the seed check.
// Root only; the input must be the root-owned 0600 boot input in BootDir.
// ctx is the oneshot process's own lifetime (the root dispatcher's);
// SIGTERM and SIGINT cancel it as well.
func RunSystemManagedBoot(ctx context.Context, args []string) {
	fs := flag.NewFlagSet("system managed-boot", flag.ExitOnError)
	input := fs.String("input", "", "the boot input ("+managedboot.BootInputPath+")")
	_ = fs.Parse(args)
	if fs.NArg() != 0 || filepath.Clean(*input) != managedboot.BootInputPath {
		log.Fatalf("system managed-boot: --input must be %s", managedboot.BootInputPath)
	}
	if os.Geteuid() != 0 {
		log.Fatal("system managed-boot: run as root")
	}
	g, err := user.LookupGroup(serviceUser)
	if err != nil {
		log.Fatalf("system managed-boot: group %s: %v", serviceUser, err)
	}
	serviceGID, err := strconv.Atoi(g.Gid)
	if err != nil {
		log.Fatalf("system managed-boot: group %s: %v", serviceUser, err)
	}
	m := newManagedBoot("/", 0, 0, serviceGID)
	in, err := m.readInput()
	if err != nil {
		m.breadcrumb(managedboot.StepInput)
		m.breadcrumb(managedboot.CodeBootstrapFailed)
		log.Fatalf("system managed-boot: %v", err)
	}
	ctx, stop := signal.NotifyContext(ctx, syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	if err = m.Run(ctx, in); err != nil {
		log.Fatalf("system managed-boot: %v", err)
	}
}

// newManagedBoot is the production wiring.
func newManagedBoot(root string, uid, gid, serviceGID int) *managedBoot {
	m := &managedBoot{
		root: root, uid: uid, gid: gid, serviceGID: serviceGID,
		http:       mbHTTPClient(),
		now:        time.Now,
		sleep:      mbSleep,
		jitter:     mbJitter,
		run:        mbRun,
		breadcrumb: mbBreadcrumb,
		dev:        mbDev,
		logf:       log.Printf,
		openStore:  mbDoorStore,
		fleetStore: mbFleetStore,
	}
	// managed-boot's verbs (daemon-reload, start --no-block) are mutations:
	// internal/systemd gives them no deadline of their own, only ctx, as
	// mbRun did. Same program, env, directory and output as mbRun.
	m.systemctl = func(ctx context.Context, args ...string) error {
		cmd := systemd.Command(systemd.SystemctlAbsolute, args...)
		cmd.Env, cmd.Dir = mbCleanEnv, "/"
		return cmd.Run(ctx, os.Stdout, os.Stderr)
	}
	return m
}

// readInput reads and decodes the boot input: a root-owned 0600 regular
// file in the root-owned 0700 BootDir, rendered or scrubbed.
func (m *managedBoot) readInput() (managedboot.LaunchInput, error) {
	st, err := os.Lstat(m.p(managedboot.BootDir))
	if err != nil {
		return managedboot.LaunchInput{}, err
	}
	if !st.IsDir() || st.Mode().Perm() != 0o700 {
		return managedboot.LaunchInput{}, errors.New("managed boot: the boot directory is not root's alone")
	}
	raw, err := mbReadRootFile(m.root, managedboot.BootInputPath, m.uid, mbFileLimit, 0o600)
	if err != nil {
		return managedboot.LaunchInput{}, err
	}
	in, _, err := managedboot.DecodeBootInput(raw)
	return in, err
}

// mbHTTPClient talks to the frozen console origin only: TLS 1.2 or later,
// no proxy from the environment, no redirects.
func mbHTTPClient() *http.Client {
	return &http.Client{
		Transport: &http.Transport{
			Proxy:                 nil,
			DialContext:           (&net.Dialer{Timeout: 30 * time.Second}).DialContext,
			TLSClientConfig:       &tls.Config{MinVersion: tls.VersionTLS12},
			TLSHandshakeTimeout:   30 * time.Second,
			ResponseHeaderTimeout: mbRequestTimeout,
		},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

func mbSleep(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// mbRun runs argv with exactly env, from /, output to the journal.
func mbRun(ctx context.Context, argv []string, env []string) error {
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Env = env
	cmd.Dir = "/"
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	return cmd.Run()
}

// mbBreadcrumb writes one value-free line to the serial console (what the
// provider's console output returns) and the journal.
func mbBreadcrumb(code string) {
	line := managedboot.Breadcrumb(code) + "\n"
	// Non-blocking: a wedged serial console must not hold the boot.
	if f, err := os.OpenFile("/dev/console", os.O_WRONLY|syscall.O_NOCTTY|syscall.O_NONBLOCK, 0); err == nil {
		_, _ = f.WriteString(line)
		_ = f.Close()
	}
	_, _ = os.Stderr.WriteString(line)
}

// mbWalk opens abs's directory components beneath root without following a
// symlink, each owned by uid and not writable by group or other; root
// itself is the trust anchor. With create, a missing component is made:
// mode for the last, 0755 before it. The last component, existing, may be
// no more permissive than mode.
func mbWalk(root, abs string, uid int, create bool, mode os.FileMode) (int, error) {
	if root == "" {
		root = "/"
	}
	fd, err := unix.Open(root, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return -1, err
	}
	parts := strings.Split(strings.Trim(filepath.Clean(abs), "/"), "/")
	for n, part := range parts {
		if part == "" {
			continue
		}
		last := n == len(parts)-1
		want := os.FileMode(0o755)
		if last {
			want = mode
		}
		made := false
		next, err := unix.Openat(fd, part, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0)
		if errors.Is(err, unix.ENOENT) && create {
			if err = unix.Mkdirat(fd, part, 0o700); err != nil && !errors.Is(err, unix.EEXIST) {
				unix.Close(fd)
				return -1, err
			}
			made = err == nil
			next, err = unix.Openat(fd, part, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0)
		}
		if err != nil {
			unix.Close(fd)
			return -1, fmt.Errorf("%s: %w", filepath.Join(parts[:n+1]...), err)
		}
		if made {
			if err = unix.Fchmod(next, uint32(want.Perm())); err == nil {
				err = unix.Fsync(fd)
			}
			if err != nil {
				unix.Close(next)
				unix.Close(fd)
				return -1, err
			}
		}
		unix.Close(fd)
		fd = next
		var st unix.Stat_t
		if err = unix.Fstat(fd, &st); err != nil {
			unix.Close(fd)
			return -1, err
		}
		perm := os.FileMode(st.Mode & 0o7777)
		if int(st.Uid) != uid || perm&0o022 != 0 || (last && create && perm&^want.Perm() != 0) {
			unix.Close(fd)
			return -1, fmt.Errorf("managed boot: /%s is not root's alone", filepath.Join(parts[:n+1]...))
		}
	}
	return fd, nil
}

// mbEnsureDir makes abs (and its missing parents) beneath root, root-owned.
func mbEnsureDir(root, abs string, mode os.FileMode, uid int) error {
	fd, err := mbWalk(root, abs, uid, true, mode)
	if err != nil {
		return err
	}
	return unix.Close(fd)
}

// mbReadRootFile reads a regular, singly linked file owned by uid, not
// writable by group or other (exactly mode when mode is nonzero), of at most
// limit bytes, from a root-owned directory chain.
func mbReadRootFile(root, abs string, uid int, limit int64, mode os.FileMode) ([]byte, error) {
	dir, err := mbWalk(root, filepath.Dir(abs), uid, false, 0o755)
	if err != nil {
		return nil, err
	}
	defer unix.Close(dir)
	fd, err := unix.Openat(dir, filepath.Base(abs), unix.O_RDONLY|unix.O_CLOEXEC|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", abs, err)
	}
	f := os.NewFile(uintptr(fd), abs)
	defer f.Close()
	var st unix.Stat_t
	if err = unix.Fstat(fd, &st); err != nil {
		return nil, err
	}
	perm := os.FileMode(st.Mode & 0o7777)
	if st.Mode&unix.S_IFMT != unix.S_IFREG || st.Nlink != 1 || int(st.Uid) != uid || perm&0o022 != 0 || (mode != 0 && perm != mode) || st.Size > limit {
		return nil, fmt.Errorf("managed boot: %s is not root's alone", abs)
	}
	body, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(body)) > limit {
		return nil, fmt.Errorf("managed boot: %s is too large", abs)
	}
	return body, nil
}

// mbWriteRootFile replaces abs with body: an exclusive temp file beside it
// (mode, group when group >= 0), fsync, rename, directory fsync.
func mbWriteRootFile(root, abs string, body []byte, mode os.FileMode, uid, group int) error {
	dir, err := mbWalk(root, filepath.Dir(abs), uid, false, 0o755)
	if err != nil {
		return err
	}
	defer unix.Close(dir)
	var suffix [8]byte
	if _, err = rand.Read(suffix[:]); err != nil {
		return err
	}
	tmp := "." + filepath.Base(abs) + "." + hex.EncodeToString(suffix[:])
	fd, err := unix.Openat(dir, tmp, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0o600)
	if err != nil {
		return err
	}
	f := os.NewFile(uintptr(fd), tmp)
	err = unix.Fchmod(fd, uint32(mode.Perm()))
	if err == nil && group >= 0 {
		err = unix.Fchown(fd, -1, group)
	}
	if err == nil {
		_, err = f.Write(body)
	}
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = unix.Renameat(dir, tmp, dir, filepath.Base(abs))
	}
	if err != nil {
		_ = unix.Unlinkat(dir, tmp, 0)
		return err
	}
	return unix.Fsync(dir)
}

// mbMove renames src to dst beneath root and syncs both directories. It is
// a rename and nothing else: a move across filesystems is refused (EXDEV),
// never copied, so a source is never half removed.
func mbMove(root, src, dst string) error {
	from, to := filepath.Join(root, src), filepath.Join(root, dst)
	if err := os.Rename(from, to); err != nil {
		return err
	}
	if err := mbSyncDir(filepath.Dir(to)); err != nil {
		return err
	}
	return mbSyncDir(filepath.Dir(from))
}

// mbDev is the st_dev of a directory, not following a symlink.
func mbDev(path string) (uint64, error) {
	var st unix.Stat_t
	if err := unix.Lstat(path, &st); err != nil {
		return 0, err
	}
	if st.Mode&unix.S_IFMT != unix.S_IFDIR {
		return 0, fmt.Errorf("managed boot: %s is not a directory", path)
	}
	return uint64(st.Dev), nil
}

// mbFsyncFile makes a file's data and metadata (its mode) durable. A
// variable so a witness can record the ordering.
var mbFsyncFile = func(path string) error {
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_CLOEXEC|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err != nil {
		return err
	}
	defer unix.Close(fd)
	return unix.Fsync(fd)
}

// mbOpenRegular opens a regular file for reading without following a
// symlink or blocking on a FIFO.
func mbOpenRegular(path string) (*os.File, error) {
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_CLOEXEC|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	f := os.NewFile(uintptr(fd), path)
	var st unix.Stat_t
	if err = unix.Fstat(fd, &st); err != nil || st.Mode&unix.S_IFMT != unix.S_IFREG {
		f.Close()
		return nil, errors.Join(fmt.Errorf("%s is not a regular file", path), err)
	}
	return f, nil
}

func mbSyncDir(path string) error {
	d, err := os.Open(path)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}

// mbShred overwrites a regular file with zeros, syncs it and unlinks it.
func mbShred(path string) error {
	fd, err := unix.Open(path, unix.O_WRONLY|unix.O_CLOEXEC|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err != nil {
		return err
	}
	f := os.NewFile(uintptr(fd), path)
	var st unix.Stat_t
	if err = unix.Fstat(fd, &st); err == nil && st.Mode&unix.S_IFMT != unix.S_IFREG {
		err = fmt.Errorf("%s is not a regular file", path)
	}
	zero := make([]byte, 64<<10)
	for left := st.Size; err == nil && left > 0; {
		n := min(left, int64(len(zero)))
		_, err = f.Write(zero[:n])
		left -= n
	}
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	if err = os.Remove(path); err != nil {
		return err
	}
	return mbSyncDir(filepath.Dir(path))
}

// mbRemoveTree shreds every file in a root-owned directory beneath root and
// removes it. It holds only regular files (a staging directory).
func mbRemoveTree(root, abs string, uid int) error {
	fd, err := mbWalk(root, abs, uid, false, 0o700)
	if err != nil {
		return err
	}
	unix.Close(fd)
	dir := filepath.Join(root, abs)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if !e.Type().IsRegular() {
			return fmt.Errorf("managed boot: %s holds something other than a file", abs)
		}
		if err = mbShred(filepath.Join(dir, e.Name())); err != nil {
			return err
		}
	}
	if err = os.Remove(dir); err != nil {
		return err
	}
	return mbSyncDir(filepath.Dir(dir))
}

// mbHashExec hashes the release about to run: a regular, singly linked
// uid:gid 0755 file, opened without following a symlink.
func mbHashExec(path string, uid, gid int) (string, error) {
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_CLOEXEC|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err != nil {
		return "", err
	}
	f := os.NewFile(uintptr(fd), path)
	defer f.Close()
	var st unix.Stat_t
	if err = unix.Fstat(fd, &st); err != nil {
		return "", err
	}
	if st.Mode&unix.S_IFMT != unix.S_IFREG || st.Nlink != 1 || int(st.Uid) != uid || int(st.Gid) != gid || st.Mode&0o7777 != 0o755 {
		return "", fmt.Errorf("managed boot: %s is not root's 0755 release", path)
	}
	h := sha256.New()
	n, err := io.Copy(h, io.LimitReader(f, mbArtifactLimit+1))
	if err != nil {
		return "", err
	}
	if n > mbArtifactLimit {
		return "", fmt.Errorf("managed boot: %s is too large", path)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
