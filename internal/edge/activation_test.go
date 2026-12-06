//go:build linux

package edge

import (
	"bytes"
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
)

// activationFixture is two real listeners and the file seam systemd's
// descriptors 3 and 4 would come through: each call hands out a fresh
// duplicate, as os.NewFile on an inherited descriptor would.
func activationFixture(t *testing.T) (http, https net.Listener, file func(uintptr, string) *os.File, calls *int) {
	t.Helper()
	http, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { http.Close() })
	https, err = net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { https.Close() })
	byFD := map[uintptr]net.Listener{3: http, 4: https}
	n := 0
	file = func(fd uintptr, name string) *os.File {
		n++
		ln, ok := byFD[fd]
		if !ok {
			t.Fatalf("descriptor %d (%s) is not one systemd passed", fd, name)
		}
		f, err := ln.(*net.TCPListener).File()
		if err != nil {
			t.Fatal(err)
		}
		return f
	}
	return http, https, file, &n
}

func envOf(m map[string]string) func(string) string {
	return func(k string) string { return m[k] }
}

// The descriptors systemd passes come back keyed by their LISTEN_FDNAMES
// name, in order from descriptor 3; a LISTEN_PID for another process means
// none of them are this process's; and a count that disagrees with the
// names is an error, not a guess.
func TestActivatedListenersByName(t *testing.T) {
	http, https, file, calls := activationFixture(t)
	got, err := activatedListeners(envOf(map[string]string{
		"LISTEN_PID": "4242", "LISTEN_FDS": "2", "LISTEN_FDNAMES": "http:https",
	}), 4242, file)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("got %d listeners, want 2: %v", len(got), got)
	}
	for name, want := range map[string]net.Listener{"http": http, "https": https} {
		ln := got[name]
		if ln == nil {
			t.Fatalf("no %s listener in %v", name, got)
		}
		if ln.Addr().String() != want.Addr().String() {
			t.Fatalf("%s = %s, want %s", name, ln.Addr(), want.Addr())
		}
		ln.Close()
	}

	*calls = 0
	got, err = activatedListeners(envOf(map[string]string{
		"LISTEN_PID": "4243", "LISTEN_FDS": "2", "LISTEN_FDNAMES": "http:https",
	}), 4242, file)
	if err != nil || len(got) != 0 || *calls != 0 {
		t.Fatalf("another process's descriptors: got %v, %v, %d files opened; want none", got, err, *calls)
	}
	got, err = activatedListeners(envOf(nil), 4242, file)
	if err != nil || len(got) != 0 || *calls != 0 {
		t.Fatalf("no LISTEN_PID: got %v, %v, %d files opened; want none", got, err, *calls)
	}

	for _, env := range []map[string]string{
		{"LISTEN_PID": "4242", "LISTEN_FDS": "2", "LISTEN_FDNAMES": "http"},
		{"LISTEN_PID": "4242", "LISTEN_FDS": "1", "LISTEN_FDNAMES": "http:https"},
		{"LISTEN_PID": "4242", "LISTEN_FDS": "2"},
		{"LISTEN_PID": "4242", "LISTEN_FDS": "two", "LISTEN_FDNAMES": "http:https"},
		{"LISTEN_PID": "4242", "LISTEN_FDS": "2", "LISTEN_FDNAMES": "http:http"},
	} {
		got, err := activatedListeners(envOf(env), 4242, file)
		if err == nil {
			t.Fatalf("%v: got %v and no error", env, got)
		}
		if len(got) != 0 {
			t.Fatalf("%v: an error came back with listeners %v", env, got)
		}
	}
}

// A listener systemd passed is used as it is and never bound again or sent
// back to the store; one that was not passed is bound and sent to the
// store under its name, and the startup line says which happened.
func TestListenPrefersInherited(t *testing.T) {
	held, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()
	var stored []string
	p := &publicListeners{
		inherited: map[string]net.Listener{"https": held},
		store: func(name string, ln net.Listener) error {
			stored = append(stored, name+" "+ln.Addr().String())
			return nil
		},
	}
	// The flag names an address that is already held: binding it would
	// fail, so success proves the inherited listener was used.
	https, err := p.listen("https", held.Addr().String(), ":https")
	if err != nil {
		t.Fatal(err)
	}
	if https != held {
		t.Fatalf("https = %v, want the inherited listener", https)
	}
	http, err := p.listen("http", "127.0.0.1:0", ":http")
	if err != nil {
		t.Fatal(err)
	}
	defer http.Close()
	if want := []string{"http " + http.Addr().String()}; len(stored) != 1 || stored[0] != want[0] {
		t.Fatalf("stored = %v, want %v", stored, want)
	}
	if got, want := p.how("https"), "inherited from systemd"; got != want {
		t.Fatalf("https how = %q, want %q", got, want)
	}
	if got, want := p.how("http"), "bound itself, kept by systemd"; got != want {
		t.Fatalf("http how = %q, want %q", got, want)
	}

	// A refused store leaves the listener serving and says so.
	q := &publicListeners{store: func(string, net.Listener) error { return errors.New("no store") }}
	ln, err := q.listen("http", "127.0.0.1:0", ":http")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	if got, want := q.how("http"), "bound itself, not kept by systemd"; got != want {
		t.Fatalf("how = %q, want %q", got, want)
	}
	// No store at all (not under the edge unit): plainly bound.
	r := &publicListeners{}
	ln2, err := r.listen("http", "127.0.0.1:0", ":http")
	if err != nil {
		t.Fatal(err)
	}
	defer ln2.Close()
	if got, want := r.how("http"), "bound itself"; got != want {
		t.Fatalf("how = %q, want %q", got, want)
	}
}

// storeListener sends systemd's FDSTORE=1 datagram, naming the listener,
// with the listening socket itself attached (SCM_RIGHTS): what the receiver
// gets back is a descriptor for the same bound socket.
func TestStoreListenerSendsNamedDescriptor(t *testing.T) {
	sockPath := filepath.Join(t.TempDir(), "notify")
	notify, err := net.ListenUnixgram("unixgram", &net.UnixAddr{Name: sockPath, Net: "unixgram"})
	if err != nil {
		t.Fatal(err)
	}
	defer notify.Close()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	if err := storeListener(sockPath, "https", ln); err != nil {
		t.Fatal(err)
	}
	buf, oob := make([]byte, 512), make([]byte, 512)
	n, oobn, _, _, err := notify.ReadMsgUnix(buf, oob)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := buf[:n], []byte("FDSTORE=1\nFDNAME=https\n"); !bytes.Equal(got, want) {
		t.Fatalf("message = %q, want %q", got, want)
	}
	msgs, err := syscall.ParseSocketControlMessage(oob[:oobn])
	if err != nil || len(msgs) != 1 {
		t.Fatalf("control messages = %v, %v; want one", msgs, err)
	}
	fds, err := syscall.ParseUnixRights(&msgs[0])
	if err != nil || len(fds) != 1 {
		t.Fatalf("rights = %v, %v; want one descriptor", fds, err)
	}
	f := os.NewFile(uintptr(fds[0]), "stored")
	got, err := net.FileListener(f)
	f.Close()
	if err != nil {
		t.Fatal(err)
	}
	defer got.Close()
	if got.Addr().String() != ln.Addr().String() {
		t.Fatalf("stored descriptor listens on %s, want %s", got.Addr(), ln.Addr())
	}

	if err := storeListener(filepath.Join(t.TempDir(), "absent"), "https", ln); err == nil {
		t.Fatal("a missing notify socket was not an error")
	}

	// An abstract NOTIFY_SOCKET ("@name") reaches the same name.
	abstract := "@carlos-edge-fdstore-test-" + strconv.Itoa(os.Getpid())
	an, err := net.ListenUnixgram("unixgram", &net.UnixAddr{Name: abstract, Net: "unixgram"})
	if err != nil {
		t.Fatal(err)
	}
	defer an.Close()
	if err := storeListener(abstract, "http", ln); err != nil {
		t.Fatal(err)
	}
	n, oobn, _, _, err = an.ReadMsgUnix(buf, oob)
	if err != nil {
		t.Fatal(err)
	}
	if got := string(buf[:n]); got != "FDSTORE=1\nFDNAME=http\n" || oobn == 0 {
		t.Fatalf("abstract socket got %q with %d control bytes", got, oobn)
	}
	if msgs, err := syscall.ParseSocketControlMessage(oob[:oobn]); err == nil && len(msgs) == 1 {
		if fds, err := syscall.ParseUnixRights(&msgs[0]); err == nil {
			for _, fd := range fds {
				syscall.Close(fd)
			}
		}
	}
}

// The store is armed only by NOTIFY_SOCKET (the edge unit's NotifyAccess=
// main), and stays off where systemd says the unit keeps no descriptors
// (FDSTORE=0, which systemd 254 and later export).
func TestFDStoreFromEnv(t *testing.T) {
	if s := fdStoreFromEnv(envOf(nil)); s != nil {
		t.Fatal("no NOTIFY_SOCKET armed the store")
	}
	if s := fdStoreFromEnv(envOf(map[string]string{"NOTIFY_SOCKET": "/run/systemd/notify", "FDSTORE": "0"})); s != nil {
		t.Fatal("FDSTORE=0 armed the store")
	}
	for _, env := range []map[string]string{
		{"NOTIFY_SOCKET": "/run/systemd/notify"},
		{"NOTIFY_SOCKET": "/run/systemd/notify", "FDSTORE": "2"},
	} {
		if s := fdStoreFromEnv(envOf(env)); s == nil {
			t.Fatalf("%v did not arm the store", env)
		}
	}
}

const inheritChildEnv = "CARLOS_EDGE_TEST_INHERIT_CHILD"

// socketInodesInChild runs a child (ls of its own descriptors) and returns
// the socket inodes it holds open.
func socketInodesInChild(t *testing.T) string {
	t.Helper()
	out, err := exec.Command("/bin/sh", "-c", "ls -l /proc/self/fd/").CombinedOutput()
	if err != nil {
		t.Fatalf("ls: %v %s", err, out)
	}
	return string(out)
}

// F1 (fix round 1): systemd passes the stored listeners as descriptors 3
// and 4 without close-on-exec. TakeInheritedListeners, which the agent
// calls first thing at its entry, leaves neither reachable by a child.
// The test runs itself as a child holding two real listeners at 3 and 4
// with systemd's variables (LISTEN_PID is set by the child, as systemd
// sets it to the pid it starts); that child first shows a process it
// starts DOES inherit both sockets (so the check can see a leak), then
// takes them and shows the next one inherits neither.
func TestTakeInheritedListenersKeepsThemFromChildren(t *testing.T) {
	var files []*os.File
	for range 2 {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		defer ln.Close()
		f, err := ln.(*net.TCPListener).File()
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		files = append(files, f)
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestTakeInheritedListenersChild$", "-test.v")
	cmd.ExtraFiles = files
	cmd.Env = append(os.Environ(), inheritChildEnv+"=1", "LISTEN_FDS=2", "LISTEN_FDNAMES=http:https", "NOTIFY_SOCKET=@carlos-edge-test-notify")
	out, err := cmd.CombinedOutput()
	if err != nil || !strings.Contains(string(out), "--- PASS: TestTakeInheritedListenersChild") {
		t.Fatalf("child: %v\n%s", err, out)
	}
}

// TestTakeInheritedListenersChild is TestTakeInheritedListenersKeepsThemFromChildren's
// child; it skips anywhere else.
func TestTakeInheritedListenersChild(t *testing.T) {
	if os.Getenv(inheritChildEnv) == "" {
		t.Skip("the child of TestTakeInheritedListenersKeepsThemFromChildren")
	}
	os.Setenv("LISTEN_PID", strconv.Itoa(os.Getpid()))
	var inodes []string
	for _, fd := range []string{"3", "4"} {
		target, err := os.Readlink("/proc/self/fd/" + fd)
		if err != nil || !strings.HasPrefix(target, "socket:[") {
			t.Fatalf("descriptor %s: %q %v", fd, target, err)
		}
		inodes = append(inodes, target)
	}
	before := socketInodesInChild(t)
	for _, in := range inodes {
		if !strings.Contains(before, in) {
			t.Fatalf("control: a child did not inherit %s before the take, so this check cannot see a leak:\n%s", in, before)
		}
	}
	l := TakeInheritedListeners()
	if l.err != nil || len(l.byName) != 2 || l.byName["http"] == nil || l.byName["https"] == nil {
		t.Fatalf("took %v, %v", l.byName, l.err)
	}
	// Fable M1: the notify socket is read once, here, and unset, so no
	// child of the agent (a tenant's process among them) is handed it.
	if l.store == nil {
		t.Fatal("NOTIFY_SOCKET did not arm the store at the take")
	}
	for _, k := range []string{"LISTEN_PID", "LISTEN_FDS", "LISTEN_FDNAMES", "NOTIFY_SOCKET"} {
		if v, ok := os.LookupEnv(k); ok {
			t.Fatalf("%s=%s is still set", k, v)
		}
	}
	after := socketInodesInChild(t)
	for _, in := range inodes {
		if strings.Contains(after, in) {
			t.Fatalf("a child started after the take still holds the public socket %s:\n%s", in, after)
		}
	}
	for name, ln := range l.byName {
		if ln.Addr() == nil {
			t.Fatalf("%s listener lost", name)
		}
		ln.Close()
	}
}
