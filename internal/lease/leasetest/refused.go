package leasetest

import (
	"bytes"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/superfly/ltx"
	_ "modernc.org/sqlite"
)

// PutRefusedBackup puts a backup at loc that a start is refused for, and
// returns its files by key. It is in the root layout: a
// snapshot at 5, and uploads at 4 and 5 that say they were made after it. A
// restore gives a database whose table t holds one row, "kept". When oneBox,
// the uploads go on from one another in one write-ahead log and the snapshot
// was read from its end, as when the box's clock was set back. When not, the
// upload at 4 is of another box's log.
func PutRefusedBackup(t *testing.T, m *VersionedBucket, bucket, loc string, oneBox bool) map[string][]byte {
	t.Helper()
	path := filepath.Join(t.TempDir(), "x.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{`PRAGMA journal_mode=WAL`, `CREATE TABLE t (v TEXT)`, `INSERT INTO t VALUES ('kept')`, `PRAGMA wal_checkpoint(TRUNCATE)`} {
		if _, err := db.ExecContext(t.Context(), q); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	image, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	const page = 4096
	pages := uint32(len(image) / page)
	snapshot := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	files := map[string][]byte{}
	add := func(level int, min, max ltx.TXID, made time.Time, offset, size int64, salt uint32, from uint32) {
		var buf bytes.Buffer
		enc, err := ltx.NewEncoder(&buf)
		if err != nil {
			t.Fatal(err)
		}
		if err := enc.EncodeHeader(ltx.Header{Version: ltx.Version, Flags: ltx.HeaderFlagNoChecksum, PageSize: page, Commit: pages,
			MinTXID: min, MaxTXID: max, Timestamp: made.UnixMilli(), WALOffset: offset, WALSize: size, WALSalt1: salt, WALSalt2: 7}); err != nil {
			t.Fatal(err)
		}
		for n := from; n <= pages; n++ {
			if err := enc.EncodePage(ltx.PageHeader{Pgno: n}, image[(n-1)*page:n*page]); err != nil {
				t.Fatal(err)
			}
		}
		if err := enc.Close(); err != nil {
			t.Fatal(err)
		}
		key := fmt.Sprintf("%s/%04x/%s", loc, level, ltx.FormatFilename(min, max))
		files[key] = buf.Bytes()
		m.Put(bucket, key, buf.Bytes())
	}
	other := uint32(100)
	if !oneBox {
		other = 200
	}
	add(0, 1, 1, snapshot.Add(-time.Hour), 32, 1000, 100, 1)
	add(0, 2, 2, snapshot.Add(-59*time.Minute), 1032, 1000, 100, pages)
	add(0, 3, 3, snapshot.Add(-58*time.Minute), 2032, 1000, 100, pages)
	add(9, 1, 5, snapshot, 32, 5000, 100, 1)
	add(0, 4, 4, snapshot.Add(time.Hour), 3032, 1000, other, pages)
	add(0, 5, 5, snapshot.Add(time.Hour+time.Minute), 4032, 1000, 100, pages)
	return files
}

// LTX is a whole-database file from min to max, made then, whose table t holds
// the one row v.
func LTX(t *testing.T, min, max ltx.TXID, made time.Time, v string) []byte {
	t.Helper()
	path := filepath.Join(t.TempDir(), "x.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{`PRAGMA journal_mode=WAL`, `CREATE TABLE t (v TEXT)`, `INSERT INTO t VALUES ('` + v + `')`, `PRAGMA wal_checkpoint(TRUNCATE)`} {
		if _, err := db.ExecContext(t.Context(), q); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	image, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	const page = 4096
	pages := uint32(len(image) / page)
	var buf bytes.Buffer
	enc, err := ltx.NewEncoder(&buf)
	if err != nil {
		t.Fatal(err)
	}
	if err := enc.EncodeHeader(ltx.Header{Version: ltx.Version, Flags: ltx.HeaderFlagNoChecksum, PageSize: page, Commit: pages,
		MinTXID: min, MaxTXID: max, Timestamp: made.UnixMilli(), WALOffset: 32, WALSize: 5000, WALSalt1: 100, WALSalt2: 7}); err != nil {
		t.Fatal(err)
	}
	for n := uint32(1); n <= pages; n++ {
		if err := enc.EncodePage(ltx.PageHeader{Pgno: n}, image[(n-1)*page:n*page]); err != nil {
			t.Fatal(err)
		}
	}
	if err := enc.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}
