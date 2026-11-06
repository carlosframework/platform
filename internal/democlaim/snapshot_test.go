//go:build linux

package democlaim

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/binary"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/benbjohnson/litestream"
	"golang.org/x/sys/unix"
	_ "modernc.org/sqlite"
)

func walFixture(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	db, e := sql.Open("sqlite", filepath.Join(dir, "source.db"))
	if e != nil {
		t.Fatal(e)
	}
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { db.Close() })
	for _, q := range []string{"PRAGMA journal_mode=WAL", "PRAGMA wal_autocheckpoint=0", "CREATE TABLE items(value TEXT)", "PRAGMA wal_checkpoint(TRUNCATE)", "INSERT INTO items VALUES ('committed in WAL')"} {
		if _, e = db.Exec(q); e != nil {
			t.Fatal(e)
		}
	}
	return dir
}

func fileHash(t *testing.T, p string) string {
	t.Helper()
	b, e := os.ReadFile(p)
	if e != nil {
		t.Fatal(e)
	}
	return fmt.Sprintf("%x", sha256.Sum256(b))
}

func TestDemoClaimSnapshotWAL(t *testing.T) {
	t.Run("committedWALOnlyRowAndSourceHashes", func(t *testing.T) {
		dir := walFixture(t)
		dbHash, walHash := fileHash(t, filepath.Join(dir, "source.db")), fileHash(t, filepath.Join(dir, "source.db-wal"))
		s, e := ExportSQLite(t.Context(), dir, "source.db", t.TempDir())
		if e != nil {
			t.Fatal(e)
		}
		if s.SHA256 != fileHash(t, s.Path) || s.Bytes <= 0 || s.Bytes > MaxSnapshotBytes {
			t.Fatalf("bad snapshot: %+v", s)
		}
		db, e := sql.Open("sqlite", "file:"+s.Path+"?mode=ro")
		if e != nil {
			t.Fatal(e)
		}
		defer db.Close()
		var v string
		if e = db.QueryRow("SELECT value FROM items").Scan(&v); e != nil || v != "committed in WAL" {
			t.Fatalf("row=%q err=%v", v, e)
		}
		if dbHash != fileHash(t, filepath.Join(dir, "source.db")) || walHash != fileHash(t, filepath.Join(dir, "source.db-wal")) {
			t.Fatal("source altered")
		}
	})
	for _, fault := range []string{"missingDBEvenWithPendingMarker", "symlink", "directorySymlink", "hardlink", "nonregular", "corrupt", "over256MiB", "walHardlink", "walSymlink", "combinedOversize"} {
		t.Run(fault, func(t *testing.T) {
			dir := t.TempDir()
			scratch := t.TempDir()
			base := filepath.Join(dir, "source.db")
			must := func(e error) {
				t.Helper()
				if e != nil {
					t.Fatal(e)
				}
			}
			switch fault {
			case "missingDBEvenWithPendingMarker":
				must(os.WriteFile(base+".demo-init-pending", []byte("pending"), 0600))
			case "symlink":
				must(os.WriteFile(filepath.Join(dir, "target"), []byte("private"), 0600))
				must(os.Symlink("target", base))
			case "directorySymlink":
				real := t.TempDir()
				must(os.WriteFile(filepath.Join(real, "source.db"), []byte("private"), 0600))
				must(os.Symlink(real, filepath.Join(dir, "link")))
				dir = filepath.Join(dir, "link")
			case "nonregular":
				must(unix.Mkfifo(base, 0600))
			default:
				must(os.WriteFile(base, []byte("not sqlite"), 0600))
				if fault == "hardlink" {
					must(os.Link(base, base+".other"))
				}
				if fault == "over256MiB" {
					must(os.Truncate(base, MaxSnapshotBytes+1))
				}
				if fault == "walHardlink" {
					must(os.Link(base, base+"-wal"))
				}
				if fault == "walSymlink" {
					must(os.Symlink(base, base+"-wal"))
				}
				if fault == "combinedOversize" {
					must(os.Truncate(base, MaxSnapshotBytes))
					must(os.WriteFile(base+"-wal", []byte("wal"), 0600))
				}
			}
			if s, e := ExportSQLite(t.Context(), dir, "source.db", scratch); e == nil || s.Path != "" {
				t.Fatalf("unsafe snapshot %+v %v", s, e)
			}
			entries, e := os.ReadDir(scratch)
			must(e)
			if len(entries) != 0 {
				t.Fatal("failed export left scratch")
			}
		})
	}
}

func TestDemoClaimExportBounded(t *testing.T) {
	t.Run("corruptWALHeaderCannotDisappear", func(t *testing.T) {
		dir := walFixture(t)
		p := filepath.Join(dir, "source.db-wal")
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		b[24] ^= 1
		if err = os.WriteFile(p, b, 0600); err != nil {
			t.Fatal(err)
		}
		if _, err = ExportSQLite(t.Context(), dir, "source.db", t.TempDir()); err == nil {
			t.Fatal("corrupt WAL silently discarded")
		}
	})
	t.Run("hugeWALPage", func(t *testing.T) {
		dir := walFixture(t)
		p := filepath.Join(dir, "source.db-wal")
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		binary.BigEndian.PutUint32(b[32:36], 0x7fffffff)
		// Keep this frame valid so the page bound, not recovery, rejects it.
		var order binary.ByteOrder = binary.LittleEndian
		if binary.BigEndian.Uint32(b[:4]) == 0x377f0683 {
			order = binary.BigEndian
		}
		s0, s1 := binary.BigEndian.Uint32(b[24:28]), binary.BigEndian.Uint32(b[28:32])
		s0, s1 = litestream.WALChecksum(order, s0, s1, b[32:40])
		s0, s1 = litestream.WALChecksum(order, s0, s1, b[56:])
		binary.BigEndian.PutUint32(b[48:52], s0)
		binary.BigEndian.PutUint32(b[52:56], s1)
		if err = os.WriteFile(p, b, 0600); err != nil {
			t.Fatal(err)
		}
		if _, err = ExportSQLite(t.Context(), dir, "source.db", t.TempDir()); err == nil {
			t.Fatal("huge WAL page accepted")
		}
	})
	t.Run("cancelRemovesScratch", func(t *testing.T) {
		dir := walFixture(t)
		scratch := t.TempDir()
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		if _, e := ExportSQLite(ctx, dir, "source.db", scratch); e == nil {
			t.Fatal("cancel ignored")
		}
		entries, e := os.ReadDir(scratch)
		if e != nil || len(entries) != 0 {
			t.Fatalf("scratch: %v %v", entries, e)
		}
	})
	t.Run("sourceChanged", func(t *testing.T) {
		dir := walFixture(t)
		s, e := OpenSource(dir, "source.db")
		if e != nil {
			t.Fatal(e)
		}
		defer s.Close()
		if e = os.Truncate(filepath.Join(dir, "source.db"), 1); e != nil {
			t.Fatal(e)
		}
		if e = s.VerifyUnchanged(); e == nil {
			t.Fatal("changed source accepted")
		}
	})
}

func TestDemoClaimSnapshotWALRecoveryPrefix(t *testing.T) {
	for _, tail := range []string{"reused", "torn", "checksum", "uncommitted", "corruptHeader"} {
		t.Run(tail, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "source.db")
			db, err := sql.Open("sqlite", path)
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			db.SetMaxOpenConns(1)
			exec := func(q string) {
				t.Helper()
				if _, err := db.Exec(q); err != nil {
					t.Fatal(err)
				}
			}
			for _, q := range []string{"PRAGMA journal_mode=WAL", "PRAGMA wal_autocheckpoint=0", "CREATE TABLE items(value TEXT)", "PRAGMA wal_checkpoint(TRUNCATE)", "INSERT INTO items VALUES ('first')", "INSERT INTO items VALUES ('second')", "INSERT INTO items VALUES ('third')", "PRAGMA wal_checkpoint(FULL)", "INSERT INTO items VALUES ('latest')"} {
				exec(q)
			}
			wal, err := os.ReadFile(path + "-wal")
			if err != nil {
				t.Fatal(err)
			}
			frameBytes := int(binary.BigEndian.Uint32(wal[8:12])) + 24
			prefix := 32 + frameBytes
			if len(wal) < prefix+frameBytes || bytes.Equal(wal[16:24], wal[prefix+8:prefix+16]) {
				t.Fatal("fixture lacks reused stale-salt tail")
			}
			switch tail {
			case "torn":
				wal = append(wal[:prefix], wal[32:32+frameBytes/2]...)
			case "checksum":
				wal = append(wal[:prefix], wal[32:prefix]...)
				// Invalid frames must not trigger the valid-prefix page bound.
				binary.BigEndian.PutUint32(wal[prefix:prefix+4], 0x7fffffff)
			case "uncommitted":
				wal = append(wal[:prefix], wal[32:prefix]...)
				binary.BigEndian.PutUint32(wal[prefix+4:prefix+8], 0)
				wal[len(wal)-1] ^= 1
				var order binary.ByteOrder = binary.LittleEndian
				if binary.BigEndian.Uint32(wal[:4]) == 0x377f0683 {
					order = binary.BigEndian
				}
				s0, s1 := binary.BigEndian.Uint32(wal[48:52]), binary.BigEndian.Uint32(wal[52:56])
				s0, s1 = litestream.WALChecksum(order, s0, s1, wal[prefix:prefix+8])
				s0, s1 = litestream.WALChecksum(order, s0, s1, wal[prefix+24:])
				binary.BigEndian.PutUint32(wal[prefix+16:prefix+20], s0)
				binary.BigEndian.PutUint32(wal[prefix+20:prefix+24], s1)
			case "corruptHeader":
				wal[24] ^= 1
			}
			if err := os.WriteFile(path+"-wal", wal, 0600); err != nil {
				t.Fatal(err)
			}
			beforeDB, beforeWAL := fileHash(t, path), fileHash(t, path+"-wal")
			s, err := ExportSQLite(t.Context(), dir, "source.db", t.TempDir())
			if tail == "corruptHeader" {
				if err == nil {
					t.Fatal("corrupt WAL header accepted")
				}
				return
			}
			if err != nil {
				t.Fatal("recoverable WAL refused:", err)
			}
			out, err := sql.Open("sqlite", "file:"+s.Path+"?mode=ro")
			if err != nil {
				t.Fatal(err)
			}
			defer out.Close()
			var rows string
			if err := out.QueryRow("SELECT group_concat(value, ',') FROM items").Scan(&rows); err != nil || rows != "first,second,third,latest" {
				t.Fatalf("committed rows=%q err=%v", rows, err)
			}
			if beforeDB != fileHash(t, path) || beforeWAL != fileHash(t, path+"-wal") {
				t.Fatal("source modified")
			}
		})
	}
}
