package dbdoortest

import (
	"bytes"
	"context"
	"database/sql"
	"os"
	"testing"
	"time"

	"github.com/benbjohnson/litestream"
	lsfile "github.com/benbjohnson/litestream/file"
	"github.com/superfly/ltx"
)

// HideUploads adds to the replica in dir the snapshot of a box that was lost
// at made, numbered past every upload there: a restore starts from it and
// leaves the uploads out (lease.ErrHiddenFiles). Its database holds the first
// batch's rows and one more, and a table named lost.
func HideUploads(t testing.TB, dir string, made time.Time) {
	t.Helper()
	const last, page = 0x32, 4096
	src := Replicate(t, t.TempDir(), 1)
	db, err := sql.Open("sqlite", src)
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.ExecContext(t.Context(), `INSERT INTO t (id, body) VALUES (999, 'a row of the lost box'); CREATE TABLE lost (x);
		PRAGMA wal_checkpoint(TRUNCATE); PRAGMA journal_mode=DELETE`)
	db.Close()
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(src)
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	enc, err := ltx.NewEncoder(&buf)
	if err != nil {
		t.Fatal(err)
	}
	if err := enc.EncodeHeader(ltx.Header{Version: ltx.Version, Flags: ltx.HeaderFlagNoChecksum, PageSize: page,
		Commit: uint32(len(raw) / page), MinTXID: 1, MaxTXID: last, Timestamp: made.UnixMilli()}); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < len(raw)/page; i++ {
		if err := enc.EncodePage(ltx.PageHeader{Pgno: uint32(i + 1)}, raw[i*page:(i+1)*page]); err != nil {
			t.Fatal(err)
		}
	}
	if err := enc.Close(); err != nil {
		t.Fatal(err)
	}
	c := lsfile.NewReplicaClient(dir)
	if _, err := c.WriteLTXFile(context.Background(), litestream.SnapshotLevel, 1, last, &buf); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(c.LTXFilePath(litestream.SnapshotLevel, 1, last), made, made); err != nil {
		t.Fatal(err)
	}
}
