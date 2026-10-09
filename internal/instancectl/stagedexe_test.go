package instancectl

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/cgroup"
	"github.com/carlosframework/platform/internal/release"
)

// The executable mount names the staged build when one is given, and the
// live link (plan 2's layout) when not.
func TestEnsureGenExeAtTargetsTheStagedPath(t *testing.T) {
	s := &Server{ExeRoot: t.TempDir()}
	staged := "/opt/carlos/versions/v2/blog"
	if err := s.ensureGenExeAt(genHost, 7, StagedExe{Path: staged}); err != nil {
		t.Fatal(err)
	}
	if got, err := os.Readlink(filepath.Join(s.ExeRoot, GenKey(genHost, 7), "app")); err != nil || got != staged {
		t.Fatalf("generation 7's exe = %q (%v), want %q", got, err, staged)
	}
	if err := s.ensureGenExeAt(genHost, 8, StagedExe{}); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.Readlink(filepath.Join(s.ExeRoot, GenKey(genHost, 8), "app")); got != "/opt/carlos/live/"+genHost {
		t.Fatalf("generation 8's exe = %q, want the live link", got)
	}
}

// A refused path answers 403 before anything is laid out, and the client
// reports ErrStagedExe, so the swap is abandoned rather than failed.
func TestGenStartRefusesAStagedExeRootCannotVouchFor(t *testing.T) {
	exeRoot := t.TempDir()
	_, sock := serveOnSocket(t, &fakeCtl{}, func(s *Server) {
		s.DropInDir, s.ExeRoot, s.OptDir = t.TempDir(), exeRoot, t.TempDir()
		s.HostApp = func(string) (string, string, error) { return release.OpsAccount, "blog", nil }
	})
	_, err := NewClient(sock).StartGenExe(context.Background(), genHost, 7, cgroup.TierDefault.MemoryMax,
		StagedExe{Path: "/etc/passwd", Version: "v2", Digest: strings.Repeat("0", 64)})
	if !errors.Is(err, ErrStagedExe) {
		t.Fatalf("StartGenExe = %v, want ErrStagedExe", err)
	}
	if _, err := os.Stat(filepath.Join(exeRoot, GenKey(genHost, 7))); !os.IsNotExist(err) {
		t.Fatal("an executable mount was laid out for a refused path")
	}
}

func TestStagedExeWithoutRegistryViewFailsClosed(t *testing.T) {
	s := &Server{OptDir: t.TempDir()}
	err := s.validateStagedExe(genHost, StagedExe{Version: "v2", Digest: strings.Repeat("0", 64)})
	if !errors.Is(err, ErrStagedExe) {
		t.Fatalf("validateStagedExe = %v, want ErrStagedExe", err)
	}
}
