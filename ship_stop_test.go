package main

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// Final review finding 5: one stop lifecycle covers the probe's cache write,
// an image export and the build. These tests drive it with a cancelled
// parent context in place of the signal and the exit seam in place of
// os.Exit.

// waitStopping waits for the handler to have seen the stop.
func waitStopping(t *testing.T, s *shipStop) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); ; {
		s.mu.Lock()
		stopping := s.stopping
		s.mu.Unlock()
		if stopping {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("the handler never saw the stop")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestShipStopWaitsForOutsideWritersThenRemovesAndExits(t *testing.T) {
	parent, cancel := context.WithCancel(context.Background())
	s := newShipStop(parent)
	t.Cleanup(s.close)
	exited := make(chan int, 1)
	s.exit = func(code int) { exited <- code }
	scratch := filepath.Join(t.TempDir(), "carlos-rootfs-x")
	if err := os.MkdirAll(filepath.Join(scratch, "spool"), 0o700); err != nil {
		t.Fatal(err)
	}
	s.remove(scratch)
	release, ok := s.hold()
	if !ok {
		t.Fatal("a writer could not start before any stop")
	}
	if holdCtx, err := holdShipStop(s.ctx); err != nil {
		t.Fatalf("holdShipStop before the stop: %v", err)
	} else {
		holdCtx()
	}

	cancel() // the stop signal
	waitStopping(t, s)
	select {
	case code := <-exited:
		t.Fatalf("exited %d while a writer was held", code)
	case <-time.After(200 * time.Millisecond):
	}
	if _, err := os.Stat(scratch); err != nil {
		t.Fatalf("the scratch was removed while a writer was held: %v", err)
	}
	if _, ok := s.hold(); ok {
		t.Error("a writer could start after the stop began")
	}
	if _, err := holdShipStop(s.ctx); err == nil {
		t.Error("holdShipStop let a writer start after the stop began")
	}

	release()
	release() // a second release is harmless
	select {
	case code := <-exited:
		if code != 130 {
			t.Errorf("exit code %d, want 130", code)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the handler did not exit once the writer let go")
	}
	if _, err := os.Stat(scratch); !os.IsNotExist(err) {
		t.Errorf("the scratch is still there: %v", err)
	}
}

func TestShipStopDisarmedOrClosedExitsNothing(t *testing.T) {
	parent, cancel := context.WithCancel(context.Background())
	s := newShipStop(parent)
	t.Cleanup(s.close)
	exited := make(chan int, 1)
	s.exit = func(code int) { exited <- code }
	s.disarm()
	cancel()
	if s.ctx.Err() == nil {
		t.Fatal("a disarmed lifecycle's context is not cancelled by the stop")
	}
	select {
	case code := <-exited:
		t.Fatalf("a disarmed handler exited %d", code)
	case <-time.After(200 * time.Millisecond):
	}

	// A normal end: close disarms before it cancels.
	s2 := newShipStop(context.Background())
	s2.exit = func(code int) { exited <- code }
	s2.close()
	select {
	case code := <-exited:
		t.Fatalf("close exited %d", code)
	case <-time.After(200 * time.Millisecond):
	}
	if s2.ctx.Err() == nil {
		t.Error("close left the context live")
	}
}

func TestHoldShipStopWithoutALifecycle(t *testing.T) {
	release, err := holdShipStop(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	release()
	if shipStopFrom(context.Background()) != nil {
		t.Error("a bare context carries a lifecycle")
	}
}
