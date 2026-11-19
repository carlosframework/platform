//go:build unix

package proxyproto

import (
	"net"
	"runtime"
	"testing"
	"time"
)

// TestQueuedBytes: the peek sees queued bytes without consuming them and
// none on a silent connection. With an expired read deadline still on the
// socket it cannot peek and says so (known false, which callers count as
// bytes present); sentAnything clears the deadline first.
func TestQueuedBytes(t *testing.T) {
	inner, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer inner.Close()
	client, err := net.Dial("tcp", inner.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	server, err := inner.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()

	if queued, known := queuedBytes(server); queued || !known {
		t.Fatalf("silent: queued %v known %v, want false true", queued, known)
	}
	if _, err := client.Write([]byte("x")); err != nil {
		t.Fatal(err)
	}
	server.SetReadDeadline(time.Now().Add(-time.Second))
	if _, known := queuedBytes(server); known {
		t.Fatal("known true under an expired read deadline")
	}
	server.SetReadDeadline(time.Time{})
	deadline := time.Now().Add(time.Second)
	for {
		queued, known := queuedBytes(server)
		if !known {
			t.Fatal("known false on a TCP socket")
		}
		if queued {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("written byte never seen")
		}
		runtime.Gosched() // loopback delivery is immediate; this only yields
	}
	b := make([]byte, 1)
	if n, err := server.Read(b); n != 1 || b[0] != 'x' || err != nil {
		t.Fatalf("peek consumed the byte: %d %q %v", n, b[:n], err)
	}
	// After the peer closes, whether its FIN has landed yet or not, nothing
	// is queued and the answer is known.
	client.Close()
	if queued, known := queuedBytes(server); queued || !known {
		t.Fatalf("closed by peer: queued %v known %v, want false true", queued, known)
	}
}
