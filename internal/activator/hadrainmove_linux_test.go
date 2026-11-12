//go:build linux

package activator

import (
	"context"
	"errors"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/hafresh"
	"github.com/carlosframework/platform/internal/hostfiles"
	"github.com/carlosframework/platform/internal/lease"
	"github.com/carlosframework/platform/internal/release"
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
	// Only the tree was incomplete: the files commit and the replica's
	// finalization succeeded, so the marker is finalized and opens at once.
	if m := s.lockView(t).Lock.Release; m == nil || m.Clean || !m.Finalized || !hafresh.MarkerOpensAt(*m, lease.LeaseTTL).IsZero() {
		t.Fatalf("files-only unclean marker %+v: want finalized, open at once", m)
	}
}

// filesCommitFails fails every manifest PUT once armed: refused (nothing
// applied) or lost (applied, the reply lost: a timed-out publication).
type filesCommitFails struct {
	release.Store
	manifest string
	mode     string // "", "refused" or "lost"
}

func (s *filesCommitFails) Put(ctx context.Context, key string, body []byte, match string) (string, error) {
	if key != s.manifest || s.mode == "" {
		return s.Store.Put(ctx, key, body, match)
	}
	if s.mode == "lost" {
		if _, err := s.Store.Put(ctx, key, body, match); err != nil {
			return "", err
		}
		return "", errors.New("applied manifest PUT, reply lost")
	}
	return "", errors.New("manifest PUT refused")
}

// The files-error boundary of finalized (Astra files-only review P2): a
// final files commit that fails or whose outcome is unknown leaves the
// marker unclean and NOT finalized, so it waits a lease term.
func TestDrainStopFilesCommitFailureNotFinalized(t *testing.T) {
	for _, mode := range []string{"refused", "lost"} {
		t.Run(mode, func(t *testing.T) {
			s := haService(t, "shop.example.com")
			store := &filesCommitFails{Store: s.b.FilesStore, manifest: hostfiles.ManifestKey(s.b.filesPrefix(s.rt.Host))}
			s.b.FilesStore = store
			if _, err := s.wakeForTest(context.Background()); err != nil {
				t.Fatalf("wake: %v\nroot was asked:\n%s", err, s.ctl.joined())
			}
			writeFiles(t, s.b, s.rt, map[string]string{"a.txt": "changed after the wake"})
			store.mode = mode
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			rel, _ := s.a.DrainStop(ctx, s.rt.Host)
			if !rel.Marker || rel.Clean {
				t.Fatalf("drain stop: %+v, want an unclean marker", rel)
			}
			m := s.lockView(t).Lock.Release
			if m == nil || m.Clean || m.Finalized || hafresh.MarkerOpensAt(*m, lease.LeaseTTL).IsZero() {
				t.Fatalf("marker %+v: want unclean, not finalized, held a lease term", m)
			}
		})
	}
}
