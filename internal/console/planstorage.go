package console

import (
	"context"
	"errors"
	"fmt"
	"log"
	"time"

	"github.com/carlosframework/platform/internal/appconfig"
	"github.com/carlosframework/platform/internal/objstore"
)

// storageDenyDue is whether the account's stores should refuse new uploads
// (plans 4b, spec §5.5): past grace with notice received, or at twice the
// cap, the table's hard ceiling, which does not wait for notice (Paul,
// 2026-10-25).
func storageDenyDue(st capState, now time.Time) bool {
	return afterGraceDue(st, now) || (st.Level.over() && st.Limit > 0 && st.Used >= 2*st.Limit)
}

// convergeStorageDeny brings every provisioned store of the account in line
// with storageDenyDue: it marks or clears each record's WritesDenied and
// re-runs the grant, which rewrites the policy (the regrantForScanning
// precedent). An unmeasured storage cap changes nothing: unknown is not
// over, and not under either.
func (s *Server) convergeStorageDeny(ctx context.Context, acct *Account, st capState, measured bool, now time.Time) error {
	if !measured {
		return nil
	}
	return s.convergeStores(ctx, acct, storageDenyDue(st, now), st, now)
}

// clearStorageDeny lifts the deny from every store of an account whose
// plan no longer limits storage (Astra plans-4b finding 5): with no cap
// there is nothing to be over.
func (s *Server) clearStorageDeny(ctx context.Context, acct *Account, now time.Time) error {
	return s.convergeStores(ctx, acct, false, capState{}, now)
}

// convergeStores applies want to every provisioned store of the account.
// Each store is tried; one that fails does not hold the others back
// (Astra plans-4b finding 4).
func (s *Server) convergeStores(ctx context.Context, acct *Account, want bool, st capState, now time.Time) error {
	if s.cfg.PlanCatalog == nil || s.cfg.StoreProvisioner == nil {
		return nil
	}
	apps, err := s.store.AppsIn(acct.ID)
	if err != nil {
		return err
	}
	var errs []error
	for _, app := range apps {
		envs, err := objstore.StoreEnvironments(ctx, s.cfg.Releases, acct.Sqid, app)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", app, err))
			continue
		}
		for _, env := range append([]string{""}, envs...) {
			if err := s.convergeStoreDeny(ctx, acct, app, env, st, want, now); err != nil {
				errs = append(errs, fmt.Errorf("%s/%s: %w", app, env, err))
			}
		}
	}
	return errors.Join(errs...)
}

// convergeStoreDeny brings one store to want: the record's WritesDenied
// first, then the policy through the grant, then WritesDenyApplied once
// the grant succeeded. A store whose grant failed is retried on the next
// pass, because WritesDenyApplied still disagrees.
func (s *Server) convergeStoreDeny(ctx context.Context, acct *Account, app, env string, st capState, want bool, now time.Time) error {
	rec, _, err := objstore.GetIn(ctx, s.cfg.Releases, acct.Sqid, app, env)
	if err != nil {
		return err
	}
	if rec == nil || rec.Provisioned == nil {
		return nil
	}
	have := rec.WritesDenied != nil
	applied := rec.WritesDenyApplied != nil && *rec.WritesDenyApplied
	if have == want && applied == want {
		return nil
	}
	pub, err := appconfig.ParsePublicKey(s.cfg.SecretsPub, "CARLOS_SECRETS_PUBKEY")
	if err != nil {
		log.Printf("console: plan storage %s: no secrets key, store policies left as they are: %v", acct.Sqid, err)
		jobFailed(ctx, fmt.Errorf("plan storage %s: no secrets key, store policies left as they are: %w", acct.Sqid, err))
		return nil
	}
	action, detail := "store.writes_allowed", fmt.Sprintf("plan storage: %d of %d bytes; new uploads allowed again", st.Used, st.Limit)
	if want {
		action, detail = "store.writes_denied", fmt.Sprintf("plan storage: %d of %d bytes; new uploads refused, downloads and deletes still work", st.Used, st.Limit)
	}
	if have != want {
		var wd *objstore.WritesDenied
		if want {
			wd = &objstore.WritesDenied{Reason: fmt.Sprintf("plan storage: %d of %d bytes", st.Used, st.Limit), At: now}
		}
		if _, err := objstore.SetWritesDenied(ctx, s.cfg.Releases, acct.Sqid, app, env, wd); err != nil {
			return err
		}
	}
	source := objstore.GrantSourceOperator
	if rec.Grant != nil && rec.Grant.Source != "" {
		source = rec.Grant.Source
	}
	if _, err := claimAppCall(s, ctx, acct, app, "plan-storage-regrant", func(ctx context.Context) (*objstore.Record, error) {
		return objstore.GrantIn(ctx, s.cfg.Releases, s.cfg.StoreProvisioner, s.cfg.StoreDeployment,
			pub, acct.Sqid, app, env, "plan", source, "", now)
	}); err != nil {
		return err
	}
	if _, err := objstore.SetWritesDenyApplied(ctx, s.cfg.Releases, acct.Sqid, app, env, want); err != nil {
		return err
	}
	s.audit(acct, app, "plan", action, detail)
	return nil
}
