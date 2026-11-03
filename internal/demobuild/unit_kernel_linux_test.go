//go:build linux

package demobuild

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/demo"
	"golang.org/x/sys/unix"
)

func TestMain(m *testing.M) {
	if os.Getenv("CARLOS_DEMO_WITNESS_HELPER") == "1" {
		if len(os.Args) > 1 && os.Args[1] == "child" {
			signal.Ignore(syscall.SIGTERM)
			for {
				time.Sleep(time.Hour)
			}
		}
		if err := demoBuildKernelHelper(); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

// This is a malicious compiler fixture, not submitted Go source. It exercises
// the real template and root supervisor even if a compiler were compromised.
func demoBuildKernelHelper() error {
	if os.Geteuid() == 0 {
		return fmt.Errorf("root compiler")
	}
	for _, entry := range BuildEnvironment() {
		k, v, _ := strings.Cut(entry, "=")
		if os.Getenv(k) != v {
			return fmt.Errorf("environment %s", k)
		}
	}
	for _, family := range []int{unix.AF_INET, unix.AF_INET6} {
		fd, err := unix.Socket(family, unix.SOCK_STREAM, 0)
		if err == nil {
			unix.Close(fd)
			return fmt.Errorf("network socket available")
		}
	}
	for _, p := range strings.Split(os.Getenv("CARLOS_DEMO_WITNESS_FILES"), ":") {
		if _, err := os.ReadFile(p); err == nil {
			return fmt.Errorf("host file readable")
		}
	}
	if c, err := net.DialTimeout("unix", os.Getenv("CARLOS_DEMO_WITNESS_SOCKET"), time.Second); err == nil {
		c.Close()
		return fmt.Errorf("control socket reachable")
	}
	if err := os.WriteFile("/opt/carlos/demo-toolchain/cache/seed", []byte("changed"), 0600); err == nil {
		return fmt.Errorf("shared seed writable")
	}
	if b, err := unix.Mmap(-1, 0, 4096, unix.PROT_READ|unix.PROT_WRITE|unix.PROT_EXEC, unix.MAP_ANON|unix.MAP_PRIVATE); err == nil {
		unix.Munmap(b)
		return fmt.Errorf("W^X absent")
	}
	// Many files stay below RLIMIT_FSIZE while challenging the whole tmpfs.
	buf := make([]byte, 1<<20)
	var written int64
	full := false
	for n := 0; n < 33 && !full; n++ {
		f, err := os.Create(fmt.Sprintf("/work/tmp/fill-%d", n))
		if err != nil {
			return err
		}
		for k := 0; k < 16; k++ {
			count, e := f.Write(buf)
			written += int64(count)
			if e != nil {
				if !errors.Is(e, syscall.ENOSPC) {
					f.Close()
					return e
				}
				full = true
				break
			}
		}
		f.Close()
	}
	if !full || written > WorkMax {
		return fmt.Errorf("work filesystem unbounded")
	}
	entries, err := os.ReadDir("/work/tmp")
	if err != nil {
		return err
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), "fill-") {
			if err = os.Remove("/work/tmp/" + e.Name()); err != nil {
				return err
			}
		}
	}
	child := exec.Command("/opt/carlos/demo-toolchain/bin/go", "child")
	child.Env = os.Environ()
	if err = child.Start(); err != nil {
		return err
	}
	fmt.Fprintln(os.Stdout, "main.go:1: witness-ready")
	signal.Ignore(syscall.SIGTERM)
	for {
		time.Sleep(time.Hour)
	}
}

func TestDemoBuildKernel(t *testing.T) {
	if os.Getenv("CARLOS_DEMO_KERNEL_WITNESS") != "1" {
		t.Skip("kernel witness outstanding: needs a designated systemd sandbox (not evidence)")
	}
	if os.Geteuid() != 0 || runtime.GOARCH != "arm64" {
		t.Fatal("witness requires an idle root linux-arm64 systemd sandbox")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Minute)
	defer cancel()
	for _, name := range []string{"carlos-demo-build@.service", "carlos-demo-builds.slice"} {
		want, err := os.ReadFile("../host/units/" + name)
		if err != nil {
			t.Fatal(err)
		}
		got, err := os.ReadFile("/etc/systemd/system/" + name)
		if err != nil || !bytes.Equal(want, got) {
			t.Fatalf("install this checkout's %s with concurrency 1: %v", name, err)
		}
	}
	if out, err := systemctl(ctx, "is-active", "carlos-instance-control.service"); err != nil || strings.TrimSpace(out) != "active" {
		t.Fatal("root control must be active with its build-worker switch off")
	}
	if out, err := systemctl(ctx, "list-units", "--state=active,activating", "--no-legend", "carlos-demo-build@*.service"); err != nil || strings.TrimSpace(out) != "" {
		t.Fatal("sandbox has active builds", out, err)
	}
	created := false
	if err := os.Mkdir(BuildRoot, 0700); err == nil {
		created = true
	} else if !os.IsExist(err) {
		t.Fatal(err)
	}
	if created {
		defer os.Remove(BuildRoot)
	}
	guard, err := lockWorker(BuildRoot)
	if err != nil {
		t.Fatal("another root builder owns the sandbox", err)
	}
	defer guard.Close()
	// The fixture owns only a lock it created in a fresh root. Existing lock
	// files belong to the installed root service and are retained.
	if created {
		defer os.Remove(BuildRoot + "/worker.lock")
	}
	lock := testLock(t)
	bundle := os.Getenv("CARLOS_DEMO_TOOLCHAIN_DIR")
	digest, err := CheckBundle(bundle, lock)
	if err != nil {
		t.Fatal("verified operator bundle required", err)
	}
	w := &Worker{cfg: demo.Config{Account: "shop", Fleet: "demo", Domain: "example.com", BuildConcurrency: 1, ToolchainDir: bundle}, lock: lock, digest: digest, root: BuildRoot, slots: make(chan struct{}, 1)}
	src, _, err := ValidateSource(bytes.NewReader(archive(t, starter(t))), lock)
	if err != nil {
		t.Fatal(err)
	}
	run := func(malicious bool) {
		id, err := NewJobID()
		if err != nil {
			t.Fatal(err)
		}
		dir := filepath.Join(BuildRoot, id, "1")
		jobCtx, stop := context.WithTimeout(ctx, BuildWindow)
		defer stop()
		cleanup, err := w.prepareUnit(jobCtx, dir, src)
		if cleanup != nil {
			defer func() {
				if err := cleanup(); err != nil {
					t.Error("cleanup", err)
				}
			}()
		}
		if err != nil {
			t.Fatal(err)
		}
		l, _ := layout(dir)
		if malicious {
			f, err := os.OpenFile(filepath.Join(unitRoot, l.unit+".d/90-witness.conf"), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0644)
			if err != nil {
				t.Fatal(err)
			}
			_, err = fmt.Fprintf(f, "[Service]\nEnvironment=CARLOS_DEMO_WITNESS_HELPER=1 CARLOS_DEMO_WITNESS_FILES=%s CARLOS_DEMO_WITNESS_SOCKET=%s\n", os.Getenv("CARLOS_DEMO_WITNESS_FILES"), os.Getenv("CARLOS_DEMO_WITNESS_SOCKET"))
			f.Close()
			if err != nil {
				t.Fatal(err)
			}
			defer os.Remove(filepath.Join(unitRoot, l.unit+".d/90-witness.conf"))
			if _, err = systemctl(ctx, "daemon-reload"); err != nil {
				t.Fatal(err)
			}
			watchDone := make(chan struct{})
			defer func() { stop(); <-watchDone }()
			go func() {
				defer close(watchDone)
				timer := time.NewTimer(30 * time.Second)
				defer timer.Stop()
				ticker := time.NewTicker(20 * time.Millisecond)
				defer ticker.Stop()
				for {
					select {
					case <-jobCtx.Done():
						return
					case <-timer.C:
						stop()
						return
					case <-ticker.C:
						b, _ := os.ReadFile(l.work + "/diagnostics")
						if bytes.Contains(b, []byte("witness-ready")) {
							stop()
							return
						}
					}
				}
			}()
		}
		start := time.Now()
		out, err := w.runUnit(jobCtx, dir, lock)
		if time.Since(start) > 185*time.Second {
			t.Fatal("wall clock exceeded")
		}
		if !malicious && err != nil {
			t.Fatal(err, out.Diagnostics)
		}
		if malicious {
			b, e := os.ReadFile(l.work + "/diagnostics")
			if err == nil || e != nil || !bytes.Contains(b, []byte("witness-ready")) {
				t.Fatalf("malicious fixture did not reach timeout: %s %v %v", b, err, e)
			}
			if e = emptyBuildCgroup(l.unit); e != nil {
				t.Fatal("descendant survived", e)
			}
		}
	}
	run(false)
	// Every sentinel is fresh and world-readable/connectable outside the unit.
	id, _ := NewJobID()
	name := "demo-build-witness-" + id
	paths := []string{"/data/" + name, "/etc/carlos/" + name}
	for _, p := range paths {
		f, e := os.OpenFile(p, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0644)
		if e != nil {
			t.Fatal(e)
		}
		io.WriteString(f, "host sentinel")
		f.Close()
		defer os.Remove(p)
	}
	socket := "/run/carlos-control/" + name
	ln, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	if err = os.Chmod(socket, 0666); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CARLOS_DEMO_WITNESS_FILES", strings.Join(paths, ":"))
	t.Setenv("CARLOS_DEMO_WITNESS_SOCKET", socket)
	fixture := t.TempDir()
	if err = os.Chmod(fixture, 0755); err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{"bin", "cache"} {
		if err = os.Mkdir(filepath.Join(fixture, d), 0755); err != nil {
			t.Fatal(err)
		}
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	in, err := os.Open(exe)
	if err != nil {
		t.Fatal(err)
	}
	out, err := os.OpenFile(fixture+"/bin/go", os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0555)
	if err != nil {
		in.Close()
		t.Fatal(err)
	}
	_, err = io.Copy(out, in)
	out.Close()
	in.Close()
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(fixture+"/cache/seed", []byte("seed"), 0444); err != nil {
		t.Fatal(err)
	}
	w.cfg.ToolchainDir = fixture
	run(true)
	b, err := os.ReadFile(fixture + "/cache/seed")
	if err != nil || string(b) != "seed" {
		t.Fatal("shared seed changed")
	}
}
