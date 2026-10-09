package instancectl

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/cgroup"
	"github.com/carlosframework/platform/internal/registry"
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

// Root reads the host's account and app from the registry read-only, and
// only while the agent has it open, so it never leaves root-owned WAL files
// the agent cannot use.
func TestRegistryHostAppReadsTheRow(t *testing.T) {
	path := filepath.Join(t.TempDir(), "registry.db")
	// The agent's own handle stays open for the whole test, as it does in
	// production: that is what keeps the -wal and -shm files in place.
	reg, err := registry.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer reg.Close()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO routes (host, kind, account, app, created_at) VALUES ('blog.example.com', 'instance', 'k7xq', 'blog', 1)`); err != nil {
		t.Fatal(err)
	}
	db.Close()
	acct, app, err := registryHostApp(path)("blog.example.com")
	if err != nil || acct != "k7xq" || app != "blog" {
		t.Fatalf("registryHostApp = %q %q %v", acct, app, err)
	}
	if _, _, err := registryHostApp(path)("nobody.example.com"); err == nil {
		t.Fatal("an unknown host was answered")
	}
}

// With the agent's registry closed there are no -wal or -shm files, and
// opening a WAL database would create them, owned by whoever opened it (root
// here). The lookup refuses instead and leaves the directory as it found it.
func TestRegistryHostAppCreatesNothingBesideTheDatabase(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "registry.db")
	reg, err := registry.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	reg.Close()
	before, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := registryHostApp(path)("blog.example.com"); err == nil {
		t.Fatal("a registry the agent does not hold open was read")
	}
	after, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(after) != len(before) {
		t.Fatalf("the lookup changed %s: %d entries before, %d after", dir, len(before), len(after))
	}
	if _, _, err := registryHostApp(filepath.Join(dir, "nope.db"))("blog.example.com"); err == nil {
		t.Fatal("a missing registry was read")
	}
	if _, err := os.Stat(filepath.Join(dir, "nope.db")); !os.IsNotExist(err) {
		t.Fatal("the lookup created a registry file")
	}
}
