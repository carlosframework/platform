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
	if err := os.MkdirAll(filepath.Dir(db), 0o755); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(db+".serve.lock", os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	return flock(f, syscall.LOCK_EX)
}

// takeDirLock keeps `console restore` and the commands that open the
// database apart: they share the lock of its directory, and restore takes it
// alone. The directory's own, so that no command run as root leaves a lock
// file the console cannot open.
func takeDirLock(db string, alone bool) (*os.File, error) {
	if err := os.MkdirAll(filepath.Dir(db), 0o755); err != nil {
		return nil, err
	}
	f, err := os.Open(filepath.Dir(db))
	if err != nil {
		return nil, err
	}
	if alone {
		return flock(f, syscall.LOCK_EX)
	}
	return flock(f, syscall.LOCK_SH)
}

// flock takes f's lock without waiting, or closes f.
func flock(f *os.File, how int) (*os.File, error) {
	if err := syscall.Flock(int(f.Fd()), how|syscall.LOCK_NB); err != nil {
		f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, errServeLockHeld
		}
		return nil, err
	}
	return f, nil
}
