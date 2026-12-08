package inferencebox

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
)

// EnsureDeps are EnsureDatabase's seams. Production: the deploy store's
// List, litestream run with its output, ops.CheckRestoredDB, os.Remove and
// the gateway unit's PrivateTmp.
type EnsureDeps struct {
	List    func(ctx context.Context, prefix string) ([]string, error)
	Run     func(ctx context.Context, argv []string) ([]byte, error)
	Check   func(path string) error // ops.CheckRestoredDB
	Remove  func(path string) error // os.Remove; ErrNotExist is success
	TempDir string                  // the unit's PrivateTmp

	dbPath string // tests only; "" is DBPath
}

// EnsureDatabase is serve's first step on the database (§7.1 step 2, D3):
// the one code path that puts a database at DBPath. A database already
// there is left alone: reason "" and no LIST.
//
// When it is absent, it first removes <DBPath>.home, -wal and -shm and
// syncs StateDir (R13): a confirmed file's sidecar would otherwise match a
// restored snapshot of that same file, and the snapshot would serve
// unconfirmed. Any error but "absent" stops here, before the LIST.
//
// Then it lists the replica. A LIST error is returned and nothing is
// created: an empty database on a box whose replica holds data would
// re-apply every credit with no spend against it. No keys is
// ReasonNew, and store.Open creates the database (pending, R2). Keys
// present: litestream restores the replica into a fresh
// <StateDir>/.restore-<hex>.db (litestream wants an absent output, as
// internal/hostbox/restore.go notes), Check proves it, and it is made
// 0600, synced and renamed onto DBPath: ReasonRestored. Any failure
// removes exactly the temp names it made; before the rename it leaves no
// DBPath. (A failed directory sync after the rename is returned too; the
// file it leaves is the checked restore, pending, since the sidecar is
// gone.)
func EnsureDatabase(ctx context.Context, d EnsureDeps, env Env) (reason string, err error) {
	path := d.dbPath
	if path == "" {
		path = DBPath
	}
	if _, err := os.Lstat(path); err == nil {
		return "", nil
	} else if !errors.Is(err, fs.ErrNotExist) {
		return "", fmt.Errorf("inference box: ensure: %w", err)
	}

	// R13: the sidecar goes first, before anything can put a file here.
	stateDir := filepath.Dir(path)
	for _, p := range []string{path + ".home", path + "-wal", path + "-shm"} {
		if err := d.Remove(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return "", refusef(err, msgEnsureRemove, p, err)
		}
	}
	if err := syncDir(stateDir); err != nil {
		return "", refusef(err, msgEnsureRemove, path+".home", err)
	}

	keys, err := d.List(ctx, objectPrefixFor(path))
	if err != nil {
		return "", refusef(err, msgEnsureList, err)
	}
	if len(keys) == 0 {
		return ReasonNew, nil
	}
	if err := restoreInto(ctx, d, env, path); err != nil {
		return "", err
	}
	return ReasonRestored, nil
}

// restoreInto restores the replica to a temp name beside path, checks it
// and renames it onto path. Every failure removes the temp names.
func restoreInto(ctx context.Context, d EnsureDeps, env Env, path string) (err error) {
	cfg, err := os.CreateTemp(d.TempDir, "carlos-inference-restore-*.yml") // 0600
	if err != nil {
		return refusef(err, msgEnsureRestore, err)
	}
	defer os.Remove(cfg.Name())
	_, werr := cfg.WriteString(replicaConfigFor(path, env))
	if cerr := cfg.Close(); werr == nil {
		werr = cerr
	}
	if werr != nil {
		return refusef(werr, msgEnsureRestore, werr)
	}

	tmp, err := tempDBName(filepath.Dir(path), ".restore")
	if err != nil {
		return refusef(err, msgEnsureRestore, err)
	}
	defer func() {
		if err != nil {
			removeTempDB(tmp)
		}
	}()
	out, rerr := d.Run(ctx, []string{LitestreamBin, "restore", "-config", cfg.Name(), "-o", tmp, path})
	if rerr != nil {
		return refusef(rerr, msgEnsureRestore, runDetail(rerr, out))
	}
	if cerr := d.Check(tmp); cerr != nil {
		return refusef(cerr, msgEnsureCheck, cerr)
	}
	// The check opens the copy read-only, which may attach an empty -wal
	// and -shm; neither is part of the restore and neither may stay beside
	// a name that is about to stop existing.
	for _, p := range []string{tmp + "-wal", tmp + "-shm"} {
		if rmErr := os.Remove(p); rmErr != nil && !errors.Is(rmErr, fs.ErrNotExist) {
			return refusef(rmErr, msgEnsureRestore, rmErr)
		}
	}
	if err := os.Chmod(tmp, 0o600); err != nil {
		return refusef(err, msgEnsureRestore, err)
	}
	if err := syncFile(tmp); err != nil {
		return refusef(err, msgEnsureRestore, err)
	}
	if err := os.Rename(tmp, path); err != nil {
		return refusef(err, msgEnsureRestore, err)
	}
	if err := syncDir(filepath.Dir(path)); err != nil {
		return refusef(err, msgEnsureRestore, err)
	}
	return nil
}

func syncFile(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	err = f.Sync()
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return err
}

// syncDir makes the directory's entries durable (a removal, a rename).
// Windows cannot fsync a directory; the gateway runs on Linux only.
func syncDir(dir string) error {
	if runtime.GOOS == "windows" {
		return nil
	}
	return syncFile(dir)
}
