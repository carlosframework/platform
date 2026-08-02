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
// never been configured — a valid state for `list` and for Sync (which
// separately decides whether an empty manifest is worth acting on).
func Get(ctx context.Context, s release.Store, acct, app string) (*Manifest, error) {
	if !release.ValidAccount(acct) {
		return nil, fmt.Errorf("config: invalid account %q", acct)
	}
	if !release.ValidApp(app) {
		return nil, fmt.Errorf("config: invalid app %q", app)
	}
	raw, _, err := s.Get(ctx, Key(acct, app))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return &Manifest{Schema: 1, App: app, Vars: map[string]Var{}}, nil
		}
		return nil, err
	}
	var m Manifest
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, fmt.Errorf("config %s: %w", Key(acct, app), err)
	}
	return &m, nil
}

// getForWrite is Get plus the etag a caller needs to write back — a
// not-found manifest reads as empty with etag "" (create-only Put).
func getForWrite(ctx context.Context, s release.Store, acct, app string) (Manifest, string, error) {
	raw, etag, err := s.Get(ctx, Key(acct, app))
	switch {
	case err == nil:
		var m Manifest
		if uerr := json.Unmarshal(raw, &m); uerr != nil {
			return Manifest{}, "", fmt.Errorf("config %s: %w", Key(acct, app), uerr)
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
	for k := range sets {
		if !ValidVarName(k) {
			return fmt.Errorf("config: invalid var name %q", k)
		}
	}
	m, etag, err := getForWrite(ctx, s, acct, app)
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
	_, err = s.Put(ctx, Key(acct, app), raw, etag)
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
