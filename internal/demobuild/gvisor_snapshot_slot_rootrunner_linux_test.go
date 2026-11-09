//go:build linux && rootrunner

package demobuild

import (
	"context"
	"io"
	"net"
	"os"
	"os/signal"
	"syscall"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/execsandbox"
)

func TestRootGVisorSnapshotSlotAdapter(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Fatal("root runner required")
	}
	pin, err := execsandbox.RunscFor("linux-arm64")
	if err != nil {
		t.Fatal(err)
	}
	var verifier execsandbox.RunscVerifier
	// Worker initialization/private modules remain deferred. Slot admission,
	// exclusion, runtime verification and poisoning use the real worker methods.
	w := &Worker{ready: true, family: execsandbox.FamilyGVisor, slots: make(chan struct{}, 1), proof: func(context.Context) error { return verifier.Verify(execsandbox.RunscPath(pin), pin) }}
	ctx, cancel := signal.NotifyContext(t.Context(), syscall.SIGTERM)
	defer cancel()
	path := "/run/carlos-control/task9-slot.sock"
	ln, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	defer os.Remove(path)
	go func() { <-ctx.Done(); ln.Close() }()
	for {
		c, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			t.Fatal(err)
		}
		c.SetDeadline(time.Now().Add(2 * time.Minute))
		release, err := w.AcquireSnapshot(ctx)
		if err != nil {
			c.Write([]byte{0})
			c.Close()
			t.Error("real snapshot slot", err)
			continue
		}
		_, writeErr := c.Write([]byte{1})
		var clean [1]byte
		_, readErr := io.ReadFull(c, clean[:])
		release(writeErr == nil && readErr == nil && clean[0] == 1)
		if writeErr != nil || readErr != nil {
			t.Error("slot release", writeErr, readErr)
		}
		c.Write([]byte{1})
		c.Close()
	}
}
