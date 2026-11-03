// rootfsdb.go is D7 of rootfs apps Plan 3 (Task 7, Astra R1 finding 8):
// the empty SQLite database a rootfs instance's first boot gets at
// CARLOS_DB. A binary app creates its database when it boots; a rootfs app
// whose data lives elsewhere never does, and litestream replicates nothing
// for a file that does not exist, so after its first serve the row would
// read as "served, no database, no replica" and every restart would be
// refused (errRootfsReplicaMissing). An app that does use SQLite opens an
// existing, empty database: WAL mode, the default page size, no tables.
package activator

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"sync"

	"github.com/carlosframework/platform/internal/instancefs"
	"github.com/carlosframework/platform/internal/registry"

	_ "modernc.org/sqlite"
)

// rootfsDBTemp is the placeholder's name in the instance directory until
// it is renamed onto the database's own name.
const rootfsDBTemp = ".carlos-db-placeholder.tmp"

// errRootfsDBTaken: something is already at the database's name, though
// Restore saw none. Whatever it is, it is left as it is.
var errRootfsDBTaken = errors.New("activator: something is already at the instance's database path; it was left as it is")

// errRootfsDBChanged: the placeholder written into the instance directory
// is no longer the file or the bytes the agent wrote.
var errRootfsDBChanged = errors.New("activator: the placeholder database was replaced in the instance directory")

var (
	emptyDBOnce  sync.Once
	emptyDBBytes []byte
	emptyDBErr   error
)

// emptySQLiteDB is an empty SQLite database's bytes, built once per
// process in a private temporary directory the agent owns: sql.Open, a
// busy_timeout, journal_mode=WAL (which writes page 1), Close, read,
// remove. The SQLite driver only ever opens this private copy, never a
// path in a tenant-writable directory.
func emptySQLiteDB() ([]byte, error) {
	emptyDBOnce.Do(func() { emptyDBBytes, emptyDBErr = buildEmptySQLiteDB() })
	return emptyDBBytes, emptyDBErr
}

func buildEmptySQLiteDB() ([]byte, error) {
	dir, err := os.MkdirTemp("", "carlos-empty-db-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, "empty.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	var mode string
	_, err = db.Exec("PRAGMA busy_timeout=5000")
	if err == nil {
		err = db.QueryRow("PRAGMA journal_mode=WAL").Scan(&mode)
	}
	if cerr := db.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return nil, fmt.Errorf("activator: build an empty database: %w", err)
	}
	if mode != "wal" {
		return nil, fmt.Errorf("activator: build an empty database: journal mode %q, not wal", mode)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	if len(raw) == 0 {
		return nil, errors.New("activator: build an empty database: SQLite wrote nothing")
	}
	return raw, nil
}

// PlaceRootfsDB places a rootfs first boot's empty database at the row's
// nested database path (the CARLOS_DB the web process gets), under the
// wake's lease, before anything runs (Plan 3 Task 7, D7).
//
// The instance directory is the tenant uid's to write, so the file is
// written as placeSeed writes one: emptySQLiteDB's bytes to rootfsDBTemp
// through instancefs.OpenBeneath (O_CREATE|O_EXCL, 0600), synced, then
// pinned by identity: reopened beneath the directory and refused unless it
// is the same file with the same bytes, still the entry at the temp name,
// then renamed onto the database's name with RENAME_NOREPLACE, so there is
// no check-then-rename window [pf 8.6]. EEXIST means something is at the
// base name, which Restore did not see: whatever it is, of any kind, is
// left alone, never overwritten, and the refusal is logged. The temp name
// is removed on every path.
func (b *ExecBackend) PlaceRootfsDB(ctx context.Context, rt registry.Route) error {
	if !rt.Rootfs() {
		return fmt.Errorf("%s: a placeholder database is only for a rootfs instance", rt.Host)
	}
	return b.placeEmptyDB(ctx, rt)
}

// placeEmptyDB shares the no-replacement placeholder placement with demo first boot.
func (b *ExecBackend) placeEmptyDB(ctx context.Context, rt registry.Route) error {
	p := b.pathsFor(rt)
	if p.layout != LayoutNested {
		return fmt.Errorf("%s: a rootfs database is placed only in a nested instance directory, and this row is %s", rt.Host, p.layout)
	}
	dir, base, err := splitDBPath(p.dbPath)
	if err != nil {
		return err
	}
	want, err := emptySQLiteDB()
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	// The instance directory, as prepare makes it before a start.
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	_ = instancefs.RemoveAllBeneath(dir, rootfsDBTemp) // a crashed attempt's
	defer func() { _ = instancefs.RemoveAllBeneath(dir, rootfsDBTemp) }()
	wrote, err := writeBeneathExcl(dir, rootfsDBTemp, want)
	if err != nil {
		return err
	}
	f, err := openSameFile(dir, rootfsDBTemp, wrote)
	if err != nil {
		return fmt.Errorf("%s: %w: %v", rt.Host, errRootfsDBChanged, err)
	}
	got, rerr := io.ReadAll(io.LimitReader(f, int64(len(want))+1))
	f.Close()
	if rerr != nil {
		return rerr
	}
	if !bytes.Equal(got, want) {
		return fmt.Errorf("%s: %w", rt.Host, errRootfsDBChanged)
	}
	if err := sameFileAt(dir, rootfsDBTemp, wrote); err != nil {
		return fmt.Errorf("%s: %w: %v", rt.Host, errRootfsDBChanged, err)
	}
	if err := instancefs.RenameBetweenNoReplace(dir, rootfsDBTemp, dir, base); err != nil {
		if errors.Is(err, fs.ErrExist) {
			log.Printf("activator: %s: not placing the first database: %s is already taken (left as it is)", rt.Host, base)
			return fmt.Errorf("%s: %w", rt.Host, errRootfsDBTaken)
		}
		return err
	}
	if err := sameFileAt(dir, base, wrote); err != nil {
		// What was renamed is not the file this wrote: the temp name was
		// replaced after the last check. What is there now came from the
		// directory's other writer, as a file placed at the name directly
		// would have, so it is left as it is and never taken for ours.
		log.Printf("activator: %s: the first database at %s is not the one placed (left as it is)", rt.Host, base)
		return fmt.Errorf("%s: %w: %v", rt.Host, errRootfsDBChanged, err)
	}
	return nil
}

// writeBeneathExcl creates dir/name beneath dir (O_EXCL, 0600), writes
// data, syncs it, and returns the identity of the file it wrote.
func writeBeneathExcl(dir, name string, data []byte) (os.FileInfo, error) {
	f, err := instancefs.OpenBeneath(dir, name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, err
	}
	_, werr := f.Write(data)
	serr := f.Sync()
	fi, iderr := f.Stat()
	cerr := f.Close()
	if err := errors.Join(werr, serr, iderr, cerr); err != nil {
		return nil, err
	}
	return fi, nil
}
