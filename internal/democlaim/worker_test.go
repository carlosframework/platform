//go:build linux

package democlaim

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func receivedCopy(t *testing.T) string {
	t.Helper()
	source := walFixture(t)
	work := t.TempDir()
	for _, suffix := range []string{"", "-wal"} {
		b, err := os.ReadFile(filepath.Join(source, "source.db"+suffix))
		if err != nil {
			t.Fatal(err)
		}
		if err = os.WriteFile(filepath.Join(work, "snapshot.db"+suffix), b, 0600); err != nil {
			t.Fatal(err)
		}
	}
	return work
}

func TestDemoClaimExportBoundedWorker(t *testing.T) {
	t.Run("checkpointCheckedResult", func(t *testing.T) {
		work := receivedCopy(t)
		if err := RunSnapshotWorkerIn(t.Context(), work); err != nil {
			t.Fatal(err)
		}
		b, err := os.ReadFile(filepath.Join(work, "result.json"))
		if err != nil {
			t.Fatal(err)
		}
		var result Snapshot
		if err = json.Unmarshal(b, &result); err != nil || result.Path != "" || result.SHA256 != fileHash(t, filepath.Join(work, "snapshot.db")) {
			t.Fatalf("result %s: %v", b, err)
		}
		st, err := os.Stat(filepath.Join(work, "snapshot.db"))
		if err != nil || result.Bytes != st.Size() {
			t.Fatal("incorrect byte count", err)
		}
		db, err := sql.Open("sqlite", "file:"+filepath.Join(work, "snapshot.db")+"?mode=ro")
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		var value string
		if err = db.QueryRow("SELECT value FROM items").Scan(&value); err != nil || value != "committed in WAL" {
			t.Fatal(value, err)
		}
	})
	for _, fault := range []string{"cancel", "missing", "symlink", "hardlink", "corrupt", "oversized", "badWAL", "resultExists"} {
		t.Run(fault, func(t *testing.T) {
			work := receivedCopy(t)
			db := filepath.Join(work, "snapshot.db")
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			must := func(err error) {
				t.Helper()
				if err != nil {
					t.Fatal(err)
				}
			}
			switch fault {
			case "cancel":
				cancel()
			case "missing":
				must(os.Remove(db))
			case "symlink":
				must(os.Rename(db, db+".saved"))
				must(os.Symlink(db+".saved", db))
			case "hardlink":
				must(os.Link(db, db+".link"))
			case "corrupt":
				must(os.WriteFile(db, []byte("invalid sqlite"), 0600))
			case "oversized":
				must(os.Truncate(db, MaxSnapshotBytes+1))
			case "badWAL":
				must(os.WriteFile(db+"-wal", []byte("invalid wal"), 0600))
			case "resultExists":
				must(os.WriteFile(filepath.Join(work, "result.json"), []byte("old"), 0600))
			}
			var beforeDB, beforeWAL string
			if fault == "resultExists" {
				beforeDB, beforeWAL = fileHash(t, db), fileHash(t, db+"-wal")
			}
			if err := RunSnapshotWorkerIn(ctx, work); err == nil {
				t.Fatal("unsafe worker succeeded")
			}
			if fault == "resultExists" {
				old, err := os.ReadFile(filepath.Join(work, "result.json"))
				if err != nil || string(old) != "old" || beforeDB != fileHash(t, db) || beforeWAL != fileHash(t, db+"-wal") {
					t.Fatal("stale-result refusal modified files", err)
				}
			}
			if fault != "resultExists" {
				if _, err := os.Stat(filepath.Join(work, "result.json")); !errors.Is(err, os.ErrNotExist) {
					t.Fatal("failed worker published result", err)
				}
			}
		})
	}
}
