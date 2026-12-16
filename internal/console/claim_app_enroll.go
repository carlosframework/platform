package console

import (
	"context"
	"errors"
	"fmt"
	"os"

	"github.com/carlosframework/platform/internal/apppolicy"
)

// policyWriterRefused is a create that could not take the policy writer
// holding its clear needs: ref is the lease refusal the door answers.
type policyWriterRefused struct{ ref *doorRefusal }

func (e policyWriterRefused) Error() string {
	return "console: policy writer refused: " + e.ref.Msg
}

// createClaimAppRow inserts a new app's SQL row through insert. Flag-off it is
// insert on the store, after the create-time clear below.
//
// Enabled, the armed gate refuses an apps row nobody holds a permit for, and a
// permit is derived from canonical admission, so the order is reversed: the
// bucket CAS reserves the canonical identity first (EnrollNewApp is idempotent
// for an open admission, so a racer in this or another console converges on
// the same app_id), then one app mutation of that identity inserts the row and
// binds app_id in the same permitted view. A refused enrollment (a foreign
// operation, a name that is not free) leaves no SQL row. A lost SQL race
// reports created false and binds nothing; the open admission is the winner's.
//
// The row is inserted only once no earlier app's policy is left at the name's
// key (#328, #329; spec §3). The key is read first, and an error reading it is
// errAppPolicyClear in every mode (fail closed). Confirmed absence needs no
// clear, so the create takes no policyLock and no writer holding and inserts
// as it did before the clear existed: a lost policy lease (a crashed console,
// or a release denied by the region-host s3:DeleteObject Deny) never blocks
// the create of a name without a policy. Nothing can write a policy for the
// name between that read and the insert: the policy door writes only for the
// live app it found at its start, checked again under the app's policy lock
// right before it writes (policyStillTheApp), and every path that frees a
// name holds that lock and counts the change (apppolicy_names.go), so a write
// admitted for an earlier app of the name is refused rather than landing on
// this one. A concurrent create of the name still loses at the unique insert.
//
// A present object is cleared inside policy publication's exclusion: the
// app's policyLock, held until the insert has returned, and a live writer
// holding (Astra plan R4-1). The policy door and the re-sign take the same
// lock, so the recheck of the name under it sees any row a racing create
// inserted, and a policy granted to that winner is never cleared on this
// create's stale check. A writer refusal is policyWriterRefused, before any
// enrollment, delete or insert; a failed clear is errAppPolicyClear and
// inserts nothing.
func (s *Server) createClaimAppRow(ctx context.Context, acct *Account, app string, insert func(*Store) (bool, error)) (bool, error) {
	present, err := s.appPolicyPresent(ctx, acct, app)
	if err != nil {
		return false, err
	}
	if !present {
		return s.insertClaimAppRow(ctx, acct, app, insert, nil)
	}
	mu := s.policyLock(acct.ID, app)
	mu.Lock()
	defer mu.Unlock()
	hold, ref := s.policyWriter(ctx)
	if ref != nil {
		return false, policyWriterRefused{ref}
	}
	return s.insertClaimAppRow(ctx, acct, app, insert, func(ctx context.Context) (bool, error) {
		return s.clearForCreate(ctx, acct, app, hold)
	})
}

// insertClaimAppRow is createClaimAppRow's insert in either mode. clear, when
// set, runs right before the insert (under claims after the enrollment, with
// the enrollment context, whose identity is what mutationAppID answers before
// the row exists, so the boundary admits the app-scoped delete); a refusal or
// a name no longer free inserts nothing.
func (s *Server) insertClaimAppRow(ctx context.Context, acct *Account, app string, insert func(*Store) (bool, error), clear func(context.Context) (bool, error)) (bool, error) {
	if !s.cfg.HostClaim {
		if clear != nil {
			if free, err := clear(ctx); err != nil || !free {
				return false, err
			}
		}
		return insert(s.store)
	}
	w, err := s.claimControl()
	if err != nil {
		return false, err
	}
	appID, err := w.EnrollNewApp(ctx, acct.Sqid, app)
	if err != nil {
		return false, err
	}
	ctx, err = s.claimEnrollmentContext(ctx, acct, app, appID)
	if err != nil {
		return false, err
	}
	if clear != nil {
		if free, err := clear(ctx); err != nil || !free {
			return false, err
		}
	}
	created := false
	err = s.store.withAutoAppSQL(ctx, acct.ID, app, "sql.CreateApp", func(st *Store) error {
		var err error
		if created, err = insert(st); err != nil || !created {
			return err
		}
		return st.BindClaimAppIdentity(acct.ID, app, appID)
	})
	if err != nil {
		return false, err
	}
	return created, nil
}

// clearForCreate is the create's recheck and clear, under the caller's
// policyLock: a row for the name now is a lost race (free false, nothing
// deleted); otherwise the clear runs as one attempt of hold, and a refused
// attempt, or one whose context ended during the clear, is a failed clear.
func (s *Server) clearForCreate(ctx context.Context, acct *Account, app string, hold policyHolding) (free bool, err error) {
	if has, err := s.store.HasAppIn(acct.ID, app); err != nil || has {
		return false, err
	}
	actx, done, ref := s.policyAttempt(ctx, hold)
	if ref != nil {
		done()
		return false, fmt.Errorf("%w: %s", errAppPolicyClear, ref.Msg)
	}
	announce, err := s.clearAppPolicy(actx, acct, app)
	// In every mode: a sole holding's attempt context is the caller's own,
	// and a create whose context ended is not finished on a store's word.
	// Settled here, before the announcement, so the serial write's latency
	// never counts against the holding.
	ended := actx.Err() != nil
	done()
	if announce {
		s.bumpSerialAppPolicy(ctx) // the old policy is gone, or may be (#1357)
	}
	if err != nil {
		return false, err
	}
	if ended {
		return false, fmt.Errorf("%w: the writer holding ended during the clear", errAppPolicyClear)
	}
	return true, nil
}

// appPolicyPresent reads the name's policy key. Only confirmed absence is
// false; an error reading the key is errAppPolicyClear, so a create that
// cannot tell fails closed as a failed clear.
func (s *Server) appPolicyPresent(ctx context.Context, acct *Account, app string) (bool, error) {
	key := apppolicy.Key(acct.Sqid, app)
	if _, _, err := s.cfg.Releases.Get(ctx, key); errors.Is(err, os.ErrNotExist) {
		return false, nil
	} else if err != nil {
		return false, fmt.Errorf("%w: read %s: %w", errAppPolicyClear, key, err)
	}
	return true, nil
}

// clearAppPolicy deletes an earlier app's policy at the name's key. It reads
// first: deployments built from infra/modules/region-host deny
// s3:DeleteObject across the deployment bucket, and a delete is sent even for
// an absent key, so confirmed absence sends no delete (Astra plan R5-1). A
// present object is deleted as the app's "app-policy-clear" mutation; any
// failure, an access-denied delete included, is errAppPolicyClear. Under
// claims a failed delete is an issued effect: it settles uncertain and leaves
// the name's admission closed, so later creates of the name fail closed until
// claim recovery covers it (a follow-up for claim activation).
//
// announce reports a delete that may have landed (policyWriteMayHaveLanded):
// the caller moves the app-policy token (#1357) once it has settled the
// clear against its holding, so a slow announcement never reads as the
// holding ending during the clear.
func (s *Server) clearAppPolicy(ctx context.Context, acct *Account, app string) (announce bool, err error) {
	if present, err := s.appPolicyPresent(ctx, acct, app); err != nil || !present {
		return false, err
	}
	err = s.appMutation(ctx, acct, app, "app-policy-clear", func(ctx context.Context) error {
		err := apppolicy.Delete(ctx, s.cfg.Releases, acct.Sqid, app)
		announce = policyWriteMayHaveLanded(err)
		return err
	})
	if err != nil {
		return announce, fmt.Errorf("%w: %w", errAppPolicyClear, err)
	}
	return announce, nil
}
