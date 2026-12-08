package inferencebox

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"

	"github.com/carlosframework/platform/internal/inference/store"
)

// Confirmed reports whether the database at path is one an operator
// confirmed on this box, so it may be replicated: the replicator's gate,
// and the control socket's "pending" (the store's flag, never the
// server's readiness).
//
// An absent database was never created, so it is not confirmed. Otherwise
// it is !pending from plan 1's store.Check, which applies Open's three
// rules (the flag, the sidecar's marker, write_seq against the sidecar's
// seq; R2, R13) read-only and writes neither the flag, the sidecar nor
// write_seq. It never goes through store.Open: a second process's Close
// would rewrite the gateway's sidecar with its own write_seq. An error is
// never a confirmation; callers keep waiting on it.
func Confirmed(ctx context.Context, path string) (bool, error) {
	if _, err := os.Lstat(path); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return false, nil
		}
		return false, fmt.Errorf("inference box: confirmed: %w", err)
	}
	pending, err := store.Check(ctx, path)
	if err != nil {
		return false, err
	}
	return !pending, nil
}
