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
// or before, and an error wrapping ErrNoRestorableBackup when AtMoment refuses
// the moment. short says that the copy may leave out changes that had reached the
// bucket (Moment.MayStopShort). The caller holds the prefix's lease, as for
// Restore, unless dbPath is a throwaway that is never replicated from
// (VerifyReplicaAt).
func RestoreAt(ctx context.Context, dbPath, bucket, prefix, region string, at time.Time) (restored, short bool, err error) {
	if at.IsZero() {
		restored, err = Restore(ctx, dbPath, bucket, prefix, region)
		return restored, false, err
	}
	res, err := ResolveReplicaAt(ctx, bucket, prefix, region, at)
	if err != nil {
		return false, false, err
	}
	if err := os.MkdirAll(filepath.Dir(dbPath), 0o700); err != nil {
		return false, false, fmt.Errorf("create %s: %w", filepath.Dir(dbPath), err)
	}
	return restoreAt(ctx, res.Client, dbPath, at)
}

// restoreAt is RestoreAt of the replica client reads.
func restoreAt(ctx context.Context, replica litestream.ReplicaClient, dbPath string, at time.Time) (restored, short bool, err error) {
	opt := litestream.NewRestoreOptions()
	opt.OutputPath = dbPath
	// S3 lists LastModified to the whole second, rounded down, so a bound
	// inside a second would admit a file written later in it. The whole
	// second before keeps it out (dbdoor's restoreOnce, the same rule).
	opt.Timestamp = at.Truncate(time.Second)
	client, short, err := judged(ctx, replica, 0, opt.Timestamp)
	if err != nil {
		return false, false, err
	}
	err = litestream.NewReplicaWithClient(nil, client).Restore(ctx, opt)
	if errors.Is(err, litestream.ErrTxNotAvailable) || errors.Is(err, litestream.ErrNoSnapshots) {
		return false, false, nil
	}
	return err == nil, short, err
}
