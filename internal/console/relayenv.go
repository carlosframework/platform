// The relay's per-environment identities (team-scoped credentials §3a): an
// OWNED environment receives its own CARLOS_RELAY, derived from an
// incarnation of its own under the app's account and app, sealed with the
// same Binding{Account, App} and written into that environment's bundle
// alone; the aggregate every relay box reads carries one entry per owned
// environment beside the app's. The walks here converge the environment
// set from the bundles' owner marks on every pass, so an environment that
// is released loses its identity on the next sync and one that is adopted
// or forked gains one.
package console

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"sort"

	"github.com/carlosframework/platform/internal/appconfig"
	"github.com/carlosframework/platform/internal/relay"
)

// ownedEnvironmentNames is every owned environment of the app, sorted,
// with its owner: what the walks converge against.
func (s *Server) ownedEnvironmentNames(ctx context.Context, acct, app string) ([]string, error) {
	owners, err := appconfig.EnvironmentOwners(ctx, s.cfg.Releases, acct, app)
	if err != nil {
		return nil, err
	}
	var out []string
	for name, scope := range owners {
		if scope != "" {
			out = append(out, name)
		}
	}
	sort.Strings(out)
	return out, nil
}

// relayApplyConfigIn is relayApplyConfig for one owned environment: its
// own incarnation (drawn once, kept across re-applies so a rotation or a
// region change does not move it), the record's regions, written into
// env's bundle, sealed with the app's own sealer (relaySealKey: an owned
// environment's boxes are the app's). It mutates rec.Environments[env]; the
// caller writes the record.
func (s *Server) relayApplyConfigIn(ctx context.Context, sealer appconfig.Sealer, acct, app string, rec *relay.Record, env string) error {
	if err := s.requireRelayLease(); err != nil {
		return err
	}
	if rec.Environments == nil {
		rec.Environments = map[string]*relay.EnvironmentIssue{}
	}
	issue := rec.Environments[env]
	if issue == nil {
		issue = &relay.EnvironmentIssue{Incarnation: relay.NewIncarnation()}
		rec.Environments[env] = issue
	}
	masters, err := s.relayRegionMasters(ctx, rec.Regions)
	if err != nil {
		return err
	}
	value, suffixes, err := relay.BuildConfigFor(acct, app, issue.Incarnation, rec.Regions, masters, s.relayURLs)
	if err != nil {
		return err
	}
	v, err := sealer.Seal(appconfig.Binding{Account: acct, App: app}, []byte(value))
	if err != nil {
		return err
	}
	if err := s.requireRelayLease(); err != nil {
		return err
	}
	if _, err := appconfig.ApplyEnvironment(ctx, s.cfg.Releases, acct, app, env,
		map[string]appconfig.Var{relayVar: v}, nil); err != nil {
		return err
	}
	issue.IssuedSuffixes = suffixes
	issue.IssuedDigest = relayEnvelopeDigest(v.Envelope)
	return nil
}

// relayUnsetConfigIn removes CARLOS_RELAY from env's bundle, reading first
// for relayUnsetConfig's reason (an unset-only apply against a missing
// bundle is refused). A bundle that is gone is nothing to unset.
func (s *Server) relayUnsetConfigIn(ctx context.Context, acct, app, env string) (bool, error) {
	if err := s.requireRelayLease(); err != nil {
		return false, err
	}
	m, _, found, err := appconfig.GetEnvironment(ctx, s.cfg.Releases, acct, app, env)
	if err != nil || !found {
		return false, err
	}
	if _, present := m.Vars[relayVar]; !present {
		return false, nil
	}
	if err := s.requireRelayLease(); err != nil {
		return false, err
	}
	n, err := appconfig.ApplyEnvironment(ctx, s.cfg.Releases, acct, app, env, nil, []string{relayVar})
	return n > 0, err
}

// relayEnvironmentCurrent reports whether env's bundle holds exactly what
// the record says was issued to it, given the masters in force, sealed to
// the app's key now: relayConvergeWalk's test, per environment.
func (s *Server) relayEnvironmentCurrent(ctx context.Context, sealer appconfig.Sealer, acct, app string, rec *relay.Record, env string) (bool, error) {
	issue := rec.Environments[env]
	if issue == nil {
		return false, nil
	}
	masters, err := s.relayRegionMasters(ctx, rec.Regions)
	if err != nil {
		return false, err
	}
	want := make(map[string]string, len(masters))
	for _, m := range masters {
		want[m.Region] = relay.Suffix(acct, app, issue.Incarnation, m.Kid)
	}
	m, _, found, err := appconfig.GetEnvironment(ctx, s.cfg.Releases, acct, app, env)
	if err != nil || !found {
		return false, err
	}
	v, present := m.Vars[relayVar]
	return present && v.Kind == "secret" && v.Envelope != "" &&
		maps.Equal(issue.IssuedSuffixes, want) &&
		issue.IssuedDigest != "" && relayEnvelopeDigest(v.Envelope) == issue.IssuedDigest &&
		s.relaySealedToCurrent(v, sealer), nil
}

// relayConvergeEnvironments brings the record's environment identities
// into agreement with the app's OWNED environments: every owned one holds
// a current identity (issued if not), and every identity whose environment
// is no longer owned is withdrawn (its variable unset, its entry dropped,
// so the next aggregate stops carrying it). It reports whether anything
// moved; the caller writes the record and publishes. sealer is the app's
// (relaySealKey), chosen by the caller before its first write.
func (s *Server) relayConvergeEnvironments(ctx context.Context, sealer appconfig.Sealer, acct, app string, rec *relay.Record) (bool, error) {
	owned, err := s.ownedEnvironmentNames(ctx, acct, app)
	if err != nil {
		return false, err
	}
	isOwned := make(map[string]bool, len(owned))
	changed := false
	for _, env := range owned {
		isOwned[env] = true
		current, err := s.relayEnvironmentCurrent(ctx, sealer, acct, app, rec, env)
		if err != nil {
			return changed, err
		}
		if current {
			continue
		}
		if err := s.relayApplyConfigIn(ctx, sealer, acct, app, rec, env); err != nil {
			return changed, err
		}
		changed = true
	}
	for env := range rec.Environments {
		if isOwned[env] {
			continue
		}
		if _, err := s.relayUnsetConfigIn(ctx, acct, app, env); err != nil {
			return changed, err
		}
		delete(rec.Environments, env)
		changed = true
	}
	if len(rec.Environments) == 0 {
		rec.Environments = nil
	}
	return changed, nil
}

// relayWithdrawEnvironments is the disable walk's half: every environment
// identity withdrawn, variables unset, entries dropped.
func (s *Server) relayWithdrawEnvironments(ctx context.Context, acct, app string, rec *relay.Record) error {
	for env := range rec.Environments {
		if _, err := s.relayUnsetConfigIn(ctx, acct, app, env); err != nil {
			return err
		}
	}
	rec.Environments = nil
	return nil
}

// relayEnvironmentHook is the console's call into the relay from the
// doors that bring an owned environment into being or release one
// (teamcreds.go): with the relay enabled for the app, converge the
// environment set and publish; otherwise nothing. Under the app's lock
// and permit like every relay operation.
//
// The app's key (relaySealKey) is chosen after relayReady and before the
// first write; an app with none gets nothing, and its callers log why. It
// takes no account lock: its callers hold it (the config PUT for a team
// write, the environment adopt door), or take it themselves first (the
// environment fork door, Task 7). The release paths call it unlocked; a
// release seals nothing unless an owned environment is also missing its
// identity.
func (s *Server) relayEnvironmentHook(ctx context.Context, acct, app string) error {
	if s.cfg.Releases == nil {
		return nil
	}
	rec, _, err := relay.GetRecord(ctx, s.cfg.Releases, acct, app)
	if err != nil {
		return err
	}
	if rec == nil || !rec.Enabled {
		return nil
	}
	if err := s.relayReady(); err != nil {
		if errors.Is(err, errRelayNoBucket) || errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	sealer, err := s.relaySealKey(ctx, acct, app)
	if err != nil {
		return err
	}
	mu := s.relayAppLock(acct, app)
	mu.Lock()
	defer mu.Unlock()
	return s.relayAppMutation(ctx, acct, app, "relay-environments", func(ctx context.Context) error {
		if err := s.requireRelayLease(); err != nil {
			return err
		}
		rec, etag, err := relay.GetRecord(ctx, s.cfg.Releases, acct, app)
		if err != nil || rec == nil || !rec.Enabled {
			return err
		}
		changed, err := s.relayConvergeEnvironments(ctx, sealer, acct, app, rec)
		if err != nil {
			return err
		}
		if !changed {
			return nil
		}
		if _, err := s.relayPutRecord(ctx, acct, app, rec, etag); err != nil {
			return err
		}
		if err := s.relayPublishAggregate(ctx); err != nil {
			return fmt.Errorf("relay environments %s/%s: publish: %w", acct, app, err)
		}
		return nil
	})
}
