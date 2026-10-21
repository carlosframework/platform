//go:build linux

package edge

import (
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
)

// amadan #337: binding must not change the process umask, so directories
// another goroutine makes while sockets are being bound keep their mode.
// Under the old umask-0177 bind, a 0755 MkdirAll racing it came out 0600.
// Not parallel: it sets the process umask to a known value for its run.
func TestSecureUnixListenLeavesTheUmaskAlone(t *testing.T) {
	old := syscall.Umask(0o022)
	t.Cleanup(func() { syscall.Umask(old) })
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "l"), 0o755); err != nil {
		t.Fatal(err)
	}

	// The directory maker runs for as long as the binder does, starting
	// together, so the two always overlap.
	const rounds = 300
	start := make(chan struct{})
	binding := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		defer close(binding)
		<-start
		for i := range rounds {
			ln, err := SecureUnixListen(filepath.Join(root, "l", "s"+strconv.Itoa(i)+".sock"))
			if err != nil {
				t.Error(err)
				return
			}
			ln.Close()
		}
	}()
	var dirs []string
	go func() {
		defer wg.Done()
		<-start
		for i := 0; ; i++ {
			select {
			case <-binding:
				return
			default:
			}
			d := filepath.Join(root, "d", strconv.Itoa(i))
			if err := os.MkdirAll(d, 0o755); err != nil {
				t.Error(err)
				return
			}
			dirs = append(dirs, d)
		}
	}()
	close(start)
	wg.Wait()
	if len(dirs) == 0 {
		t.Fatal("no directory was made while the binds ran")
	}
	for _, d := range dirs {
		fi, err := os.Stat(d)
		if err != nil {
			t.Fatal(err)
		}
		if got := fi.Mode().Perm(); got != 0o755 {
			t.Fatalf("%s is %o, want 0755: a bind changed the process umask", d, got)
		}
	}
	if got := syscall.Umask(0o022); got != 0o022 {
		t.Fatalf("umask after the binds = %o, want 022", got)
	}
}

// The listener is reached at socketPath, reports it, removes it on Close,
// and leaves no private directory behind.
func TestSecureUnixListenServesAtItsPathAndLeavesNothingBehind(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	sock := filepath.Join(dir, "c.sock")
	ln, err := SecureUnixListen(sock)
	if err != nil {
		t.Fatal(err)
	}
	if got := ln.Addr().String(); got != sock {
		t.Errorf("Addr = %s, want %s", got, sock)
	}
	accepted := make(chan error, 1)
	go func() {
		c, err := ln.Accept()
		if err == nil {
			c.Close()
		}
		accepted <- err
	}()
	c, err := net.Dial("unix", sock)
	if err != nil {
		t.Fatalf("dial %s: %v", sock, err)
	}
	c.Close()
	if err := <-accepted; err != nil {
		t.Fatal(err)
	}
	if entries := names(t, dir); len(entries) != 1 || entries[0] != "c.sock" {
		t.Fatalf("directory holds %v, want only c.sock", entries)
	}
	if err := ln.Close(); err != nil {
		t.Fatal(err)
	}
	if entries := names(t, dir); len(entries) != 0 {
		t.Fatalf("after Close the directory holds %v, want nothing", entries)
	}
}

// A path that cannot be cleared (here: a directory with something in it)
// fails before anything is bound, and is left as it was.
func TestSecureUnixListenRefusesAPathItCannotClear(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	sock := filepath.Join(dir, "c.sock")
	if err := os.MkdirAll(filepath.Join(sock, "occupied"), 0o755); err != nil {
		t.Fatal(err)
	}
	if ln, err := SecureUnixListen(sock); err == nil {
		ln.Close()
		t.Fatal("bound over a non-empty directory")
	}
	if entries := names(t, dir); len(entries) != 1 || entries[0] != "c.sock" {
		t.Fatalf("directory holds %v after a failed bind, want only the original c.sock", entries)
	}
}

// An abstract address has no file, so no permissions: refused, not bound.
func TestSecureUnixListenRefusesAnAbstractAddress(t *testing.T) {
	t.Parallel()
	for _, p := range []string{"@carlos-test-abstract", ""} {
		if ln, err := SecureUnixListen(p); err == nil {
			ln.Close()
			t.Errorf("SecureUnixListen(%q) bound; want a refusal", p)
		}
	}
}

// The listener is a *net.UnixListener, as net.Listen("unix") gives, so
// callers keep SetDeadline, File and SetUnlinkOnClose.
func TestSecureUnixListenGivesAUnixListener(t *testing.T) {
	t.Parallel()
	ln, err := SecureUnixListen(filepath.Join(t.TempDir(), "c.sock"))
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	if _, ok := ln.(*net.UnixListener); !ok {
		t.Fatalf("listener is %T, want *net.UnixListener", ln)
	}
}

// A second Close must not remove a socket a later listener has since bound
// at the same path.
func TestSecureUnixListenClosesItsPathOnce(t *testing.T) {
	t.Parallel()
	sock := filepath.Join(t.TempDir(), "c.sock")
	first, err := SecureUnixListen(sock)
	if err != nil {
		t.Fatal(err)
	}
	first.Close()
	second, err := SecureUnixListen(sock)
	if err != nil {
		t.Fatal(err)
	}
	defer second.Close()
	first.Close()
	if _, err := os.Stat(sock); err != nil {
		t.Fatalf("the second listener's socket is gone after the first closed again: %v", err)
	}
}

func names(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range entries {
		out = append(out, e.Name())
	}
	return out
}

// A socket path at the longest length the kernel accepts still binds: the
// private directory's name is sized so the bind inside it is no longer
// than socketPath, even for a short socket name.
func TestSecureUnixListenBindsAtTheLengthLimit(t *testing.T) {
	t.Parallel()
	limit := 107 // sun_path is 108 bytes on Linux, including the NUL
	if runtime.GOOS != "linux" {
		limit = 103 // 104 on the BSDs and darwin
	}
	dir := t.TempDir()
	pad := limit - len(dir) - len("/") - len("/c.sock")
	if pad < 1 {
		t.Skipf("temp dir %s leaves no room under %d bytes", dir, limit)
	}
	long := filepath.Join(dir, strings.Repeat("p", pad))
	if err := os.Mkdir(long, 0o755); err != nil {
		t.Fatal(err)
	}
	sock := filepath.Join(long, "c.sock")
	if len(sock) != limit {
		t.Fatalf("built a %d-byte path, want %d", len(sock), limit)
	}
	ln, err := SecureUnixListen(sock)
	if err != nil {
		t.Fatalf("a %d-byte socket path did not bind: %v", len(sock), err)
	}
	ln.Close()
}
