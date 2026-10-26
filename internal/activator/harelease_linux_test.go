//go:build linux

package activator

import (
	"path/filepath"
	"syscall"
	"testing"
)

// r2.8: a final publish that is not complete (here something that is not
// a regular file in the tree) releases with an unclean marker.
func TestReleaseUncleanWhenFinalPublishIncomplete(t *testing.T) {
	s, e := haServiceEntry(t, "shop.example.com")
	writeFiles(t, s.b, s.rt, map[string]string{"a.txt": "x"})
	if err := syscall.Mkfifo(filepath.Join(filesDirOf(s.b, s.rt), "pipe"), 0o600); err != nil {
		t.Skipf("no FIFOs here: %v", err)
	}
	s.stopForTest(e)
	if v := s.lockView(t); !s.stoppedFor(e) || v.Lock.Release == nil || v.Lock.Release.Clean {
		t.Fatalf("want an unclean marker: %+v", v.Lock.Release)
	}
}
