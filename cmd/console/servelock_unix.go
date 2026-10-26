//go:build !windows

package main

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
)

// errServeLockHeld is a lock another process holds: a serving console, or
// an offline hosts-used verb.
var errServeLockHeld = errors.New("held")

// takeServeLock takes the console's serve lock, <db>.serve.lock, exclusive
// and without waiting, and holds it for the life of the process (the kernel
// drops it when the process exits, so it is never stale). `console serve`
// holds it while it serves; the offline hosts-used verbs take it to prove
// the console is stopped. The database's directory is made first, as
// console.Open makes it, so a fresh install takes the lock too. Every
// caller treats any error as a refusal: nothing serves, and no offline verb
// runs, without the lock.
func takeServeLock(db string) (*os.File, error) {
	if dir := filepath.Dir(db); dir != "." && dir != "" {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return nil, err
		}
	}
	f, err := os.OpenFile(db+".serve.lock", os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, errServeLockHeld
		}
		return nil, err
	}
	return f, nil
}
