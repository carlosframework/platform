package objstore

import (
	"context"
	"os"
	"time"

	"github.com/carlosframework/platform/internal/release"
)

// DenyMode is what a store's policies refuse beyond the denies every store
// has.
type DenyMode uint8

const (
	DenyNone DenyMode = iota
	// DenyWrites refuses new uploads: a store past its plan's storage grace
	// (plans 4b).
	DenyWrites
	// DenyAll refuses everything: a store an operator suspended. The
	// objects stay as they are.
	DenyAll
)

// Suspended says since when a store refuses everything. Why is for
// operators, and stays in the console's own records.
type Suspended struct {
	At time.Time `json:"at"`
}

// DenyMode is what the record asks its policies to refuse.
func (r *Record) DenyMode() DenyMode {
	switch {
	case r.Suspended != nil:
		return DenyAll
	case r.WritesDenied != nil:
		return DenyWrites
	}
	return DenyNone
}

// suspendDenies is DenyAll's two statements: the bucket, and its objects.
func suspendDenies(bucketARN string) []policyStatement {
	return []policyStatement{
		{Effect: "Deny", Action: []string{"s3:*"}, Resource: bucketARN},
		{Effect: "Deny", Action: []string{"s3:*"}, Resource: bucketARN + "/*"},
	}
}

// ConvergeSuspension sets (sus non-nil) or clears one provisioned store's
// Suspended and rewrites the policies of its user and its writer to match.
// It mints and deletes no key. The record is written first, as pending, and
// marked done last, so a run that failed in between is done again by the
// next, whichever way that one goes; a store already as asked is left alone.
// A missing record is os.ErrNotExist.
func ConvergeSuspension(ctx context.Context, s release.Store, p Provisioner, acct, app, env string, sus *Suspended) error {
	return release.WithAppMutation(ctx, s, acct, app, "objstore.ConvergeSuspension", func(ctx context.Context) error {
		rec, _, err := GetIn(ctx, s, acct, app, env)
		if err != nil {
			return err
		}
		if rec == nil {
			return os.ErrNotExist
		}
		if (rec.Suspended != nil) != (sus != nil) {
			if rec, err = updateStore(ctx, s, acct, app, env, func(rec *Record) { rec.Suspended, rec.SuspendPending = sus, true }); err != nil {
				return err
			}
		} else if !rec.SuspendPending {
			return nil
		}
		if _, err := claimRawConvergePolicyIn(ctx, s, p, acct, app, env); err != nil {
			return err
		}
		rp, err := storeProvisioner(p, rec, acct, app, env)
		if err != nil {
			return err
		}
		if err := claimRawConvergeWriterIn(ctx, s, rp, acct, app, env, rec.Provisioned.Bucket); err != nil {
			return err
		}
		_, err = updateStore(ctx, s, acct, app, env, func(rec *Record) { rec.SuspendPending = false })
		return err
	})
}
