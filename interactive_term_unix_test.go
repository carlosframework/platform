//go:build linux || darwin

package main

import (
	"errors"
	"os"
	"testing"
	"time"
)

// TestFdInputStops (fix round 1, P2 2): a Read blocked on a descriptor
// that never closes returns errInputStopped soon after Stop, and leaves
// what is written afterwards unread.
func TestFdInputStops(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { r.Close(); w.Close() })
	in := newInput(r)
	if _, err := w.Write([]byte("ls\r")); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 16)
	if n, err := in.Read(buf); err != nil || string(buf[:n]) != "ls\r" {
		t.Fatalf("Read = %q, %v", buf[:n], err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := in.Read(buf)
		done <- err
	}()
	time.Sleep(50 * time.Millisecond)
	start := time.Now()
	in.Stop()
	select {
	case err := <-done:
		if !errors.Is(err, errInputStopped) {
			t.Fatalf("Read after Stop = %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Read still blocked 2s after Stop")
	}
	if d := time.Since(start); d > time.Second {
		t.Fatalf("Stop took %s", d)
	}
	if _, err := w.Write([]byte("x")); err != nil {
		t.Fatal(err)
	}
	_ = r.SetReadDeadline(time.Now().Add(time.Second))
	if n, err := r.Read(buf); err != nil || string(buf[:n]) != "x" {
		t.Fatalf("after Stop the pipe read %q, %v; want the x nobody took", buf[:n], err)
	}
}
