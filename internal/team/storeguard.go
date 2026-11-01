package team

import (
	"context"
	"os"
	"path/filepath"
	"time"
)

// withStoreGuard serializes the database commit and the following witness
// write, including replacement handles and processes. The lock file is
// permanent; unlinking it would let another opener lock a different inode.
func (s *Store) withStoreGuard(ctx context.Context, fn func() error) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if s.broken != nil {
		return fail(CodeStaleStore, "store must be reopened after incomplete commit: %v", s.broken)
	}
	f, err := os.OpenFile(s.path+".lock", os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		locked, err := tryStoreLock(f)
		if err != nil {
			return err
		}
		if locked {
			defer unlockStoreFile(f)
			return fn()
		}
		timer := time.NewTimer(10 * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
}

// The database and its lock must have one path even when a caller uses a
// relative path or a symlink. Hard-linked SQLite databases are unsupported.
func canonicalStorePath(path string) (string, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	resolved, err := filepath.EvalSymlinks(abs)
	if err == nil {
		return resolved, nil
	}
	if !os.IsNotExist(err) {
		return "", err
	}
	if _, statErr := os.Lstat(abs); !os.IsNotExist(statErr) {
		return "", err // an existing dangling symlink cannot name a second lock
	}
	dir, err := filepath.EvalSymlinks(filepath.Dir(abs))
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, filepath.Base(abs)), nil
}
