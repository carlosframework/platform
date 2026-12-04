//go:build linux && rootrunner

package host

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"os/user"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/execsandbox"
	"github.com/carlosframework/platform/internal/instancectl"
	"github.com/carlosframework/platform/internal/instanceexec"
	"github.com/carlosframework/platform/internal/instancefs"
	"github.com/klauspost/compress/zstd"
	"golang.org/x/sys/unix"
)

const gvisorFixtureHost = "bright-otter-42.example.com"
const gvisorFixtureRootfs = "/var/lib/carlos/oci-rootfs"

// This test binary is the transferred platform trampoline AND fixture app.
// No local carlos executable or production bundle constructor is required.
func init() {
	if len(os.Args) < 2 {
		return
	}
	switch os.Args[1] {
	case "gvisor-test-exit-env":
		if len(os.Args) != 3 {
			os.Exit(75)
		}
		rec := instancectl.ExitRecord{Invocation: os.Getenv("INVOCATION_ID"), Result: os.Getenv("SERVICE_RESULT"), Code: os.Getenv("EXIT_CODE"), Status: os.Getenv("EXIT_STATUS")}
		file, err := os.OpenFile("/run/carlos-runsc/"+os.Args[2]+".exit-env.json", os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(75)
		}
		err = json.NewEncoder(file).Encode(rec)
		closeErr := file.Close()
		if err != nil || closeErr != nil {
			fmt.Fprintln(os.Stderr, err, closeErr)
			os.Exit(75)
		}
		os.Exit(0)
	case "instance-exec":
		instanceexec.RunExec(os.Args[2:])
		os.Exit(0)
	case "instance-exit":
		instanceexec.RunExit(os.Args[2:])
		os.Exit(0)
	case "instance-probe":
		instanceexec.RunProbe(os.Args[2:])
		os.Exit(0)
	case "gvisor-test-app":
		if err := gvisorGuestApp(); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(72)
		}
		os.Exit(0)
	case "gvisor-test-child":
		os.Exit(0)
	case "gvisor-test-compiler":
		if err := gvisorCompilerApp(); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(73)
		}
		os.Exit(0)
	}
}

type gvisorGuestEvidence struct {
	UID, GID, PID, PPID                                  int
	Status                                               string
	MemoryLimit                                          string
	Limits                                               unix.Rlimit
	FileSizeLimit                                        unix.Rlimit
	FileSizeError                                        string
	Permitted, LeafRefused, ParentRefused, EscapeRefused bool
}

func gvisorGuestEvidenceNow(dir string) (gvisorGuestEvidence, error) {
	e := gvisorGuestEvidence{UID: os.Getuid(), GID: os.Getgid(), PID: os.Getpid(), PPID: os.Getppid(), MemoryLimit: os.Getenv("GOMEMLIMIT")}
	status, err := os.ReadFile("/proc/self/status")
	if err != nil {
		return e, err
	}
	e.Status = string(status)
	if err := unix.Getrlimit(unix.RLIMIT_NOFILE, &e.Limits); err != nil {
		return e, err
	}
	f, err := instancefs.OpenBeneath(dir, "allowed", os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
	if err != nil {
		return e, fmt.Errorf("permitted openat2: %w", err)
	}
	_, err = f.Write([]byte("own bytes"))
	f.Close()
	if err != nil {
		return e, err
	}
	b, err := instancefs.ReadBeneath(dir, "allowed")
	e.Permitted = err == nil && string(b) == "own bytes"
	if err := os.Symlink("allowed", filepath.Join(dir, "leaf")); err != nil {
		return e, err
	}
	_, err = instancefs.ReadBeneath(dir, "leaf")
	e.LeafRefused = errors.Is(err, instancefs.ErrSymlink)
	if err := os.Symlink(dir, filepath.Join(dir, "parent")); err != nil {
		return e, err
	}
	_, err = instancefs.ReadBeneath(filepath.Join(dir, "parent"), "allowed")
	e.ParentRefused = errors.Is(err, instancefs.ErrSymlink)
	_, err = instancefs.ReadBeneath(dir, "../allowed")
	e.EscapeRefused = errors.Is(err, instancefs.ErrEscapes)
	return e, nil
}

func gvisorGuestApp() error {
	// Every guest wait has its own deadline, including a lost host connection.
	timer := time.AfterFunc(25*time.Second, func() { os.Exit(74) })
	defer timer.Stop()
	e, err := gvisorGuestEvidenceNow("/data/instances/" + gvisorFixtureHost)
	if err != nil {
		return err
	}
	sigs := make(chan os.Signal, 1)
	signal.Notify(sigs, syscall.SIGTERM)
	defer signal.Stop(sigs)
	l, err := net.ListenUnix("unix", &net.UnixAddr{Name: "/run/carlos/instances/" + gvisorFixtureHost + "/app.sock", Net: "unix"})
	if err != nil {
		return err
	}
	defer l.Close()
	l.SetDeadline(time.Now().Add(15 * time.Second))
	conn, err := l.AcceptUnix()
	if err != nil {
		return err
	}
	conn.SetDeadline(time.Now().Add(3 * time.Second))
	err = json.NewEncoder(conn).Encode(e)
	conn.Close()
	if err != nil {
		return err
	}
	select {
	case <-sigs:
		return os.WriteFile("/data/instances/"+gvisorFixtureHost+"/graceful", []byte("SIGTERM"), 0600)
	case <-time.After(15 * time.Second):
		return errors.New("guest stop timeout")
	}
}

func gvisorCompilerApp() error {
	// A compiler-shaped witness: read source, fork/exec a child, map executable
	// memory, and write an output. Task 9 supplies the real offline Go toolchain.
	b, err := os.ReadFile("/work/src/input")
	if err != nil {
		return err
	}
	if string(b) != "fixture source" {
		return errors.New("unexpected source")
	}
	if err := os.WriteFile("/work/src/write-canary", []byte("changed"), 0666); !errors.Is(err, syscall.EROFS) {
		return fmt.Errorf("source write: %v", err)
	}
	if b, err := os.ReadFile("/work/src/write-canary"); err != nil || string(b) != "unchanged source canary" {
		return fmt.Errorf("source canary changed: %q %v", b, err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := exec.CommandContext(ctx, "/opt/carlos/app", "gvisor-test-child").Run(); err != nil {
		return err
	}
	mem, err := unix.Mmap(-1, 0, 4096, unix.PROT_READ|unix.PROT_WRITE|unix.PROT_EXEC, unix.MAP_PRIVATE|unix.MAP_ANON)
	if err != nil {
		return err
	}
	if err := unix.Munmap(mem); err != nil {
		return err
	}
	e, err := gvisorGuestEvidenceNow("/work/out")
	if err != nil {
		return err
	}
	if err := unix.Getrlimit(unix.RLIMIT_FSIZE, &e.FileSizeLimit); err != nil {
		return err
	}
	if e.FileSizeLimit.Cur != 33554432 || e.FileSizeLimit.Max != 33554432 {
		return fmt.Errorf("guest file-size limit: %+v", e.FileSizeLimit)
	}
	// Ignore only the accompanying signal so the witness can record EFBIG.
	signal.Ignore(syscall.SIGXFSZ)
	defer signal.Reset(syscall.SIGXFSZ)
	boundary, err := os.OpenFile("/work/out/file-size-boundary", os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	defer boundary.Close()
	defer os.Remove("/work/out/file-size-boundary")
	if n, err := boundary.WriteAt([]byte{1}, 33554431); n != 1 || err != nil {
		return fmt.Errorf("write at file-size limit: n=%d err=%v", n, err)
	}
	if n, err := boundary.WriteAt([]byte{1}, 33554432); n != 0 || !errors.Is(err, syscall.EFBIG) {
		return fmt.Errorf("write beyond file-size limit: n=%d err=%v", n, err)
	}
	e.FileSizeError = "EFBIG"
	fmt.Fprintln(os.Stderr, "guest file-size boundary: 33554432 bytes allowed; extension refused with EFBIG")
	raw, err := json.Marshal(e)
	if err != nil {
		return err
	}
	fmt.Fprintln(os.Stderr, "compiler-shaped diagnostics")
	return os.WriteFile("/work/out/evidence.json", raw, 0600)
}

type gvisorFixture struct {
	t          *testing.T
	uid, gid   int
	runtime    string
	skeletons  map[string]string
	nofile     unix.Rlimit
	serial     int
	probeNonce string
}

func gvisorCommand(timeout time.Duration, name string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.WaitDelay = 2 * time.Second
	b, err := cmd.CombinedOutput()
	return string(b), err
}

func newGVisorFixture(t *testing.T) *gvisorFixture {
	t.Helper()
	checkGVisorMeasuredTemplates(t)
	if os.Geteuid() != 0 {
		t.Fatal("root is required")
	}
	if b, err := os.ReadFile("/proc/1/comm"); err != nil || strings.TrimSpace(string(b)) != "systemd" {
		t.Fatalf("systemd PID 1 required: %q %v", b, err)
	}
	if _, err := os.Stat("/sys/fs/cgroup/cgroup.controllers"); err != nil {
		t.Fatalf("cgroup v2 required: %v", err)
	}
	f := &gvisorFixture{t: t, skeletons: map[string]string{}}
	slice, err := gvisorCommand(5*time.Second, "systemctl", "show", "carlos-gvisor-fixture.slice", "--property=ActiveState", "--property=ControlGroup", "--property=FragmentPath")
	sliceProperties := gvisorProperties(slice)
	if err != nil || sliceProperties["ActiveState"] != "inactive" || sliceProperties["ControlGroup"] != "" || sliceProperties["FragmentPath"] != "" {
		t.Fatalf("fixture slice already exists: %s %v", slice, err)
	}
	t.Cleanup(func() {
		if out, err := gvisorCommand(10*time.Second, "systemctl", "stop", "carlos-gvisor-fixture.slice"); err != nil {
			t.Errorf("slice cleanup: %s %v", out, err)
		}
	})
	// Refuse production paths before creating anything. Cleanup owns only roots
	// successfully created here, and never removes a pre-existing path.
	// /etc/carlos exists on every box; the units name it in InaccessiblePaths=.
	roots := []string{"/opt/carlos", "/var/lib/carlos", "/run/carlos-control", "/run/carlos-runsc", "/run/carlos", "/data", "/etc/carlos"}
	for _, p := range roots {
		if _, err := os.Lstat(p); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("fixture refuses existing path %s: %v", p, err)
		}
	}
	if _, err := user.Lookup("carlos"); err == nil {
		t.Fatal("fixture refuses existing carlos user")
	} else {
		var missing user.UnknownUserError
		if !errors.As(err, &missing) {
			t.Fatal(err)
		}
	}
	if _, err := user.LookupGroup("carlos"); err == nil {
		t.Fatal("fixture refuses existing carlos group")
	} else {
		var missing user.UnknownGroupError
		if !errors.As(err, &missing) {
			t.Fatal(err)
		}
	}
	for _, p := range roots {
		if err := os.Mkdir(p, 0755); err != nil {
			t.Fatal(err)
		}
		p := p
		t.Cleanup(func() {
			if err := os.RemoveAll(p); err != nil {
				t.Errorf("remove owned %s: %v", p, err)
			}
		})
	}
	if out, err := gvisorCommand(10*time.Second, "groupadd", "--system", "carlos"); err != nil {
		t.Fatalf("groupadd: %s %v", out, err)
	}
	t.Cleanup(func() {
		if _, err := user.LookupGroup("carlos"); err != nil {
			var missing user.UnknownGroupError
			if errors.As(err, &missing) {
				return // userdel may remove the private group itself.
			}
			t.Errorf("group cleanup lookup: %v", err)
			return
		}
		if out, err := gvisorCommand(10*time.Second, "groupdel", "carlos"); err != nil {
			t.Errorf("group cleanup: %s %v", out, err)
		}
	})
	if out, err := gvisorCommand(10*time.Second, "useradd", "--system", "--gid", "carlos", "--no-create-home", "--home-dir", "/nonexistent", "--shell", "/usr/sbin/nologin", "carlos"); err != nil {
		t.Fatalf("useradd: %s %v", out, err)
	}
	t.Cleanup(func() {
		if out, err := gvisorCommand(10*time.Second, "userdel", "carlos"); err != nil {
			t.Errorf("user cleanup: %s %v", out, err)
		}
	})
	u, err := user.Lookup("carlos")
	if err != nil {
		t.Fatal(err)
	}
	f.uid, err = strconv.Atoi(u.Uid)
	if err != nil || f.uid == 0 {
		t.Fatal("invalid uid", u)
	}
	f.gid, err = strconv.Atoi(u.Gid)
	if err != nil || f.gid == 0 {
		t.Fatal("invalid gid", u)
	}
	for _, p := range []string{gvisorFixtureRootfs, "/run/carlos-control/oci", "/opt/carlos/live", "/data/instances/" + gvisorFixtureHost, "/run/carlos/instances/" + gvisorFixtureHost, "/data/instances/_probe", "/run/carlos/instances/_probe", "/var/lib/carlos/work/src", "/var/lib/carlos/work/out", "/var/lib/carlos/work/tmp", "/var/lib/carlos/work/home", "/var/lib/carlos/work/cache"} {
		if err := os.MkdirAll(p, 0755); err != nil {
			t.Fatal(err)
		}
	}
	for _, p := range []string{"/data/instances/" + gvisorFixtureHost, "/run/carlos/instances/" + gvisorFixtureHost, "/data/instances/_probe", "/run/carlos/instances/_probe", "/var/lib/carlos/work/out", "/var/lib/carlos/work/tmp", "/var/lib/carlos/work/home", "/var/lib/carlos/work/cache"} {
		if err := os.Chown(p, f.uid, f.gid); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(p, 0700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Chmod("/run/carlos-control", 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod("/run/carlos-runsc", 0700); err != nil {
		t.Fatal(err)
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	in, err := os.Open(self)
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close()
	out, err := os.OpenFile("/opt/carlos/carlos", os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0755)
	if err != nil {
		t.Fatal(err)
	}
	_, err = io.Copy(out, in)
	cerr := out.Close()
	if err != nil || cerr != nil {
		t.Fatal(err, cerr)
	}
	if err := os.Link("/opt/carlos/carlos", "/opt/carlos/app"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../app", "/opt/carlos/live/"+gvisorFixtureHost); err != nil {
		t.Fatal(err)
	}
	f.writeJSON("/data/instances/"+gvisorFixtureHost+"/launch.run.json", instancectl.Launch{Schema: instancectl.LaunchSchema, Host: gvisorFixtureHost, Argv: []string{instanceexec.LiveDir + "/" + gvisorFixtureHost, "gvisor-test-app"}, Env: []string{"GOMEMLIMIT=1", "GOMEMLIMIT=off"}}, 0600)
	if err := os.Chown("/data/instances/"+gvisorFixtureHost+"/launch.run.json", f.uid, f.gid); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile("/var/lib/carlos/work/src/input", []byte("fixture source"), 0444); err != nil {
		t.Fatal(err)
	}
	// DAC permits this fixture-only write; only the read-only source mount
	// should refuse it. The production source permissions are not changed.
	canary := "/var/lib/carlos/work/src/write-canary"
	if err := os.WriteFile(canary, []byte("unchanged source canary"), 0666); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(canary, 0666); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		b, err := os.ReadFile(canary)
		var st unix.Stat_t
		if err != nil || string(b) != "unchanged source canary" || unix.Lstat(canary, &st) != nil || st.Uid != 0 || st.Gid != 0 || st.Mode != unix.S_IFREG|0666 || st.Nlink != 1 {
			t.Errorf("source canary contents/metadata changed: %q %+v %v", b, st, err)
		}
	})
	if err := os.Chmod(gvisorFixtureRootfs, 0700); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(f.assertRootfs)
	f.runtime = f.fetchRunsc()
	help, err := gvisorCommand(10*time.Second, f.runtime, "flags")
	if err != nil {
		t.Fatalf("runsc flags: %s %v", help, err)
	}
	if !strings.Contains(help, `(default "systrap")`) {
		t.Fatalf("locked runsc does not default to systrap: %s", help)
	}
	t.Log("locked runsc default platform: systrap")
	// Native templates omit LimitNOFILE: these are systemd's inherited defaults.
	defaults, err := gvisorCommand(10*time.Second, "systemctl", "show", "--property=DefaultLimitNOFILE", "--property=DefaultLimitNOFILESoft")
	if err != nil {
		t.Fatal(defaults, err)
	}
	vals := gvisorProperties(defaults)
	f.nofile.Cur, err = strconv.ParseUint(vals["DefaultLimitNOFILESoft"], 10, 64)
	if err != nil {
		t.Fatal(defaults, err)
	}
	f.nofile.Max, err = strconv.ParseUint(vals["DefaultLimitNOFILE"], 10, 64)
	if err != nil {
		t.Fatal(defaults, err)
	}
	t.Logf("native inherited RLIMIT_NOFILE soft=%d hard=%d", f.nofile.Cur, f.nofile.Max)
	return f
}

func (f *gvisorFixture) writeJSON(path string, v any, mode os.FileMode) {
	f.t.Helper()
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		f.t.Fatal(err)
	}
	h, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode)
	if err != nil {
		f.t.Fatal(err)
	}
	_, err = h.Write(b)
	cerr := h.Close()
	if err != nil || cerr != nil {
		f.t.Fatal(err, cerr)
	}
}

func (f *gvisorFixture) assertRootfs() {
	f.t.Helper()
	for path, before := range f.skeletons {
		after, err := gvisorSkeletonDigest(path)
		f.t.Logf("skeleton %s before=%s after=%s", filepath.Base(path), before, after)
		if err != nil || before != after {
			f.t.Errorf("rootfs skeleton changed: %s: %v", path, err)
		}
	}
}

func gvisorSkeletonDigest(root string) (string, error) {
	hash := sha256.New()
	err := filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		var st unix.Stat_t
		if err := unix.Lstat(path, &st); err != nil {
			return err
		}
		if st.Uid != 0 || st.Gid != 0 {
			return fmt.Errorf("skeleton owner: %s", path)
		}
		if entry.IsDir() {
			if st.Mode != unix.S_IFDIR|0755 {
				return fmt.Errorf("skeleton directory mode: %s", path)
			}
		} else if st.Mode != unix.S_IFREG|0444 || st.Size != 0 || st.Nlink != 1 {
			return fmt.Errorf("skeleton file metadata: %s", path)
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		fmt.Fprintf(hash, "%s\t%o\t%d:%d\t%d\n", rel, st.Mode, st.Uid, st.Gid, st.Size)
		return nil
	})
	if err != nil {
		return "", err
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}

func (f *gvisorFixture) fetchRunsc() string {
	t := f.t
	t.Helper()
	pin, err := execsandbox.RunscFor("linux-" + runtime.GOARCH)
	if err != nil {
		t.Fatal(err)
	}
	// The sole external test network exception is this pinned HTTPS archive.
	// Disable redirects and hash the compressed archive before decoding it.
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "GET", pin.TarballURL, nil)
	if err != nil {
		t.Fatal(err)
	}
	client := &http.Client{Timeout: 60 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return errors.New("redirect refused") }}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatal(resp.Status)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, (128<<20)+1))
	if err != nil || len(raw) > 128<<20 {
		t.Fatal("archive bounds", err)
	}
	sum := sha512.Sum512(raw)
	if hex.EncodeToString(sum[:]) != pin.TarballSHA512 {
		t.Fatal("archive SHA512 mismatch")
	}
	z, err := zstd.NewReader(bytes.NewReader(raw), zstd.WithDecoderMaxMemory(256<<20))
	if err != nil {
		t.Fatal(err)
	}
	defer z.Close()
	tr := tar.NewReader(io.LimitReader(z, 512<<20))
	wanted := map[string]string{}
	for _, member := range pin.Files {
		wanted[member.Path] = member.SHA256
	}
	binaries := map[string][]byte{}
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		want, ok := wanted[h.Name]
		if !ok {
			continue
		}
		if _, duplicate := binaries[h.Name]; duplicate || h.Typeflag != tar.TypeReg || h.Size <= 0 || h.Size > 96<<20 {
			t.Fatalf("invalid runtime member %s", h.Name)
		}
		binary, err := io.ReadAll(io.LimitReader(tr, (96<<20)+1))
		if err != nil || int64(len(binary)) != h.Size {
			t.Fatal("runtime member length", err)
		}
		sha := sha256.Sum256(binary)
		if hex.EncodeToString(sha[:]) != want {
			t.Fatalf("runtime member SHA256 mismatch: %s", h.Name)
		}
		binaries[h.Name] = binary
	}
	if len(binaries) != len(pin.Files) {
		t.Fatal("runtime member missing")
	}
	setDir := execsandbox.RunscDir(pin)
	if err := os.Mkdir("/opt/carlos/runsc", 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(setDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(setDir, "gvisor-bin"), 0755); err != nil {
		t.Fatal(err)
	}
	for _, member := range pin.Files {
		path := filepath.Join(setDir, member.Path)
		h, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0755)
		if err != nil {
			t.Fatal(err)
		}
		_, err = h.Write(binaries[member.Path])
		cerr := h.Close()
		if err != nil || cerr != nil {
			t.Fatal(err, cerr)
		}
		var st unix.Stat_t
		if err := unix.Lstat(path, &st); err != nil {
			t.Fatal(err)
		}
		if st.Uid != 0 || st.Gid != 0 || st.Mode != unix.S_IFREG|0755 || st.Nlink != 1 {
			t.Fatalf("invalid installed member metadata: %s %+v", member.Path, st)
		}
		t.Logf("verified runtime member %s SHA256=%s", member.Path, member.SHA256)
	}
	for _, path := range []string{"/opt", "/opt/carlos", "/opt/carlos/runsc", setDir, filepath.Join(setDir, "gvisor-bin")} {
		var st unix.Stat_t
		if err := unix.Lstat(path, &st); err != nil {
			t.Fatal(err)
		}
		if st.Uid != 0 || st.Gid != 0 || st.Mode != unix.S_IFDIR|0755 {
			t.Fatalf("invalid runtime directory metadata: %s %+v", path, st)
		}
	}
	t.Logf("verified pinned runtime linux-%s SetID=%s", runtime.GOARCH, pin.SetID())
	return execsandbox.RunscPath(pin)
}

func gvisorProperties(raw string) map[string]string {
	out := map[string]string{}
	for _, line := range strings.Split(raw, "\n") {
		k, v, ok := strings.Cut(line, "=")
		if ok {
			out[k] = v
		}
	}
	return out
}

func (f *gvisorFixture) bundle(kind, id string) string {
	t := f.t
	t.Helper()
	iid := gvisorFixtureHost
	args := []string{"/opt/carlos/carlos", "instance-exec", "--sandbox=gvisor", "run", iid}
	env := []string{"GOMEMLIMIT=241591905"}
	cwd := "/data/instances/" + iid
	if kind == "probe" {
		iid = "_probe"
		cwd = "/data/instances/_probe"
		args = []string{"/opt/carlos/carlos", "instance-probe", "--sandbox=gvisor"}
		var nonce [32]byte
		if _, err := rand.Read(nonce[:]); err != nil {
			t.Fatal(err)
		}
		f.probeNonce = hex.EncodeToString(nonce[:])
		env = append(env, "CARLOS_GVISOR_PROBE_NONCE="+f.probeNonce)
	}
	if kind == "build" {
		args = []string{"/opt/carlos/app", "gvisor-test-compiler"}
		cwd = "/work/src"
		env = []string{"GOMEMLIMIT=966367638"}
	}
	mounts, rootfs := f.mountsAndSkeleton(kind, iid, id)
	caps := map[string]any{}
	for _, k := range []string{"bounding", "effective", "inheritable", "permitted", "ambient"} {
		caps[k] = []string{}
	}
	ns := []map[string]string{}
	for _, typ := range []string{"pid", "ipc", "uts", "mount", "network"} {
		ns = append(ns, map[string]string{"type": typ})
	}
	rlimits := []map[string]any{{"type": "RLIMIT_NOFILE", "soft": f.nofile.Cur, "hard": f.nofile.Max}}
	user := map[string]any{"uid": f.uid, "gid": f.gid, "additionalGids": []int{}}
	if kind == "build" {
		user["umask"] = 63
		rlimits = append(rlimits, map[string]any{"type": "RLIMIT_FSIZE", "soft": 33554432, "hard": 33554432})
	}
	config := map[string]any{"ociVersion": "1.0.2", "root": map[string]any{"path": rootfs, "readonly": true}, "process": map[string]any{"terminal": false, "user": user, "args": args, "env": env, "cwd": cwd, "capabilities": caps, "noNewPrivileges": true, "rlimits": rlimits}, "mounts": mounts, "linux": map[string]any{"namespaces": ns}}
	path := execsandbox.BundleDir(id)
	if err := os.Mkdir(path, 0700); err != nil {
		t.Fatal(err)
	}
	f.writeJSON(filepath.Join(path, "config.json"), config, 0600)
	return path
}

func (f *gvisorFixture) mountsAndSkeleton(kind, iid, id string) ([]map[string]any, string) {
	f.t.Helper()
	mount := func(dst, typ, src string, opts ...string) map[string]any {
		return map[string]any{"destination": dst, "type": typ, "source": src, "options": opts}
	}
	mounts := []map[string]any{
		mount("/proc", "proc", "proc", "nosuid", "noexec", "nodev"),
		mount("/dev", "tmpfs", "tmpfs", "nosuid", "strictatime", "mode=755", "size=65536k"),
		mount("/dev/pts", "devpts", "devpts", "nosuid", "noexec", "newinstance", "ptmxmode=0666", "mode=0620"),
		mount("/dev/shm", "tmpfs", "shm", "nosuid", "noexec", "nodev", "mode=1777", "size=65536k"),
		mount("/tmp", "tmpfs", "tmpfs", "nosuid", "nodev", "mode=1777"),
		mount("/opt/carlos/carlos", "bind", "/opt/carlos/carlos", "bind", "ro"),
		mount("/opt/carlos/app", "bind", "/opt/carlos/app", "bind", "ro"),
		mount("/opt/carlos/live", "bind", "/opt/carlos/live", "bind", "ro"),
	}
	if kind == "build" {
		for _, dir := range []string{"src", "out", "tmp", "home", "cache"} {
			mode := "rw"
			if dir == "src" {
				mode = "ro"
			}
			mounts = append(mounts, mount("/work/"+dir, "bind", "/var/lib/carlos/work/"+dir, "bind", mode, "nosuid", "nodev"))
		}
	} else {
		for _, root := range []string{"/data/instances/", "/run/carlos/instances/"} {
			mounts = append(mounts, mount(root+iid, "bind", root+iid, "bind", "rw", "nosuid", "nodev"))
		}
	}

	root := filepath.Join(gvisorFixtureRootfs, id)
	if err := os.Mkdir(root, 0755); err != nil {
		f.t.Fatal(err)
	}
	for _, mount := range mounts {
		target := mount["destination"].(string)
		path := filepath.Join(root, target)
		file := target == "/opt/carlos/carlos" || target == "/opt/carlos/app"
		if file {
			if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
				f.t.Fatal(err)
			}
			h, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0444)
			if err != nil {
				f.t.Fatal(err)
			}
			if err := h.Close(); err != nil {
				f.t.Fatal(err)
			}
		} else if err := os.MkdirAll(path, 0755); err != nil {
			f.t.Fatal(err)
		}
	}
	digest, err := gvisorSkeletonDigest(root)
	if err != nil {
		f.t.Fatal(err)
	}
	f.skeletons[root] = digest
	return mounts, root
}

// The controller authorized this diagnostic matrix in task-2-resume2.md.
// Runtime flags and candidate omissions here are test-only experiments.
// The measured fixture units predate the allowlisted view (F4 round 1):
// they keep their runsc state and bundles in the shared trees, so they
// carry the pinned hardening less its TemporaryFileSystem= line.
var gvisorFixtureHardening = strings.Replace(gvisorCandidateHardening, "TemporaryFileSystem="+execsandbox.GVisorHardening()["TemporaryFileSystem"]+"\n", "", 1)

type gvisorBisectVariant struct {
	name, hardening, overlay string
}

type gvisorBisectResult struct {
	variant     gvisorBisectVariant
	passed      bool
	elapsed     time.Duration
	failure     string
	diagnostics []string
}

func TestRootGVisorHardeningBisect(t *testing.T) {
	f := newGVisorFixture(t)
	variants := []gvisorBisectVariant{{name: "all", hardening: gvisorFixtureHardening}}
	var results []gvisorBisectResult
	defer func() {
		// Deduplicate full debug lines so the result row fit the runner's stdout cap.
		messages := []string{}
		index := map[string]int{}
		t.Log("BISECT_TABLE_BEGIN\nvariant | overlay | result | elapsed_ms | evidence")
		for _, r := range results {
			refs := []string{}
			evidence := append([]string(nil), r.diagnostics...)
			if r.failure != "" {
				evidence = append(evidence, "witness: "+r.failure)
			}
			for _, message := range evidence {
				id, ok := index[message]
				if !ok {
					id = len(messages) + 1
					messages = append(messages, message)
					index[message] = id
				}
				refs = append(refs, fmt.Sprintf("E%02d", id))
			}
			verdict := "FAIL"
			if r.passed {
				verdict = "PASS"
			}
			t.Logf("BISECT_ROW %s | %s | %s | %d | %s", r.variant.name, r.variant.overlay, verdict, r.elapsed.Milliseconds(), strings.Join(refs, ","))
		}
		for i, message := range messages {
			t.Logf("BISECT_EVIDENCE E%02d %s", i+1, message)
		}
		t.Log("BISECT_TABLE_END")
	}()
	deadline := time.Now().Add(20 * time.Minute)
	anyPass := false
	for _, variant := range variants {
		for _, overlay := range []string{"none"} {
			if time.Now().After(deadline) {
				t.Fatal("bounded bisection deadline exceeded")
			}
			variant.overlay = overlay
			result, err := f.bisectVariant(variant, len(results)+1)
			results = append(results, result)
			if err != nil {
				t.Fatalf("bisection infrastructure/cleanup: %v", err)
			}
			if result.passed {
				anyPass = true
			}
		}
	}
	if !anyPass {
		t.Fatal("no configuration passed; stop BLOCKED")
	}
}

func (f *gvisorFixture) bisectVariant(v gvisorBisectVariant, number int) (result gvisorBisectResult, infrastructureErr error) {
	result.variant = v
	started := time.Now()
	defer func() {
		result.elapsed = time.Since(started)
		if infrastructureErr != nil {
			result.passed = false
			result.failure += "; cleanup: " + infrastructureErr.Error()
		}
	}()
	id := fmt.Sprintf("bisect-run-%02d", number)
	unit := "carlos-gvisor-" + id + ".service"
	path := "/run/systemd/system/" + unit
	bundle := f.bundle("run", id)
	logDir := "/run/carlos-runsc/bisect-logs/" + id
	if err := os.MkdirAll(filepath.Dir(logDir), 0700); err != nil {
		return result, err
	}
	if err := os.Mkdir(logDir, 0700); err != nil {
		return result, err
	}
	load, err := gvisorCommand(5*time.Second, "systemctl", "show", unit, "--property=LoadState", "--value")
	if err != nil || strings.TrimSpace(load) != "not-found" {
		return result, fmt.Errorf("refuse preexisting unit %s: %s %v", unit, load, err)
	}
	var lines []string
	for _, line := range strings.Split(gvisorRunSkeleton, "\n") {
		if strings.HasPrefix(line, "BindsTo=") || strings.HasPrefix(line, "Requires=") || strings.HasPrefix(line, "After=") || strings.HasPrefix(line, "Before=") {
			continue
		}
		if strings.HasPrefix(line, "Slice=") {
			line = "Slice=carlos-gvisor-fixture.slice"
		}
		if strings.HasPrefix(line, "StandardOutput=") {
			line = "StandardOutput=journal"
		}
		line = strings.ReplaceAll(line, "%I", gvisorFixtureHost)
		line = strings.ReplaceAll(line, "%i", gvisorFixtureHost)
		lines = append(lines, line)
	}
	debugFlags := " --debug --debug-log=" + logDir + "/ --debug-log-format=text"
	debugFlags += " --overlay2=" + v.overlay
	body := strings.Join(lines, "\n") + "\n" + v.hardening +
		"ExecStartPre=-" + f.runtime + " --root=/run/carlos-runsc delete -force " + id + "\n" +
		"ExecStart=" + f.runtime + " --root=/run/carlos-runsc --ignore-cgroups --network=none --host-uds=create" + debugFlags + " run --bundle " + bundle + " " + id + "\n" +
		"ExecStop=-" + f.runtime + " --root=/run/carlos-runsc kill " + id + " TERM\n" +
		"ExecStopPost=/opt/carlos/carlos gvisor-test-exit-env " + id + "\n" +
		"ExecStopPost=/opt/carlos/carlos instance-exit --sandbox=gvisor run " + gvisorFixtureHost + "\n" +
		"ExecStopPost=-" + f.runtime + " --root=/run/carlos-runsc delete -force " + id + "\n"
	file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0644)
	if err != nil {
		return result, err
	}
	_, err = file.WriteString(body)
	closeErr := file.Close()
	var invocation, cgroup string
	defer func() {
		// Stop-post owns runtime deletion, even on a failed startup. No variant
		// begins until this unit, its cgroup and its runtime ID are proved gone.
		out, err := gvisorCommand(30*time.Second, "systemctl", "stop", unit)
		if err != nil {
			infrastructureErr = errors.Join(infrastructureErr, fmt.Errorf("stop %s: %s %w", unit, out, err))
			return
		}
		props, err := gvisorCommand(5*time.Second, "systemctl", "show", unit, "--property=ActiveState", "--property=Result", "--property=ExecMainStatus")
		values := gvisorProperties(props)
		if err != nil || (values["ActiveState"] != "inactive" && values["ActiveState"] != "failed") {
			infrastructureErr = errors.Join(infrastructureErr, fmt.Errorf("unsettled unit: %s %v", props, err))
			return
		}
		if cgroup != "" {
			err := filepath.WalkDir(filepath.Join("/sys/fs/cgroup", cgroup), func(p string, d os.DirEntry, err error) error {
				if errors.Is(err, os.ErrNotExist) {
					return nil
				}
				if err != nil {
					return err
				}
				if d.Name() == "cgroup.procs" {
					b, err := os.ReadFile(p)
					if err != nil {
						return err
					}
					if len(strings.TrimSpace(string(b))) != 0 {
						return fmt.Errorf("populated cgroup %s", p)
					}
				}
				return nil
			})
			if err != nil {
				infrastructureErr = errors.Join(infrastructureErr, err)
				return
			}
		}
		runtimeList, err := gvisorCommand(5*time.Second, f.runtime, "--root=/run/carlos-runsc", "list", "--format=json")
		var states []struct {
			ID string `json:"id"`
		}
		if err != nil {
			infrastructureErr = errors.Join(infrastructureErr, fmt.Errorf("runtime list: %s %w", runtimeList, err))
			return
		}
		if err := json.Unmarshal([]byte(runtimeList), &states); err != nil {
			infrastructureErr = errors.Join(infrastructureErr, err)
			return
		}
		for _, s := range states {
			if s.ID == id {
				infrastructureErr = errors.Join(infrastructureErr, fmt.Errorf("runtime %s survived stop-post", id))
				return
			}
		}
		if result.passed {
			if values["Result"] != "success" || values["ActiveState"] != "inactive" {
				result.passed = false
				result.failure = "unclean graceful stop: " + strings.TrimSpace(props)
			}
			recordPath := "/run/carlos/instances/" + gvisorFixtureHost + "/" + instancectl.ExitRecordName(instancectl.RoleRun, invocation)
			raw, err := os.ReadFile(recordPath)
			var rec instancectl.ExitRecord
			var st unix.Stat_t
			expected, expectedErr := gvisorExitEnvironment(id)
			graceful, gracefulErr := os.ReadFile("/data/instances/" + gvisorFixtureHost + "/graceful")
			if err != nil || json.Unmarshal(raw, &rec) != nil || expectedErr != nil || !gvisorSameExit(rec, expected) || rec.Invocation != invocation || rec.Result != "success" || unix.Stat(recordPath, &st) != nil || st.Uid != uint32(f.uid) || st.Gid != uint32(f.gid) || st.Mode&0777 != 0600 || gracefulErr != nil || string(graceful) != "SIGTERM" {
				result.passed = false
				result.failure = fmt.Sprintf("exit record contract: %s %v", raw, err)
			}
		}
		root := filepath.Join(gvisorFixtureRootfs, id)
		before := f.skeletons[root]
		after, err := gvisorSkeletonDigest(root)
		f.t.Logf("BISECT_SKELETON %s/%s before=%s after=%s", v.name, v.overlay, before, after)
		if err != nil || before != after {
			result.passed = false
			result.failure += fmt.Sprintf("; rootfs skeleton changed: %v", err)
		}
		result.diagnostics = f.bisectDebugErrors(logDir)
		if !result.passed && len(result.diagnostics) == 0 {
			journal, _ := gvisorCommand(5*time.Second, "journalctl", "-u", unit, "--no-pager", "-o", "cat", "-n", "12")
			for _, line := range strings.Split(journal, "\n") {
				if strings.Contains(line, "instance-exec:") || strings.Contains(line, "running container:") {
					result.diagnostics = append(result.diagnostics, "journal: "+line)
					break
				}
			}
		}
		if err := os.Remove(path); err != nil {
			infrastructureErr = errors.Join(infrastructureErr, err)
		}
		if out, err := gvisorCommand(5*time.Second, "systemctl", "daemon-reload"); err != nil {
			infrastructureErr = errors.Join(infrastructureErr, fmt.Errorf("reload: %s %w", out, err))
		}
		gvisorCommand(5*time.Second, "systemctl", "reset-failed", unit)
		for _, p := range []string{bundle, logDir, root, "/run/carlos-runsc/" + id + ".exit-env.json", "/data/instances/" + gvisorFixtureHost, "/run/carlos/instances/" + gvisorFixtureHost} {
			if err := os.RemoveAll(p); err != nil {
				infrastructureErr = errors.Join(infrastructureErr, err)
			}
		}
		// Only fixture data is reset after the unit, cgroup and runtime ID are gone.
		delete(f.skeletons, root)
		for _, p := range []string{"/data/instances/" + gvisorFixtureHost, "/run/carlos/instances/" + gvisorFixtureHost} {
			if err := os.Mkdir(p, 0755); err != nil {
				infrastructureErr = errors.Join(infrastructureErr, err)
			}
			if p != gvisorFixtureRootfs {
				if err := os.Chown(p, f.uid, f.gid); err != nil {
					infrastructureErr = errors.Join(infrastructureErr, err)
				}
				if err := os.Chmod(p, 0700); err != nil {
					infrastructureErr = errors.Join(infrastructureErr, err)
				}
			}
		}
		launch := instancectl.Launch{Schema: instancectl.LaunchSchema, Host: gvisorFixtureHost, Argv: []string{instanceexec.LiveDir + "/" + gvisorFixtureHost, "gvisor-test-app"}, Env: []string{"GOMEMLIMIT=1", "GOMEMLIMIT=off"}}
		raw, err := json.Marshal(launch)
		if err != nil {
			infrastructureErr = errors.Join(infrastructureErr, err)
			return
		}
		lp := "/data/instances/" + gvisorFixtureHost + "/launch.run.json"
		if err := os.WriteFile(lp, raw, 0600); err != nil {
			infrastructureErr = errors.Join(infrastructureErr, err)
		}
		if err := os.Chown(lp, f.uid, f.gid); err != nil {
			infrastructureErr = errors.Join(infrastructureErr, err)
		}
	}()
	if err != nil || closeErr != nil {
		return result, errors.Join(err, closeErr)
	}
	if out, err := gvisorCommand(5*time.Second, "systemctl", "daemon-reload"); err != nil {
		return result, fmt.Errorf("reload: %s %w", out, err)
	}
	if out, err := gvisorCommand(20*time.Second, "systemctl", "start", unit); err != nil {
		result.failure = "start: " + strings.TrimSpace(out)
		return result, nil
	}
	props, err := gvisorCommand(5*time.Second, "systemctl", "show", unit, "--property=InvocationID", "--property=ControlGroup")
	if err != nil {
		return result, err
	}
	values := gvisorProperties(props)
	invocation = values["InvocationID"]
	cgroup = values["ControlGroup"]
	if v.hardening != "" {
		args := []string{"show", unit}
		for name := range gvisorProperties(v.hardening) {
			args = append(args, "--property="+name)
		}
		effective, err := gvisorCommand(5*time.Second, "systemctl", args...)
		if err != nil {
			return result, err
		}
		shown := execsandbox.GVisorHardening()
		directives := gvisorProperties(execsandbox.GVisorHardeningLines())
		for name, want := range gvisorProperties(v.hardening) {
			// A pinned property reads back in systemctl's form, not the
			// directive's, whatever else the variant adds (an appended
			// NoNewPrivileges=yes defeated the whole-string compare, Astra R1 4).
			if pinned, ok := shown[name]; ok && want == directives[name] {
				want = pinned
			}
			if gvisorProperties(effective)[name] != want {
				result.failure = "effective property mismatch: " + name
				return result, nil
			}
		}
	}
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		conn, err := net.DialTimeout("unix", "/run/carlos/instances/"+gvisorFixtureHost+"/app.sock", 200*time.Millisecond)
		if err == nil {
			conn.SetDeadline(time.Now().Add(3 * time.Second))
			var e gvisorGuestEvidence
			err = json.NewDecoder(conn).Decode(&e)
			conn.Close()
			if err != nil {
				result.failure = "guest evidence: " + err.Error()
				return result, nil
			}
			if e.UID != f.uid || e.GID != f.gid || e.PPID != 1 || e.PID == 1 || e.MemoryLimit != "241591905" || (e.Limits.Max != f.nofile.Max || e.Limits.Cur < f.nofile.Cur) || !e.Permitted || !e.LeafRefused || !e.ParentRefused || !e.EscapeRefused {
				result.failure = fmt.Sprintf("guest contract uid=%d gid=%d pid=%d ppid=%d memory=%s limits=%+v opens=%v/%v/%v/%v", e.UID, e.GID, e.PID, e.PPID, e.MemoryLimit, e.Limits, e.Permitted, e.LeafRefused, e.ParentRefused, e.EscapeRefused)
				return result, nil
			}
			status := map[string]string{}
			for _, line := range strings.Split(e.Status, "\n") {
				k, v, _ := strings.Cut(line, ":")
				status[k] = strings.TrimSpace(v)
			}
			for _, key := range []string{"CapInh", "CapPrm", "CapEff", "CapBnd", "CapAmb"} {
				if status[key] != "0000000000000000" {
					result.failure = "guest " + key + "=" + status[key]
					return result, nil
				}
			}
			if status["NoNewPrivs"] != "1" {
				result.failure = "guest NoNewPrivs=" + status["NoNewPrivs"]
				return result, nil
			}
			f.t.Logf("BISECT_NOFILE %s/%s native=%d/%d guest=%d/%d", v.name, v.overlay, f.nofile.Cur, f.nofile.Max, e.Limits.Cur, e.Limits.Max)
			result.passed = true
			return result, nil
		}
		state, err := gvisorCommand(2*time.Second, "systemctl", "show", unit, "--property=ActiveState", "--value")
		if err != nil {
			return result, err
		}
		if strings.TrimSpace(state) != "active" && strings.TrimSpace(state) != "activating" {
			result.failure = "runtime exited before guest socket"
			return result, nil
		}
		time.Sleep(50 * time.Millisecond)
	}
	result.failure = "guest socket timeout"
	return result, nil
}

func (f *gvisorFixture) bisectDebugErrors(dir string) []string {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return []string{"debug-log read: " + err.Error()}
	}
	var errorsFound []string
	for _, entry := range entries {
		if !entry.Type().IsRegular() {
			continue
		}
		h, err := os.Open(filepath.Join(dir, entry.Name()))
		if err != nil {
			errorsFound = append(errorsFound, "debug-log open: "+err.Error())
			continue
		}
		raw, err := io.ReadAll(io.LimitReader(h, 4<<20))
		h.Close()
		if err != nil {
			errorsFound = append(errorsFound, "debug-log read: "+err.Error())
			continue
		}
		first := ""
		for _, line := range strings.Split(string(raw), "\n") {
			// Go's text logger starts fatal/error records with F/E plus MMDD.
			strong := len(line) > 5 && (line[0] == 'F' || line[0] == 'E') && line[1] >= '0' && line[1] <= '9'
			lower := strings.ToLower(line)
			if strong || strings.Contains(lower, "panic:") || strings.Contains(lower, "fatal error:") {
				first = line
				break
			}
		}
		if first == "" {
			for _, line := range strings.Split(string(raw), "\n") {
				lower := strings.ToLower(line)
				if strings.Contains(lower, "failed") || strings.Contains(lower, "error:") {
					first = line
					break
				}
			}
		}
		if first != "" {
			// Keep the component and source location, remove only variable logger
			// timestamp/thread prefixes so repeated evidence shares one table key.
			if split := strings.Index(first, "] "); split >= 0 {
				prefix := strings.Fields(first[:split])
				if len(prefix) > 0 {
					first = prefix[len(prefix)-1] + "] " + first[split+2:]
				}
			}
			component := "runsc"
			for _, name := range []string{"gofer", "boot", "sentry"} {
				if strings.Contains(entry.Name(), name) {
					component = name
					break
				}
			}
			errorsFound = append(errorsFound, component+": "+first)
		}
	}
	return errorsFound
}

func gvisorExitEnvironment(id string) (instancectl.ExitRecord, error) {
	var rec instancectl.ExitRecord
	raw, err := os.ReadFile("/run/carlos-runsc/" + id + ".exit-env.json")
	if err != nil {
		return rec, err
	}
	err = json.Unmarshal(raw, &rec)
	return rec, err
}

func gvisorSameExit(got, want instancectl.ExitRecord) bool {
	return got.Invocation == want.Invocation && got.Result == want.Result && got.Code == want.Code && got.Status == want.Status
}
