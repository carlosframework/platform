// CAS-guarded reads and writes of a Manifest, on top of release.Store — the
// same read-modify-write-with-If-Match discipline release.Promote already
// uses for channel pointers, without that function's signing (config
// manifests aren't a fleet trust boundary the way a channel pointer is:
// nothing executes because a manifest says so).
package appconfig

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"

	"github.com/carlosframework/platform/internal/release"
)

// Get fetches app's config manifest, an empty one (not an error) if it has
// never been configured — a valid state for `list`, which has nothing to
// print either way.
func Get(ctx context.Context, s release.Store, acct, app string) (*Manifest, error) {
	m, found, err := getIfExists(ctx, s, acct, app)
	if err != nil {
		return nil, err
	}
	if !found {
		return &Manifest{Schema: 1, App: app, Vars: map[string]Var{}}, nil
	}
	return m, nil
}

// getIfExists is Get plus the one bit Get deliberately folds away: whether a
// manifest object exists in the bucket at all. An empty manifest is
// ambiguous on its own — "never configured" and "configured, then fully
// unset" both read as zero vars — and Sync must tell them apart: the first
// has to leave a host's hand-staged env file untouched, the second has to
// converge it to empty. found==false means no object, and the returned
// manifest is nil.
func getIfExists(ctx context.Context, s release.Store, acct, app string) (*Manifest, bool, error) {
	if !release.ValidAccount(acct) {
		return nil, false, fmt.Errorf("config: invalid account %q", acct)
	}
	if !release.ValidApp(app) {
		return nil, false, fmt.Errorf("config: invalid app %q", app)
	}
	return getIfExistsAt(ctx, s, Key(acct, app))
}

// getIfExistsAt is getIfExists generalized to any manifest key — Key(acct,
// app) for the default bundle, EnvironmentKey(acct, app, name) for a named
// one (see environments.go). Same shape either way: a config.json and a
// named environment bundle are the identical manifest format at sibling
// bucket paths, so one read path serves both.
func getIfExistsAt(ctx context.Context, s release.Store, key string) (*Manifest, bool, error) {
	raw, _, err := s.Get(ctx, key)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, false, nil
		}
		return nil, false, err
	}
	var m Manifest
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, false, fmt.Errorf("config %s: %w", key, err)
	}
	// json.Unmarshal has already dropped any fields this binary doesn't
	// know about, so acting on a newer-schema manifest would silently
	// discard whatever those fields meant. Refuse instead.
	if m.Schema > 1 {
		return nil, false, fmt.Errorf("config %s: schema %d is newer than this binary understands — upgrade carlos", key, m.Schema)
	}
	return &m, true, nil
}

// getForWrite is Get plus the etag a caller needs to write back — a
// not-found manifest reads as empty with etag "" (create-only Put).
func getForWrite(ctx context.Context, s release.Store, acct, app string) (Manifest, string, error) {
	return getForWriteAt(ctx, s, Key(acct, app), app)
}

// getForWriteAt is getForWrite generalized to any manifest key — see
// getIfExistsAt's doc comment for why one path serves both the default
// bundle and a named environment.
func getForWriteAt(ctx context.Context, s release.Store, key, app string) (Manifest, string, error) {
	raw, etag, err := s.Get(ctx, key)
	switch {
	case err == nil:
		var m Manifest
		if uerr := json.Unmarshal(raw, &m); uerr != nil {
			return Manifest{}, "", fmt.Errorf("config %s: %w", key, uerr)
		}
		// Same newer-schema refusal as getIfExists — writing back through
		// this path would downgrade the object to schema 1 minus the fields
		// unmarshal already dropped.
		if m.Schema > 1 {
			return Manifest{}, "", fmt.Errorf("config %s: schema %d is newer than this binary understands — upgrade carlos", key, m.Schema)
		}
		return m, etag, nil
	case errors.Is(err, os.ErrNotExist):
		return Manifest{Schema: 1, App: app, Vars: map[string]Var{}}, "", nil
	default:
		return Manifest{}, "", err
	}
}

// apply reads, applies sets and unsets, and writes back via CAS. A racing
// concurrent write surfaces as release.ErrCASConflict — callers report it
// and let the operator re-run; there is no automatic retry, matching
// release.Promote's own behavior.
func apply(ctx context.Context, s release.Store, acct, app string, sets map[string]Var, unsets []string) error {
	if !release.ValidAccount(acct) {
		return fmt.Errorf("config: invalid account %q", acct)
	}
	if !release.ValidApp(app) {
		return fmt.Errorf("config: invalid app %q", app)
	}
	return applyAt(ctx, s, Key(acct, app), app, sets, unsets)
}

// applyAt is apply generalized to any manifest key — see getIfExistsAt's doc
// comment for why one path serves both the default bundle and a named
// environment. Callers validate acct/app/environment-name themselves before
// reaching here, same division as apply does for Key(acct, app).
func applyAt(ctx context.Context, s release.Store, key, app string, sets map[string]Var, unsets []string) error {
	for k, v := range sets {
		if !ValidVarName(k) {
			return fmt.Errorf("config: invalid var name %q", k)
		}
		// Env values are validated here, while the operator can still see
		// the plaintext — a bad value that only failed at render time would
		// stall the whole app's config convergence on every host, hours
		// later and out of sight. Secret values get the same check in the
		// CLI, before sealing; by this point they're opaque envelopes.
		if v.Kind == "env" {
			if err := ValidVarValue(v.Value); err != nil {
				return fmt.Errorf("config: var %s: %w", k, err)
			}
		}
	}
	m, etag, err := getForWriteAt(ctx, s, key, app)
	if err != nil {
		return err
	}
	if m.Vars == nil {
		m.Vars = map[string]Var{}
	}
	for _, k := range unsets {
		delete(m.Vars, k)
	}
	for k, v := range sets {
		m.Vars[k] = v
	}
	m.Schema, m.App = 1, app
	raw, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	_, err = s.Put(ctx, key, raw, etag)
	return err
}

// SetEnv writes one or more plaintext config vars.
func SetEnv(ctx context.Context, s release.Store, acct, app string, kv map[string]string) error {
	sets := make(map[string]Var, len(kv))
	for k, v := range kv {
		sets[k] = Var{Kind: "env", Value: v}
	}
	return apply(ctx, s, acct, app, sets, nil)
}

// SetSecret writes one or more secrets. sealed values must already be
// Seal-produced envelopes — this function stores them opaquely and never
// sees plaintext.
func SetSecret(ctx context.Context, s release.Store, acct, app string, sealed map[string]string) error {
	sets := make(map[string]Var, len(sealed))
	for k, v := range sealed {
		sets[k] = Var{Kind: "secret", Envelope: v}
	}
	return apply(ctx, s, acct, app, sets, nil)
}

// Unset removes vars (env or secret) by key. Unsetting a key that isn't set
// is a no-op success, matching heroku config:unset's idempotence.
func Unset(ctx context.Context, s release.Store, acct, app string, keys []string) error {
	return apply(ctx, s, acct, app, nil, keys)
}
