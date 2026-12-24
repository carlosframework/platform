package lease

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/benbjohnson/litestream"
)

// RestoreAt is Restore of the replica as it was at at: every change that
// had reached the bucket by then. A zero at is Restore, the newest copy.
// restored is false with a nil error when the replica holds nothing from at
// or before. The caller holds the prefix's lease, as for Restore, unless
// dbPath is a throwaway that is never replicated from (VerifyReplicaAt).
func RestoreAt(ctx context.Context, dbPath, bucket, prefix, region string, at time.Time) (bool, error) {
	if at.IsZero() {
		return Restore(ctx, dbPath, bucket, prefix, region)
	}
	res, err := ResolveReplicaAt(ctx, bucket, prefix, region, at)
	if err != nil {
		return false, err
	}
	if err := os.MkdirAll(filepath.Dir(dbPath), 0o700); err != nil {
		return false, fmt.Errorf("create %s: %w", filepath.Dir(dbPath), err)
	}
	opt := litestream.NewRestoreOptions()
	opt.OutputPath = dbPath
	// S3 lists LastModified to the whole second, rounded down, so a bound
	// inside a second would admit a file written later in it. The whole
	// second before keeps it out (dbdoor's restoreOnce, the same rule).
	opt.Timestamp = at.Truncate(time.Second)
	err = litestream.NewReplicaWithClient(nil, res.Client).Restore(ctx, opt)
	if errors.Is(err, litestream.ErrTxNotAvailable) || errors.Is(err, litestream.ErrNoSnapshots) {
		return false, nil
	}
	return err == nil, err
}
