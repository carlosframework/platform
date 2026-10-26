package activator

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/carlosframework/platform/internal/hafresh"
)

// The local release record (region HA, I2): <db>.release.json, written
// beside the database when an HA host is released, and read back at its
// next wake to feed hafresh.DecideKeep. Reading it, statting the database
// and digesting the files tree are Linux-only (ctime); on other systems
// readLocalNow errors, so they never keep a local copy.

// maxRecordBytes bounds a release record read. A real one is well under a
// kilobyte; anything bigger is not a record this box wrote.
const maxRecordBytes = 64 << 10

// recordPath is the host's local release record: <dbPath>.release.json.
func recordPath(p instancePaths, host string) string {
	return p.dbPath + ".release.json"
}

// hostFilesDir is the host's files directory: <dataDir>/<host>, the
// instance directory's <host> on the nested layout.
func hostFilesDir(p instancePaths, host string) string {
	return filepath.Join(p.dataDir, host)
}

// writeReleaseRecord writes rec as the host's local release record,
// durably: a new temporary file in the record's directory (created
// exclusively, so a planted link is never followed), fsynced, renamed over
// the record, and the directory fsynced.
func writeReleaseRecord(p instancePaths, host string, rec hafresh.LocalRecord) error {
	body, err := json.Marshal(rec)
	if err != nil {
		return fmt.Errorf("release record: %w", err)
	}
	return writeFileDurably(recordPath(p, host), body)
}

// writeFileDurably writes body at path as writeReleaseRecord does: a new
// temporary file beside it (created exclusively), fsynced, renamed over
// path, and the directory fsynced.
func writeFileDurably(path string, body []byte) error {
	dir := filepath.Dir(path)
	f, err := os.CreateTemp(dir, ".release-*.tmp")
	if err != nil {
		return fmt.Errorf("release record: %w", err)
	}
	tmp := f.Name()
	ok := false
	defer func() {
		if !ok {
			_ = os.Remove(tmp)
		}
	}()
	if _, err := f.Write(body); err != nil {
		_ = f.Close()
		return fmt.Errorf("release record: %w", err)
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return fmt.Errorf("release record: %w", err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("release record: %w", err)
	}
	if err := os.Rename(tmp, path); err != nil {
		return fmt.Errorf("release record: %w", err)
	}
	ok = true
	d, err := os.Open(dir)
	if err != nil {
		return fmt.Errorf("release record: sync dir: %w", err)
	}
	defer d.Close()
	if err := d.Sync(); err != nil {
		return fmt.Errorf("release record: sync dir: %w", err)
	}
	return nil
}

// readLocalNow reads the host's local state for the keep decision: the
// local release record, the database's identity, whether its -wal is
// absent or empty, and the files tree digest (the files directory and the
// env file). A missing or undecodable record is HaveRecord false, a
// missing database DBExists false; neither is an error. Any other read
// failure is an error, and the caller restores: an error never keeps.
func readLocalNow(p instancePaths, host string) (hafresh.LocalNow, error) {
	var now hafresh.LocalNow
	body, err := readRecordFile(recordPath(p, host))
	switch {
	case errors.Is(err, fs.ErrNotExist):
	case err != nil:
		return hafresh.LocalNow{}, fmt.Errorf("release record: %w", err)
	default:
		var rec hafresh.LocalRecord
		if json.Unmarshal(body, &rec) == nil {
			now.HaveRecord, now.Record = true, rec
		}
	}
	db, err := statFileID(p.dbPath)
	switch {
	case errors.Is(err, fs.ErrNotExist):
	case err != nil:
		return hafresh.LocalNow{}, fmt.Errorf("release record: database: %w", err)
	default:
		now.DBExists, now.DB = true, db
	}
	wal, err := statFileID(p.dbPath + "-wal")
	switch {
	case errors.Is(err, fs.ErrNotExist):
		now.WALEmpty = true
	case err != nil:
		return hafresh.LocalNow{}, fmt.Errorf("release record: wal: %w", err)
	default:
		now.WALEmpty = wal.Size == 0
	}
	if now.TreeDigest, err = treeDigest(hostFilesDir(p, host), p.envFile); err != nil {
		return hafresh.LocalNow{}, fmt.Errorf("release record: files: %w", err)
	}
	return now, nil
}
