//go:build linux

package activator

import (
	"context"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// Files Final incomplete: the marker is unclean, and the drain stop says
// so (the drain fails on it).
func TestDrainStopFilesFinalIncomplete(t *testing.T) {
	s, _ := haServiceEntry(t, "shop.example.com")
	writeFiles(t, s.b, s.rt, map[string]string{"a.txt": "x"})
	if err := syscall.Mkfifo(filepath.Join(filesDirOf(s.b, s.rt), "pipe"), 0o600); err != nil {
		t.Skipf("no FIFOs here: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	rel, err := s.a.DrainStop(ctx, s.rt.Host)
	if err != nil || !rel.Marker || rel.Clean {
		t.Fatalf("drain stop: %+v %v, want an unclean marker", rel, err)
	}
}
