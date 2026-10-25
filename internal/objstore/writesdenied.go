package objstore

import (
	"context"
	"errors"
	"fmt"
	"os"

	"github.com/carlosframework/platform/internal/release"
)

// SetWritesDenied sets (wd non-nil) or clears (nil) one store's
// WritesDenied, leaving every other field as it is (plans 4b). It writes
// the record only; the policy changes on the next grant walk, which the
// caller runs. A missing record is os.ErrNotExist.
func SetWritesDenied(ctx context.Context, s release.Store, acct, app, env string, wd *WritesDenied) (*Record, error) {
	return updateStore(ctx, s, acct, app, env, func(rec *Record) { rec.WritesDenied = wd })
}

// SetWritesDenyApplied records what the last successful grant wrote for
// WritesDenied.
func SetWritesDenyApplied(ctx context.Context, s release.Store, acct, app, env string, applied bool) (*Record, error) {
	return updateStore(ctx, s, acct, app, env, func(rec *Record) { rec.WritesDenyApplied = &applied })
}

// updateStore applies change to one store's record under CAS, three tries.
func updateStore(ctx context.Context, s release.Store, acct, app, env string, change func(*Record)) (*Record, error) {
	for attempt := 0; attempt < 3; attempt++ {
		rec, etag, err := GetIn(ctx, s, acct, app, env)
		if err != nil {
			return nil, err
		}
		if rec == nil {
			return nil, os.ErrNotExist
		}
		change(rec)
		if _, err := PutIn(ctx, s, acct, app, env, rec, etag); err != nil {
			if errors.Is(err, release.ErrCASConflict) {
				continue
			}
			return nil, err
		}
		return rec, nil
	}
	return nil, fmt.Errorf("objstore: %s: lost the write race three times", KeyIn(acct, app, env))
}
