//go:build linux

package hostbox

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestTypedParkerMovesExactFileAndSymlinkWithoutFollowing(t *testing.T) {
	root := t.TempDir()
	data := filepath.Join(root, "data")
	if err := os.Mkdir(data, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(data, "db"), []byte("db"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("db", filepath.Join(data, "live")); err != nil {
		t.Fatal(err)
	}
	p := TypedParker{Roots: map[string]string{"data": data}, ParkedRoot: root, Incarnation: "inc", Host: "shop.example", Retirement: "ret"}
	file, err := p.CaptureArtifact("data", "db", "owner", ArtifactPath)
	if err != nil {
		t.Fatal(err)
	}
	link, err := p.CaptureArtifact("data", "live", "owner", ArtifactLiveLink)
	if err != nil {
		t.Fatal(err)
	}
	if file.Ino == link.Ino || file.Type == link.Type {
		t.Fatal("capture followed symlink")
	}
	if err := p.Park(context.Background(), "ignored", file); err != nil {
		t.Fatal(err)
	}
	if err := p.Park(context.Background(), "ignored", link); err != nil {
		t.Fatal(err)
	}
	parked := filepath.Join(root, ".parked", "inc", "shop.example", "ret", "data")
	if got, err := os.Readlink(filepath.Join(parked, "live")); err != nil || got != "db" {
		t.Fatalf("parked symlink=%q err=%v", got, err)
	}
	// Missing source replay accepts only the exact recorded destination inode.
	if err := p.Park(context.Background(), "ignored", file); err != nil {
		t.Fatalf("idempotent replay: %v", err)
	}
}

func TestTypedParkerRefusesSuccessorAndSymlinkIntermediate(t *testing.T) {
	root := t.TempDir()
	data := filepath.Join(root, "data")
	other := filepath.Join(root, "other")
	os.Mkdir(data, 0o700)
	os.Mkdir(other, 0o700)
	if err := os.WriteFile(filepath.Join(data, "db"), []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	p := TypedParker{Roots: map[string]string{"data": data}, ParkedRoot: root, Incarnation: "inc", Host: "shop.example", Retirement: "ret"}
	a, err := p.CaptureArtifact("data", "db", "owner", ArtifactPath)
	if err != nil {
		t.Fatal(err)
	}
	held, err := os.Open(filepath.Join(data, "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()
	if err := os.Remove(filepath.Join(data, "db")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(data, "db"), []byte("successor"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := p.Park(context.Background(), "ignored", a); !errors.Is(err, ErrChanged) {
		t.Fatalf("successor error=%v", err)
	}
	if err := os.Symlink(other, filepath.Join(data, "escape")); err != nil {
		t.Fatal(err)
	}
	if _, err := p.CaptureArtifact("data", "escape/file", "owner", ArtifactPath); err == nil {
		t.Fatal("symlink intermediate accepted")
	}
}

func TestTypedParkerNoReplacePreservesExistingDestination(t *testing.T) {
	root := t.TempDir()
	data := filepath.Join(root, "data")
	dest := filepath.Join(root, ".parked", "inc", "shop.example", "ret", "data")
	os.Mkdir(data, 0o700)
	os.MkdirAll(dest, 0o700)
	os.WriteFile(filepath.Join(data, "db"), []byte("old"), 0o600)
	os.WriteFile(filepath.Join(dest, "db"), []byte("occupied"), 0o600)
	p := TypedParker{Roots: map[string]string{"data": data}, ParkedRoot: root, Incarnation: "inc", Host: "shop.example", Retirement: "ret"}
	a, err := p.CaptureArtifact("data", "db", "owner", ArtifactPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Park(context.Background(), "ignored", a); !errors.Is(err, ErrChanged) {
		t.Fatalf("error=%v", err)
	}
	if string(mustReadTyped(t, filepath.Join(data, "db"))) != "old" || string(mustReadTyped(t, filepath.Join(dest, "db"))) != "occupied" {
		t.Fatal("no-replace modified source or destination")
	}
}

func TestTypedParkerRetryAfterRenameFsyncFailureSyncsBothParents(t *testing.T) {
	root := t.TempDir()
	data := filepath.Join(root, "data")
	os.Mkdir(data, 0o700)
	os.WriteFile(filepath.Join(data, "db"), []byte("old"), 0o600)
	calls := 0
	p := TypedParker{Roots: map[string]string{"data": data}, ParkedRoot: root, Incarnation: "inc", Host: "shop.example", Retirement: "ret", syncParents: func(a, b int) error {
		calls++
		if calls == 1 {
			return errors.New("injected fsync failure")
		}
		return syncFDs(a, b)
	}}
	a, err := p.CaptureArtifact("data", "db", "owner", ArtifactPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Park(context.Background(), "ignored", a); err == nil {
		t.Fatal("first park did not report fsync failure")
	}
	if _, err := os.Stat(filepath.Join(data, "db")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("rename did not happen: %v", err)
	}
	if err := p.Park(context.Background(), "ignored", a); err != nil {
		t.Fatalf("retry: %v", err)
	}
	if calls != 2 {
		t.Fatalf("sync calls=%d, want initial and replay", calls)
	}
}
