package console

import (
	"context"
	"errors"
	"fmt"
	"log"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/provision"
)

// Bringing what is off into line with the open operator actions (spec
// 2026-12-23-operator-review-and-suspension §5). Boxes already refuse the
// hosts an account's limits record lists (plans 4d), so stopping a site is
// a write to that record and a serial bump.

// errNoPlanCatalog is a console with no plans: it publishes no limits
// records, so there is no list for boxes to read.
var errNoPlanCatalog = errors.New("no plan catalog")

// mergedDisabled is every host boxes must refuse for row's account: those a
// lapse turned off and those an operator did.
func mergedDisabled(row AccountPlanRow) []string {
	if len(row.OperatorDisabled) == 0 {
		return row.Disabled
	}
	out := slices.Concat(row.Disabled, row.OperatorDisabled)
	slices.Sort(out)
	return slices.Compact(out)
}

// operatorHosts is every host the open actions turn off. An account's own
// names are covered by a wildcard, so an app created later is off before
// any pass sees it. A read that fails is an error beside the hosts that
// could be worked out: the caller adds them and never takes any away.
func (s *Server) operatorHosts(ctx context.Context, acct *Account, open []OperatorAction) ([]string, error) {
	if len(open) == 0 {
		return nil, nil
	}
	whole := false
	apps := map[string]bool{}
	for _, a := range open {
		whole = whole || a.Kind == actionAccount
		if a.Kind == actionApp {
			apps[a.App] = true
		}
	}
	var out []string
	var errs []error
	domain := strings.ToLower(strings.TrimSpace(s.cfg.AppsDomain))
	if whole {
		if domain != "" {
			out = append(out, acct.Sqid+"."+domain, "*."+acct.Sqid+"."+domain)
		}
		live, err := s.store.LiveAppsCreated(acct.ID)
		if err != nil {
			errs = append(errs, fmt.Errorf("apps: %w", err))
		}
		for app := range live {
			apps[app] = true
		}
	}
	for _, app := range slices.Sorted(maps.Keys(apps)) {
		if apex := s.apexHost(acct.Sqid, app); apex != "" {
			out = append(out, apex, "*."+apex)
		}
		hosts, err := provision.RecordHosts(ctx, s.cfg.Releases, acct.Sqid, app)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: instances: %w", app, err))
		}
		out = append(out, hosts...)
		workers, err := provision.ListSidecarRecordsStrict(ctx, s.cfg.Releases, acct.Sqid, app)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: workers: %w", app, err))
		}
		for _, w := range workers {
			out = append(out, w.Host)
		}
	}
	// Every name a claim gives the account, its regional names included, not
	// only the custom domains a plan counts.
	claims, unread, err := s.claims.ListWithUnread(ctx, s.cfg.Releases)
	if err != nil {
		errs = append(errs, fmt.Errorf("domains: %w", err))
	}
	for _, c := range claims {
		if c.Account != acct.Sqid || (!whole && !apps[c.App]) {
			continue
		}
		out = append(out, c.Host)
		if c.Catchall || c.Wildcard {
			out = append(out, "*."+strings.TrimPrefix(c.Host, "*."))
		}
	}
	for _, u := range unread {
		if u.Account == acct.Sqid || u.Account == "" {
			errs = append(errs, fmt.Errorf("domain %s could not be read", u.Host))
		}
		if u.Account == acct.Sqid && whole {
			out = append(out, u.Host)
		}
	}
	for i := range out {
		out[i] = strings.ToLower(out[i])
	}
	slices.Sort(out)
	return slices.Compact(out), errors.Join(errs...)
}

// convergeActions brings an account into line with its open actions, and
// back when they are undone. The door that takes an action calls it, and
// the limits pass repeats it each minute, so a part that failed is finished
// later. An error is a part that is not in force yet.
//
// Every part is tried, whatever became of the others, and each action
// records how far each got.
func (s *Server) convergeActions(ctx context.Context, acct *Account, now time.Time) error {
	defer s.lapseLock(acct.ID)()
	owed, err := s.store.owedActionsFor(ctx, acct.ID)
	if err != nil {
		return err
	}
	var open []OperatorAction
	for _, a := range owed {
		if a.UndoneAt.IsZero() {
			open = append(open, a)
		}
	}
	parts := map[string]string{}
	var errs []error
	for _, p := range []struct {
		name string
		do   func() error
	}{
		{partApps, func() error { return s.convergeActionHosts(ctx, acct, open, now) }},
		{partEmail, func() error { return s.convergeHeldMail(ctx, acct, open, now) }},
		{partPush, func() error { return s.convergeHeldPush(ctx, acct, open, now) }},
		{partStorage, func() error { return s.convergeHeldStores(ctx, acct, open, now) }},
	} {
		parts[p.name] = partDone
		if err := p.do(); err != nil {
			parts[p.name] = partFailed
			errs = append(errs, fmt.Errorf("%s: %w", p.name, err))
		}
	}
	for _, a := range owed {
		if err := s.store.SetActionParts(ctx, a, parts, len(errs) == 0, now); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func (s *Server) convergeActionHosts(ctx context.Context, acct *Account, open []OperatorAction, now time.Time) error {
	if s.cfg.PlanCatalog == nil || s.cfg.Releases == nil {
		return errNoPlanCatalog
	}
	if s.store.planExempt(acct.ID) {
		return errPlanExempt
	}
	row, err := s.store.AccountPlanContext(ctx, acct.ID)
	if err != nil {
		return err
	}
	if row == nil {
		// Not given its default plan yet, so it has no record to write to.
		if _, err := s.store.EnsureDefaultPlans(s.cfg.PlanCatalog.DefaultPlan, now); err != nil {
			return err
		}
		if row, err = s.store.AccountPlanContext(ctx, acct.ID); err != nil {
			return err
		}
		if row == nil {
			return fmt.Errorf("account %s has no plan row", acct.Sqid)
		}
	}
	hosts, readErr := s.operatorHosts(ctx, acct, open)
	if readErr != nil {
		hosts = append(hosts, row.OperatorDisabled...)
	}
	changed, err := s.store.SetOperatorDisabled(ctx, acct.ID, hosts, now)
	if err != nil {
		return errors.Join(readErr, err)
	}
	if changed {
		if row, err = s.store.AccountPlanContext(ctx, acct.ID); err != nil {
			return errors.Join(readErr, err)
		}
	}
	if changed || row.PublishedRevision < row.Revision {
		if err := s.publishAccountLimits(ctx, *row, now); err != nil {
			return errors.Join(readErr, fmt.Errorf("limits record: %w", err))
		}
		s.bumpSerial(ctx)
	}
	return readErr
}

// operatorActionsPass converges every account with an action not fully in
// force or not fully taken back, and now and then the rest.
func (s *Server) operatorActionsPass(ctx context.Context, now time.Time) {
	ids, err := s.store.ActionAccounts(ctx, now)
	if err != nil {
		log.Printf("console: operator actions: %v", err)
		jobFailed(ctx, fmt.Errorf("operator actions: %w", err))
		return
	}
	for _, id := range ids {
		if ctx.Err() != nil {
			return
		}
		acct, err := s.store.AccountByIDContext(ctx, id)
		if err == nil && acct != nil {
			err = s.convergeActions(ctx, acct, now)
		}
		if err != nil {
			log.Printf("console: operator actions: account %d: %v", id, err)
			jobFailed(ctx, fmt.Errorf("operator actions: account %d: %w", id, err))
		}
	}
}
