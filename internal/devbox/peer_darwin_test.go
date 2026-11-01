//go:build darwin

package devbox

import (
	"net"
	"os"
	"testing"

	"golang.org/x/sys/unix"
)

// A Unix socket pair made by this process: LOCAL_PEERCRED attributes the
// other end to this process's uid. A TCP connection has no peer uid.
func TestPeerUIDDarwin(t *testing.T) {
	fds, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_STREAM, 0)
	if err != nil {
		t.Fatal(err)
	}
	conns := make([]net.Conn, 2)
	for i, fd := range fds {
		f := os.NewFile(uintptr(fd), "pair")
		c, err := net.FileConn(f) // dups fd
		f.Close()
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { c.Close() })
		conns[i] = c
	}
	for _, c := range conns {
		uid, err := PeerUID(c)
		if err != nil {
			t.Fatalf("PeerUID = %v", err)
		}
		if uid != uint32(os.Getuid()) {
			t.Fatalf("PeerUID = %d, want %d", uid, os.Getuid())
		}
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	c, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if _, err := PeerUID(c); err == nil {
		t.Fatal("PeerUID on a TCP connection = nil error, want a refusal")
	}
}
