//go:build !linux

package edge

import (
	"io"
	"net"
	"os"
	"path/filepath"
	"testing"
)

// TestDialConsoleFleetRefusesOffLinux: without SO_PEERCRED no listener is
// proved, so the dial refuses even the edge's own listener and sends
// nothing.
func TestDialConsoleFleetRefusesOffLinux(t *testing.T) {
	dir, err := os.MkdirTemp("", "cfp")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	sock := filepath.Join(dir, "s")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	got := make(chan int, 1)
	go func() {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		b, _ := io.ReadAll(c)
		c.Close()
		got <- len(b)
	}()
	if c, err := dialConsoleFleet(t.Context(), sock, os.Getuid()); err == nil {
		c.Close()
		t.Fatal("a listener was accepted with no way to prove its user")
	}
	if n := <-got; n != 0 {
		t.Fatalf("%d bytes reached the listener", n)
	}
}
