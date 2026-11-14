//go:build linux

package lease_test

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/carlosframework/platform/internal/lease"
	leasetest "github.com/carlosframework/platform/internal/lease/locktest"
)

// openDBFiles counts this process's open file descriptors on the database
// at path and its -wal and -shm files: litestream's DB.init opens the
// database (sql.DB and a long-running descriptor), its Close closes them.
func openDBFiles(t *testing.T, path string) int {
	t.Helper()
	fds, err := os.ReadDir("/proc/self/fd")
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, fd := range fds {
		target, err := os.Readlink(filepath.Join("/proc/self/fd", fd.Name()))
		if err != nil {
			continue // closed since the listing
		}
		if target == path || target == path+"-wal" || target == path+"-shm" {
			n++
		}
	}
	return n
}

// replicating is a non-HA replicator of a fresh database on prefix, its
// first sync shipped.
func replicating(t *testing.T, fx *leasetest.LockFixture, prefix string) (*lease.Replicator, string) {
	t.Helper()
	h, err := lease.Acquire(ctx, fx.Bucket, prefix, "")
	if err != nil {
		t.Fatal(err)
	}
	dbPath := tempDB(t)
	r, err := h.Replicate(ctx, dbPath, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { r.Abandon(ctx) })
	if err := r.SyncAndWait(ctx); err != nil {
		t.Fatalf("first sync: %v", err)
	}
	return r, dbPath
}

// M1 review Astra P2-1: a non-HA teardown is terminal. Once a Close or an
// Abandon has torn the replicator down, a later Close or CloseProven
// answers ErrSpent before any sync: it makes no request to the bucket and
// reopens nothing (litestream's DB.init would reopen a closed database,
// which no later Close would close).
func TestTeardownIsTerminal(t *testing.T) {
	for _, tc := range []struct {
		name  string
		first func(*lease.Replicator) error
		again func(*lease.Replicator) error
	}{
		{"close then close", func(r *lease.Replicator) error { return r.Close(ctx) }, func(r *lease.Replicator) error { return r.Close(ctx) }},
		{"close then close proven", func(r *lease.Replicator) error { return r.Close(ctx) }, func(r *lease.Replicator) error { return r.CloseProven(ctx) }},
		{"abandon then close", func(r *lease.Replicator) error { r.Abandon(ctx); return nil }, func(r *lease.Replicator) error { return r.Close(ctx) }},
		{"abandon then close proven", func(r *lease.Replicator) error { r.Abandon(ctx); return nil }, func(r *lease.Replicator) error { return r.CloseProven(ctx) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fx := leasetest.NewLockFixture(t)
			r, dbPath := replicating(t, fx, "instances/terminal.example.com")
			if err := tc.first(r); err != nil {
				t.Fatalf("first teardown: %v", err)
			}
			if n := openDBFiles(t, dbPath); n != 0 {
				t.Fatalf("the first teardown left %d descriptors on the database open", n)
			}
			before := len(fx.Requests())
			err := tc.again(r)
			reqs, open := fx.Requests()[before:], openDBFiles(t, dbPath)
			if !errors.Is(err, lease.ErrSpent) || len(reqs) != 0 || open != 0 {
				t.Fatalf("a call after the teardown = %v, made requests %v, left %d descriptors on the database open; want ErrSpent, none and none", err, reqs, open)
			}
		})
	}
}
