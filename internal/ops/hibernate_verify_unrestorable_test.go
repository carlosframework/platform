package ops

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/benbjohnson/litestream"
	lsfile "github.com/benbjohnson/litestream/file"

	"github.com/carlosframework/platform/internal/dbdoor/dbdoortest"
	"github.com/carlosframework/platform/internal/dbverify"
)

// brokenCopyOf copies the replica in src and removes its chain start:
// every snapshot and every file starting at TXID 1.
func brokenCopyOf(t *testing.T, src string) string {
	t.Helper()
	dst := t.TempDir()
	err := filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, p)
		if d.IsDir() {
			return os.MkdirAll(filepath.Join(dst, rel), 0o700)
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		return os.WriteFile(filepath.Join(dst, rel), b, 0o600)
	})
	if err != nil {
		t.Fatal(err)
	}
	client := lsfile.NewReplicaClient(dst)
	removed, kept := 0, 0
	for level := 0; level <= litestream.SnapshotLevel; level++ {
		itr, err := client.LTXFiles(context.Background(), level, 0, false)
		if err != nil {
			t.Fatal(err)
		}
		for itr.Next() {
			f := itr.Item()
			if level != litestream.SnapshotLevel && f.MinTXID != 1 {
				kept++
				continue
			}
			if err := os.Remove(client.LTXFilePath(level, f.MinTXID, f.MaxTXID)); err != nil {
				t.Fatal(err)
			}
			removed++
		}
		_ = itr.Close()
	}
	if removed == 0 || kept == 0 {
		t.Fatalf("fixture: removed %d, kept %d LTX files; want some of each", removed, kept)
	}
	return dst
}

// A replica whose files survive without their chain start is a failed
// drill, never "no replica yet": the backup is damaged, not absent
// (#2053, review round 1).
func TestVerifyHibernatingFailsABrokenChain(t *testing.T) {
	fx := newDrillFx(t, "broken.example.com")
	fx.replicaFor[fx.prefix("broken.example.com")] = brokenCopyOf(t, fx.replica)
	got := fx.run(context.Background(), fx.drill(), fx.routes("broken.example.com"), nil)
	v, ok := got["broken.example.com"]
	if !ok || v.Result != dbverify.ResultFailed || v.Reason != ReasonRestoreError {
		t.Fatalf("broken chain verdict = %+v (present %v), want failed, %s", v, ok, ReasonRestoreError)
	}
	fx.scratchEmpty()
}

// So is one whose restore would leave newer files out: it restores clean, to
// an older database (#2137).
func TestVerifyHibernatingFailsHiddenFiles(t *testing.T) {
	fx := newDrillFx(t, "hidden.example.com")
	dir := t.TempDir()
	dbdoortest.Replicate(t, dir, 2)
	dbdoortest.HideUploads(t, dir, time.Now().Add(-time.Hour))
	fx.replicaFor[fx.prefix("hidden.example.com")] = dir
	got := fx.run(context.Background(), fx.drill(), fx.routes("hidden.example.com"), nil)
	v, ok := got["hidden.example.com"]
	if !ok || v.Result != dbverify.ResultFailed || v.Reason != ReasonHiddenFiles || !strings.Contains(v.Detail, "numbered below it") {
		t.Fatalf("verdict = %+v (present %v), want failed, %s", v, ok, ReasonHiddenFiles)
	}
	fx.scratchEmpty()
}
